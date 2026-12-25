package flow

import (
	"testing"
	"time"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
)

func TestOneEpisodeIsNotASeason(t *testing.T) {
	w := newWorld(t)
	first, whole := w.ask(alice, show(), 1), w.ask(bob, show())
	w.run()
	w.library(holds(season(1, 1080, 0, 0), season(2, 0)), show())
	w.is(first, working, labels[Searching], "", "")
	w.library(holds(season(1, 1080, 1080, 1080, -1), season(2, 0)), show())
	w.is(first, done, "", "", "")
	w.is(whole, working, labels[Searching], "", "")
	w.library(holds(season(0, 0), season(1, 1080, 1080, 1080, -1), season(2, 1080), season(3, -1)), show())
	w.is(whole, done, "", "", "")
}

func TestCompleteIsSilosOwnRule(t *testing.T) {
	undated := &pluginv1.LibrarySeasonFacts{Number: 1, Episodes: []*pluginv1.LibraryEpisodeFacts{{Number: 1, Files: []*pluginv1.LibraryFileFacts{{Height: 720}}}, {Number: 2}}}
	early := season(1, -1, -1)
	early.Episodes[0].Files = []*pluginv1.LibraryFileFacts{{Height: 720}}
	for name, test := range map[string]struct {
		facts   *pluginv1.LibraryTitleFacts
		title   *pluginv1.RequestTitle
		seasons []int32
		fourK   bool
		want    bool
	}{
		"no dates, one file":            {holds(undated), show(), []int32{1}, false, true},
		"only an episode ahead of time": {holds(early), show(), []int32{1}, false, false},
		"a season nobody knows":         {holds(season(1, 1080)), show(), []int32{1, 2}, false, false},
		"no season started":             {holds(season(1, -1)), show(), nil, false, false},
		"only specials":                 {holds(season(0, 1080)), show(), nil, false, false},
		"specials asked for":            {holds(season(0, 1080)), show(), []int32{0}, false, true},
		"4K wants 4K for each episode":  {holds(season(1, 2160, 1080)), show(), nil, true, false},
		"4K for each episode":           {holds(season(1, 2160, 2160)), show(), nil, true, true},
		"a 4K movie in HD":              {film(1080), movie(), nil, true, false},
		"a 4K movie":                    {film(2160), movie(), nil, true, true},
	} {
		if got := complete(test.facts, Want{Title: test.title, Seasons: test.seasons, FourK: test.fourK}, "2030-01-10"); got != test.want {
			t.Errorf("%s: complete is %v", name, got)
		}
	}
}

func TestNumberingDifferenceArrivesAfterADay(t *testing.T) {
	w := newWorld(t)
	id := w.ask(alice, show(), 1, 2)
	w.run()
	w.library(holds(season(1, 1080, 0), season(2, 1080, 0)), show())
	w.arr.orders[0].Step = Available
	w.later(48 * time.Hour)
	w.is(id, working, "", textReady, "") // no time given, so no day has passed

	w.arr.orders[0].AvailableAt = w.clock
	w.later(23 * time.Hour)
	w.is(id, working, "", textReady, "")
	w.facts = holds(season(1, 1080, 0), season(2, 0))
	w.later(time.Hour)
	w.is(id, working, "", textReady, "") // season 2 has nothing
	w.facts = holds(season(1, 1080, 0), season(2, 1080, 0))
	w.later(15 * time.Minute)
	w.is(id, done, "", "", "")
}

func TestArrivedAnotherWay(t *testing.T) {
	w := newWorld(t)
	w.approval["request"] = true
	id := w.ask(alice, movie())
	w.run()
	w.library(film(1080), movie())
	w.is(id, done, "", "", "") // nothing is left to approve
	if w.arr.calls != 0 {
		t.Fatalf("%d calls went out", w.arr.calls)
	}
}

func TestLostTitleIsMarkedAndComesBack(t *testing.T) {
	w := newWorld(t)
	id := w.ask(alice, show(), 1)
	w.run()
	w.library(holds(season(1, 1080, 1080)), show())
	w.is(id, done, "", "", "")
	w.library(&pluginv1.LibraryTitleFacts{Settling: true}, show())
	w.is(id, done, "", "", "") // it may only be replaced
	w.library(holds(season(1, 1080, 0)), show())
	w.is(id, done, "", "", "") // something of it is there
	w.library(holds(season(1, 0, 0), season(2, 1080)), show())
	w.is(id, removed, "", "", "")
	w.library(holds(season(1, 1080, 1080)), show())
	w.is(id, done, "", "", "")

	w.library(&pluginv1.LibraryTitleFacts{}, show())
	again := w.ask(alice, show(), 1)
	w.run()
	w.library(holds(season(1, 1080, 1080)), show())
	w.is(again, done, "", "", "")
	w.is(id, removed, "", "", "") // the new request took its place
}
