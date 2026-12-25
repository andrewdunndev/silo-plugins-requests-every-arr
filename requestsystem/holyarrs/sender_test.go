package holyarrs

import (
	"net/http"
	"slices"
	"testing"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"

	"github.com/grtn91/silo-plugins-requests-every-arr/requestsystem/flow"
)

// lab makes this a build that can send, as -ldflags -X does.
func lab(t *testing.T) {
	signalPath = "/api/v1/lab/signal"
	t.Cleanup(func() { signalPath = "" })
}

func TestOffByDefaultSendsNothing(t *testing.T) {
	b := newBackend(t)
	if got := b.settings(); got.Sender != nil {
		t.Fatalf("a normal build has %+v", got)
	}
	lab(t)
	if b.settings().Sender == nil {
		t.Fatal("a lab build can't send")
	}
}

func signalOf(title *pluginv1.RequestTitle) flow.Signal {
	return flow.Signal{ID: "0123456789abcdef0123456789abcdef", Title: title, Seasons: []int32{1, 2}, Requesters: 2, Orders: []string{"77"}}
}

// TestSignalNamesNobody checks all that is sent, byte for byte.
func TestSignalNamesNobody(t *testing.T) {
	lab(t)
	b := newBackend(t)
	b.answer("POST /api/v1/lab/signal", 200, object{})
	send := b.settings().Sender.Send
	if err := send(t.Context(), signalOf(show("11"))); err != nil {
		t.Fatal(err)
	}
	film := flow.Signal{ID: "00", Title: movie("12"), Whole: true, Requesters: 1}
	if err := send(t.Context(), film); err != nil {
		t.Fatal(err)
	}
	want := []string{
		`POST /api/v1/lab/signal {"event":"requesters_done","signal_id":"0123456789abcdef0123456789abcdef",` +
			`"title":{"media_type":"series","external_ids":{"tmdb":"11"},"name":"Tin Harbor","year":0},` +
			`"whole_title":false,"seasons":[1,2],"requesters":2,"holyarrs_requests":[77]}`,
		`POST /api/v1/lab/signal {"event":"requesters_done","signal_id":"00",` +
			`"title":{"media_type":"movie","external_ids":{"tmdb":"12"},"name":"Paper Lantern","year":0},` +
			`"whole_title":true,"seasons":[],"requesters":1,"holyarrs_requests":[]}`,
	}
	if got := b.sent("POST"); !slices.Equal(got, want) {
		t.Fatalf("sent %q", got)
	}
}

// A redirect turns a POST into a GET, which would look like a success.
func TestSignalFollowsNoRedirect(t *testing.T) {
	lab(t)
	b := newBackend(t)
	b.handle("POST /api/v1/lab/signal", http.RedirectHandler("/api/v1/auth/me", 302).ServeHTTP)
	wants(t, b.settings().Sender.Send(t.Context(), signalOf(movie("12"))), flow.Rejected)
}
