// Package holyarrsrouter implements the request_router.v1 RPCs over HolyArrs' native
// request ("ask") API. The Server holds no state and stores no credentials;
// every call carries its own connections.
package holyarrsrouter

import (
	"context"
	"errors"
	"fmt"
	"github.com/grtn91/silo-plugins-requests-every-arr/internal/safeerr"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/grtn91/silo-plugins-requests-every-arr/internal/holyarrs"
)

// Server implements the request_router.v1 RPCs. It is stateless.
type Server struct {
	pluginv1.UnimplementedRequestRouterServer
}

// New returns a ready-to-serve request router.
func New() *Server { return &Server{} }

// title is the HolyArrs identity of a Silo request.
type title struct {
	kind  string         // holyarrs.KindMovie | holyarrs.KindShow
	id    string         // the id sent to HolyArrs, e.g. tmdb:693134
	match holyarrs.Match // how to recognise its asks, and the seasons wanted (Quality unset)
}

var (
	digits = regexp.MustCompile(`^[1-9][0-9]{0,11}$`)
	imdbID = regexp.MustCompile(`^tt[0-9]{1,12}$`)
)

// titleOf translates the Silo descriptor. Movies need a TMDB id (HolyArrs asks
// for movies by TMDB only). Series prefer TMDB and fall back to TVDB, then
// IMDb, all of which HolyArrs accepts for shows and Silo sends with the same
// meaning ("tvdb" a TVDB series id, "imdb" a tt-prefixed IMDb id).
func titleOf(d *pluginv1.RequestDescriptor) (title, error) {
	ids := d.GetExternalIds()
	tmdb := strings.TrimSpace(ids["tmdb"])
	if !digits.MatchString(tmdb) {
		tmdb = ""
	}
	switch d.GetMediaType() {
	case "movie":
		if tmdb == "" {
			return title{}, errors.New("request has no TMDB id; HolyArrs asks for movies by TMDB id")
		}
		ref := "tmdb:" + tmdb
		return title{kind: holyarrs.KindMovie, id: ref, match: holyarrs.Match{Kind: holyarrs.KindMovie, TMDBID: tmdb, Refs: []string{ref}}}, nil
	case "series":
		var refs []string
		if tmdb != "" {
			refs = append(refs, "tmdb:"+tmdb)
		}
		if v := strings.TrimSpace(ids["tvdb"]); digits.MatchString(v) {
			refs = append(refs, "tvdb:"+v)
		}
		if v := strings.TrimSpace(ids["imdb"]); imdbID.MatchString(v) {
			refs = append(refs, "imdb:"+v)
		}
		if len(refs) == 0 {
			return title{}, errors.New("request has no TMDB, TVDB or IMDb id for HolyArrs to find the series by")
		}
		var seasons []int
		for _, n := range d.GetSeasons() {
			seasons = append(seasons, int(n))
		}
		return title{kind: holyarrs.KindShow, id: refs[0], match: holyarrs.Match{Kind: holyarrs.KindShow, TMDBID: tmdb, Refs: refs, Seasons: seasons}}, nil
	}
	return title{}, fmt.Errorf("HolyArrs requests support movies and series, not %q", d.GetMediaType())
}

// Time budgets. The host bounds each router RPC (60 seconds today); a write
// gets at most two thirds of what is left so a reconcile can still run when
// the write's answer is lost.
const (
	maxWrite = 45 * time.Second
	maxRead  = 10 * time.Second
)

func budget(ctx context.Context, most time.Duration, share float64) time.Duration {
	if deadline, ok := ctx.Deadline(); ok {
		return min(most, time.Duration(float64(time.Until(deadline))*share))
	}
	return most
}

func withBudget(ctx context.Context, most time.Duration, share float64) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, budget(ctx, most, share))
}

// Fulfill asks HolyArrs for the title once per (connection, quality) and
// returns one target each. Targets run concurrently and are contained: one
// failing quality or connection never affects the others.
//
// When every target failed for a reason that may pass (HolyArrs down or rate
// limiting) and HolyArrs surely made no ask, it returns an error instead: Silo
// keeps the request approved and submits it again with backoff. An ask that may
// have been made is never submitted again that way: HolyArrs joins open asks
// only, so an ask an admin declined in the meantime would be made and approved
// anew. Silo cannot retry one target of several, so one that succeeded, was
// refused for good or may have been made keeps the whole answer.
func (s *Server) Fulfill(ctx context.Context, req *pluginv1.FulfillRequest) (*pluginv1.FulfillResponse, error) {
	t, err := titleOf(req.GetRequest())
	if err != nil {
		// One request-level failure, not N identical per-target failures.
		return &pluginv1.FulfillResponse{Message: err.Error()}, nil
	}
	type job struct {
		conn Connection
		q    *pluginv1.RequestedQuality
	}
	var jobs []job
	for _, c := range req.GetConnections() {
		conn := connectionFromRouter(c)
		for _, q := range req.GetQualities() {
			if q.GetIs4K() && !conn.Supports4K {
				continue // this connection does not take 4K; never fall back to HD
			}
			jobs = append(jobs, job{conn, q})
		}
	}
	if len(jobs) == 0 {
		return &pluginv1.FulfillResponse{Message: "no HolyArrs connection handles the requested qualities"}, nil
	}
	// Read the account once per connection, fresh, before any ask is made: an
	// outage found here is safe to retry. With approval in HolyArrs, an account
	// that HolyArrs auto-approves would also skip the review the admin chose.
	// The check is shared by the HD and 4K targets.
	refused := map[string]string{}
	outage := map[string]bool{} // refused only because HolyArrs is down or rate limiting
	{
		var mu sync.Mutex
		var pre sync.WaitGroup
		seen := map[string]bool{}
		for _, j := range jobs {
			if seen[j.conn.ID] {
				continue
			}
			seen[j.conn.ID] = true
			pre.Go(func() {
				msg, transient := accountProblem(ctx, j.conn)
				mu.Lock()
				refused[j.conn.ID], outage[j.conn.ID] = msg, transient
				mu.Unlock()
			})
		}
		pre.Wait()
	}
	targets := make([]*pluginv1.FulfillmentTarget, len(jobs))
	transient := make([]bool, len(jobs))
	var wg sync.WaitGroup
	for i, j := range jobs {
		if msg := refused[j.conn.ID]; msg != "" {
			targets[i] = &pluginv1.FulfillmentTarget{Quality: j.q.GetId(), ConnectionId: j.conn.ID, Status: holyarrs.SiloFailed, Message: msg}
			transient[i] = outage[j.conn.ID]
			continue
		}
		wg.Go(func() {
			targets[i], transient[i] = fulfillOne(ctx, j.conn, j.q, t)
		})
	}
	wg.Wait()
	if !slices.Contains(transient, false) {
		return nil, status.Error(codes.Unavailable, targets[0].Message)
	}
	return &pluginv1.FulfillResponse{Targets: targets}, nil
}

// accountProblem says why nothing can be asked over a connection now, or ""
// when it can, and whether the reason may pass by itself (see
// holyarrs.IsTransient). With approval in Silo only such a passing reason
// counts; the ask itself brings out any other.
//
// With approval in HolyArrs it also says why the connection cannot keep that
// promise. It fails closed: an account that cannot be read is refused too. The
// owner is refused because HolyArrs' owner auto-approval is a setting this key
// may not read. A permission change between this check and the ask is left to
// HolyArrs.
func accountProblem(ctx context.Context, conn Connection) (string, bool) {
	if err := checkBaseURL(conn.BaseURL); err != nil {
		return err.Error(), false
	}
	mctx, cancel := withBudget(ctx, maxRead, 0.25)
	me, err := holyarrs.New(conn.BaseURL, conn.APIKey).GetMe(mctx)
	cancel()
	if conn.AutoApprove {
		if holyarrs.IsTransient(err) {
			return holyarrs.Describe(err), true
		}
		return "", false
	}
	if err != nil {
		return "approval is set to HolyArrs, but the HolyArrs account could not be checked: " + holyarrs.Describe(err), holyarrs.IsTransient(err)
	}
	return reviewAccountProblem(me), false
}

// reviewAccountProblem checks an account for approval in HolyArrs. It fails
// closed: an answer that does not name a known non-owner role and list the
// account's permissions is refused.
func reviewAccountProblem(me *holyarrs.Me) string {
	switch {
	case me.Role != "admin" && me.Role != "member" && me.Role != "owner", me.Perms == nil:
		return "approval is set to HolyArrs, but HolyArrs did not say which role and permissions the account has, so the plugin cannot tell whether HolyArrs would approve its requests on its own"
	case me.Role == "owner":
		return "approval is set to HolyArrs, but the API key belongs to HolyArrs' owner, whose requests HolyArrs can approve on its own; use a dedicated account"
	case me.Has(holyarrs.PermAutoApprove):
		return "approval is set to HolyArrs, but the HolyArrs account has the auto_approve permission, so HolyArrs would approve its requests without an admin; remove that permission or set approval to Silo"
	}
	return ""
}

// mayExist ends the message of a target whose ask HolyArrs may have made.
const mayExist = "; HolyArrs may already have this request: check there before pressing Retry"

// fulfillOne submits one (connection, quality) target. It also reports whether
// the target failed for a reason that may pass by itself, with no ask made.
func fulfillOne(ctx context.Context, conn Connection, q *pluginv1.RequestedQuality, t title) (*pluginv1.FulfillmentTarget, bool) {
	target := &pluginv1.FulfillmentTarget{Quality: q.GetId(), ConnectionId: conn.ID}
	fail := func(msg string) (*pluginv1.FulfillmentTarget, bool) {
		target.Status = holyarrs.SiloFailed
		target.Message = msg
		return target, false
	}
	// Nothing to get, so HolyArrs made no ask: report it done without an id
	// rather than invent one.
	ready := func(body holyarrs.ErrorBody) (*pluginv1.FulfillmentTarget, bool) {
		target.Status = holyarrs.SiloCompleted
		target.ExternalStatus = holyarrs.StateAvailable
		target.Message = "already in HolyArrs' library"
		if body.Server != "" {
			target.Message = "already available on a media server HolyArrs knows"
		}
		return target, false
	}
	if errs := conn.FieldErrors(); len(errs) > 0 {
		return fail(joinFieldErrors(errs))
	}
	if err := checkBaseURL(conn.BaseURL); err != nil {
		return fail(err.Error())
	}
	if strings.TrimSpace(conn.APIKey) == "" {
		return fail("the connection has no API key")
	}
	client := holyarrs.New(conn.BaseURL, conn.APIKey)
	line := conn.QualityFor(q.GetIs4K())
	m := t.match
	m.Quality = line
	// Bounded, so a HolyArrs that hangs is answered before the host gives up on
	// the call and on its other targets.
	lookUp := func() (*holyarrs.Ask, error) {
		lctx, cancel := withBudget(ctx, maxRead, 0.5)
		defer cancel()
		return client.FindExistingAsk(lctx, m)
	}

	cctx, cancel := withBudget(ctx, maxWrite, 2.0/3)
	want := holyarrs.AskBody{ID: t.id, Kind: t.kind, Quality: line, Seasons: m.Seasons, Follow: false}
	res, err := client.CreateAsk(cctx, want)
	cancel()

	var ask *holyarrs.Ask
	var notes []string
	switch {
	case err == nil && res.Ask.ID > 0:
		if !gives(&res.Ask, m.Seasons) {
			return fail(fmt.Sprintf("HolyArrs answered with request %d, which does not cover the requested seasons; once that request is decided in HolyArrs, this one can be retried", res.Ask.ID))
		}
		if !askFits(res, m) {
			return fail(fmt.Sprintf("HolyArrs answered with request %d, which is not for this title in the %q quality", res.Ask.ID, line))
		}
		ask = &res.Ask
		if res.Joined || res.Already {
			notes = append(notes, "joined an existing HolyArrs request")
		}
	case err == nil:
		// 2xx without an ask id: find what HolyArrs made rather than
		// queue a target that cannot be tracked.
		found, have, ferr := recoverAsk(ctx, client, want, m)
		if have.Ready {
			return ready(have)
		}
		if ferr != nil {
			return fail("HolyArrs accepted the request but returned no request id, and no matching request could be found" + mayExist)
		}
		ask = found
	default:
		code, body, isStatus := holyarrs.ParseError(err)
		switch {
		case isStatus && code == http.StatusConflict && body.InLibrary:
			if body.Ready {
				return ready(body)
			}
			found, ferr := lookUp()
			if ferr != nil {
				// HolyArrs is already getting the title for its library
				// outside any ask. There is no request id to track; Silo's
				// library presence check completes the target once the
				// media arrives.
				target.Status = holyarrs.SiloQueued
				target.ExternalStatus = "in_library"
				target.Message = "HolyArrs already has this title in its library and is getting it; no HolyArrs request tracks it, so Silo completes it when the media reaches Silo's library"
				return target, false
			}
			ask = found
		case isStatus && code == http.StatusConflict:
			// A conflict is not automatically a duplicate: reuse only an
			// open or available ask for exactly this title and quality.
			found, ferr := lookUp()
			if ferr != nil {
				return fail(holyarrs.Describe(err))
			}
			ask = found
			notes = append(notes, "reused existing HolyArrs request")
		case holyarrs.IsAmbiguous(err) && !holyarrs.IsSafeToResend(err):
			found, have, ferr := recoverAsk(ctx, client, want, m)
			if have.Ready {
				return ready(have)
			}
			if ferr != nil {
				return fail(holyarrs.Describe(err) + mayExist)
			}
			ask = found
			notes = append(notes, "recovered after an unclear answer from HolyArrs")
		case code == http.StatusBadRequest && len(m.Seasons) > 0:
			return fail(holyarrs.Describe(err) + "; HolyArrs may not list one of the requested seasons")
		default:
			target, _ = fail(holyarrs.Describe(err))
			return target, holyarrs.IsSafeToResend(err)
		}
	}

	// Silo approved this request, so with approval in Silo the plugin
	// approves a waiting ask for the title, whether it made the ask or joined
	// one. Approval happens here, with the config Silo resolved for this
	// request (route overrides and request picks included). Anything left to
	// retry is recorded in the external id (see targetref.go).
	body := conn.ApproveFor(ask, q.GetIs4K())
	var pending *pendingApproval
	if conn.AutoApprove {
		if ask.State == holyarrs.StateAsked {
			var note string
			ask, note = approve(ctx, client, ask, body, m.Seasons)
			if note != "" {
				notes = append(notes, note)
			}
		} else if !body.Empty() && ask.State != holyarrs.StateTurnedDown {
			// Said, not hidden: the request runs on the settings it was approved with.
			notes = append(notes, choicesNotApplied(body))
		}
		// Owed until settled, whether this call approved it or joined an ask
		// someone approved that HolyArrs is still adding (and may roll back).
		// A poll can approve it only if it can tell the ask again, so an ask
		// the request's own ids do not identify is left to HolyArrs.
		// The line must be a valid HolyArrs line id: it is written into the
		// external id, which Silo stores and logs.
		if !settled(ask) {
			if validQualityID(ask.Quality) && stillFor(ask, t, q.GetIs4K(), ask.Quality) {
				pending = &pendingApproval{Body: body, FourK: q.GetIs4K(), Line: ask.Quality}
			} else {
				for i, n := range notes {
					notes[i] = strings.TrimSuffix(n, retryPromise)
				}
				notes = append(notes, "approve it in HolyArrs if it stays waiting: the plugin cannot identify this HolyArrs request again to retry")
			}
		}
	}
	mapped := holyarrs.MapStatus(ask)
	target.ExternalId = formatTargetRef(ask.ID, pending)
	target.Status = mapped.Status
	target.ExternalStatus = mapped.External
	target.Message = safeerr.Scrub(joinMessages(append(notes, mapped.Message)...), conn.APIKey)
	target.Wording = wording(mapped)
	return target, false
}

// recoverAsk finds the ask behind a create whose answer was lost. HolyArrs
// leaves out the seasons it already keeps up to date, so that ask can name
// fewer than were requested, but so can an older one. When this account has
// only such an ask open, the same body is sent once more: HolyArrs joins or
// widens the ask or makes the missing one, and answers that everything is in
// the library when the ask at hand is all there was left to get. When that
// answer says everything is ready, no ask is left to track: it is returned
// instead of one.
func recoverAsk(ctx context.Context, client *holyarrs.Client, want holyarrs.AskBody, m holyarrs.Match) (ask *holyarrs.Ask, have holyarrs.ErrorBody, err error) {
	lctx, lcancel := withBudget(ctx, maxRead, 0.5)
	asks, err := client.ListAsks(lctx, m.Kind)
	lcancel()
	if err != nil {
		return nil, have, err
	}
	if ask, err := holyarrs.FindAsk(asks, m); err == nil {
		return ask, have, nil
	}
	var part *holyarrs.Ask
	for i := range asks {
		a := &asks[i]
		open := a.State == holyarrs.StateAsked || a.State == holyarrs.StateApproved
		if a.Mine && open && a.Quality == m.Quality && m.Identifies(*a) && a.Narrows(m.Seasons) && (part == nil || a.ID > part.ID) {
			part = a
		}
	}
	if part == nil {
		return nil, have, holyarrs.ErrNotFound
	}
	cctx, cancel := withBudget(ctx, maxWrite, 2.0/3)
	defer cancel()
	res, err := client.CreateAsk(cctx, want)
	if err != nil {
		_, body, _ := holyarrs.ParseError(err)
		switch {
		case body.InLibrary && body.Ready:
			return nil, body, nil
		case body.InLibrary:
			return part, have, nil
		}
		return nil, have, err
	}
	if res.Ask.ID <= 0 || !askFits(res, m) {
		return nil, have, holyarrs.ErrNotFound
	}
	return &res.Ask, have, nil
}

// askFits validates the ask HolyArrs returned for a create: the same kind and
// title, and the requested copy. HolyArrs lets lines on the main copy share
// one open ask, so a joined ask may carry another main-copy line; a 4K target
// must always get a 4K ask and an HD target never one. An ask for seasons may
// name more than were requested (it was joined or widened) or fewer (HolyArrs
// leaves out those it already keeps up to date), but not different ones, and
// not only single episodes or future seasons.
func askFits(res *holyarrs.AskResult, m holyarrs.Match) bool {
	a := res.Ask
	if a.Kind != m.Kind {
		return false
	}
	// A series asked by TVDB or IMDb only cannot be matched by TMDB id;
	// HolyArrs resolved the id itself, so the kind check has to do.
	if !m.Identifies(a) && m.TMDBID != "" {
		return false
	}
	if a.FourK != (m.Quality == holyarrs.QualityFourK) {
		return false
	}
	return gives(&a, m.Seasons) && (a.Quality == m.Quality || res.Joined || res.Already)
}

// gives reports whether an ask is for the requested seasons, or for those of
// them that HolyArrs did not keep up to date yet.
func gives(ask *holyarrs.Ask, seasons []int) bool {
	return ask.Covers(seasons) || ask.Narrows(seasons)
}

// asksForMore is the note on a waiting ask that asks for anything beyond the
// requested seasons. Silo approved only those, and approving fewer than the ask
// has would drop the rest, so such an ask is left to HolyArrs. Who is on it
// does not matter: what someone asked for stays on an ask they withdrew from,
// so even one only this account is on can hold seasons Silo never approved.
const asksForMore = "not approved: this HolyArrs request asks for more than Silo's request does, and the plugin cannot tell whether Silo approved the rest; approve it in HolyArrs"

// approve approves a waiting ask: Silo already approved the request. It
// returns the ask as it now stands and a note when approval did not happen.
// Only asks seen waiting are approved: HolyArrs' approve route also
// re-approves turned-down asks, which would overrule a refusal.
//
// Asks are shared, so the ask is read again right before the approval, which
// is not sent when that read fails or shows an ask that is decided, is no
// longer the one the caller checked, or asks for more than the requested
// seasons. HolyArrs approves whatever the ask holds when the call
// arrives, so a change between this read and the approval still gets through;
// only a check inside HolyArrs' approve route could rule that out.
//
// body carries the Pick rules and Library folder to approve with (zero
// fields: HolyArrs' request settings).
func approve(ctx context.Context, client *holyarrs.Client, ask *holyarrs.Ask, body holyarrs.ApproveBody, seasons []int) (*holyarrs.Ask, string) {
	decided := func(a *holyarrs.Ask) (*holyarrs.Ask, string) {
		if !body.Empty() && a.State != holyarrs.StateTurnedDown {
			return a, choicesNotApplied(body)
		}
		return a, ""
	}
	cctx, ccancel := withBudget(ctx, maxRead, 0.25)
	now, err := client.GetAsk(cctx, ask.ID)
	ccancel()
	switch {
	case err != nil:
		return ask, "not approved yet: the HolyArrs request could not be checked again (" + holyarrs.Describe(err) + ")" + retryPromise
	case now.ID == ask.ID && now.State != holyarrs.StateAsked:
		// Before the comparison: whoever decides an ask may also move it to
		// another quality line.
		return decided(now)
	case !sameAsk(now, ask):
		return ask, "not approved: the HolyArrs request changed while it was being approved; approve it in HolyArrs"
	case now.Beyond(seasons):
		return now, asksForMore
	}
	actx, cancel := withBudget(ctx, maxWrite, 2.0/3)
	res, err := client.ApproveAsk(actx, ask.ID, body)
	cancel()
	if err == nil && res.Ask.ID == ask.ID {
		if n := strings.TrimSpace(res.Notice); n != "" {
			return &res.Ask, "HolyArrs: " + n
		}
		return &res.Ask, ""
	}
	// Someone decided it first (409), or the answer was lost: read it again.
	// HolyArrs keeps adding an approved title after the caller hangs up.
	rctx, rcancel := withBudget(ctx, maxRead, 0.5)
	fresh, gerr := client.GetAsk(rctx, ask.ID)
	rcancel()
	if gerr == nil && fresh.ID == ask.ID {
		if fresh.State != holyarrs.StateAsked {
			return decided(fresh)
		}
		ask = fresh
	}
	if code, eb, ok := holyarrs.ParseError(err); ok && code == http.StatusConflict && eb.StorageGroup != "" {
		// HolyArrs' storage group leaves the folder to a person. Retrying
		// changes nothing until someone picks one, so say who can.
		return ask, fmt.Sprintf("not approved yet: HolyArrs' storage group %q leaves the Library folder to a person; "+
			"approve this request in HolyArrs and pick the folder there (a Library folder set on the connection, or picked by the approver, helps later requests)", eb.StorageGroup)
	}
	why := "no usable answer"
	if err != nil {
		why = holyarrs.Describe(err)
	}
	return ask, "created in HolyArrs but not approved yet (" + why + ")" + retryPromise
}

// sameAsk reports whether two reads are of one ask for the same title, copy
// and quality line.
func sameAsk(a, b *holyarrs.Ask) bool {
	return a.ID == b.ID && a.Kind == b.Kind && a.TMDBID == b.TMDBID && a.Ref == b.Ref && a.FourK == b.FourK && a.Quality == b.Quality
}

// retryPromise ends an approval failure note when a status check retries it.
const retryPromise = "; approval is retried on the next status check"

// choicesNotApplied says a chosen Pick rules or Library folder could not be
// applied because HolyArrs had approved the request before the plugin could.
func choicesNotApplied(body holyarrs.ApproveBody) string {
	var what []string
	if body.PickRulesID != 0 {
		what = append(what, fmt.Sprintf("Pick rules %d", body.PickRulesID))
	}
	if body.LibraryFolderID != 0 {
		what = append(what, fmt.Sprintf("Library folder %d", body.LibraryFolderID))
	}
	return fmt.Sprintf("%s not applied: HolyArrs had already approved this request (auto-approval or an existing request), so it uses the settings it was approved with", strings.Join(what, " and "))
}

// CheckStatus reads each target's ask and maps its state back. It approves
// only asks whose external id says Fulfill's approval is still owed (see
// targetref.go), with the recorded body, so an approval that failed at
// Fulfill (HolyArrs says to approve again when its metadata server was slow)
// heals without an admin. It never decides approval from the config it is
// handed: Silo polls with the saved config, without route overrides or
// request picks. Targets whose connection is missing, whose id is malformed,
// or whose read fails transiently are left out so their last status stands.
func (s *Server) CheckStatus(ctx context.Context, req *pluginv1.CheckStatusRequest) (*pluginv1.CheckStatusResponse, error) {
	type connState struct {
		conn        Connection
		client      *holyarrs.Client
		unreachable bool
		me          *bool // nil: not asked yet
	}
	conns := map[string]*connState{}
	for _, c := range req.GetConnections() {
		conn := connectionFromRouter(c)
		if checkBaseURL(conn.BaseURL) != nil {
			continue
		}
		conns[conn.ID] = &connState{conn: conn, client: holyarrs.New(conn.BaseURL, conn.APIKey)}
	}
	// authenticated tells a 404 for a deleted ask from one for a wrong
	// key or URL: only an authenticated account's 404 means it is gone.
	authenticated := func(cs *connState) bool {
		if cs.me == nil {
			mctx, cancel := withBudget(ctx, maxRead, 0.5)
			_, err := cs.client.GetMe(mctx)
			cancel()
			ok := err == nil
			cs.me = &ok
		}
		return *cs.me
	}

	type pending struct {
		cs    *connState
		ask   *holyarrs.Ask
		owed  *pendingApproval
		slot  int
		refID string
	}
	// The title the targets are for: a marked ask is approved only while it
	// is still the ask for this title and tier, since an admin can point a
	// saved connection at another HolyArrs.
	t, titleErr := titleOf(req.GetRequest())
	var statuses []*pluginv1.TargetStatus
	var waiting []pending
	for _, ref := range req.GetTargets() {
		cs, ok := conns[ref.GetConnectionId()]
		if !ok || cs.unreachable {
			continue
		}
		tref, ok := parseTargetRef(ref.GetExternalId())
		if !ok {
			continue // no ask tracks it (Silo's presence check completes it), or the id is not ours
		}
		id := tref.AskID
		rctx, cancel := withBudget(ctx, maxRead, 0.5)
		ask, err := cs.client.GetAsk(rctx, id)
		cancel()
		if err != nil {
			code := holyarrs.StatusCode(err)
			switch {
			case code == http.StatusNotFound && authenticated(cs):
				statuses = append(statuses, &pluginv1.TargetStatus{
					Quality: ref.GetQuality(), ConnectionId: ref.GetConnectionId(),
					Status: holyarrs.SiloFailed, ExternalStatus: "deleted",
					Message: "the request no longer exists in HolyArrs",
				})
			case code == 0:
				// Unreachable: skip this connection's other targets too.
				cs.unreachable = true
			}
			continue
		}
		if ask.ID != id {
			continue
		}
		// A marked target's ask must still be the one it was made for, in
		// any state: an ask that is not (the connection now points at
		// another HolyArrs) is neither reported nor approved, and the last
		// status stands.
		if tref.Pending != nil && (titleErr != nil || !stillFor(ask, t, tref.Pending.FourK, tref.Pending.Line)) {
			continue
		}
		owed := tref.Pending != nil && ask.State == holyarrs.StateAsked
		var notes []string
		if owed && ask.Beyond(t.match.Seasons) {
			owed, notes = false, []string{asksForMore}
		}
		statuses = append(statuses, statusOf(ref, ask, notes, cs.conn.APIKey))
		if owed {
			waiting = append(waiting, pending{cs, ask, tref.Pending, len(statuses) - 1, ref.GetExternalId()})
		}
	}
	// Approvals go last and only while time is left, so a slow HolyArrs
	// never costs the statuses already read.
	for _, p := range waiting {
		if budget(ctx, time.Hour, 1) < 15*time.Second {
			break
		}
		ask, note := approve(ctx, p.cs.client, p.ask, p.owed.Body, t.match.Seasons)
		ref := &pluginv1.TargetRef{Quality: statuses[p.slot].GetQuality(), ConnectionId: statuses[p.slot].GetConnectionId()}
		var notes []string
		if note != "" {
			notes = append(notes, note)
		}
		statuses[p.slot] = statusOf(ref, ask, notes, p.cs.conn.APIKey)
	}
	return &pluginv1.CheckStatusResponse{Statuses: statuses}, nil
}

// statusOf maps an ask to a target status. HolyArrs' notices and problems
// are passed on, scrubbed of anything credential-like and of the key.
func statusOf(ref *pluginv1.TargetRef, ask *holyarrs.Ask, notes []string, apiKey string) *pluginv1.TargetStatus {
	mapped := holyarrs.MapStatus(ask)
	return &pluginv1.TargetStatus{
		Quality:        ref.GetQuality(),
		ConnectionId:   ref.GetConnectionId(),
		Status:         mapped.Status,
		ExternalStatus: mapped.External,
		Message:        safeerr.Scrub(joinMessages(append(notes, mapped.Message)...), apiKey),
		Wording:        wording(mapped),
	}
}

// stillFor reports whether ask is still the ask a marked target was made
// for: same kind and title, the same quality line, and the same copy (an HD
// target never matches a 4K ask; a 4K target's ask may be in an own line the
// connection keeps as its 4K copy, which HolyArrs does not flag as 4K).
func stillFor(ask *holyarrs.Ask, t title, fourK bool, line string) bool {
	if ask.Kind != t.match.Kind || !t.match.Identifies(*ask) || ask.Quality != line {
		return false
	}
	return fourK || !ask.FourK
}

// wording converts a mapped status's wording. Silo accepts wording only on
// queued and downloading targets.
func wording(m holyarrs.Mapped) *pluginv1.RequestStatusWording {
	if m.Wording == nil || (m.Status != holyarrs.SiloQueued && m.Status != holyarrs.SiloDownloading) {
		return nil
	}
	return &pluginv1.RequestStatusWording{Label: m.Wording.Label, Detail: m.Wording.Detail}
}

// TestConnection checks the base URL and API key against /auth/me, the
// account's permissions for what the connection is set to do, and the
// configured quality lines against those the account may ask for. It never
// submits a request and never returns a gRPC error.
func (s *Server) TestConnection(ctx context.Context, req *pluginv1.TestConnectionRequest) (*pluginv1.TestConnectionResponse, error) {
	conn := connectionFromRouter(req.GetConnection())
	failed := func(msg string) (*pluginv1.TestConnectionResponse, error) {
		return &pluginv1.TestConnectionResponse{Ok: false, Message: msg}, nil
	}
	if err := checkBaseURL(conn.BaseURL); err != nil {
		return failed(err.Error())
	}
	if errs := conn.FieldErrors(); len(errs) > 0 {
		return failed(joinFieldErrors(errs))
	}
	client := holyarrs.New(conn.BaseURL, conn.APIKey)
	me, err := client.GetMe(ctx)
	if err != nil {
		return failed(holyarrs.Describe(err))
	}
	if msg := permissionProblems(me, conn); msg != "" {
		return failed(msg)
	}
	if !conn.AutoApprove {
		if msg := reviewAccountProblem(me); msg != "" {
			return failed(msg)
		}
	}
	limit, err := client.GetLimit(ctx)
	if err != nil {
		return failed("connected, but could not read the account's request qualities: " + holyarrs.Describe(err))
	}
	if errs := qualityErrors(limit, conn); len(errs) > 0 {
		return failed(joinFieldErrors(errs))
	}
	msg := fmt.Sprintf("connected to HolyArrs as %q", me.Name)
	if conn.hasPickRules() {
		rules, err := client.GetPickRules(ctx)
		switch {
		case err == nil:
			if errs := pickRulesErrors(rules, conn); len(errs) > 0 {
				return failed(joinFieldErrors(errs))
			}
		case holyarrs.StatusCode(err) == http.StatusForbidden:
			msg += "; the chosen Pick rules could not be checked: listing them needs the manage_library permission"
		default:
			return failed("connected, but could not read HolyArrs' Pick rules: " + holyarrs.Describe(err))
		}
	}
	if conn.hasLibraryFolders() {
		folders, err := client.GetLibraryFolders(ctx)
		switch {
		case err == nil:
			if errs := libraryFolderErrors(folders, conn); len(errs) > 0 {
				return failed(joinFieldErrors(errs))
			}
		case holyarrs.StatusCode(err) == http.StatusForbidden:
			msg += "; the chosen Library folders could not be checked: listing them needs the manage_library permission"
		default:
			return failed("connected, but could not read HolyArrs' Library folders: " + holyarrs.Describe(err))
		}
	}
	if conn.hasApproveChoices() && me.Role == "owner" {
		msg += "; HolyArrs applies its own auto-approval to the owner's requests when its owner auto-approve setting is on, and then ignores the chosen Pick rules and Library folders: use a dedicated account"
	}
	if !conn.AutoApprove {
		msg += "; requests wait for approval in HolyArrs"
	}
	return &pluginv1.TestConnectionResponse{Ok: true, Message: msg}, nil
}

// permissionProblems says what the account lacks for the connection's
// settings, or what it holds that would overrule them; "" when it fits.
func permissionProblems(me *holyarrs.Me, conn Connection) string {
	var missing []string
	if !me.Has(holyarrs.PermAsk) {
		missing = append(missing, holyarrs.PermAsk)
	}
	if conn.AutoApprove && !me.Has(holyarrs.PermApprove) {
		missing = append(missing, holyarrs.PermApprove)
	}
	if conn.Supports4K && !me.Has(holyarrs.PermAskFourK) {
		missing = append(missing, holyarrs.PermAskFourK)
	}
	if len(missing) > 0 {
		return fmt.Sprintf("the HolyArrs account %q lacks the %s permission(s) this connection needs", me.Name, strings.Join(missing, ", "))
	}
	// With auto-approve off, HolyArrs admins decide. An account that
	// auto-approves its own asks would approve them anyway. The owner's
	// auto-approval depends on a setting this key may not read, so the
	// check covers other accounts only.
	if !conn.AutoApprove && me.Role != "owner" && me.Has(holyarrs.PermAutoApprove) {
		return "approval is set to HolyArrs, but the HolyArrs account has the auto_approve permission, so HolyArrs would approve its requests without an admin; remove that permission or set approval to Silo"
	}
	// Chosen Pick rules and folders are sent with the plugin's approval.
	// HolyArrs' own auto-approval runs first and takes its request settings.
	if conn.hasApproveChoices() && me.Role != "owner" && me.Has(holyarrs.PermAutoApprove) {
		return fmt.Sprintf("Pick rules or Library folders are chosen, but the HolyArrs account %q has the auto_approve permission, so HolyArrs approves its requests itself with its defaults; remove that permission so the plugin approves them", me.Name)
	}
	return ""
}

// ListConfigOptions fills the quality selects from the lines the account may
// ask for. An unreachable HolyArrs gets no options, and the form falls back
// to each field's static options.
func (s *Server) ListConfigOptions(ctx context.Context, req *pluginv1.ListConfigOptionsRequest) (*pluginv1.ListConfigOptionsResponse, error) {
	conn := connectionFromRouter(req.GetConnection())
	if checkBaseURL(conn.BaseURL) != nil || strings.TrimSpace(conn.APIKey) == "" {
		return &pluginv1.ListConfigOptionsResponse{}, nil
	}
	ctx, cancel := lookupContext(ctx)
	defer cancel()
	client := holyarrs.New(conn.BaseURL, conn.APIKey)
	out := map[string]*pluginv1.ConfigOptionList{}
	if limit, err := client.GetLimit(ctx); err == nil {
		maps.Copy(out, qualityOptions(limit))
	}
	// Listing Pick rules needs manage_library; without it the selects keep
	// their static "HolyArrs default" option.
	if rules, err := client.GetPickRules(ctx); err == nil {
		maps.Copy(out, pickRulesOptions(rules))
	}
	if folders, err := client.GetLibraryFolders(ctx); err == nil {
		maps.Copy(out, libraryFolderOptions(folders))
	}
	return &pluginv1.ListConfigOptionsResponse{OptionsByField: out}, nil
}

// Validate checks the config at save time: field types and quality ids
// always; the base URL's form; and, when HolyArrs answers, the lines against
// the account's. An unreachable HolyArrs does not block saving; Fulfill and
// TestConnection check again.
func (s *Server) Validate(ctx context.Context, req *pluginv1.ValidateRequest) (*pluginv1.ValidateResponse, error) {
	conn := connectionFromRouter(req.GetConnection())
	out := &pluginv1.ValidateResponse{FieldErrors: conn.FieldErrors()}
	baseOK := true
	if strings.TrimSpace(conn.BaseURL) != "" {
		if err := checkBaseURL(conn.BaseURL); err != nil {
			out.FormError = err.Error()
			baseOK = false
		}
	}
	if baseOK && conn.BaseURL != "" && strings.TrimSpace(conn.APIKey) != "" {
		lctx, cancel := lookupContext(ctx)
		client := holyarrs.New(conn.BaseURL, conn.APIKey)
		found := map[string]string{}
		if limit, err := client.GetLimit(lctx); err == nil {
			maps.Copy(found, qualityErrors(limit, conn))
		}
		if conn.hasPickRules() {
			if rules, err := client.GetPickRules(lctx); err == nil {
				maps.Copy(found, pickRulesErrors(rules, conn))
			}
		}
		if conn.hasLibraryFolders() {
			if folders, err := client.GetLibraryFolders(lctx); err == nil {
				maps.Copy(found, libraryFolderErrors(folders, conn))
			}
		}
		cancel()
		for k, v := range found {
			if _, ok := out.FieldErrors[k]; !ok {
				out.FieldErrors[k] = v
			}
		}
	}
	if len(out.FieldErrors) == 0 {
		out.FieldErrors = nil
	}
	return out, nil
}

// joinFieldErrors joins field errors in a stable order.
func joinFieldErrors(errs map[string]string) string {
	keys := make([]string, 0, len(errs))
	for k := range errs {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	msgs := make([]string, 0, len(keys))
	for _, k := range keys {
		msgs = append(msgs, errs[k])
	}
	return strings.Join(msgs, "; ")
}

// joinMessages joins the non-empty messages.
func joinMessages(msgs ...string) string {
	var out []string
	for _, m := range msgs {
		if m = strings.TrimSpace(m); m != "" {
			out = append(out, m)
		}
	}
	return strings.Join(out, "; ")
}
