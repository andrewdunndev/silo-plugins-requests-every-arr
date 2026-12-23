package holyarrs

import (
	"context"
	"fmt"
	"github.com/grtn91/silo-plugins-requests-every-arr/internal/safehttp"
	"net/url"
	"strconv"

	"github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/httpclient"
)

// Client is one HolyArrs connection. It wraps the SDK's JSON client, which
// sends the X-Api-Key header, bounds response sizes and maps non-2xx answers
// to *httpclient.StatusError.
type Client struct {
	c *httpclient.Client
}

// New builds a client for baseURL with apiKey. The key is only ever sent as
// the X-Api-Key header.
func New(baseURL, apiKey string) *Client {
	return &Client{c: safehttp.New(baseURL, apiKey)}
}

// GetMe returns the account behind the API key. A 2xx answer that is not an
// authenticated API-key identity is ErrNotAuthenticated, so a login page,
// proxy or local-network skip cannot pass for a working key.
func (c *Client) GetMe(ctx context.Context) (*Me, error) {
	var me Me
	if err := c.c.GetJSON(ctx, "/api/v1/auth/me", &me); err != nil {
		return nil, err
	}
	if me.ID <= 0 || me.Via != "api_key" {
		return nil, ErrNotAuthenticated
	}
	return &me, nil
}

// GetLimit returns the quality lines the account may ask for.
func (c *Client) GetLimit(ctx context.Context) (*Limit, error) {
	var l Limit
	if err := c.c.GetJSON(ctx, "/api/v1/asks/limit", &l); err != nil {
		return nil, err
	}
	return &l, nil
}

// CreateAsk submits an ask. HolyArrs answers 201 for a new ask and 200 with
// joined/already for an open ask it reused; both decode the same way. A 409
// for a title already in the library carries title_id/ready (see ParseError).
func (c *Client) CreateAsk(ctx context.Context, body AskBody) (*AskResult, error) {
	var out AskResult
	if err := c.c.PostJSON(ctx, "/api/v1/asks", body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetAsk fetches one ask. 404 means it is gone or the account may not see it.
func (c *Client) GetAsk(ctx context.Context, id int64) (*Ask, error) {
	var out Ask
	if err := c.c.GetJSON(ctx, "/api/v1/asks/"+strconv.FormatInt(id, 10), &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ApproveAsk approves a waiting ask. An empty body ({}) takes HolyArrs' request
// settings for library folder and Pick rules. HolyArrs applies a chosen
// pick_rules_id to main-copy asks only: a 4K ask always gets the 4K rules.
// HolyArrs also approves a turned-down ask through this route, so callers
// must only send asks they saw waiting. 409 means someone decided it first.
func (c *Client) ApproveAsk(ctx context.Context, id int64, body ApproveBody) (*AskResult, error) {
	var out AskResult
	if err := c.c.PostJSON(ctx, "/api/v1/asks/"+strconv.FormatInt(id, 10)+"/approve", body, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// List bounds. HolyArrs pages at most 500 asks per call; the plugin reads at
// most maxScan of the newest-first list, so a reconcile never pages forever.
const (
	pageSize = 500
	maxScan  = 2000
)

// ListAsks reads the asks of one kind, open ones first and then newest first,
// up to maxScan of them. An account that approves (or a plugin) sees
// everyone's asks; any other account sees only its own.
func (c *Client) ListAsks(ctx context.Context, kind string) ([]Ask, error) {
	var out []Ask
	for offset := 0; offset < maxScan; offset += pageSize {
		q := url.Values{}
		q.Set("kind", kind)
		q.Set("limit", strconv.Itoa(pageSize))
		q.Set("offset", strconv.Itoa(offset))
		var page askPage
		if err := c.c.GetJSON(ctx, "/api/v1/asks?"+q.Encode(), &page); err != nil {
			return nil, err
		}
		out = append(out, page.Asks...)
		if len(page.Asks) < pageSize || offset+len(page.Asks) >= page.Total {
			break
		}
	}
	return out, nil
}

// GetPickRules lists HolyArrs' Pick rules. It needs the manage_library
// permission; without it HolyArrs answers 403.
func (c *Client) GetPickRules(ctx context.Context) ([]PickRules, error) {
	var out pickRulesPage
	if err := c.c.GetJSON(ctx, "/api/v1/pick-rules", &out); err != nil {
		return nil, err
	}
	return out.PickRules, nil
}

// GetLibraryFolders lists HolyArrs' Library folders. It needs the
// manage_library permission; without it HolyArrs answers 403.
func (c *Client) GetLibraryFolders(ctx context.Context) ([]LibraryFolder, error) {
	var out libraryFoldersPage
	if err := c.c.GetJSON(ctx, "/api/v1/library-folders", &out); err != nil {
		return nil, err
	}
	return out.LibraryFolders, nil
}

// Match describes the ask a Silo target stands for.
type Match struct {
	Kind    string
	TMDBID  string   // empty when Silo has none
	Refs    []string // every id the plugin could have asked by, e.g. tmdb:1, tvdb:2
	Quality string
	Seasons []int // the requested seasons of a show; empty: the whole show
}

// Identifies reports whether a is an ask for the same title as m.
func (m Match) Identifies(a Ask) bool {
	if a.Kind != m.Kind {
		return false
	}
	if m.TMDBID != "" && a.TMDBID == m.TMDBID {
		return true
	}
	for _, r := range m.Refs {
		if r != "" && a.Ref == r {
			return true
		}
	}
	return false
}

// FindAsk returns the best ask in asks for m: same kind, title and quality
// line, asking for all of m's seasons; open asks before available ones, then
// the newest. Turned-down asks are never reused: a new Silo request must not
// inherit someone's refusal, and approving one would overrule it. Nor is an
// available ask reused for named seasons: it says what was in when it was
// done, which need not include a season or episodes that came later.
func FindAsk(asks []Ask, m Match) (*Ask, error) {
	var best *Ask
	for i := range asks {
		a := &asks[i]
		if a.ID <= 0 || !m.Identifies(*a) || a.Quality != m.Quality || !a.Covers(m.Seasons) {
			continue
		}
		if len(m.Seasons) > 0 && a.State == StateAvailable {
			continue
		}
		rank := statePriority(a.State)
		if rank == 0 {
			continue
		}
		if best == nil || rank > statePriority(best.State) || (rank == statePriority(best.State) && a.ID > best.ID) {
			best = a
		}
	}
	if best == nil {
		return nil, ErrNotFound
	}
	return best, nil
}

func statePriority(state string) int {
	switch state {
	case StateAsked, StateApproved:
		return 2
	case StateAvailable:
		return 1
	default:
		return 0
	}
}

// FindExistingAsk lists the kind's asks and picks the one for m.
func (c *Client) FindExistingAsk(ctx context.Context, m Match) (*Ask, error) {
	asks, err := c.ListAsks(ctx, m.Kind)
	if err != nil {
		return nil, fmt.Errorf("list asks: %w", err)
	}
	return FindAsk(asks, m)
}
