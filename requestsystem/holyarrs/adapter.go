// Package holyarrs lets the request system order from HolyArrs, through
// every-arr's own client. It reads the settings and checks them.
package holyarrs

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"strconv"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	"github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/httpclient"
	"github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/requestsystem"

	api "github.com/grtn91/silo-plugins-requests-every-arr/internal/holyarrs"
	"github.com/grtn91/silo-plugins-requests-every-arr/internal/safehttp"
	"github.com/grtn91/silo-plugins-requests-every-arr/requestsystem/flow"
)

// manager is one HolyArrs server. Every error it returns is a *flow.Problem.
type manager struct {
	asks   *api.Client
	raw    *httpclient.Client // for the one route the client has no method for; follows no redirect
	server string
}

func newManager(address, key string) *manager {
	sum := sha256.Sum256([]byte("holyarrs " + address))
	return &manager{asks: api.New(address, key), raw: direct(address, key), server: hex.EncodeToString(sum[:16])}
}

// direct is safehttp's client without redirects. Go makes a GET of a POST or a
// DELETE that is redirected, and that would look like a success.
func direct(address, key string) *httpclient.Client {
	client := *safehttp.Client
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return httpclient.New(address, key, &client)
}

func (m *manager) Server() string { return m.server }

// Find also returns requests in a quality the owner added. HolyArrs may join a
// standard request to one of those.
func (m *manager) Find(ctx context.Context, want flow.Want) ([]flow.Order, error) {
	match := matchOf(want.Title)
	asks, err := m.asks.ListAsks(ctx, match.Kind)
	if err != nil {
		return nil, m.problem(ctx, err, false)
	}
	var out []flow.Order
	for _, ask := range asks {
		if ask.ID > 0 && ask.FourK == want.FourK && match.Identifies(ask) {
			out = append(out, orderOf(ask))
		}
	}
	return out, nil
}

func (m *manager) Place(ctx context.Context, want flow.Want) (flow.Order, error) {
	match := matchOf(want.Title)
	body := api.AskBody{ID: match.Refs[0], Kind: match.Kind, Quality: api.QualityStandard}
	if want.FourK {
		body.Quality = api.QualityFourK
	}
	for _, season := range want.Seasons {
		body.Seasons = append(body.Seasons, int(season))
	}
	out, err := m.asks.CreateAsk(ctx, body)
	if err != nil {
		if code, answer, _ := api.ParseError(err); code == http.StatusConflict && answer.InLibrary {
			return flow.Order{}, &flow.Problem{Kind: flow.InLibrary, Status: code}
		}
		return flow.Order{}, m.problem(ctx, err, true)
	}
	// HolyArrs looked the title up itself, and may know the request it joined
	// by another ID only. So the ID is not compared.
	if out.Ask.ID <= 0 || out.Ask.Kind != match.Kind {
		return flow.Order{}, &flow.Problem{Kind: flow.Unclear}
	}
	return orderOf(out.Ask), nil
}

func (m *manager) Read(ctx context.Context, id string) (flow.Order, error) {
	ask, err := m.read(ctx, id)
	if err != nil {
		return flow.Order{}, err
	}
	return orderOf(*ask), nil
}

func (m *manager) read(ctx context.Context, id string) (*api.Ask, error) {
	number, _ := strconv.ParseInt(id, 10, 64) // orderOf wrote it
	ask, err := m.asks.GetAsk(ctx, number)
	if err != nil {
		return nil, m.problem(ctx, err, false)
	}
	if ask.ID != number { // not HolyArrs
		return nil, &flow.Problem{Kind: flow.Unreachable}
	}
	return ask, nil
}

// Approve leaves the folder and the Pick rules to HolyArrs' settings.
func (m *manager) Approve(ctx context.Context, id string) (flow.Order, error) {
	number, _ := strconv.ParseInt(id, 10, 64)
	out, err := m.asks.ApproveAsk(ctx, number, api.ApproveBody{})
	if err != nil {
		return flow.Order{}, m.problem(ctx, err, true)
	}
	if out.Ask.ID != number {
		return flow.Order{}, &flow.Problem{Kind: flow.Unclear}
	}
	return orderOf(out.Ask), nil
}

// Withdraw reads the request first, because an account that may approve can
// also take back a request that is under way. HolyArrs has no condition for
// this, so an approval between the two calls is not noticed.
func (m *manager) Withdraw(ctx context.Context, id string) error {
	ask, err := m.read(ctx, id)
	if err != nil {
		return err
	}
	if ask.State != api.StateAsked || !ask.Mine || len(ask.People) != 1 {
		return &flow.Problem{Kind: flow.Rejected}
	}
	err = m.raw.DoJSON(ctx, http.MethodDelete, "/api/v1/asks/"+strconv.FormatInt(ask.ID, 10), nil, nil)
	if err != nil {
		return m.problem(ctx, err, true)
	}
	return nil
}

// problem sorts an error of the client. Its text can hold an address or an
// answer, so only the kind and the status go on.
func (m *manager) problem(ctx context.Context, err error, write bool) *flow.Problem {
	out := sorted(err, write)
	if out.Kind != flow.Gone {
		return out
	}
	// A proxy without HolyArrs behind it says 404 too, and so may HolyArrs to
	// an account it does not know. Only a known account can tell what is gone.
	if _, err := m.asks.GetMe(ctx); err != nil {
		if out = sorted(err, false); out.Kind == flow.Gone {
			out.Kind = flow.Unreachable
		}
	}
	return out
}

func sorted(err error, write bool) *flow.Problem {
	out := &flow.Problem{Kind: flow.Rejected, Status: api.StatusCode(err)}
	switch {
	case errors.Is(err, api.ErrNotAuthenticated), out.Status == http.StatusUnauthorized:
		out.Kind = flow.BadKey
	case out.Status == http.StatusForbidden:
		out.Kind = flow.Forbidden
	case out.Status == http.StatusNotFound:
		out.Kind = flow.Gone
	case write && api.IsAmbiguous(err) && !api.IsSafeToResend(err):
		out.Kind = flow.Unclear
	case out.Status == 0: // also an answer that is not HolyArrs'
		out.Kind = flow.Unreachable
	case !write, api.IsTransient(err):
		// A read asks for nothing that could be refused. HolyArrs answers 409
		// to all of them while its requests part is off.
		out.Kind = flow.Busy
	}
	return out
}

func matchOf(title *pluginv1.RequestTitle) api.Match {
	id := title.GetExternalIds()["tmdb"]
	out := api.Match{Kind: api.KindMovie, TMDBID: id, Refs: []string{"tmdb:" + id}}
	if title.GetMediaType() == requestsystem.MediaSeries {
		out.Kind = api.KindShow
		// HolyArrs may know a show by one of these only.
		for _, source := range []string{"tvdb", "imdb"} {
			if id := title.GetExternalIds()[source]; id != "" {
				out.Refs = append(out.Refs, source+":"+id)
			}
		}
	}
	return out
}

func orderOf(ask api.Ask) flow.Order {
	out := flow.Order{ID: strconv.FormatInt(ask.ID, 10), Step: stepOf(ask), FourK: ask.FourK}
	if ask.AvailableAt != nil {
		out.AvailableAt = *ask.AvailableAt
	}
	// Single episodes and future seasons can't be said in an Order, so one
	// that has them is neither whole nor for its seasons.
	if len(ask.Episodes) > 0 || ask.FutureOnly {
		return out
	}
	out.Whole = len(ask.Seasons) == 0
	for _, season := range ask.Seasons {
		out.Seasons = append(out.Seasons, int32(season))
	}
	return out
}

func stepOf(ask api.Ask) flow.Step {
	switch ask.State {
	case api.StateAsked:
		return flow.Asked
	case api.StateTurnedDown:
		return flow.Declined
	case api.StateAvailable:
		return flow.Available
	case api.StateApproved:
	default:
		return flow.Unknown
	}
	switch {
	case ask.Problem != "": // such as a title that is no longer in HolyArrs
		return flow.Failed
	case ask.TitleID == nil && ask.Adding:
		return flow.Adding
	case ask.TitleID == nil:
		return flow.Failed
	case ask.Step == nil: // nothing left to do, and not yet called available
		return flow.Unknown
	}
	return map[string]flow.Step{
		api.StepSearching: flow.Searching, api.StepDownloading: flow.Downloading, api.StepImporting: flow.Importing,
		api.StepWaiting: flow.Waiting, api.StepNotOut: flow.NotOut, api.StepWaitingOnAdmin: flow.NeedsAdmin, api.StepNotKept: flow.NotFollowed,
	}[ask.Step.Kind] // Unknown for a new one
}
