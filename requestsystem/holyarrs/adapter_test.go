package holyarrs

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"

	"github.com/grtn91/silo-plugins-requests-every-arr/requestsystem/flow"
)

// wants checks the kind of a problem, and that it is one without text.
func wants(t *testing.T, err error, kind flow.Kind) {
	t.Helper()
	problem, ok := errors.AsType[*flow.Problem](err)
	if !ok || problem.Kind != kind {
		t.Fatalf("got %v, want %v", err, kind)
	}
	if strings.Contains(err.Error(), marker) || strings.Contains(err.Error(), testKey) {
		t.Fatalf("the error says too much: %v", err)
	}
}

func hangUp(w http.ResponseWriter, _ *http.Request) {
	if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
		conn.Close()
	}
}

func TestProblemCarriesNoBackendText(t *testing.T) {
	const (
		list    = "GET /api/v1/asks"
		place   = "POST /api/v1/asks"
		approve = "POST /api/v1/asks/77/approve"
		one     = "GET /api/v1/asks/77"
	)
	calls := map[string]func(flow.Manager) error{
		list:    func(m flow.Manager) error { _, err := m.Find(t.Context(), flow.Want{Title: movie("11")}); return err },
		place:   func(m flow.Manager) error { _, err := m.Place(t.Context(), flow.Want{Title: movie("11")}); return err },
		approve: func(m flow.Manager) error { _, err := m.Approve(t.Context(), "77"); return err },
		one:     func(m flow.Manager) error { _, err := m.Read(t.Context(), "77"); return err },
	}
	says := func(status int, body any) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { reply(w, status, body) }
	}
	page := says(200, "<html>"+marker+testKey)
	for _, tc := range []struct {
		route  string
		answer http.HandlerFunc
		want   flow.Kind
	}{
		{list, says(500, leaky), flow.Busy},
		{list, says(401, leaky), flow.BadKey},
		{list, hangUp, flow.Unreachable},
		{list, page, flow.Unreachable},
		{list, http.RedirectHandler("http://holyarrs.invalid/?key="+testKey+marker, 302).ServeHTTP, flow.Unreachable},
		{place, says(500, leaky), flow.Unclear},
		{place, hangUp, flow.Unclear},
		{place, page, flow.Unclear},
		{place, says(201, object{"ask": ask(0, "movie", "11", "asked", nil)}), flow.Unclear},
		{place, says(201, object{"ask": ask(77, "show", "11", "asked", nil)}), flow.Unclear}, // not what was asked for
		{place, says(429, leaky), flow.Busy},
		{place, says(400, leaky), flow.Rejected},
		{place, says(403, leaky), flow.Forbidden},
		{place, says(409, object{"error": leaky, "title_id": 5, "ready": false}), flow.InLibrary},
		{place, says(409, leaky), flow.Rejected},
		{approve, says(503, leaky), flow.Unclear},
		{approve, says(200, object{"ask": ask(78, "movie", "11", "approved", nil)}), flow.Unclear}, // another request
		{approve, says(403, leaky), flow.Forbidden},
		{approve, says(409, leaky), flow.Rejected},
		{approve, says(404, leaky), flow.Gone},
		// Whatever a read is answered with, it does not refuse the request.
		{one, says(304, nil), flow.Busy},
		{one, says(400, leaky), flow.Busy},
		{one, says(409, leaky), flow.Busy}, // to everything, while requests are off
	} {
		b := newBackend(t)
		b.handle(tc.route, tc.answer)
		t.Run(tc.route, func(t *testing.T) { wants(t, calls[tc.route](b.manager()), tc.want) })
	}
	for _, route := range []string{"GET /api/v1/auth/me", "GET /api/v1/asks/limit"} {
		for _, status := range []int{200, 401, 403, 404, 429, 500} {
			b := newBackend(t)
			b.answer(route, status, leaky[:len(leaky)-1]) // at 200 it can't be read
			got, err := Checks{}.TestConfiguration(t.Context(), &pluginv1.TestConfigurationRequest{Config: entries(object{"url": b.URL, "api_key": testKey})})
			if err != nil || got.GetOk() || got.GetMessage() == "" {
				t.Fatalf("%s %d: %v, %v", route, status, got, err)
			}
			for _, bad := range []string{marker, testKey, b.URL} {
				if strings.Contains(got.String(), bad) {
					t.Errorf("%s %d: %q got out: %v", route, status, bad, got)
				}
			}
		}
	}
}

func TestTurnedDownOrderIsFound(t *testing.T) {
	b := newBackend(t)
	b.asks(
		ask(9, "show", "12", "asked", nil),                       // another title
		ask(8, "show", "11", "approved", object{"four_k": true}), // another version
		ask(7, "show", "11", "turned_down", object{"seasons": []int{1, 2}}),
		ask(6, "show", "", "available", object{"ref": "tmdb:11", "available_at": "2030-01-02T03:04:05Z"}),
	)
	got, err := b.manager().Find(t.Context(), flow.Want{Title: show("11")})
	want := []flow.Order{
		{ID: "7", Step: flow.Declined, Seasons: []int32{1, 2}},
		{ID: "6", Step: flow.Available, Whole: true, AvailableAt: time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("found %+v, %v; want %+v", got, err, want)
	}
}

// An order for single episodes must not look whole: the plugin would approve it.
func TestOrderWithEpisodesIsNotForSeasons(t *testing.T) {
	for _, more := range []object{
		{"episodes": []object{{"season": 2, "episodes": []int{1}}}},
		{"seasons": []int{1}, "episodes": []object{{"season": 2, "episodes": []int{1}}}},
		{"future_only": true},
	} {
		b := newBackend(t)
		b.answer("GET /api/v1/asks/7", 200, ask(7, "show", "11", "asked", more))
		got, err := b.manager().Read(t.Context(), "7")
		if err != nil || !reflect.DeepEqual(got, flow.Order{ID: "7", Step: flow.Asked}) {
			t.Errorf("%v: got %+v, %v", more, got, err)
		}
	}
}

// With TVDB as its source for shows, HolyArrs may know a show without its TMDB
// ID. A request by TMDB ID joins it all the same.
func TestOrderKnownByAnotherID(t *testing.T) {
	title := show("11")
	title.ExternalIds["tvdb"], title.ExternalIds["imdb"] = "200", "tt300"
	for _, ref := range []string{"tvdb:200", "imdb:tt300"} {
		b := newBackend(t)
		joined := ask(50, "show", "", "asked", object{"ref": ref})
		b.asks(ask(51, "show", "", "asked", object{"ref": "tvdb:201"}), joined)
		b.answer("POST /api/v1/asks", 200, object{"ask": joined, "joined": true})
		want := flow.Order{ID: "50", Step: flow.Asked, Whole: true}
		if got, err := b.manager().Find(t.Context(), flow.Want{Title: title}); err != nil || !reflect.DeepEqual(got, []flow.Order{want}) {
			t.Errorf("%s: found %+v, %v", ref, got, err)
		}
		if got, err := b.manager().Place(t.Context(), flow.Want{Title: show("11")}); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%s: placed %+v, %v", ref, got, err)
		}
	}
}

func TestWithdrawFollowsNoRedirect(t *testing.T) {
	b := newBackend(t)
	b.answer("GET /api/v1/asks/7", 200, ask(7, "movie", "11", "asked", nil))
	b.handle("DELETE /api/v1/asks/7", http.RedirectHandler("/api/v1/asks/7", 302).ServeHTTP)
	wants(t, b.manager().Withdraw(t.Context(), "7"), flow.Rejected)
}

func TestStepsOfARequest(t *testing.T) {
	in := func(kind string) object { return object{"title_id": 5, "step": object{"kind": kind}} }
	for _, tc := range []struct {
		more object
		want flow.Step
	}{
		{object{"state": "turned_down"}, flow.Declined}, {object{"state": marker}, flow.Unknown}, {object{"title_id": 5, "problem": marker}, flow.Failed},
		{object{"adding": true}, flow.Adding}, {nil, flow.Failed}, {object{"title_id": 5}, flow.Unknown},
		{in("searching"), flow.Searching}, {in("downloading"), flow.Downloading}, {in("importing"), flow.Importing},
		{in("waiting"), flow.Waiting}, {in("not_out"), flow.NotOut}, {in("waiting_on_admin"), flow.NeedsAdmin},
		{in("not_kept"), flow.NotFollowed}, {in("something new"), flow.Unknown},
	} {
		b := newBackend(t)
		b.answer("GET /api/v1/asks/7", 200, ask(7, "movie", "11", "approved", tc.more))
		if got, err := b.manager().Read(t.Context(), "7"); err != nil || got.Step != tc.want {
			t.Errorf("%v: step %v, %v; want %v", tc.more, got.Step, err, tc.want)
		}
	}
}

// Only a promise that nothing was sent lets the flow forget that it asked.
func TestOnlyARefusedConnectionWasNotSent(t *testing.T) {
	b := newBackend(t)
	release := make(chan struct{})
	b.handle("POST /api/v1/asks", func(http.ResponseWriter, *http.Request) { <-release })
	short, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	_, err := b.manager().Place(short, flow.Want{Title: movie("11")})
	close(release)
	wants(t, err, flow.Unclear)

	b.Close()
	_, err = b.manager().Place(t.Context(), flow.Want{Title: movie("11")})
	wants(t, err, flow.Unreachable)
}

func TestWithdrawOnlyWhileWaiting(t *testing.T) {
	for name, tc := range map[string]struct {
		state string
		more  object
		sent  int
	}{
		"waiting":       {"asked", nil, 1},
		"approved":      {"approved", object{"title_id": 5}, 0},
		"available":     {"available", nil, 0},
		"others joined": {"asked", object{"people": []object{{"id": 3}, {"id": 4}}}, 0},
		"somebody else": {"asked", object{"mine": false, "people": []object{{"id": 4}}}, 0},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBackend(t)
			b.answer("GET /api/v1/asks/7", 200, ask(7, "movie", "11", tc.state, tc.more))
			b.answer("DELETE /api/v1/asks/7", 204, nil)
			err := b.manager().Withdraw(t.Context(), "7")
			if tc.sent == 0 {
				wants(t, err, flow.Rejected)
			} else if err != nil {
				t.Fatal(err)
			}
			if got := b.sent("DELETE"); len(got) != tc.sent {
				t.Fatalf("sent %q", got)
			}
		})
	}
}

func TestWrongKeyIsNotGone(t *testing.T) {
	for _, tc := range []struct {
		me   int
		body any
		want flow.Kind
	}{
		{200, account("member", "ask"), flow.Gone},
		{401, leaky, flow.BadKey},
		{200, object{"id": 0, "via": "local"}, flow.BadKey},
		{404, "404 page not found", flow.Unreachable}, // a proxy without HolyArrs
		{502, "", flow.Busy},
	} {
		b := newBackend(t)
		b.answer("GET /api/v1/auth/me", tc.me, tc.body)
		_, err := b.manager().Read(t.Context(), "7")
		wants(t, err, tc.want)
	}
}

// An answer for a movie is no answer for a show, but what is sent counts here.
func TestNoPersonIsSent(t *testing.T) {
	b := newBackend(t)
	b.answer("POST /api/v1/asks", 201, object{"ask": ask(77, "movie", "11", "asked", nil)})
	b.answer("POST /api/v1/asks/77/approve", 200, object{"ask": ask(77, "movie", "11", "approved", object{"adding": true})})
	_, _ = b.manager().Place(t.Context(), flow.Want{Title: movie("11")})
	if got, err := b.manager().Approve(t.Context(), "77"); err != nil || got.ID != "77" || got.Step != flow.Adding {
		t.Fatalf("approved %+v, %v", got, err)
	}
	_, _ = b.manager().Place(t.Context(), flow.Want{Title: show("11"), Seasons: []int32{0, 2}, FourK: true})
	want := []string{
		`POST /api/v1/asks {"id":"tmdb:11","kind":"movie","quality":"standard","follow":false}`,
		`POST /api/v1/asks/77/approve {}`,
		`POST /api/v1/asks {"id":"tmdb:11","kind":"show","quality":"4k","seasons":[0,2],"follow":false}`,
	}
	if got := b.sent("POST"); !slices.Equal(got, want) {
		t.Fatalf("sent %q, want %q", got, want)
	}
}
