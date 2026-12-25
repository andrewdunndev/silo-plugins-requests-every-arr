package flow

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"google.golang.org/protobuf/types/known/structpb"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	"github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/requestsystem"
)

const (
	idSeasons = "seasons"
	idVersion = "version"

	standard = "standard"
	fourK    = "4k"

	maxPicked = 30 // seasons in one request, each with a unique key of its own
)

// chosen reads what a person asks for. Without a form it is the whole title,
// or the seasons the client named, in the standard version. The host refuses a
// value that the form does not offer.
func chosen(req *pluginv1.RequestActionRequest) Want {
	values := req.GetValues().GetFields()
	want := Want{Title: req.GetTitle(), FourK: values[idVersion].GetStringValue() == fourK}
	if want.Title.GetMediaType() != requestsystem.MediaSeries {
		return want
	}
	want.Seasons = slices.Clone(req.GetSeasons())
	if value, ok := values[idSeasons]; ok {
		want.Seasons = nil
		items := value.GetListValue().GetValues()
		if value.GetListValue() == nil {
			items = []*structpb.Value{value} // the host lets one alone pass, and no season would be the whole show
		}
		for _, item := range items {
			number, _ := strconv.ParseInt(item.GetStringValue(), 10, 32)
			want.Seasons = append(want.Seasons, int32(number))
		}
	}
	slices.Sort(want.Seasons)
	want.Seasons = slices.Compact(want.Seasons)
	return want
}

// createForm asks for seasons and the version, as far as there is a choice.
func createForm(req *pluginv1.RequestActionRequest, want Want, facts *pluginv1.LibraryTitleFacts, today string, offer4K bool) *pluginv1.RequestForm {
	form := &pluginv1.RequestForm{Title: formCreate, SubmitLabel: formSubmit}
	series := want.Title.GetMediaType() == requestsystem.MediaSeries
	if seasons := req.GetTitleSeasons(); series && len(seasons) > 0 && len(seasons) <= requestsystem.MaxOptions {
		field := &pluginv1.RequestField{Id: idSeasons, Type: "multiselect", Label: fieldSeasons, Help: helpSeasons}
		var picked []*structpb.Value
		for _, season := range seasons {
			number := season.GetNumber()
			option := &pluginv1.RequestFieldOption{Value: strconv.Itoa(int(number)), Label: fmt.Sprintf(nameSeason, number)}
			if number == 0 {
				option.Label = nameSpecials
			}
			if complete(facts, Want{Title: want.Title, Seasons: []int32{number}, FourK: want.FourK}, today) {
				option.DisabledReason = seasonHere
			} else if slices.Contains(want.Seasons, number) {
				picked = append(picked, structpb.NewStringValue(option.Value))
			}
			field.Options = append(field.Options, option)
		}
		if len(picked) > 0 {
			field.DefaultValue = structpb.NewListValue(&structpb.ListValue{Values: picked})
		}
		form.Fields = append(form.Fields, field)
	}
	if offer4K {
		version := standard
		if want.FourK {
			version = fourK
		}
		form.Fields = append(form.Fields, &pluginv1.RequestField{
			Id: idVersion, Type: "select", Label: fieldVersion, DefaultValue: structpb.NewStringValue(version),
			Reloads: series, // other seasons are complete in the other version
			Options: []*pluginv1.RequestFieldOption{
				{Value: standard, Label: nameStandard},
				{Value: fourK, Label: name4K, Permission: requestsystem.Permission4K},
			},
		})
	}
	return form
}

// uniqueKeys lets each person have one open request for a season, or for the
// whole title, in each version.
func uniqueKeys(want Want, viewer *pluginv1.RequestViewer) []string {
	version := standard
	if want.FourK {
		version = fourK
	}
	base := strings.Join([]string{
		want.Title.GetMediaType(), "tmdb", want.Title.GetExternalIds()["tmdb"], version, viewer.GetAccountId(), viewer.GetProfileId(),
	}, ":")
	if len(want.Seasons) == 0 {
		return []string{base + ":all"}
	}
	keys := make([]string, len(want.Seasons))
	for i, season := range want.Seasons {
		keys[i] = fmt.Sprintf("%s:%d", base, season)
	}
	return keys
}
