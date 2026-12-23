package holyarrs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const testKey = "secret-key"

func serve(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Api-Key") != testKey {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"error":"sign in first"}`))
			return
		}
		h(w, r)
	}))
	t.Cleanup(srv.Close)
	return New(srv.URL, testKey)
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func TestGetMeAcceptsAnAPIKeyIdentity(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/auth/me" {
			t.Errorf("path %s", r.URL.Path)
		}
		writeJSON(w, 200, map[string]any{"id": 7, "name": "silo", "via": "api_key", "role": "member", "perms": []string{"ask", "approve"}})
	})
	me, err := c.GetMe(context.Background())
	if err != nil {
		t.Fatalf("GetMe: %v", err)
	}
	if me.ID != 7 || !me.Has(PermApprove) || me.Has(PermAskFourK) {
		t.Fatalf("me = %+v", me)
	}
}

func TestGetMeRejectsWhatIsNotAnAuthenticatedKey(t *testing.T) {
	cases := map[string]http.HandlerFunc{
		"html login page": func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte("<!doctype html><title>Sign in</title>"))
		},
		"malformed json": func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(`{"id":`)) },
		"empty object":   func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, map[string]any{}) },
		"anonymous": func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, 200, map[string]any{"id": 0, "via": "api_key"})
		},
		"local network skip": func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, 200, map[string]any{"id": 1, "via": "local_network"})
		},
	}
	for name, h := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := serve(t, h).GetMe(context.Background()); err == nil {
				t.Fatal("want an error")
			}
		})
	}
}

func TestGetMeInvalidKeyAndUnreachable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 401, map[string]string{"error": "that API key is not valid"})
	}))
	defer srv.Close()
	_, err := New(srv.URL, "wrong").GetMe(context.Background())
	// HolyArrs' own text is not passed on; the status says what happened.
	if StatusCode(err) != 401 || Describe(err) != "HolyArrs rejected the API key (HTTP 401)" || strings.Contains(Describe(err), "not valid") {
		t.Fatalf("err=%v describe=%q", err, Describe(err))
	}

	srv2 := httptest.NewServer(http.NotFoundHandler())
	url := srv2.URL
	srv2.Close()
	_, err = New(url, testKey).GetMe(context.Background())
	if err == nil || !IsAmbiguous(err) || StatusCode(err) != 0 {
		t.Fatalf("unreachable: err=%v", err)
	}
	if d := Describe(err); !strings.Contains(d, "could not reach HolyArrs") || strings.Contains(d, testKey) {
		t.Fatalf("describe = %q", d)
	}
}

func TestCreateAskSendsTheNativeBody(t *testing.T) {
	var got map[string]any
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/asks" || r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("%s %s %s", r.Method, r.URL.Path, r.Header.Get("Content-Type"))
		}
		_ = json.NewDecoder(r.Body).Decode(&got)
		writeJSON(w, 201, map[string]any{"ask": map[string]any{"id": 42, "kind": "movie", "tmdb_id": "693134", "ref": "tmdb:693134", "state": "approved", "quality": "standard", "title_id": 123, "auto_approved": true}, "joined": false, "already": false})
	})
	res, err := c.CreateAsk(context.Background(), AskBody{ID: "tmdb:693134", Kind: KindMovie, Quality: QualityStandard})
	if err != nil {
		t.Fatalf("CreateAsk: %v", err)
	}
	want := map[string]any{"id": "tmdb:693134", "kind": "movie", "quality": "standard", "follow": false}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("body = %v, want %v", got, want)
	}
	if res.Ask.ID != 42 || res.Ask.TitleID == nil || *res.Ask.TitleID != 123 || !res.Ask.AutoApproved {
		t.Fatalf("res = %+v", res)
	}
}

func TestCreateAskParsesTheInLibraryConflict(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 409, map[string]any{"error": "this movie is already in the Library, ready to watch", "title_id": 9, "ready": true})
	})
	_, err := c.CreateAsk(context.Background(), AskBody{ID: "tmdb:1", Kind: KindMovie})
	code, body, ok := ParseError(err)
	if !ok || code != 409 || !body.InLibrary || !body.Ready || body.TitleID != 9 {
		t.Fatalf("code=%d body=%+v ok=%v", code, body, ok)
	}
	if IsAmbiguous(err) {
		t.Fatal("a 409 is not ambiguous")
	}
}

func TestPlainConflictIsNotInLibrary(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 409, map[string]string{"error": "this ask was already decided"})
	})
	_, err := c.ApproveAsk(context.Background(), 5, ApproveBody{})
	if code, body, _ := ParseError(err); code != 409 || body.InLibrary {
		t.Fatalf("code=%d body=%+v", code, body)
	}
}

func TestApproveAskPostsAnEmptyObject(t *testing.T) {
	var raw string
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/asks/42/approve" {
			t.Errorf("path %s", r.URL.Path)
		}
		b, _ := io.ReadAll(r.Body)
		raw = strings.TrimSpace(string(b))
		writeJSON(w, 200, map[string]any{"ask": map[string]any{"id": 42, "state": "approved"}})
	})
	res, err := c.ApproveAsk(context.Background(), 42, ApproveBody{})
	if err != nil || res.Ask.State != StateApproved {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if raw != "{}" {
		t.Fatalf("body = %q", raw)
	}
}

func TestListAsksPagesAndStopsAtTheCap(t *testing.T) {
	calls := 0
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		q := r.URL.Query()
		if q.Get("kind") != "show" || q.Get("limit") != "500" {
			t.Errorf("query %s", r.URL.RawQuery)
		}
		off, _ := strconv.Atoi(q.Get("offset"))
		asks := make([]Ask, pageSize)
		for i := range asks {
			asks[i] = Ask{ID: int64(off + i + 1), Kind: KindShow}
		}
		writeJSON(w, 200, map[string]any{"asks": asks, "total": 100000})
	})
	asks, err := c.ListAsks(context.Background(), KindShow)
	if err != nil {
		t.Fatal(err)
	}
	if len(asks) != maxScan || calls != maxScan/pageSize {
		t.Fatalf("got %d asks in %d calls", len(asks), calls)
	}
}

func TestListAsksStopsAtTheTotal(t *testing.T) {
	calls := 0
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		writeJSON(w, 200, map[string]any{"asks": []Ask{{ID: 1}, {ID: 2}}, "total": 2})
	})
	asks, err := c.ListAsks(context.Background(), KindMovie)
	if err != nil || len(asks) != 2 || calls != 1 {
		t.Fatalf("asks=%d calls=%d err=%v", len(asks), calls, err)
	}
}

func TestFindAskMatching(t *testing.T) {
	m := Match{Kind: KindMovie, TMDBID: "10", Refs: []string{"tmdb:10"}, Quality: QualityStandard}
	asks := []Ask{
		{ID: 1, Kind: KindMovie, TMDBID: "10", Quality: QualityStandard, State: StateTurnedDown},
		{ID: 2, Kind: KindMovie, TMDBID: "10", Quality: QualityFourK, FourK: true, State: StateApproved},
		{ID: 3, Kind: KindShow, TMDBID: "10", Quality: QualityStandard, State: StateApproved},
		{ID: 4, Kind: KindMovie, TMDBID: "11", Quality: QualityStandard, State: StateApproved},
		{ID: 5, Kind: KindMovie, TMDBID: "10", Quality: QualityStandard, State: StateAvailable},
		{ID: 6, Kind: KindMovie, TMDBID: "10", Quality: QualityStandard, State: StateApproved},
	}
	got, err := FindAsk(asks, m)
	if err != nil || got.ID != 6 {
		t.Fatalf("got %+v err %v, want ask 6 (open beats available)", got, err)
	}
	got, err = FindAsk(asks[:5], m)
	if err != nil || got.ID != 5 {
		t.Fatalf("got %+v err %v, want available ask 5", got, err)
	}
	if _, err := FindAsk(asks[:4], m); !errors.Is(err, ErrNotFound) {
		t.Fatalf("turned down must not be reused: %v", err)
	}
	// A show found by TVDB: the ref identifies it when there is no TMDB id.
	show := Match{Kind: KindShow, Refs: []string{"tvdb:81189"}, Quality: QualityStandard}
	got, err = FindAsk([]Ask{{ID: 9, Kind: KindShow, Ref: "tvdb:81189", Quality: QualityStandard, State: StateAsked}}, show)
	if err != nil || got.ID != 9 {
		t.Fatalf("by ref: %+v %v", got, err)
	}
}

func TestFindAskMatchesSeasons(t *testing.T) {
	ask := func(id int64, state string, seasons ...int) Ask {
		return Ask{ID: id, Kind: KindShow, TMDBID: "10", Quality: QualityStandard, State: state, Seasons: seasons}
	}
	future, episodes := ask(8, StateApproved), ask(9, StateApproved)
	future.FutureOnly, episodes.Episodes = true, []AskEpisodes{{Season: 2}}
	asks := []Ask{ask(1, StateApproved, 1, 2), ask(2, StateApproved, 1), ask(3, StateAvailable, 3), future, episodes}
	for _, tc := range []struct {
		name    string
		asks    []Ask
		seasons []int
		want    int64 // 0: none
	}{
		{"covered by a wider ask", asks, []int{2}, 1},
		{"newest that covers", asks, []int{1}, 2},
		{"partly covered", asks, []int{2, 3}, 0},
		{"available is not reused", asks, []int{3}, 0},
		{"whole show is not a season ask", asks, nil, 0},
		{"whole show ask covers a season", append(asks, ask(4, StateAsked)), []int{5}, 4},
		{"whole show", append(asks, ask(4, StateAsked)), nil, 4},
	} {
		got, err := FindAsk(tc.asks, Match{Kind: KindShow, TMDBID: "10", Quality: QualityStandard, Seasons: tc.seasons})
		if (tc.want == 0) != errors.Is(err, ErrNotFound) || got != nil && got.ID != tc.want {
			t.Errorf("%s: got %+v err %v, want ask %d", tc.name, got, err, tc.want)
		}
	}
}

func TestDescribeNeverEchoesProxyPages(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte("<html><body>nginx: upstream holyarrs:8080 failed</body></html>"))
	})
	_, err := c.GetAsk(context.Background(), 1)
	d := Describe(err)
	if strings.Contains(d, "<html") || strings.Contains(d, "upstream") || !strings.Contains(d, "502") {
		t.Fatalf("describe = %q", d)
	}
	if !IsAmbiguous(err) {
		t.Fatal("5xx is ambiguous")
	}
}

func TestIsTransient(t *testing.T) {
	for name, tc := range map[string]struct {
		handler http.HandlerFunc
		want    bool
	}{
		"503": {func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(503) }, true},
		"429": {func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(429) }, true},
		"401": {func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(401) }, false},
		"409": {func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(409) }, false},
		"not JSON": {func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte("<html>sign in</html>"))
		}, false},
		"body cut short": {cutShort, true},
		"redirect elsewhere": {func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Location", "http://other.invalid/")
			w.WriteHeader(302)
		}, false},
	} {
		_, err := serve(t, tc.handler).GetAsk(context.Background(), 1)
		if err == nil || IsTransient(err) != tc.want {
			t.Errorf("%s: IsTransient(%v) = %v, want %v", name, err, !tc.want, tc.want)
		}
	}
	if IsTransient(nil) || IsTransient(ErrNotFound) || IsTransient(ErrNotAuthenticated) {
		t.Error("no error and the plugin's own answers are not transient")
	}
	reset := fmt.Errorf("httpclient: decode response: %w", &net.OpError{Op: "read", Err: syscall.ECONNRESET})
	if !IsTransient(reset) {
		t.Error("a connection reset while the body is read is transient")
	}
}

// cutShort breaks the connection before the whole promised body is sent.
func cutShort(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Length", "100")
	w.WriteHeader(201)
	_, _ = w.Write([]byte(`{"id": 1, "ki`))
}

func TestDescribeTellsACutAnswerFromInvalidJSON(t *testing.T) {
	_, err := serve(t, cutShort).CreateAsk(context.Background(), AskBody{})
	if msg := Describe(err); !IsAmbiguous(err) || !strings.Contains(msg, "broke") || strings.Contains(msg, "base URL") {
		t.Fatalf("Describe(%v) = %q", err, msg)
	}
}

func TestIsSafeToResend(t *testing.T) {
	create := func(h http.HandlerFunc) error {
		ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		_, err := serve(t, h).CreateAsk(ctx, AskBody{})
		return err
	}
	code := func(c int) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(c) }
	}
	srv := httptest.NewServer(http.NotFoundHandler())
	srv.Close()
	_, refused := New(srv.URL, testKey).CreateAsk(context.Background(), AskBody{})
	for name, tc := range map[string]struct {
		err  error
		want bool
	}{
		"connection refused": {refused, true},
		"unknown host":       {&url.Error{Op: "Post", Err: &net.OpError{Op: "dial", Err: &net.DNSError{IsNotFound: true}}}, true},
		"429":                {create(code(429)), true},
		"500":                {create(code(500)), false},
		"502":                {create(code(502)), false},
		"503":                {create(code(503)), false},
		"409":                {create(code(409)), false},
		"body cut short":     {create(cutShort), false},
		"no answer in time": {create(func(_ http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			<-r.Context().Done()
		}), false},
		"connection dropped": {create(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }), false},
	} {
		if tc.err == nil || IsSafeToResend(tc.err) != tc.want {
			t.Errorf("%s: IsSafeToResend(%v) = %v, want %v", name, tc.err, !tc.want, tc.want)
		}
	}
	if IsSafeToResend(nil) {
		t.Error("a write that succeeded must not be sent again")
	}
}

func TestDescribeBoundsLongMessages(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 400, map[string]string{"error": strings.Repeat("x", 5000) + "\nsecond line"})
	})
	_, err := c.GetAsk(context.Background(), 1)
	d := Describe(err)
	if len([]rune(d)) > maxMessageRunes+40 || strings.Contains(d, "\n") {
		t.Fatalf("describe too long or multi-line: %d runes", len([]rune(d)))
	}
}

func TestDescribeTimeout(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(2 * time.Second):
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := c.CreateAsk(ctx, AskBody{ID: "tmdb:1"})
	if !IsAmbiguous(err) || Describe(err) != "HolyArrs did not answer in time" {
		t.Fatalf("err=%v describe=%q", err, Describe(err))
	}
}

// TestLiveHolyArrs is the opt-in integration test. It needs an isolated
// HolyArrs test instance; it only reads (auth/me, asks/limit, asks), so it
// never acquires media.
func TestLiveHolyArrs(t *testing.T) {
	url, key := os.Getenv("HOLYARRS_TEST_URL"), os.Getenv("HOLYARRS_TEST_API_KEY")
	if url == "" || key == "" {
		t.Skip("set HOLYARRS_TEST_URL and HOLYARRS_TEST_API_KEY to run against a HolyArrs test instance")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	c := New(url, key)
	me, err := c.GetMe(ctx)
	if err != nil {
		t.Fatalf("GetMe: %s", Describe(err))
	}
	t.Logf("account %q role %s perms %v", me.Name, me.Role, me.Perms)
	l, err := c.GetLimit(ctx)
	if err != nil {
		t.Fatalf("GetLimit: %s", Describe(err))
	}
	t.Logf("movie lines %+v show lines %+v", l.Qualities.Movie, l.Qualities.Show)
	if _, err := c.ListAsks(ctx, KindMovie); err != nil {
		t.Fatalf("ListAsks: %s", Describe(err))
	}
}

func TestAskNarrows(t *testing.T) {
	for name, tc := range map[string]struct {
		ask     Ask
		seasons []int
		want    bool
	}{
		"some of the seasons":       {Ask{Seasons: []int{2}}, []int{1, 2}, true},
		"some of the whole show":    {Ask{Seasons: []int{2}}, nil, true},
		"another season too":        {Ask{Seasons: []int{2, 3}}, []int{1, 2}, false},
		"the whole show":            {Ask{}, nil, false},
		"single episodes":           {Ask{Episodes: []AskEpisodes{{Season: 2}}}, []int{2}, false},
		"a season and an episode":   {Ask{Seasons: []int{1}, Episodes: []AskEpisodes{{Season: 2}}}, []int{1, 2}, false},
		"future seasons only":       {Ask{FutureOnly: true}, nil, false},
		"future only with a season": {Ask{FutureOnly: true, Seasons: []int{2}}, nil, false},
	} {
		if got := tc.ask.Narrows(tc.seasons); got != tc.want {
			t.Errorf("%s: Narrows = %v", name, got)
		}
	}
}
