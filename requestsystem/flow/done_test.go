package flow

import (
	"slices"
	"testing"
	"time"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
)

const toldLater = textPressed + " " + textWillTell

// sending turns sending on, and returns what takes the signals.
func (w *world) sending() *receiver {
	out := &receiver{}
	w.settings.Sender = out
	w.plugin = w.server()
	return out
}

// arrived tells the plugin that the library has something new.
func (w *world) arrived(title *pluginv1.RequestTitle) {
	w.t.Helper()
	w.run()
	w.library(w.facts, title)
	w.run()
}

// offers checks the only button of a request, "" for none.
func (w *world) offers(id, label string) {
	w.t.Helper()
	actions := w.record(id).GetActions()
	if label == "" && len(actions) == 0 {
		return
	}
	if len(actions) != 1 || actions[0].GetLabel() != label || actions[0].GetKind() != kindOther || actions[0].GetPermission() != "request" {
		w.t.Fatalf("request %s offers %v, want %q", id, actions, label)
	}
}

func (w *world) pressDone(who person, id string) {
	w.t.Helper()
	w.press(who, id, "done", kindOther)
}

// count checks how many signals arrived.
func (r *receiver) count(t *testing.T, want int) {
	t.Helper()
	if len(r.got) != want {
		t.Fatalf("%d signals arrived, want %d: %v", len(r.got), want, r.got)
	}
}

// The show is asked for before all of it is there, so that a request is taken.
func (w *world) wholeShow(who person) string {
	w.t.Helper()
	w.facts = holds(season(1, 1080, 0))
	id := w.ask(who, show())
	w.run()
	w.facts = holds(season(1, 1080, 1080))
	w.arrived(show())
	w.is(id, done, "", "", "")
	return id
}

// oneSeason gets a person season 1.
func (w *world) oneSeason(who person) string {
	w.t.Helper()
	w.facts = holds(season(1, 0))
	id := w.ask(who, show(), 1)
	w.run()
	w.facts = holds(season(1, 1080))
	w.arrived(show())
	w.is(id, done, "", "", "")
	return id
}

// aMovie gets a movie for everyone named.
func (w *world) aMovie(people ...person) (ids []string) {
	w.t.Helper()
	w.facts = &pluginv1.LibraryTitleFacts{}
	for _, who := range people {
		ids = append(ids, w.ask(who, movie()))
	}
	w.run()
	w.facts = film(1080)
	w.arrived(movie())
	for _, id := range ids {
		w.is(id, done, "", "", "")
		w.offers(id, labelDone)
	}
	return ids
}

func TestOnlyTheRequesterCanPress(t *testing.T) {
	w := newWorld(t)
	id := w.aMovie(alice)[0]
	press := func(who person, action string, preview bool) string {
		t.Helper()
		response := w.act(who, &pluginv1.RequestActionRequest{Kind: kindOther, ActionId: action, RecordId: id, Preview: preview})
		if response.GetRefused().GetCode() != "not_requester" {
			t.Fatalf("%v pressed %s: %v", who, action, response)
		}
		return response.GetRefused().GetMessage()
	}
	others := []person{bob, {alice.account, "child"}, {bob.account, alice.profile}}
	for _, who := range others {
		for _, preview := range []bool{true, false} {
			if got := press(who, "done", preview); got != "Only the person who requested this can do that." {
				t.Fatalf("refused with %q", got)
			}
		}
	}
	w.offers(id, labelDone)
	w.pressDone(alice, id)
	for _, who := range others {
		press(who, "undo", false)
	}
	w.is(id, done, "", textPressed, "")
	w.offers(id, labelUndo)
}

func TestPressCoversOwnRecords(t *testing.T) {
	w := newWorld(t)
	w.facts = holds(season(1, 0), season(2, 0), season(3, 0))
	first, second, third, his := w.ask(alice, show(), 1), w.ask(alice, show(), 2), w.ask(alice, show(), 3), w.ask(bob, show(), 1)
	w.facts = holds(season(1, 1080), season(2, 1080), season(3, 0))
	w.arrived(show())
	w.pressDone(alice, first)
	w.is(first, done, "", textPressed, "")
	w.is(second, done, "", textPressed, "")
	w.is(third, working, labels[Searching], "", "")
	w.is(his, done, "", "", "")

	w.press(alice, second, "undo", kindOther)
	for _, id := range []string{first, second, his} {
		w.is(id, done, "", "", "")
		w.offers(id, labelDone)
	}
	// A client with the old button gets to know that it is old.
	if got := w.act(alice, &pluginv1.RequestActionRequest{Kind: kindOther, ActionId: "undo", RecordId: first}); got.GetStale() == nil {
		t.Fatalf("an old button did %v", got)
	}
}

func TestLaterSeasonBringsTheButtonBack(t *testing.T) {
	w := newWorld(t)
	post := w.sending()
	whole, part := w.wholeShow(alice), w.oneSeason(bob)
	w.pressDone(alice, whole)
	w.library(holds(season(1, 1080, 1080), season(2, 1080)), show())
	w.is(whole, done, "", "", "")
	w.offers(whole, labelDone) // pressed, and no signal yet

	w.pressDone(alice, whole)
	w.pressDone(bob, part)
	w.later(10 * time.Minute)
	post.count(t, 1)
	w.library(holds(season(1, 1080, 1080), season(2, 1080), season(3, 1080)), show())
	w.is(whole, done, "", "", "")
	w.offers(whole, labelDone)
	w.is(part, done, "", textSent, "") // it is not about season 3
	w.later(24 * time.Hour)
	post.count(t, 1)

	w.pressDone(alice, whole)
	w.later(10 * time.Minute)
	post.count(t, 2)
	if post.got[1].ID == post.got[0].ID || !slices.Equal(post.got[1].Seasons, []int32{1, 2, 3}) {
		t.Fatalf("the signals are %v", post.got)
	}
}

// The library event can come before the press is saved, or not at all.
func TestLaterSeasonIsSeenBeforeASignal(t *testing.T) {
	w := newWorld(t)
	post := w.sending()
	first, second := w.wholeShow(alice), ""
	w.facts = holds(season(1, 1080, 0))
	second = w.ask(bob, show())
	w.facts = holds(season(1, 1080, 1080))
	w.arrived(show())
	w.pressDone(alice, first)
	w.facts = holds(season(1, 1080, 1080), season(2, 1080))
	w.pressDone(bob, second)
	w.later(24 * time.Hour)
	w.is(first, done, "", "", "")
	w.offers(first, labelDone)
	w.is(second, done, "", toldLater, "")
	post.count(t, 0)
}

func TestNewEpisodeDoesNot(t *testing.T) {
	w := newWorld(t)
	post := w.sending()
	id := w.wholeShow(alice)
	w.pressDone(alice, id)
	more := holds(season(0, 1080), season(1, 1080, 1080, 1080), season(2, 0)) // also specials, and a season without a file
	w.library(more, show())
	w.is(id, done, "", toldLater, "")
	w.later(10 * time.Minute)
	post.count(t, 1)
	w.library(holds(season(1, 1080, 1080, 1080, 1080)), show())
	w.is(id, done, "", textSent, "")
	w.offers(id, "")
}

func TestLossEndsThePress(t *testing.T) {
	w := newWorld(t)
	post := w.sending()
	post.fail = &Problem{Kind: Unclear, Status: 502}
	id := w.aMovie(alice)[0]
	w.pressDone(alice, id)
	w.later(10 * time.Minute)
	w.is(id, done, "", textUntold, "")
	w.library(&pluginv1.LibraryTitleFacts{}, movie())
	w.is(id, removed, "", "", "")
	post.fail = nil
	w.later(24 * time.Hour)
	post.count(t, 0)
	w.library(film(1080), movie())
	w.is(id, done, "", "", "") // a new copy, that nobody is done with
	w.offers(id, labelDone)
}
