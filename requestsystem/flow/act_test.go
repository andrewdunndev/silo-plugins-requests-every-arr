package flow

import (
	"slices"
	"testing"

	"google.golang.org/protobuf/types/known/structpb"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	"github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/requestsystem"
)

func TestDescribe(t *testing.T) {
	w := newWorld(t)
	w.settings.Offer4K = true
	for name, server := range map[string]*Server{"set up": w.server(), "not set up": New(nil, nil)} {
		got, err := server.Describe(t.Context(), nil)
		if err == nil {
			err = requestsystem.ValidateDescription(got)
		}
		if err != nil || got.GetReady() != (name == "set up") || len(got.GetPermissions()) == 1 != got.GetReady() {
			t.Errorf("%s: %v, %v", name, got, err)
		}
	}
}

func Test4KNamesItsPermission(t *testing.T) {
	w := newWorld(t)
	w.settings.Offer4K = true
	w.plugin = w.server()
	form := w.act(alice, &pluginv1.RequestActionRequest{Kind: kindCreate, Title: movie(), Preview: true}).GetForm()
	if len(form.GetFields()) != 1 || form.GetFields()[0].GetOptions()[1].GetPermission() != requestsystem.Permission4K {
		t.Fatalf("the form is %v", form)
	}
	id := w.ask4K(alice, movie())
	w.run()
	if got := w.record(id).GetPermissions(); !slices.Equal(got, []string{requestsystem.Permission4K}) {
		t.Fatalf("a 4K request names %v", got)
	}
	w.count(1, 1, 0, 1)
	if !w.arr.orders[0].FourK {
		t.Fatal("a 4K request ordered the standard version")
	}
	if got := w.record(w.ask(alice, movie())).GetPermissions(); len(got) != 0 {
		t.Fatalf("a standard request names %v", got)
	}

	w.off[requestsystem.Permission4K] = true
	response := w.act(bob, &pluginv1.RequestActionRequest{Kind: kindCreate, Title: movie(), Values: version4K()})
	if response.GetRefused().GetCode() != "not_allowed" {
		t.Fatalf("4K without the permission: %v", response)
	}
}

func titleSeasons(last int32) (out []*pluginv1.RequestTitleSeason) {
	for n := range last + 1 {
		out = append(out, &pluginv1.RequestTitleSeason{Number: n})
	}
	return out
}

func picked(seasons ...string) *structpb.Struct {
	list := &structpb.ListValue{}
	for _, season := range seasons {
		list.Values = append(list.Values, structpb.NewStringValue(season))
	}
	return &structpb.Struct{Fields: map[string]*structpb.Value{idSeasons: structpb.NewListValue(list)}}
}

func TestSeasonForm(t *testing.T) {
	w := newWorld(t)
	w.facts = holds(season(1, 1080), season(2, 0))
	create := func(values *structpb.Struct, preview bool) *pluginv1.RequestActionResponse {
		return w.act(alice, &pluginv1.RequestActionRequest{
			Kind: kindCreate, Title: show(), TitleSeasons: titleSeasons(40), Seasons: []int32{1, 2}, Values: values, Preview: preview,
		})
	}
	fields := create(nil, true).GetForm().GetFields()
	if len(fields) != 1 || fields[0].GetOptions()[0].GetLabel() != nameSpecials || fields[0].GetOptions()[1].GetDisabledReason() != seasonHere ||
		fields[0].GetOptions()[2].GetDisabledReason() != "" {
		t.Fatalf("the form has %v", fields)
	}
	if value := fields[0].GetDefaultValue().GetListValue().GetValues(); len(value) != 1 || value[0].GetStringValue() != "2" {
		t.Fatalf("the form starts with %v", value)
	}
	if got := create(picked("1"), false).GetRefused().GetCode(); got != requestsystem.RefusedAvailable {
		t.Fatalf("a season that is there: %q", got)
	}
	var many []string
	for _, option := range fields[0].GetOptions()[2:33] {
		many = append(many, option.GetValue())
	}
	if got := create(picked(many...), false).GetRefused(); got.GetMessage() != refusedMany {
		t.Fatalf("31 seasons: %v", got)
	}
	some := w.record(w.created(create(picked("3", "2"), false)))
	if !slices.Equal(some.GetSeasons(), []int32{2, 3}) || !slices.Equal(some.GetUniqueKeys(), []string{
		"series:tmdb:990000101:standard:7:alice:2", "series:tmdb:990000101:standard:7:alice:3",
	}) {
		t.Fatalf("saved seasons %v, keys %v", some.GetSeasons(), some.GetUniqueKeys())
	}
	one := &structpb.Struct{Fields: map[string]*structpb.Value{idSeasons: structpb.NewStringValue("5")}}
	if got := w.record(w.created(create(one, false))).GetSeasons(); !slices.Equal(got, []int32{5}) { // the host lets this pass
		t.Fatalf("a season outside a list saved %v", got)
	}
	if got := create(picked("3", "4"), false).GetRefused().GetCode(); got != requestsystem.RefusedRequested {
		t.Fatalf("a season that is requested: %q", got)
	}
	if whole := w.record(w.created(create(picked(), false))); len(whole.GetSeasons()) != 0 || whole.GetUniqueKeys()[0] != "series:tmdb:990000101:standard:7:alice:all" {
		t.Fatalf("no season picked saved %v", whole)
	}
}
