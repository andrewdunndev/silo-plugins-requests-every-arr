package main

import (
	"encoding/json"
	"slices"
	"testing"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	publicmanifest "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/manifest"

	"github.com/grtn91/silo-plugins-requests-every-arr/internal/dispatch"
)

// LoadWithChecksum runs the SDK's full manifest validation, requester
// options included: each option's field must be a dynamic string select and
// each chooser a static admin/requester/approver select.
func loadManifest(t *testing.T) *pluginv1.PluginManifest {
	t.Helper()
	m, err := publicmanifest.LoadWithChecksum(manifestJSON, version)
	if err != nil {
		t.Fatalf("LoadWithChecksum: %v", err)
	}
	return m
}

func capability(t *testing.T, m *pluginv1.PluginManifest, id string) *pluginv1.CapabilityDescriptor {
	t.Helper()
	for _, c := range m.GetCapabilities() {
		if c.GetId() == id {
			return c
		}
	}
	t.Fatalf("no capability %q", id)
	return nil
}

func fieldsOf(c *pluginv1.CapabilityDescriptor) map[string]*pluginv1.AdminFormField {
	out := map[string]*pluginv1.AdminFormField{}
	for _, f := range c.GetConfigSchema()[0].GetAdminForm().GetFields() {
		out[f.GetKey()] = f
	}
	return out
}

func TestEmbeddedManifestLoads(t *testing.T) {
	m := loadManifest(t)
	if m.GetPluginId() != "silo.requests.everyarr" || m.GetPresentation().GetLicenseSpdx() != "AGPL-3.0-only" {
		t.Fatalf("plugin_id/license: %q %q", m.GetPluginId(), m.GetPresentation().GetLicenseSpdx())
	}
	var ids []string
	for _, c := range m.GetCapabilities() {
		if c.GetType() != "request_router.v1" {
			t.Fatalf("capability %s has type %s", c.GetId(), c.GetType())
		}
		ids = append(ids, c.GetId())
	}
	served := dispatch.New().Capabilities()
	slices.Sort(ids)
	slices.Sort(served)
	if !slices.Equal(ids, served) {
		t.Fatalf("manifest capabilities %v, dispatcher serves %v", ids, served)
	}
}

func TestEveryOptionValueIsNonEmpty(t *testing.T) {
	for _, c := range loadManifest(t).GetCapabilities() {
		for key, f := range fieldsOf(c) {
			for _, o := range f.GetOptions() {
				if o.GetValue() == "" {
					t.Errorf("%s.%s has an empty option value; Silo's route editor cannot show it", c.GetId(), key)
				}
			}
		}
	}
}

func TestRequesterOptionsAndChoosers(t *testing.T) {
	m := loadManifest(t)
	want := map[string][]string{
		"seerr":    {"radarr_profile_id", "radarr_root_folder", "sonarr_profile_id", "sonarr_root_folder"},
		"radarr":   {"quality_profile_id", "root_folder"},
		"sonarr":   {"quality_profile_id", "root_folder"},
		"holyarrs": {"movie_pick_rules", "movie_library_folder", "show_pick_rules", "show_library_folder"},
	}
	for id, fields := range want {
		c := capability(t, m, id)
		var got []string
		form := fieldsOf(c)
		for _, o := range c.GetRequestRouter().GetRequesterOptions() {
			got = append(got, o.GetField())
			ch := form[o.GetChooserField()]
			if ch == nil || ch.GetDefaultValue().GetStringValue() != "admin" {
				t.Errorf("%s: chooser %q of %s must exist and default to admin", id, o.GetChooserField(), o.GetField())
			}
		}
		if !slices.Equal(got, fields) {
			t.Errorf("%s requester options = %v, want %v", id, got, fields)
		}
	}
}

func TestHolyArrsSupportsSeasons(t *testing.T) {
	if !capability(t, loadManifest(t), "holyarrs").GetRequestRouter().GetSupportsSeasons() {
		t.Error("holyarrs must declare supports_seasons")
	}
}

func TestArrCapabilitiesPinTheirService(t *testing.T) {
	m := loadManifest(t)
	for _, tc := range []struct {
		id, kind, other string
		seasons         bool
	}{
		{"radarr", "radarr", "monitor", false},
		{"sonarr", "sonarr", "minimum_availability", true},
	} {
		c := capability(t, m, tc.id)
		f := fieldsOf(c)
		kind := f["service_kind"]
		if kind.GetDefaultValue().GetStringValue() != tc.kind || len(kind.GetOptions()) != 1 || kind.GetOptions()[0].GetValue() != tc.kind {
			t.Errorf("%s: service_kind must be fixed to %s, got %v", tc.id, tc.kind, kind)
		}
		if f[tc.other] != nil {
			t.Errorf("%s: %s belongs to the other service", tc.id, tc.other)
		}
		if c.GetRequestRouter().GetSupportsSeasons() != tc.seasons || !c.GetRequestRouter().GetReportsDownloadProgress() {
			t.Errorf("%s: descriptor = %v", tc.id, c.GetRequestRouter())
		}
		// Silo routing sets and reads these keys; they must keep their names.
		for _, k := range []string{"service_kind", "is_default", "is_4k", "is_default_4k", "anime_enabled", "anime_root_folder", "anime_quality_profile_id", "anime_tags"} {
			if f[k] == nil {
				t.Errorf("%s: missing routing key %s", tc.id, k)
			}
		}
	}
}

func TestApprovalModes(t *testing.T) {
	m := loadManifest(t)
	for id, modes := range map[string][]string{"seerr": {"silo", "seerr"}, "holyarrs": {"silo", "holyarrs"}} {
		f := fieldsOf(capability(t, m, id))
		mode := f["approval_mode"]
		if mode == nil || mode.GetDefaultValue().GetStringValue() != "silo" {
			t.Fatalf("%s: approval_mode must default to silo", id)
		}
		var got []string
		for _, o := range mode.GetOptions() {
			got = append(got, o.GetValue())
		}
		if !slices.Equal(got, modes) {
			t.Errorf("%s approval modes = %v", id, got)
		}
		if f["auto_approve"] != nil {
			t.Errorf("%s: auto_approve is replaced by approval_mode", id)
		}
	}
}

func TestSchemaDeclaresEveryFormField(t *testing.T) {
	for _, c := range loadManifest(t).GetCapabilities() {
		var schema struct {
			Properties map[string]any `json:"properties"`
		}
		if err := json.Unmarshal([]byte(c.GetConfigSchema()[0].GetJsonSchema()), &schema); err != nil {
			t.Fatal(err)
		}
		for key := range fieldsOf(c) {
			if _, ok := schema.Properties[key]; !ok {
				t.Errorf("%s: form field %s is not in the json schema", c.GetId(), key)
			}
		}
	}
}
