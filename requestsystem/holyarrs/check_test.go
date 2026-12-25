package holyarrs

import (
	"net/http"
	"testing"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
)

// tested runs Check Connection on what a test changed of settings that work.
func (b *backend) tested(t *testing.T, beforeSave bool, change object) *pluginv1.TestConfigurationResponse {
	t.Helper()
	values := object{"url": b.URL, "api_key": testKey}
	for key, value := range change {
		values[key] = value
	}
	got, err := Checks{}.TestConfiguration(t.Context(), &pluginv1.TestConfigurationRequest{Config: entries(values), BeforeSave: beforeSave})
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func TestCheckNamesWhatIsMissing(t *testing.T) {
	const lacks = "The account of this API key lacks these permissions in HolyArrs: "
	for name, tc := range map[string]struct {
		change object
		me     object
		limit  object
		field  string
		want   string
	}{
		"works":            {},
		"works with 4K":    {change: object{"offer_4k": true}},
		"no address":       {change: object{"url": ""}, field: "url", want: noAddress},
		"key in address":   {change: object{"url": "http://holyarrs.invalid/?key=x"}, field: "url", want: noAddress},
		"no key":           {change: object{"api_key": " "}, field: "api_key", want: "Enter an API key of HolyArrs."},
		"may not approve":  {me: account("member", "ask"), want: lacks + "approve."},
		"may not ask 4K":   {change: object{"offer_4k": true}, me: account("member", "approve"), want: lacks + "ask, ask_four_k."},
		"no standard line": {limit: limit("own-1"), want: noStandard},
		// In both modes: HolyArrs would also approve seasons that nobody approved in Silo.
		"admin without auto": {me: account("admin", "ask", "approve")},
		"owner":              {me: account("owner", "ask", "approve"), field: "api_key", want: ownerKey},
		"auto-approve":       {me: account("admin", "ask", "approve", "auto_approve"), field: "api_key", want: autoApproves},
		"for shows only":     {change: object{"approval": "holyarrs"}, me: account("member", "ask", "auto_approve_shows"), field: "api_key", want: autoApproves},
		"no word on rights":  {me: object{"id": 3, "via": "api_key", "role": "member"}, field: "api_key", want: unknownRights},
		"no word on role":    {me: account("", "ask", "approve"), field: "api_key", want: unknownRights},
		"no 4K line":         {change: object{"offer_4k": true}, limit: limit("standard"), field: "offer_4k", want: no4K},
	} {
		b := newBackend(t)
		if tc.me != nil {
			b.answer("GET /api/v1/auth/me", 200, tc.me)
		}
		if tc.limit != nil {
			b.answer("GET /api/v1/asks/limit", 200, tc.limit)
		}
		got := b.tested(t, false, tc.change)
		if got.GetOk() != (tc.want == "") || got.GetMessage() != tc.want || got.GetFieldErrors()[tc.field] != map[bool]string{true: tc.want}[tc.field != ""] {
			t.Errorf("%s: %v", name, got)
		}
	}
	b := newBackend(t)
	b.handle("GET /old/api/v1/auth/me", http.RedirectHandler("/api/v1/auth/me", 301).ServeHTTP)
	b.handle("GET /old/api/v1/asks/limit", http.RedirectHandler("/api/v1/asks/limit", 301).ServeHTTP)
	if got := b.tested(t, true, object{"url": b.URL + "/old"}); got.GetOk() || got.GetFieldErrors()["url"] != "This address leads to another one. Enter the address that HolyArrs itself has." {
		t.Errorf("an address that redirects: %v", got)
	}
	// No values at all take the settings away, which has to be possible.
	empty := &pluginv1.TestConfigurationRequest{Config: entries(nil), BeforeSave: true}
	if got, err := (Checks{}).TestConfiguration(t.Context(), empty); err != nil || !got.GetOk() {
		t.Errorf("settings can't be taken away: %v, %v", got, err)
	}
}

func TestServerTellsServersApart(t *testing.T) {
	server := func(address string) string {
		return Settings(entries(object{"url": address, "api_key": testKey})).Manager.Server()
	}
	one := server("https://holyarrs.invalid/base")
	if len(one) != 32 || server(" HTTPS://HolyArrs.invalid:443/base/ ") != one {
		t.Errorf("one address in two ways of writing is not one server: %q", one)
	}
	for _, other := range []string{"http://holyarrs.invalid/base", "https://holyarrs.invalid", "https://holyarrs.invalid:8443/base"} {
		if server(other) == one {
			t.Errorf("%s is taken for the same server", other)
		}
	}
	if got := Settings(nil); got.Manager != nil {
		t.Error("without settings there is a manager")
	}
}
