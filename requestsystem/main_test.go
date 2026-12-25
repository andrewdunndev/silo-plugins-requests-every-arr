package main

import (
	"slices"
	"strings"
	"testing"

	"google.golang.org/protobuf/types/known/structpb"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	"github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/config"
	"github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/manifest"

	"github.com/grtn91/silo-plugins-requests-every-arr/requestsystem/holyarrs"
)

func TestManifestLoads(t *testing.T) {
	m, err := manifest.LoadWithChecksum(manifestJSON, "1.2.3")
	if err != nil {
		t.Fatal(err)
	}
	if c := m.GetCapabilities(); len(c) != 1 || c[0].GetType() != "request_system.v1" || c[0].GetRequestSystem().GetRevision() != 1 {
		t.Fatalf("capabilities: %v", c)
	}
	if !manifest.SupportsConfigurationCheck(m) || len(m.GetGlobalConfigSchema()) != 1 {
		t.Fatal("there is not one settings entry with a check")
	}
	setup := m.GetPresentation().GetSetupMarkdown()
	for _, wrong := range []string{"scopes", "requester of everything, and its weekly limit"} { // no such choice, and no limit with `approve`
		if strings.Contains(setup, wrong) {
			t.Errorf("the setup text says %q", wrong)
		}
	}
	entry := m.GetGlobalConfigSchema()[0]
	if !entry.GetCheckBeforeSave() || !slices.Equal(entry.GetDestinationFields(), []string{"url"}) {
		t.Fatal("the key can be saved unchecked, or go to a new address")
	}

	// The form, filled in, is what the plugin reads.
	values := map[string]any{"url": "http://holyarrs.invalid", "api_key": "placeholder"}
	for _, field := range entry.GetAdminForm().GetFields() {
		if field.GetSecret() != (field.GetKey() == "api_key") {
			t.Errorf("field %s: secret is %v", field.GetKey(), field.GetSecret())
		}
		if field.GetDefaultValue() != nil {
			values[field.GetKey()] = field.GetDefaultValue().AsInterface()
		}
	}
	if len(values) != 4 {
		t.Fatalf("the form has other fields: %v", values)
	}
	check := func(own, offer4K bool) {
		t.Helper()
		if err := config.ValidateManifestGlobalValue(m, entry.GetKey(), values); err != nil {
			t.Fatal(err)
		}
		value, err := structpb.NewStruct(values)
		if err != nil {
			t.Fatal(err)
		}
		got := holyarrs.Settings([]*pluginv1.ConfigEntry{{Key: entry.GetKey(), Value: value}})
		if got.Manager == nil || got.OwnApproval != own || got.Offer4K != offer4K {
			t.Fatalf("settings: %+v", got)
		}
	}
	check(false, false)
	values["approval"], values["offer_4k"] = "holyarrs", true
	check(true, true)
}
