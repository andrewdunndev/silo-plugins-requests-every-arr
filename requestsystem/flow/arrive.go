package flow

import (
	"context"
	"errors"
	"slices"

	"google.golang.org/protobuf/proto"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	"github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/requestsystem"
)

const height4K = 2160 // what Silo gives every 4K file

// arrive finishes an open record if its requester can open what was asked for.
func (b *batch) arrive(ctx context.Context, record *pluginv1.RequestRecord, d data, enough func(*pluginv1.LibraryTitleFacts, Want, string) bool) (bool, error) {
	facts, err := b.host().LibraryFactsFor(ctx, record.GetAccountId(), record.GetProfileId(), []*pluginv1.RequestTitle{record.GetTitle()})
	if err != nil {
		return false, err
	}
	if !enough(facts[0], wantOf(record, d), b.today()) {
		return false, nil
	}
	next := proto.CloneOf(record)
	say(next, done, "", "", "")
	next.DueAt = nil
	// The host lets a request that was not approved be done only if it sees
	// for itself that nothing is left to approve. Otherwise it goes on waiting.
	code, err := b.commit(ctx, request{next, d})
	if code != 0 {
		return false, nil
	}
	return err == nil, err
}

// libraryChanged follows a title that arrived, left or came back.
func (b *batch) libraryChanged(ctx context.Context, title *pluginv1.RequestTitle) error {
	records, err := b.sameTitle(ctx, title)
	if err != nil {
		return err
	}
	facts, err := b.library(ctx, title)
	if err != nil {
		return err
	}
	// Someone who asked again after a loss has a request in the old one's place.
	replaced := map[string]bool{}
	for _, record := range records {
		if record.GetPhase() != ended && record.GetPhase() != removed {
			for _, key := range record.GetUniqueKeys() {
				replaced[key] = true
			}
		}
	}
	var failed error
	for _, record := range records { // newest first
		failed = errors.Join(failed, b.compare(ctx, record, facts, replaced))
	}
	return failed
}

// compare holds one record against the library.
func (b *batch) compare(ctx context.Context, record *pluginv1.RequestRecord, facts *pluginv1.LibraryTitleFacts, replaced map[string]bool) error {
	d := dataOf(record)
	want := wantOf(record, d)
	switch {
	case requestsystem.OpenPhase(record.GetPhase()):
		_, err := b.arrive(ctx, record, d, complete)
		return err
	case record.GetPhase() == done && !facts.GetSettling() && !anyOf(facts, want):
		d.unpress() // a new copy is a new start
		say(record, removed, "", "", "")
		b.after(record, 0) // others may have waited for this one only
	case record.GetPhase() == done && d.outgrown(record, facts):
		return b.giveBack(ctx, record, d)
	case record.GetPhase() == removed && someOfEach(facts, want, b.today()) &&
		!slices.ContainsFunc(record.GetUniqueKeys(), func(key string) bool { return replaced[key] }):
		record.Phase = done
		for _, key := range record.GetUniqueKeys() {
			replaced[key] = true
		}
	default:
		return nil
	}
	return b.save(ctx, record, d)
}

func has(files []*pluginv1.LibraryFileFacts, fourK bool) bool {
	return slices.ContainsFunc(files, func(file *pluginv1.LibraryFileFacts) bool { return !fourK || file.GetHeight() >= height4K })
}

// complete reports whether the library has everything that is wanted: the
// movie, or every episode that has aired. The whole show is every regular
// season that has started. It is Silo's own rule, with two differences. It
// looks at the version. And Silo never calls a whole show complete while its
// episode list has known gaps, such as a started season without episodes. The
// facts don't show those gaps, so such a request can be done a little early.
func complete(facts *pluginv1.LibraryTitleFacts, want Want, today string) bool {
	return each(facts, want, func(season *pluginv1.LibrarySeasonFacts) (started, enough bool) {
		aired, upcoming, have, haveAired := 0, 0, 0, 0
		for _, episode := range season.GetEpisodes() {
			present := has(episode.GetFiles(), want.FourK)
			if present {
				have++
			}
			switch date := episode.GetAirDate(); {
			case date == "":
			case date > today:
				upcoming++
			default:
				aired++
				if present {
					haveAired++
				}
			}
		}
		if aired > 0 {
			return true, haveAired == aired
		}
		return have > 0, have > 0 && upcoming == 0
	})
}

// someOfEach reports whether the library has a file for every season that is
// wanted. That is enough once the manager says it has everything: the two may
// number a show differently.
func someOfEach(facts *pluginv1.LibraryTitleFacts, want Want, today string) bool {
	return each(facts, want, func(season *pluginv1.LibrarySeasonFacts) (started, enough bool) {
		enough = seasonHas(season, want.FourK)
		return enough || slices.ContainsFunc(season.GetEpisodes(), func(e *pluginv1.LibraryEpisodeFacts) bool {
			return e.GetAirDate() != "" && e.GetAirDate() <= today
		}), enough
	})
}

func seasonHas(season *pluginv1.LibrarySeasonFacts, fourK bool) bool {
	return slices.ContainsFunc(season.GetEpisodes(), func(e *pluginv1.LibraryEpisodeFacts) bool { return has(e.GetFiles(), fourK) })
}

// each applies a rule to every season that is wanted, and at least one.
func each(facts *pluginv1.LibraryTitleFacts, want Want, rule func(*pluginv1.LibrarySeasonFacts) (started, enough bool)) bool {
	if !facts.GetPresent() {
		return false
	}
	if want.Title.GetMediaType() != requestsystem.MediaSeries {
		return !want.FourK || has(facts.GetFiles(), true)
	}
	found := 0
	for _, season := range facts.GetSeasons() {
		started, enough := rule(season)
		if len(want.Seasons) == 0 && (season.GetNumber() == 0 || !started) ||
			len(want.Seasons) > 0 && !slices.Contains(want.Seasons, season.GetNumber()) {
			continue
		}
		if !enough {
			return false
		}
		found++
	}
	return found > 0 && found >= len(want.Seasons)
}

// anyOf reports whether anything that was asked for has a file.
func anyOf(facts *pluginv1.LibraryTitleFacts, want Want) bool {
	if want.Title.GetMediaType() != requestsystem.MediaSeries {
		return facts.GetPresent() && (!want.FourK || has(facts.GetFiles(), true))
	}
	return slices.ContainsFunc(facts.GetSeasons(), func(season *pluginv1.LibrarySeasonFacts) bool {
		return (len(want.Seasons) == 0 || slices.Contains(want.Seasons, season.GetNumber())) && seasonHas(season, want.FourK)
	})
}
