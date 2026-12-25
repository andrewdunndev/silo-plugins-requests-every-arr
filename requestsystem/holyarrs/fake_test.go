package holyarrs

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"google.golang.org/protobuf/types/known/structpb"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"

	"github.com/grtn91/silo-plugins-requests-every-arr/requestsystem/flow"
)

const (
	testKey = "placeholder-key"
	marker  = "MARKER" // text of HolyArrs that must not get anywhere
	// leaky is an error that says too much.
	leaky = `{"error":"MARKER http://holyarrs.invalid/?key=placeholder-key","message":"MARKER placeholder-key"}`
)

type object = map[string]any

// backend answers with the JSON of HolyArrs 1.4.14. A test sets the answers it
// needs by method and path.
type backend struct {
	*httptest.Server
	mu    sync.Mutex
	on    map[string]http.HandlerFunc
	calls []string // method, path and body
}

func newBackend(t *testing.T) *backend {
	b := &backend{on: map[string]http.HandlerFunc{}}
	b.answer("GET /api/v1/auth/me", 200, account("member", "ask", "ask_four_k", "approve"))
	b.answer("GET /api/v1/asks/limit", 200, limit("standard", "4k"))
	b.asks()
	b.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		b.mu.Lock()
		b.calls = append(b.calls, strings.TrimSpace(r.Method+" "+r.URL.Path+" "+string(body)))
		handler := b.on[r.Method+" "+r.URL.Path]
		b.mu.Unlock()
		if handler == nil {
			reply(w, 404, object{"error": "no such ask"})
			return
		}
		handler(w, r)
	}))
	t.Cleanup(b.Close)
	return b
}

func reply(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if text, ok := body.(string); ok {
		_, _ = io.WriteString(w, text)
	} else if body != nil {
		_ = json.NewEncoder(w).Encode(body)
	}
}

func (b *backend) handle(route string, handler http.HandlerFunc) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.on[route] = handler
}

func (b *backend) answer(route string, status int, body any) {
	b.handle(route, func(w http.ResponseWriter, _ *http.Request) { reply(w, status, body) })
}

func (b *backend) asks(asks ...object) {
	b.answer("GET /api/v1/asks", 200, object{"asks": append([]object{}, asks...), "total": len(asks), "counts": object{}})
}

// sent returns the calls of a method.
func (b *backend) sent(method string) (out []string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, call := range b.calls {
		if strings.HasPrefix(call, method+" ") {
			out = append(out, call)
		}
	}
	return out
}

func account(role string, perms ...string) object {
	return object{"id": 3, "name": marker, "via": "api_key", "role": role, "perms": perms}
}

func limit(lines ...string) object {
	var out []object
	for _, line := range lines {
		out = append(out, object{"id": line, "name": "", "extra": line == "4k"})
	}
	return object{"no_limit": true, "qualities": object{"movie": out, "show": out}}
}

// ask is a request as HolyArrs lists it, by the plugin's account alone.
func ask(id int, kind, tmdb, state string, more object) object {
	out := object{
		"id": id, "kind": kind, "tmdb_id": tmdb, "ref": "tmdb:" + tmdb, "seasons": []int{}, "episodes": nil, "future_only": false,
		"four_k": false, "quality": "standard", "state": state, "state_label": marker, "note": marker, "mine": true,
		"people": []object{{"id": 3, "name": marker}},
	}
	for key, value := range more {
		out[key] = value
	}
	return out
}

func movie(tmdb string) *pluginv1.RequestTitle {
	return &pluginv1.RequestTitle{MediaType: "movie", ExternalIds: map[string]string{"tmdb": tmdb}, Name: "Paper Lantern"}
}

func show(tmdb string) *pluginv1.RequestTitle {
	return &pluginv1.RequestTitle{MediaType: "series", ExternalIds: map[string]string{"tmdb": tmdb}, Name: "Tin Harbor"}
}

func entries(values object) []*pluginv1.ConfigEntry {
	value, err := structpb.NewStruct(values)
	if err != nil {
		panic(err)
	}
	return []*pluginv1.ConfigEntry{{Key: entryKey, Value: value}}
}

func (b *backend) manager() flow.Manager { return b.settings().Manager }

func (b *backend) settings() flow.Settings {
	return Settings(entries(object{"url": b.URL, "api_key": testKey}))
}
