package holyarrsrouter

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/grtn91/silo-plugins-requests-every-arr/internal/holyarrs"
)

const testKey = "test-api-key"

// fake is an in-memory HolyArrs that follows the source's ask semantics
// closely enough for the plugin: an open ask for the same title and line is
// joined when it covers the seasons asked for (a waiting one is widened to
// them), a title in the library is a 409, the account auto-approves when it
// holds auto_approve, and approve refuses asks that are not waiting.
type fake struct {
	t   *testing.T
	srv *httptest.Server

	mu       sync.Mutex
	me       map[string]any
	limit    map[string]any
	asks     []*holyarrs.Ask
	nextID   int64
	creates  []holyarrs.AskBody
	approves []int64
	// approveRules is the pick_rules_id each approval was sent with.
	approveRules []int64
	// approveBodies is the full body each approval was sent with.
	approveBodies []holyarrs.ApproveBody
	pickRules     []map[string]any
	folders       []map[string]any
	lists         int
	getMe         int
	// inLibrary makes a create for that ref answer the in-library 409.
	inLibrary map[string]map[string]any
	// Hooks replace the default behaviour of a route when set.
	onCreate  func(w http.ResponseWriter, body holyarrs.AskBody) bool
	onApprove func(w http.ResponseWriter, id int64) bool
	onGet     func(w http.ResponseWriter, id int64) bool
	onList    func(w http.ResponseWriter) bool
	onMe      func(w http.ResponseWriter) bool
}

func newFake(t *testing.T) *fake {
	f := &fake{
		t:      t,
		nextID: 100,
		me: map[string]any{"id": 3, "name": "silo", "via": "api_key", "role": "member",
			"perms": []string{"ask", "ask_four_k", "approve"}},
		limit: map[string]any{"qualities": map[string]any{
			"movie": []map[string]any{{"id": "standard", "name": "HD", "extra": false}, {"id": "4k", "name": "", "extra": true}},
			"show":  []map[string]any{{"id": "standard", "name": "HD", "extra": false}, {"id": "4k", "name": "", "extra": true}},
		}},
		inLibrary: map[string]map[string]any{},
		pickRules: []map[string]any{
			{"id": 1, "name": "Good everyday", "kinds": []string{"movie", "show"}, "preset": true},
			{"id": 2, "name": "4K", "kinds": []string{"movie", "show"}, "preset": true},
			{"id": 7, "name": "Remux movies", "kinds": []string{"movie"}},
			{"id": 8, "name": "Anime shows", "kinds": []string{"show"}},
			{"id": 9, "name": "Lossless", "kinds": []string{"music"}},
		},
		folders: []map[string]any{
			{"id": 11, "path": "/media/movies", "kind": "movie", "label": "Movies", "free_space": 1 << 40},
			{"id": 12, "path": "/media/shows", "kind": "show", "storage_group": "Fast"},
			{"id": 13, "path": "/media/old", "kind": "movie", "look_only": true},
		},
	}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fake) perms() []string {
	p, _ := f.me["perms"].([]string)
	return p
}

func (f *fake) has(perm string) bool {
	for _, p := range f.perms() {
		if p == perm {
			return true
		}
	}
	return false
}

func reply(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-Api-Key") != testKey {
		reply(w, 401, map[string]string{"error": "sign in first"})
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	path := r.URL.Path
	switch {
	case r.Method == "GET" && path == "/api/v1/auth/me":
		f.getMe++
		if f.onMe != nil && f.onMe(w) {
			return
		}
		reply(w, 200, f.me)
	case r.Method == "GET" && path == "/api/v1/pick-rules":
		if !f.has("manage_library") {
			reply(w, 403, map[string]string{"error": "that person may not do this"})
			return
		}
		reply(w, 200, map[string]any{"pick_rules": f.pickRules})
	case r.Method == "GET" && path == "/api/v1/library-folders":
		if !f.has("manage_library") {
			reply(w, 403, map[string]string{"error": "that person may not do this"})
			return
		}
		reply(w, 200, map[string]any{"library_folders": f.folders})
	case r.Method == "GET" && path == "/api/v1/asks/limit":
		reply(w, 200, f.limit)
	case r.Method == "GET" && path == "/api/v1/asks":
		f.lists++
		if f.onList != nil && f.onList(w) {
			return
		}
		var out []holyarrs.Ask
		for _, a := range f.asks {
			if a.Kind == r.URL.Query().Get("kind") {
				out = append(out, *a)
			}
		}
		reply(w, 200, map[string]any{"asks": out, "total": len(out)})
	case r.Method == "POST" && path == "/api/v1/asks":
		var body holyarrs.AskBody
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.creates = append(f.creates, body)
		if f.onCreate != nil && f.onCreate(w, body) {
			return
		}
		f.create(w, body)
	case r.Method == "POST" && strings.HasSuffix(path, "/approve"):
		id, _ := strconv.ParseInt(strings.TrimSuffix(strings.TrimPrefix(path, "/api/v1/asks/"), "/approve"), 10, 64)
		f.approves = append(f.approves, id)
		var body holyarrs.ApproveBody
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.approveRules = append(f.approveRules, body.PickRulesID)
		f.approveBodies = append(f.approveBodies, body)
		if f.onApprove != nil && f.onApprove(w, id) {
			return
		}
		if !f.has("approve") {
			reply(w, 403, map[string]string{"error": "that person may not do this"})
			return
		}
		a := f.find(id)
		if a == nil {
			reply(w, 404, map[string]string{"error": "no such ask"})
			return
		}
		if a.State != holyarrs.StateAsked {
			reply(w, 409, map[string]string{"error": "this ask was already decided"})
			return
		}
		approveInPlace(a)
		reply(w, 200, map[string]any{"ask": a})
	case r.Method == "GET" && strings.HasPrefix(path, "/api/v1/asks/"):
		id, _ := strconv.ParseInt(strings.TrimPrefix(path, "/api/v1/asks/"), 10, 64)
		if f.onGet != nil && f.onGet(w, id) {
			return
		}
		a := f.find(id)
		if a == nil {
			reply(w, 404, map[string]string{"error": "no such ask"})
			return
		}
		reply(w, 200, a)
	default:
		reply(w, 404, map[string]string{"error": "not found"})
	}
}

func approveInPlace(a *holyarrs.Ask) {
	tid := int64(900 + a.ID)
	a.State, a.TitleID, a.Step = holyarrs.StateApproved, &tid, &holyarrs.Step{Kind: holyarrs.StepSearching}
}

func (f *fake) find(id int64) *holyarrs.Ask {
	for _, a := range f.asks {
		if a.ID == id {
			return a
		}
	}
	return nil
}

func (f *fake) create(w http.ResponseWriter, body holyarrs.AskBody) {
	if body.Quality == holyarrs.QualityFourK && !f.has("ask_four_k") {
		reply(w, 400, map[string]string{"error": "that quality cannot be asked for"})
		return
	}
	if lib, ok := f.inLibrary[body.ID]; ok {
		reply(w, 409, lib)
		return
	}
	for _, a := range f.asks {
		if a.Kind == body.Kind && a.Ref == body.ID && a.Quality == body.Quality &&
			(a.State == holyarrs.StateAsked || a.State == holyarrs.StateApproved && a.Covers(body.Seasons)) {
			already := a.Mine
			a.Mine = true
			if !already {
				a.People = append(a.People, holyarrs.Asker{ID: 3})
			}
			if len(body.Seasons) == 0 {
				a.Seasons = nil
			} else if !a.Covers(body.Seasons) {
				a.Seasons = append(a.Seasons, body.Seasons...)
			}
			reply(w, 200, map[string]any{"ask": a, "joined": !already, "already": already})
			return
		}
	}
	f.nextID++
	_, num, _ := strings.Cut(body.ID, ":")
	a := &holyarrs.Ask{ID: f.nextID, Kind: body.Kind, Ref: body.ID, Quality: body.Quality,
		Seasons: body.Seasons, People: []holyarrs.Asker{{ID: 3}},
		FourK: body.Quality == holyarrs.QualityFourK, State: holyarrs.StateAsked, Mine: true}
	if strings.HasPrefix(body.ID, "tmdb:") {
		a.TMDBID = num
	}
	auto := f.has("auto_approve") && (!a.FourK || f.has("auto_approve_four_k"))
	if auto {
		approveInPlace(a)
		a.AutoApproved = true
	}
	f.asks = append(f.asks, a)
	reply(w, 201, map[string]any{"ask": a, "joined": false, "already": false})
}

// addAsk seeds an ask.
func (f *fake) addAsk(a holyarrs.Ask) *holyarrs.Ask {
	f.mu.Lock()
	defer f.mu.Unlock()
	cp := a
	f.asks = append(f.asks, &cp)
	return &cp
}

// withdraw takes a person off an ask others are on too. As in HolyArrs, what
// they asked for stays on it.
func (f *fake) withdraw(id, person int64) {
	f.mu.Lock()
	defer f.mu.Unlock()
	a := f.find(id)
	a.People = slices.DeleteFunc(a.People, func(p holyarrs.Asker) bool { return p.ID == person })
}

func (f *fake) setPerms(perms ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.me["perms"] = perms
}

func (f *fake) counts() (creates, approves, lists int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.creates), len(f.approves), f.lists
}

// hangOn puts a server in front of the fake that never answers the calls hangs
// picks, and passes the others on.
func (f *fake) hangOn(hangs func(r *http.Request) bool) string {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !hangs(r) {
			f.serve(w, r)
			return
		}
		_, _ = io.Copy(io.Discard, r.Body)
		<-r.Context().Done()
	}))
	f.t.Cleanup(srv.Close)
	return srv.URL
}

// conn builds a RouterConnection to the fake with the given config.
func (f *fake) conn(id string, cfg map[string]any) *pluginv1.RouterConnection {
	s, err := structpb.NewStruct(cfg)
	if err != nil {
		f.t.Fatal(err)
	}
	return &pluginv1.RouterConnection{Id: id, BaseUrl: f.srv.URL, ApiKey: testKey, Config: s}
}

var (
	hd    = &pluginv1.RequestedQuality{Id: "1080p"}
	uhd   = &pluginv1.RequestedQuality{Id: "2160p", Is4K: true}
	movie = &pluginv1.RequestDescriptor{MediaType: "movie", Title: "Dune", ExternalIds: map[string]string{"tmdb": "693134", "imdb": "tt15239678"}}
	show  = &pluginv1.RequestDescriptor{MediaType: "series", Title: "GoT", ExternalIds: map[string]string{"tmdb": "1399", "tvdb": "121361"}}
)

// deadURL is the address of a server that has shut down, so calls to it fail
// at once with a refused connection.
func deadURL(t *testing.T) string {
	srv := httptest.NewServer(http.NotFoundHandler())
	u := srv.URL
	srv.Close()
	return u
}
