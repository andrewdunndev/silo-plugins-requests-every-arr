package holyarrsrouter

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/grtn91/silo-plugins-requests-every-arr/internal/holyarrs"
)

func fulfill(t *testing.T, d *pluginv1.RequestDescriptor, qs []*pluginv1.RequestedQuality, conns ...*pluginv1.RouterConnection) *pluginv1.FulfillResponse {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	resp, err := New().Fulfill(ctx, &pluginv1.FulfillRequest{Request: d, Qualities: qs, Connections: conns})
	if err != nil {
		t.Fatalf("Fulfill returned a gRPC error: %v", err)
	}
	return resp
}

// fulfillLater submits a request that must come back as an error, which is
// what makes Silo keep it and submit it again, and returns its message.
func fulfillLater(t *testing.T, d *pluginv1.RequestDescriptor, qs []*pluginv1.RequestedQuality, conns ...*pluginv1.RouterConnection) string {
	t.Helper()
	resp, err := New().Fulfill(context.Background(), &pluginv1.FulfillRequest{Request: d, Qualities: qs, Connections: conns})
	if status.Code(err) != codes.Unavailable {
		t.Fatalf("Fulfill = %+v, %v; want an Unavailable error so Silo retries", resp, err)
	}
	return status.Convert(err).Message()
}

func one(t *testing.T, resp *pluginv1.FulfillResponse) *pluginv1.FulfillmentTarget {
	t.Helper()
	if len(resp.GetTargets()) != 1 {
		t.Fatalf("want 1 target, got %d (message %q)", len(resp.GetTargets()), resp.GetMessage())
	}
	return resp.GetTargets()[0]
}

func TestFulfillMovieHDApprovesThePendingAsk(t *testing.T) {
	f := newFake(t)
	tg := one(t, fulfill(t, movie, []*pluginv1.RequestedQuality{hd}, f.conn("c1", nil)))
	if tg.Status != "queued" || tg.ExternalId != "101" || tg.Quality != "1080p" || tg.ConnectionId != "c1" || tg.ExternalStatus != "approved/searching" {
		t.Fatalf("target = %+v", tg)
	}
	if tg.Wording.GetLabel() != "Searching" {
		t.Fatalf("wording = %+v", tg.Wording)
	}
	if !reflect.DeepEqual(f.creates[0], holyarrs.AskBody{ID: "tmdb:693134", Kind: "movie", Quality: "standard", Follow: false}) {
		t.Fatalf("create body = %+v", f.creates[0])
	}
	if _, approves, _ := f.counts(); approves != 1 {
		t.Fatalf("approves = %d, want 1", approves)
	}
}

func TestFulfillAutoApprovedAskIsNotApprovedAgain(t *testing.T) {
	f := newFake(t)
	f.setPerms("ask", "approve", "auto_approve")
	tg := one(t, fulfill(t, movie, []*pluginv1.RequestedQuality{hd}, f.conn("c1", nil)))
	if tg.Status != "queued" || tg.ExternalStatus != "approved/searching" {
		t.Fatalf("target = %+v", tg)
	}
	if _, approves, _ := f.counts(); approves != 0 {
		t.Fatalf("approves = %d, want 0", approves)
	}
}

func TestFulfillApprovalDisabledLeavesTheAskWaiting(t *testing.T) {
	f := newFake(t)
	tg := one(t, fulfill(t, movie, []*pluginv1.RequestedQuality{hd}, f.conn("c1", map[string]any{"approval_mode": "holyarrs"})))
	if tg.Status != "queued" || tg.ExternalStatus != "asked" || tg.ExternalId != "101" || tg.Wording.GetLabel() != "Awaiting approval" {
		t.Fatalf("target = %+v", tg)
	}
	if _, approves, _ := f.counts(); approves != 0 {
		t.Fatalf("approves = %d, want 0", approves)
	}
}

func TestFulfillApprovalWithoutPermissionKeepsTheID(t *testing.T) {
	f := newFake(t)
	f.setPerms("ask")
	tg := one(t, fulfill(t, movie, []*pluginv1.RequestedQuality{hd}, f.conn("c1", nil)))
	// The approval is still owed: the id carries it for CheckStatus.
	if tg.Status != "queued" || tg.ExternalId != "101~a0.0.h.standard" || tg.ExternalStatus != "asked" {
		t.Fatalf("target = %+v", tg)
	}
	if !strings.Contains(tg.Message, "not approved yet") || !strings.Contains(tg.Message, "403") {
		t.Fatalf("message = %q", tg.Message)
	}
}

func TestFulfillApprovalFailureAfterCreatePreservesTheID(t *testing.T) {
	f := newFake(t)
	f.onApprove = func(w http.ResponseWriter, id int64) bool {
		reply(w, 503, map[string]string{"error": "The metadata server did not answer in time. It is back in Waiting; approve it again."})
		return true
	}
	tg := one(t, fulfill(t, movie, []*pluginv1.RequestedQuality{hd}, f.conn("c1", nil)))
	if tg.Status != "queued" || tg.ExternalId != "101~a0.0.h.standard" || !strings.Contains(tg.Message, "retried") {
		t.Fatalf("target = %+v", tg)
	}
}

func TestFulfillConcurrentApprovalReadsTheDecision(t *testing.T) {
	f := newFake(t)
	f.onApprove = func(w http.ResponseWriter, id int64) bool {
		// Another approver won the race.
		approveInPlace(f.find(id))
		reply(w, 409, map[string]string{"error": "this ask was already decided"})
		return true
	}
	tg := one(t, fulfill(t, movie, []*pluginv1.RequestedQuality{hd}, f.conn("c1", nil)))
	if tg.Status != "queued" || tg.ExternalStatus != "approved/searching" || tg.Message != "" {
		t.Fatalf("target = %+v", tg)
	}
}

func TestFulfillMovie4KAndDualQuality(t *testing.T) {
	f := newFake(t)
	resp := fulfill(t, movie, []*pluginv1.RequestedQuality{hd, uhd}, f.conn("c1", map[string]any{"supports_4k": true}))
	if len(resp.Targets) != 2 {
		t.Fatalf("targets = %+v", resp.Targets)
	}
	byQ := map[string]*pluginv1.FulfillmentTarget{}
	for _, tg := range resp.Targets {
		byQ[tg.Quality] = tg
	}
	if byQ["1080p"].ExternalId == byQ["2160p"].ExternalId || byQ["1080p"].ExternalId == "" || byQ["2160p"].ExternalId == "" {
		t.Fatalf("HD and 4K must be separate asks: %+v", resp.Targets)
	}
	qualities := map[string]bool{}
	for _, c := range f.creates {
		qualities[c.Quality] = true
	}
	if !qualities["standard"] || !qualities["4k"] {
		t.Fatalf("creates = %+v", f.creates)
	}
}

func TestFulfill4KSkipsAConnectionWithout4K(t *testing.T) {
	f := newFake(t)
	resp := fulfill(t, movie, []*pluginv1.RequestedQuality{uhd}, f.conn("c1", nil))
	if len(resp.Targets) != 0 || resp.Message == "" {
		t.Fatalf("resp = %+v", resp)
	}
	if creates, _, _ := f.counts(); creates != 0 {
		t.Fatal("a 4K request must never be sent as HD")
	}
}

func TestFulfillSeriesHDAnd4K(t *testing.T) {
	f := newFake(t)
	resp := fulfill(t, show, []*pluginv1.RequestedQuality{hd, uhd}, f.conn("c1", map[string]any{"supports_4k": true}))
	if len(resp.Targets) != 2 {
		t.Fatalf("targets = %+v", resp.Targets)
	}
	for _, c := range f.creates {
		if c.Kind != "show" || c.ID != "tmdb:1399" {
			t.Fatalf("create = %+v", c)
		}
	}
	for _, tg := range resp.Targets {
		if tg.Status != "queued" || tg.ExternalId == "" {
			t.Fatalf("target = %+v", tg)
		}
	}
}

func TestFulfillSeriesFallsBackToTVDB(t *testing.T) {
	f := newFake(t)
	d := &pluginv1.RequestDescriptor{MediaType: "series", ExternalIds: map[string]string{"tvdb": "121361"}}
	tg := one(t, fulfill(t, d, []*pluginv1.RequestedQuality{hd}, f.conn("c1", nil)))
	if tg.Status != "queued" || f.creates[0].ID != "tvdb:121361" {
		t.Fatalf("target=%+v creates=%+v", tg, f.creates)
	}
}

func TestFulfillCustomQualityMapping(t *testing.T) {
	f := newFake(t)
	f.limit = map[string]any{"qualities": map[string]any{
		"movie": []map[string]any{{"id": "standard"}, {"id": "own-remux", "name": "Remux", "extra": true}},
		"show":  []map[string]any{{"id": "standard"}},
	}}
	tg := one(t, fulfill(t, movie, []*pluginv1.RequestedQuality{hd}, f.conn("c1", map[string]any{"hd_quality": "own-remux"})))
	if tg.Status != "queued" || f.creates[0].Quality != "own-remux" {
		t.Fatalf("target=%+v creates=%+v", tg, f.creates)
	}
}

func TestFulfillUnsupportedQualityFailsWithoutDowngrade(t *testing.T) {
	f := newFake(t)
	f.setPerms("ask", "approve") // no ask_four_k
	tg := one(t, fulfill(t, movie, []*pluginv1.RequestedQuality{uhd}, f.conn("c1", map[string]any{"supports_4k": true})))
	if tg.Status != "failed" || !strings.Contains(tg.Message, "HTTP 400") || strings.Contains(tg.Message, "cannot be asked for") {
		t.Fatalf("target = %+v", tg)
	}
	if len(f.creates) != 1 || f.creates[0].Quality != "4k" {
		t.Fatalf("creates = %+v", f.creates)
	}
}

func TestFulfillRequestLevelFailures(t *testing.T) {
	f := newFake(t)
	for name, d := range map[string]*pluginv1.RequestDescriptor{
		"unsupported media type": {MediaType: "music", ExternalIds: map[string]string{"tmdb": "1"}},
		"movie without tmdb":     {MediaType: "movie", ExternalIds: map[string]string{"imdb": "tt1"}},
		"bad tmdb":               {MediaType: "movie", ExternalIds: map[string]string{"tmdb": "12a"}},
		"series without ids":     {MediaType: "series", ExternalIds: map[string]string{"imdb": "nm123"}},
	} {
		t.Run(name, func(t *testing.T) {
			resp := fulfill(t, d, []*pluginv1.RequestedQuality{hd}, f.conn("c1", nil))
			if len(resp.Targets) != 0 || resp.Message == "" {
				t.Fatalf("resp = %+v", resp)
			}
		})
	}
	if creates, _, _ := f.counts(); creates != 0 {
		t.Fatal("nothing may be sent for an invalid request")
	}
}

func TestFulfillMultipleConnectionsAndPartialFailure(t *testing.T) {
	good := newFake(t)
	bad := newFake(t)
	bad.onCreate = func(w http.ResponseWriter, body holyarrs.AskBody) bool {
		reply(w, 400, map[string]string{"error": "the movies part is off"})
		return true
	}
	down := &pluginv1.RouterConnection{Id: "down", BaseUrl: deadURL(t), ApiKey: testKey}
	resp := fulfill(t, movie, []*pluginv1.RequestedQuality{hd}, good.conn("good", nil), bad.conn("bad", nil), down)
	got := map[string]*pluginv1.FulfillmentTarget{}
	for _, tg := range resp.Targets {
		got[tg.ConnectionId] = tg
	}
	if got["good"].GetStatus() != "queued" || got["bad"].GetStatus() != "failed" || got["down"].GetStatus() != "failed" {
		t.Fatalf("targets = %+v", resp.Targets)
	}
	if !strings.Contains(got["bad"].Message, "HTTP 400") || strings.Contains(got["bad"].Message, "the movies part is off") {
		t.Fatalf("bad message = %q", got["bad"].Message)
	}
	if strings.Contains(got["down"].Message, testKey) {
		t.Fatal("API key leaked into a message")
	}
}

func TestFulfillInvalidConfigFailsTheTarget(t *testing.T) {
	f := newFake(t)
	tg := one(t, fulfill(t, movie, []*pluginv1.RequestedQuality{hd}, f.conn("c1", map[string]any{"hd_quality": "Ultra HD!"})))
	if tg.Status != "failed" || !strings.Contains(tg.Message, "hd_quality") {
		t.Fatalf("target = %+v", tg)
	}
	if creates, _, _ := f.counts(); creates != 0 {
		t.Fatal("must not send with a broken config")
	}
}

func TestFulfillJoinedAndAlreadyAsks(t *testing.T) {
	f := newFake(t)
	f.addAsk(holyarrs.Ask{ID: 7, Kind: "movie", TMDBID: "693134", Ref: "tmdb:693134", Quality: "standard", State: holyarrs.StateAsked})
	tg := one(t, fulfill(t, movie, []*pluginv1.RequestedQuality{hd}, f.conn("c1", nil)))
	if tg.ExternalId != "7" || tg.Status != "queued" || !strings.Contains(tg.Message, "joined") {
		t.Fatalf("joined target = %+v", tg)
	}
	// A retry is "already": same ask, no new one, no second approval.
	tg = one(t, fulfill(t, movie, []*pluginv1.RequestedQuality{hd}, f.conn("c1", nil)))
	if tg.ExternalId != "7" {
		t.Fatalf("retry target = %+v", tg)
	}
	if len(f.asks) != 1 {
		t.Fatalf("retry created a duplicate: %d asks", len(f.asks))
	}
	if _, approves, _ := f.counts(); approves != 1 {
		t.Fatalf("approves = %d, want 1", approves)
	}
}

func TestFulfillRejectsAnAskForAnotherTitle(t *testing.T) {
	f := newFake(t)
	f.onCreate = func(w http.ResponseWriter, body holyarrs.AskBody) bool {
		reply(w, 201, map[string]any{"ask": holyarrs.Ask{ID: 5, Kind: "movie", TMDBID: "1", Ref: "tmdb:1", Quality: "standard", State: "approved"}})
		return true
	}
	tg := one(t, fulfill(t, movie, []*pluginv1.RequestedQuality{hd}, f.conn("c1", nil)))
	if tg.Status != "failed" || tg.ExternalId != "" {
		t.Fatalf("target = %+v", tg)
	}
}

func TestFulfillRejectsAnHDAskFor4K(t *testing.T) {
	f := newFake(t)
	f.onCreate = func(w http.ResponseWriter, body holyarrs.AskBody) bool {
		reply(w, 201, map[string]any{"ask": holyarrs.Ask{ID: 5, Kind: "movie", TMDBID: "693134", Quality: "standard", State: "approved"}})
		return true
	}
	tg := one(t, fulfill(t, movie, []*pluginv1.RequestedQuality{uhd}, f.conn("c1", map[string]any{"supports_4k": true})))
	if tg.Status != "failed" {
		t.Fatalf("target = %+v", tg)
	}
}

func TestFulfillAlreadyAvailable(t *testing.T) {
	f := newFake(t)
	f.inLibrary["tmdb:693134"] = map[string]any{"error": "this movie is already in the Library, ready to watch", "title_id": 9, "ready": true}
	tg := one(t, fulfill(t, movie, []*pluginv1.RequestedQuality{hd}, f.conn("c1", nil)))
	if tg.Status != "completed" || tg.ExternalId != "" || tg.ExternalStatus != "available" {
		t.Fatalf("target = %+v", tg)
	}
}

func TestFulfillOwnedOnAMediaServer(t *testing.T) {
	f := newFake(t)
	f.inLibrary["tmdb:693134"] = map[string]any{"error": "this movie is already on Plex, ready to watch", "title_id": 0, "ready": true, "server": "Plex"}
	tg := one(t, fulfill(t, movie, []*pluginv1.RequestedQuality{hd}, f.conn("c1", nil)))
	if tg.Status != "completed" || tg.ExternalId != "" {
		t.Fatalf("target = %+v", tg)
	}
}

func TestFulfillAlreadyManagedWithoutAnAsk(t *testing.T) {
	f := newFake(t)
	f.inLibrary["tmdb:693134"] = map[string]any{"error": "this movie is already in the Library; HolyArrs is looking for it", "title_id": 9, "ready": false}
	tg := one(t, fulfill(t, movie, []*pluginv1.RequestedQuality{hd}, f.conn("c1", nil)))
	if tg.Status != "queued" || tg.ExternalId != "" || tg.ExternalStatus != "in_library" {
		t.Fatalf("target = %+v", tg)
	}
}

func TestFulfillAlreadyManagedWithAnAvailableAsk(t *testing.T) {
	f := newFake(t)
	f.inLibrary["tmdb:693134"] = map[string]any{"error": "…looking for it", "title_id": 9, "ready": false}
	f.addAsk(holyarrs.Ask{ID: 3, Kind: "movie", TMDBID: "693134", Ref: "tmdb:693134", Quality: "standard", State: holyarrs.StateAvailable})
	tg := one(t, fulfill(t, movie, []*pluginv1.RequestedQuality{hd}, f.conn("c1", nil)))
	if tg.ExternalId != "3" || tg.Status != "completed" {
		t.Fatalf("target = %+v", tg)
	}
}

func TestFulfillQualityConflictReconciles(t *testing.T) {
	f := newFake(t)
	f.addAsk(holyarrs.Ask{ID: 8, Kind: "movie", TMDBID: "693134", Ref: "tmdb:693134", Quality: "standard", State: holyarrs.StateApproved, TitleID: ptr(int64(1)), Step: &holyarrs.Step{Kind: "downloading"}})
	f.onCreate = func(w http.ResponseWriter, body holyarrs.AskBody) bool {
		reply(w, 409, map[string]string{"error": "someone already asked for this movie in that quality; decide their ask instead"})
		return true
	}
	tg := one(t, fulfill(t, movie, []*pluginv1.RequestedQuality{hd}, f.conn("c1", nil)))
	if tg.ExternalId != "8" || tg.Status != "downloading" {
		t.Fatalf("target = %+v", tg)
	}
}

func TestFulfillConflictWithoutAMatchFails(t *testing.T) {
	f := newFake(t)
	// A turned-down ask must not be reused, and a 409 is not a duplicate.
	f.addAsk(holyarrs.Ask{ID: 8, Kind: "movie", TMDBID: "693134", Ref: "tmdb:693134", Quality: "standard", State: holyarrs.StateTurnedDown})
	f.onCreate = func(w http.ResponseWriter, body holyarrs.AskBody) bool {
		reply(w, 409, map[string]string{"error": "the movies part is switched off"})
		return true
	}
	tg := one(t, fulfill(t, movie, []*pluginv1.RequestedQuality{hd}, f.conn("c1", nil)))
	if tg.Status != "failed" || tg.ExternalId != "" || !strings.Contains(tg.Message, "HTTP 409") || strings.Contains(tg.Message, "switched off") {
		t.Fatalf("target = %+v", tg)
	}
	if _, approves, _ := f.counts(); approves != 0 {
		t.Fatal("a turned-down ask must never be approved")
	}
}

func TestFulfillAmbiguousTimeoutReconciles(t *testing.T) {
	f := newFake(t)
	f.onCreate = func(w http.ResponseWriter, body holyarrs.AskBody) bool {
		// HolyArrs made the ask but the answer is lost.
		f.nextID++
		f.asks = append(f.asks, &holyarrs.Ask{ID: f.nextID, Kind: body.Kind, TMDBID: "693134", Ref: body.ID, Quality: body.Quality, State: holyarrs.StateAsked})
		reply(w, 502, nil)
		return true
	}
	tg := one(t, fulfill(t, movie, []*pluginv1.RequestedQuality{hd}, f.conn("c1", nil)))
	if tg.ExternalId != "101" || tg.Status != "queued" || !strings.Contains(tg.Message, "unclear") {
		t.Fatalf("target = %+v", tg)
	}
	if _, _, lists := f.counts(); lists != 1 {
		t.Fatalf("lists = %d", lists)
	}
}

// checkFirst is what an admin is told when HolyArrs may have the request.
const checkFirst = "HolyArrs may already have this request: check there before pressing Retry"

func TestFulfillAmbiguousWithoutAnAskFails(t *testing.T) {
	f := newFake(t)
	f.onCreate = func(w http.ResponseWriter, body holyarrs.AskBody) bool {
		reply(w, 500, map[string]string{"error": "something went wrong; see the log"})
		return true
	}
	tg := one(t, fulfill(t, movie, []*pluginv1.RequestedQuality{hd}, f.conn("c1", nil)))
	if tg.Status != "failed" || tg.ExternalId != "" || !strings.Contains(tg.Message, "HTTP 500") || !strings.Contains(tg.Message, checkFirst) || strings.Contains(tg.Message, "see the log") {
		t.Fatalf("target = %+v", tg)
	}
}

// The ask may be there, but HolyArrs went down before it could be looked up:
// Silo must not submit it again by itself. A refusal stays a refusal even then.
func TestFulfillOutageDuringTheLookUp(t *testing.T) {
	for name, c := range map[string]struct {
		code int
		body string
		want string
	}{
		"2xx without an ask id": {201, `{}`, checkFirst},
		"2xx that is not JSON":  {200, `<html>`, checkFirst},
		"conflict":              {409, `{"error": "already decided"}`, "HTTP 409"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			f.onCreate = func(w http.ResponseWriter, _ holyarrs.AskBody) bool {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(c.code)
				_, _ = w.Write([]byte(c.body))
				return true
			}
			f.onList = func(w http.ResponseWriter) bool {
				reply(w, 502, nil)
				return true
			}
			tg := one(t, fulfill(t, movie, []*pluginv1.RequestedQuality{hd}, f.conn("c1", nil)))
			if tg.Status != "failed" || !strings.Contains(tg.Message, c.want) {
				t.Fatalf("target = %+v, want %q", tg, c.want)
			}
		})
	}
}

// A reverse proxy answers 502 while HolyArrs is down. The account is read
// before anything is asked, so Silo can submit the request again.
func TestFulfillOutageBeforeTheAskIsRetried(t *testing.T) {
	for _, mode := range []string{"silo", "holyarrs"} {
		f := newFake(t)
		f.onMe = func(w http.ResponseWriter) bool {
			reply(w, 502, nil)
			return true
		}
		msg := fulfillLater(t, movie, []*pluginv1.RequestedQuality{hd, uhd}, f.conn("c1", map[string]any{"approval_mode": mode, "supports_4k": true}))
		if creates, _, _ := f.counts(); creates != 0 || f.getMe != 1 || !strings.Contains(msg, "HTTP 502") {
			t.Fatalf("%s: %d creates, %d account reads, message %q; want one read and no create", mode, creates, f.getMe, msg)
		}
	}
}

// With approval in Silo the account does not have to be readable.
func TestFulfillSiloApprovalNeedsNoReadableAccount(t *testing.T) {
	f := newFake(t)
	f.onMe = func(w http.ResponseWriter) bool {
		reply(w, 403, nil)
		return true
	}
	tg := one(t, fulfill(t, movie, []*pluginv1.RequestedQuality{hd}, f.conn("c1", nil)))
	if tg.ExternalId != "101" || tg.Status != "queued" {
		t.Fatalf("target = %+v", tg)
	}
}

func TestFulfillUnreachableIsRetried(t *testing.T) {
	for _, mode := range []string{"silo", "holyarrs"} {
		c := newFake(t).conn("c1", map[string]any{"approval_mode": mode, "supports_4k": true})
		c.BaseUrl = deadURL(t)
		msg := fulfillLater(t, movie, []*pluginv1.RequestedQuality{hd, uhd}, c)
		if !strings.Contains(msg, "could not reach HolyArrs") || strings.Contains(msg, c.BaseUrl) || strings.Contains(msg, testKey) {
			t.Fatalf("%s: message = %q", mode, msg)
		}
	}
}

// HolyArrs goes down between the account read and the ask, which then cannot
// connect: nothing was asked, so there is nothing to look up either.
func TestFulfillUnreachableAskIsRetried(t *testing.T) {
	f := newFake(t)
	f.onMe = func(w http.ResponseWriter) bool {
		_ = f.srv.Listener.Close()
		w.Header().Set("Connection", "close")
		reply(w, 200, f.me)
		return true
	}
	msg := fulfillLater(t, movie, []*pluginv1.RequestedQuality{hd}, f.conn("c1", nil))
	if f.getMe != 1 || !strings.Contains(msg, "could not reach HolyArrs") || strings.Contains(msg, checkFirst) {
		t.Fatalf("%d account reads, message %q", f.getMe, msg)
	}
}

func TestFulfillTooManyRequestsIsRetried(t *testing.T) {
	for want, body := range map[string]map[string]any{
		"rate limiting":        {"error": "slow down"},
		"weekly request limit": {"error": "you have asked for 10 movies", "retry_at": "2026-12-24T10:00:00Z", "per_week": 10, "kind": "movies"},
	} {
		f := newFake(t)
		f.onCreate = func(w http.ResponseWriter, _ holyarrs.AskBody) bool {
			reply(w, 429, body)
			return true
		}
		msg := fulfillLater(t, movie, []*pluginv1.RequestedQuality{hd}, f.conn("c1", nil))
		if !strings.Contains(msg, want) || strings.Contains(msg, body["error"].(string)) {
			t.Fatalf("message = %q, want %q", msg, want)
		}
	}
}

// loseAnswers makes HolyArrs take an ask and go down before answering.
func loseAnswers(f *fake) {
	f.onCreate = func(w http.ResponseWriter, body holyarrs.AskBody) bool {
		f.create(httptest.NewRecorder(), body)
		reply(w, 502, nil)
		return true
	}
	f.onList = func(w http.ResponseWriter) bool {
		reply(w, 502, nil)
		return true
	}
}

// HolyArrs joins open asks only, so submitting again after an admin turned the
// ask down would make a new one and approve it.
func TestFulfillDeclineAfterALostAnswerStands(t *testing.T) {
	f := newFake(t)
	loseAnswers(f)
	req := &pluginv1.FulfillRequest{Request: movie, Qualities: []*pluginv1.RequestedQuality{hd}, Connections: []*pluginv1.RouterConnection{f.conn("c1", nil)}}
	resp, err := New().Fulfill(context.Background(), req)

	f.onCreate, f.onList = nil, nil
	f.asks[0].State = holyarrs.StateTurnedDown
	if err != nil { // what Silo does with an error
		resp, err = New().Fulfill(context.Background(), req)
	}
	if err != nil {
		t.Fatal(err)
	}
	if creates, approves, _ := f.counts(); creates != 1 || approves != 0 || len(f.asks) != 1 {
		t.Fatalf("%d creates, %d approvals, %d asks; want the declined ask alone", creates, approves, len(f.asks))
	}
	if tg := one(t, resp); tg.Status != "failed" || !strings.Contains(tg.Message, checkFirst) {
		t.Fatalf("target = %+v", tg)
	}
}

// An admin who presses Retry while the ask is still open gets that ask.
func TestFulfillManualRetryJoinsTheAskOfALostAnswer(t *testing.T) {
	for _, d := range []*pluginv1.RequestDescriptor{movie, show} {
		f := newFake(t)
		loseAnswers(f)
		if tg := one(t, fulfill(t, d, []*pluginv1.RequestedQuality{hd}, f.conn("c1", nil))); tg.Status != "failed" {
			t.Fatalf("target = %+v", tg)
		}

		f.onCreate, f.onList = nil, nil
		tg := one(t, fulfill(t, d, []*pluginv1.RequestedQuality{hd}, f.conn("c1", nil)))
		if tg.ExternalId != "101" || tg.Status != "queued" || len(f.asks) != 1 {
			t.Fatalf("target = %+v with %d asks, want the first ask joined", tg, len(f.asks))
		}
	}
}

// Silo cannot retry one target of several, so a permanent refusal, an ask that
// may have been made, or a success (see
// TestFulfillMultipleConnectionsAndPartialFailure) beside a target that could
// be retried keeps the answer.
func TestFulfillRetriesOnlyWhenEveryTargetMayPass(t *testing.T) {
	f := newFake(t)
	hdCode := 429
	f.onCreate = func(w http.ResponseWriter, body holyarrs.AskBody) bool {
		code := 429
		if body.Quality != holyarrs.QualityFourK {
			code = hdCode
		}
		reply(w, code, nil)
		return true
	}
	both := []*pluginv1.RequestedQuality{hd, uhd}
	fulfillLater(t, movie, both, f.conn("c1", map[string]any{"supports_4k": true}))

	for _, hdCode = range []int{400, 503} {
		resp := fulfill(t, movie, both, f.conn("c1", map[string]any{"supports_4k": true}))
		if len(resp.Targets) != 2 || !strings.Contains(resp.Targets[0].Message, fmt.Sprintf("HTTP %d", hdCode)) || !strings.Contains(resp.Targets[1].Message, "HTTP 429") {
			t.Fatalf("resp = %+v", resp)
		}
	}
}

func TestFulfillHangAnswersBeforeTheDeadline(t *testing.T) {
	c := newFake(t).conn("c1", nil)
	c.BaseUrl = newFake(t).hangOn(func(*http.Request) bool { return true })
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, err := New().Fulfill(ctx, &pluginv1.FulfillRequest{Request: movie, Qualities: []*pluginv1.RequestedQuality{hd}, Connections: []*pluginv1.RouterConnection{c}})
	if ctx.Err() != nil {
		t.Fatal("Fulfill used up the host's deadline, so its answer is lost")
	}
	if status.Code(err) != codes.Unavailable || !strings.Contains(err.Error(), "did not answer in time") {
		t.Fatalf("err = %v", err)
	}
}

// An answer after the host's deadline is an error to Silo, which would submit
// every target again, the ones HolyArrs already has included.
func TestFulfillHangAfterTheAskKeepsTheOtherTargets(t *testing.T) {
	list := func(r *http.Request) bool { return r.Method == "GET" && r.URL.Path == "/api/v1/asks" }
	var approving atomic.Bool
	for name, c := range map[string]struct {
		code   int
		body   string // the create's answer; empty: the fake's own
		hangs  func(r *http.Request) bool
		status string
		want   string
	}{
		"create":                {0, "", func(r *http.Request) bool { return r.Method == "POST" }, "failed", checkFirst},
		"2xx without an ask id": {201, `{}`, list, "failed", checkFirst},
		"in the library":        {409, `{"error": "in the library", "title_id": 5}`, list, "queued", "already has this title"},
		"other conflict":        {409, `{"error": "already decided"}`, list, "failed", "HTTP 409"},
		"read before approval":  {0, "", func(r *http.Request) bool { return strings.HasPrefix(r.URL.Path, "/api/v1/asks/") }, "queued", "could not be checked again"},
		"approval and the read after it": {0, "", func(r *http.Request) bool {
			if strings.HasSuffix(r.URL.Path, "/approve") {
				approving.Store(true)
			}
			return approving.Load() && strings.HasPrefix(r.URL.Path, "/api/v1/asks/")
		}, "queued", "created in HolyArrs but not approved yet"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			good, bad := newFake(t), newFake(t)
			if c.body != "" {
				bad.onCreate = func(w http.ResponseWriter, _ holyarrs.AskBody) bool {
					w.WriteHeader(c.code)
					_, _ = w.Write([]byte(c.body))
					return true
				}
			}
			hung := bad.conn("c2", nil)
			hung.BaseUrl = bad.hangOn(c.hangs)
			ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer cancel()
			resp, err := New().Fulfill(ctx, &pluginv1.FulfillRequest{Request: movie, Qualities: []*pluginv1.RequestedQuality{hd}, Connections: []*pluginv1.RouterConnection{good.conn("c1", nil), hung}})
			if ctx.Err() != nil {
				t.Fatal("Fulfill used up the host's deadline, so its answer is lost")
			}
			if err != nil || len(resp.Targets) != 2 {
				t.Fatalf("resp = %+v, %v", resp, err)
			}
			if tg := resp.Targets[0]; tg.ExternalId != "101" || tg.Status != "queued" {
				t.Fatalf("good target = %+v", tg)
			}
			if tg := resp.Targets[1]; tg.Status != c.status || !strings.Contains(tg.Message, c.want) {
				t.Fatalf("hung target = %+v, want %s with %q", tg, c.status, c.want)
			}
		})
	}
}

func TestFulfillEmpty2xxRecoversTheID(t *testing.T) {
	f := newFake(t)
	f.onCreate = func(w http.ResponseWriter, body holyarrs.AskBody) bool {
		f.asks = append(f.asks, &holyarrs.Ask{ID: 55, Kind: body.Kind, TMDBID: "693134", Ref: body.ID, Quality: body.Quality, State: holyarrs.StateAvailable})
		w.WriteHeader(201)
		return true
	}
	tg := one(t, fulfill(t, movie, []*pluginv1.RequestedQuality{hd}, f.conn("c1", nil)))
	if tg.ExternalId != "55" || tg.Status != "completed" {
		t.Fatalf("target = %+v", tg)
	}
}

func TestFulfillInvalidAPIKey(t *testing.T) {
	f := newFake(t)
	c := f.conn("c1", nil)
	c.ApiKey = "wrong"
	tg := one(t, fulfill(t, movie, []*pluginv1.RequestedQuality{hd}, c))
	if tg.Status != "failed" || !strings.Contains(tg.Message, "401") || strings.Contains(tg.Message, "wrong") {
		t.Fatalf("target = %+v", tg)
	}
}

func TestFulfillTurnedDownByStreamingRule(t *testing.T) {
	f := newFake(t)
	f.onApprove = func(w http.ResponseWriter, id int64) bool {
		a := f.find(id)
		a.State = holyarrs.StateTurnedDown
		reply(w, 200, map[string]any{"ask": a, "notice": "Skipped: it streams on Netflix."})
		return true
	}
	tg := one(t, fulfill(t, movie, []*pluginv1.RequestedQuality{hd}, f.conn("c1", nil)))
	if tg.Status != "failed" || tg.ExternalId != "101" || !strings.Contains(tg.Message, "Netflix") {
		t.Fatalf("target = %+v", tg)
	}
}

func ptr[T any](v T) *T { return &v }

func checkStatus(t *testing.T, refs []*pluginv1.TargetRef, conns ...*pluginv1.RouterConnection) []*pluginv1.TargetStatus {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	resp, err := New().CheckStatus(ctx, &pluginv1.CheckStatusRequest{Targets: refs, Connections: conns})
	if err != nil {
		t.Fatalf("CheckStatus: %v", err)
	}
	return resp.Statuses
}

func TestCheckStatusMapsEachAsk(t *testing.T) {
	f := newFake(t)
	f.addAsk(holyarrs.Ask{ID: 1, Kind: "movie", State: holyarrs.StateApproved, TitleID: ptr(int64(5)), Step: &holyarrs.Step{Kind: "downloading"}})
	f.addAsk(holyarrs.Ask{ID: 2, Kind: "movie", State: holyarrs.StateAvailable})
	f.addAsk(holyarrs.Ask{ID: 3, Kind: "movie", State: holyarrs.StateTurnedDown})
	f.addAsk(holyarrs.Ask{ID: 4, Kind: "show", State: holyarrs.StateApproved, TitleID: ptr(int64(5)), Step: &holyarrs.Step{Kind: "not_out"}})
	refs := []*pluginv1.TargetRef{
		{Quality: "1080p", ConnectionId: "c1", ExternalId: "1"},
		{Quality: "2160p", ConnectionId: "c1", ExternalId: "2"},
		{Quality: "1080p", ConnectionId: "c2", ExternalId: "3"},
		{Quality: "1080p", ConnectionId: "c3", ExternalId: "4"},
		{Quality: "1080p", ConnectionId: "missing", ExternalId: "1"},
		{Quality: "1080p", ConnectionId: "c1", ExternalId: ""},
	}
	sts := checkStatus(t, refs, f.conn("c1", nil), f.conn("c2", nil), f.conn("c3", nil))
	want := []string{"downloading", "completed", "failed", "queued"}
	if len(sts) != len(want) {
		t.Fatalf("statuses = %+v", sts)
	}
	for i, st := range sts {
		if st.Status != want[i] || st.Quality != refs[i].Quality || st.ConnectionId != refs[i].ConnectionId {
			t.Fatalf("status %d = %+v, want %s", i, st, want[i])
		}
	}
	if sts[3].Wording.GetLabel() != "Not out yet" {
		t.Fatalf("wording = %+v", sts[3].Wording)
	}
}

func TestCheckStatusDeletedAskFails(t *testing.T) {
	f := newFake(t)
	sts := checkStatus(t, []*pluginv1.TargetRef{{Quality: "1080p", ConnectionId: "c1", ExternalId: "77"}}, f.conn("c1", nil))
	if len(sts) != 1 || sts[0].Status != "failed" || sts[0].ExternalStatus != "deleted" {
		t.Fatalf("statuses = %+v", sts)
	}
}

func TestCheckStatus404WithBadAuthIsNotDeletion(t *testing.T) {
	f := newFake(t)
	f.me["via"] = "local_network" // the key is not what got in
	sts := checkStatus(t, []*pluginv1.TargetRef{{Quality: "1080p", ConnectionId: "c1", ExternalId: "77"}}, f.conn("c1", nil))
	if len(sts) != 0 {
		t.Fatalf("an unconfirmed 404 must not fail the target: %+v", sts)
	}
}

func TestCheckStatusTransientFailuresKeepTheLastStatus(t *testing.T) {
	f := newFake(t)
	f.addAsk(holyarrs.Ask{ID: 1, Kind: "movie", State: holyarrs.StateAvailable})
	f.onGet = func(w http.ResponseWriter, id int64) bool {
		reply(w, 503, nil)
		return true
	}
	down := &pluginv1.RouterConnection{Id: "down", BaseUrl: deadURL(t), ApiKey: testKey}
	sts := checkStatus(t, []*pluginv1.TargetRef{
		{Quality: "1080p", ConnectionId: "c1", ExternalId: "1"},
		{Quality: "1080p", ConnectionId: "down", ExternalId: "1"},
		{Quality: "2160p", ConnectionId: "down", ExternalId: "2"},
	}, f.conn("c1", nil), down)
	if len(sts) != 0 {
		t.Fatalf("statuses = %+v", sts)
	}
}

// checkStatusFor polls like Silo does: with the request and the saved config.
func checkStatusFor(t *testing.T, d *pluginv1.RequestDescriptor, refs []*pluginv1.TargetRef, conns ...*pluginv1.RouterConnection) []*pluginv1.TargetStatus {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	resp, err := New().CheckStatus(ctx, &pluginv1.CheckStatusRequest{Request: d, Targets: refs, Connections: conns})
	if err != nil {
		t.Fatalf("CheckStatus: %v", err)
	}
	return resp.Statuses
}

func TestCheckStatusRetriesApproval(t *testing.T) {
	f := newFake(t)
	f.addAsk(holyarrs.Ask{ID: 1, Kind: "movie", TMDBID: "693134", Ref: "tmdb:693134", Quality: "standard", State: holyarrs.StateAsked})
	f.addAsk(holyarrs.Ask{ID: 2, Kind: "movie", TMDBID: "693134", Ref: "tmdb:693134", Quality: "standard", State: holyarrs.StateAsked})
	// Only the id decides: a marked target is approved, a plain one never,
	// whatever the saved config says.
	sts := checkStatusFor(t, movie, []*pluginv1.TargetRef{
		{Quality: "1080p", ConnectionId: "auto", ExternalId: "1~a0.0.h.standard"},
		{Quality: "1080p", ConnectionId: "manual", ExternalId: "2"},
	}, f.conn("auto", nil), f.conn("manual", nil))
	if len(sts) != 2 || sts[0].ExternalStatus != "approved/searching" || sts[1].ExternalStatus != "asked" {
		t.Fatalf("statuses = %+v", sts)
	}
	if len(f.approves) != 1 || f.approves[0] != 1 {
		t.Fatalf("approves = %v", f.approves)
	}
}

func TestCheckStatusNeverApprovesATurnedDownAsk(t *testing.T) {
	f := newFake(t)
	f.addAsk(holyarrs.Ask{ID: 1, Kind: "movie", State: holyarrs.StateTurnedDown})
	sts := checkStatus(t, []*pluginv1.TargetRef{{Quality: "1080p", ConnectionId: "c1", ExternalId: "1"}}, f.conn("c1", nil))
	if len(sts) != 1 || sts[0].Status != "failed" || len(f.approves) != 0 {
		t.Fatalf("statuses=%+v approves=%v", sts, f.approves)
	}
}

func TestTestConnection(t *testing.T) {
	cases := []struct {
		name  string
		setup func(f *fake)
		cfg   map[string]any
		ok    bool
		want  string
	}{
		{"valid", nil, nil, true, "connected"},
		{"4k valid", nil, map[string]any{"supports_4k": true}, true, "connected"},
		{"missing approve", func(f *fake) { f.setPerms("ask") }, nil, false, "approve"},
		{"approve not needed when off", func(f *fake) { f.setPerms("ask") }, map[string]any{"approval_mode": "holyarrs"}, true, "connected"},
		{"missing ask_four_k", func(f *fake) { f.setPerms("ask", "approve") }, map[string]any{"supports_4k": true}, false, "ask_four_k"},
		{"auto-approving account with approval off", func(f *fake) { f.setPerms("ask", "auto_approve") }, map[string]any{"approval_mode": "holyarrs"}, false, "auto_approve"},
		{"anonymous", func(f *fake) { f.me["id"] = 0 }, nil, false, "did not authenticate"},
		{"html", func(f *fake) {
			f.onGet = nil
			f.me = nil
		}, nil, false, ""},
		{"quality not offered", nil, map[string]any{"hd_quality": "own-x"}, false, "own-x"},
		{"4k line on the main copy", func(f *fake) {
			f.limit = map[string]any{"qualities": map[string]any{"movie": []map[string]any{{"id": "standard"}, {"id": "own-uhd", "extra": false}}}}
		}, map[string]any{"supports_4k": true, "fourk_quality": "own-uhd"}, false, "main copy"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFake(t)
			if c.setup != nil {
				c.setup(f)
			}
			resp, err := New().TestConnection(context.Background(), &pluginv1.TestConnectionRequest{Connection: f.conn("c1", c.cfg)})
			if err != nil {
				t.Fatal(err)
			}
			if resp.Ok != c.ok || !strings.Contains(resp.Message, c.want) {
				t.Fatalf("resp = %+v", resp)
			}
		})
	}
}

func TestTestConnectionRejectsHTMLAndBadURLs(t *testing.T) {
	html := newFake(t)
	html.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<html>Sign in</html>"))
	})
	resp, _ := New().TestConnection(context.Background(), &pluginv1.TestConnectionRequest{Connection: html.conn("c1", nil)})
	if resp.Ok || !strings.Contains(resp.Message, "not the expected JSON") {
		t.Fatalf("html: %+v", resp)
	}
	for _, u := range []string{"", "ftp://x", "http://user:pw@host", "http://host/?a=b", "holyarrs:8080"} {
		resp, _ := New().TestConnection(context.Background(), &pluginv1.TestConnectionRequest{Connection: &pluginv1.RouterConnection{BaseUrl: u, ApiKey: "k"}})
		if resp.Ok {
			t.Fatalf("%q accepted", u)
		}
	}
}

func TestValidate(t *testing.T) {
	f := newFake(t)
	resp, _ := New().Validate(context.Background(), &pluginv1.ValidateRequest{Connection: f.conn("c1", nil)})
	if len(resp.FieldErrors) != 0 || resp.FormError != "" {
		t.Fatalf("clean config: %+v", resp)
	}
	resp, _ = New().Validate(context.Background(), &pluginv1.ValidateRequest{Connection: f.conn("c1", map[string]any{"hd_quality": "own-nope", "supports_4k": "maybe"})})
	if resp.FieldErrors["hd_quality"] == "" || resp.FieldErrors["supports_4k"] == "" {
		t.Fatalf("errors = %+v", resp.FieldErrors)
	}
	// Unreachable HolyArrs: format checks only, never blocks a valid save.
	down := &pluginv1.RouterConnection{BaseUrl: deadURL(t), ApiKey: "k"}
	resp, _ = New().Validate(context.Background(), &pluginv1.ValidateRequest{Connection: down})
	if len(resp.FieldErrors) != 0 || resp.FormError != "" {
		t.Fatalf("unreachable: %+v", resp)
	}
	resp, _ = New().Validate(context.Background(), &pluginv1.ValidateRequest{Connection: &pluginv1.RouterConnection{BaseUrl: "nope://x"}})
	if resp.FormError == "" {
		t.Fatal("bad base URL accepted")
	}
}

func TestListConfigOptions(t *testing.T) {
	f := newFake(t)
	f.limit = map[string]any{"qualities": map[string]any{
		"movie": []map[string]any{{"id": "standard", "name": "HD"}, {"id": "4k", "extra": true}, {"id": "own-remux", "name": "Remux", "extra": true}},
		"show":  []map[string]any{{"id": "standard", "name": "HD"}, {"id": "4k", "extra": true}},
	}}
	resp, _ := New().ListConfigOptions(context.Background(), &pluginv1.ListConfigOptionsRequest{Connection: f.conn("c1", nil)})
	got := func(field string) (out []string) {
		for _, o := range resp.OptionsByField[field].GetOptions() {
			if o.Value == "" {
				t.Fatal("empty option value")
			}
			out = append(out, o.Value+"="+o.Label)
		}
		return out
	}
	if h := strings.Join(got("hd_quality"), ","); h != "standard=HD,own-remux=Remux (movies only)" {
		t.Fatalf("hd options = %s", h)
	}
	if u := strings.Join(got("fourk_quality"), ","); u != "4k=4K,own-remux=Remux (movies only)" {
		t.Fatalf("4k options = %s", u)
	}
	empty, _ := New().ListConfigOptions(context.Background(), &pluginv1.ListConfigOptionsRequest{Connection: &pluginv1.RouterConnection{BaseUrl: deadURL(t), ApiKey: "k"}})
	if len(empty.OptionsByField) != 0 {
		t.Fatal("unreachable HolyArrs must give no options")
	}
}

func TestFulfillWithoutAnAPIKeyFailsAtOnce(t *testing.T) {
	f := newFake(t)
	c := f.conn("c1", nil)
	c.ApiKey = " "
	tg := one(t, fulfill(t, movie, []*pluginv1.RequestedQuality{hd}, c))
	if tg.Status != "failed" || tg.Message != "the connection has no API key" {
		t.Fatalf("target = %+v", tg)
	}
	if creates, _, lists := f.counts(); creates != 0 || lists != 0 {
		t.Fatal("nothing may be sent without a key")
	}
}

func TestFulfillApprovesWithTheChosenPickRules(t *testing.T) {
	f := newFake(t)
	cfg := map[string]any{"supports_4k": true, "movie_pick_rules": "7", "show_pick_rules": "8"}
	fulfill(t, movie, []*pluginv1.RequestedQuality{hd, uhd}, f.conn("c1", cfg))
	fulfill(t, show, []*pluginv1.RequestedQuality{hd}, f.conn("c1", cfg))
	got := map[string]int64{}
	for i, id := range f.approves {
		a := f.find(id)
		got[a.Kind+"/"+a.Quality] = f.approveRules[i]
	}
	// 4K asks keep HolyArrs' 4K rules: nothing is sent for them.
	want := map[string]int64{"movie/standard": 7, "movie/4k": 0, "show/standard": 8}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("approved with %v, want %v", got, want)
	}
}

func TestFulfillDefaultPickRulesSendsNone(t *testing.T) {
	f := newFake(t)
	fulfill(t, movie, []*pluginv1.RequestedQuality{hd}, f.conn("c1", map[string]any{"movie_pick_rules": "default"}))
	if len(f.approveRules) != 1 || f.approveRules[0] != 0 {
		t.Fatalf("approveRules = %v", f.approveRules)
	}
}

func TestFulfillSaysWhenPickRulesCouldNotApply(t *testing.T) {
	f := newFake(t)
	f.addAsk(holyarrs.Ask{ID: 7, Kind: "movie", TMDBID: "693134", Ref: "tmdb:693134", Quality: "standard",
		State: holyarrs.StateApproved, TitleID: ptr(int64(1)), Step: &holyarrs.Step{Kind: "searching"}})
	tg := one(t, fulfill(t, movie, []*pluginv1.RequestedQuality{hd}, f.conn("c1", map[string]any{"movie_pick_rules": "7"})))
	if tg.Status != "queued" || !strings.Contains(tg.Message, "Pick rules 7 not applied") {
		t.Fatalf("target = %+v", tg)
	}
}

func TestCheckStatusRetriesApprovalWithPickRules(t *testing.T) {
	f := newFake(t)
	f.addAsk(holyarrs.Ask{ID: 1, Kind: "show", TMDBID: "1399", Ref: "tmdb:1399", Quality: "standard", State: holyarrs.StateAsked})
	// The rules come from the id, not from the saved config (which has none).
	checkStatusFor(t, show, []*pluginv1.TargetRef{{Quality: "1080p", ConnectionId: "c1", ExternalId: "1~a8.0.h.standard"}}, f.conn("c1", nil))
	if len(f.approveRules) != 1 || f.approveRules[0] != 8 {
		t.Fatalf("approveRules = %v", f.approveRules)
	}
}

func TestPickRulesOptionsAndChecks(t *testing.T) {
	f := newFake(t)
	f.setPerms("ask", "approve", "manage_library")
	resp, _ := New().ListConfigOptions(context.Background(), &pluginv1.ListConfigOptionsRequest{Connection: f.conn("c1", nil)})
	labels := func(field string) (out []string) {
		for _, o := range resp.OptionsByField[field].GetOptions() {
			out = append(out, o.Value+"="+o.Label)
		}
		return out
	}
	if m := strings.Join(labels("movie_pick_rules"), ","); m != "default=HolyArrs default,1=Good everyday,2=4K,7=Remux movies" {
		t.Fatalf("movie options = %s", m)
	}
	if s := strings.Join(labels("show_pick_rules"), ","); s != "default=HolyArrs default,1=Good everyday,2=4K,8=Anime shows" {
		t.Fatalf("show options = %s", s)
	}
	if resp.OptionsByField["hd_quality"] == nil {
		t.Fatal("quality options are still listed")
	}

	cases := []struct {
		cfg  map[string]any
		ok   bool
		want string
	}{
		{map[string]any{"movie_pick_rules": "7", "show_pick_rules": "8"}, true, "connected"},
		{map[string]any{"movie_pick_rules": "8"}, false, "not for movies"},
		{map[string]any{"show_pick_rules": "9"}, false, "not for shows"},
		{map[string]any{"movie_pick_rules": "99"}, false, "no Pick rules with id 99"},
	}
	for _, c := range cases {
		r, _ := New().TestConnection(context.Background(), &pluginv1.TestConnectionRequest{Connection: f.conn("c1", c.cfg)})
		if r.Ok != c.ok || !strings.Contains(r.Message, c.want) {
			t.Fatalf("%v: %+v", c.cfg, r)
		}
		v, _ := New().Validate(context.Background(), &pluginv1.ValidateRequest{Connection: f.conn("c1", c.cfg)})
		if (len(v.FieldErrors) == 0) != c.ok {
			t.Fatalf("validate %v: %+v", c.cfg, v.FieldErrors)
		}
	}
}

func TestPickRulesWithoutManageLibrary(t *testing.T) {
	f := newFake(t) // no manage_library
	resp, _ := New().ListConfigOptions(context.Background(), &pluginv1.ListConfigOptionsRequest{Connection: f.conn("c1", nil)})
	if resp.OptionsByField["movie_pick_rules"] != nil || resp.OptionsByField["hd_quality"] == nil {
		t.Fatalf("options = %v", resp.OptionsByField)
	}
	r, _ := New().TestConnection(context.Background(), &pluginv1.TestConnectionRequest{Connection: f.conn("c1", map[string]any{"movie_pick_rules": "7"})})
	if !r.Ok || !strings.Contains(r.Message, "manage_library") {
		t.Fatalf("test = %+v", r)
	}
}

func TestPickRulesNeedThePluginToApprove(t *testing.T) {
	f := newFake(t)
	f.setPerms("ask", "approve", "auto_approve", "manage_library")
	r, _ := New().TestConnection(context.Background(), &pluginv1.TestConnectionRequest{Connection: f.conn("c1", map[string]any{"movie_pick_rules": "7"})})
	if r.Ok || !strings.Contains(r.Message, "auto_approve permission") {
		t.Fatalf("auto-approving account: %+v", r)
	}
	c := parse(t, map[string]any{"approval_mode": "holyarrs", "show_pick_rules": "8"})
	if c.FieldErrors()["show_pick_rules"] == "" {
		t.Fatal("pick rules with approval off accepted")
	}
	if errs := parse(t, map[string]any{"movie_pick_rules": "Remux"}).FieldErrors(); errs["movie_pick_rules"] == "" {
		t.Fatal("non-numeric pick rules accepted")
	}
	if c := parse(t, map[string]any{"movie_pick_rules": 7.0}); c.PickRules["movie"] != 7 {
		t.Fatalf("numeric config: %+v", c.PickRules)
	}
}
