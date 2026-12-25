package flow

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestUndoUntilSent(t *testing.T) {
	w := newWorld(t)
	post := w.sending()
	id := w.aMovie(alice)[0]
	w.pressDone(alice, id)
	w.is(id, done, "", toldLater, "")
	w.offers(id, labelUndo)
	w.later(9 * time.Minute)
	post.count(t, 0)
	w.press(alice, id, "undo", kindOther)
	w.is(id, done, "", "", "")
	w.offers(id, labelDone)
	w.later(24 * time.Hour)
	post.count(t, 0)

	w.pressDone(alice, id)
	w.later(10*time.Minute - time.Second)
	post.count(t, 0)
	w.later(time.Second)
	post.count(t, 1)
	w.is(id, done, "", textSent, "")
	w.offers(id, "")
	w.later(24 * time.Hour)
	post.count(t, 1)
}

// Somebody who pressed earlier does not cut the time of the next one short.
func TestEveryPressHasItsUndoTime(t *testing.T) {
	w := newWorld(t)
	post := w.sending()
	ids := w.aMovie(alice, bob)
	w.pressDone(alice, ids[0])
	w.later(5 * time.Minute)
	w.pressDone(bob, ids[1])
	w.later(9 * time.Minute)
	post.count(t, 0)
	w.offers(ids[1], labelUndo)
	w.later(time.Minute)
	post.count(t, 1)
}

func TestUndoWinsOverASignalAboutToGo(t *testing.T) {
	w := newWorld(t)
	post := w.sending()
	id := w.aMovie(alice)[0]
	w.pressDone(alice, id)
	w.clock = w.clock.Add(10 * time.Minute)
	w.before = func() { w.press(alice, id, "undo", kindOther) }
	w.run()
	post.count(t, 0)
	w.is(id, done, "", "", "")
}

func TestOneSignalWhenAllAreDone(t *testing.T) {
	w := newWorld(t)
	post := w.sending()
	w.facts = holds(season(1, 0), season(2, 0))
	one, two, his := w.ask(alice, show(), 1), w.ask(alice, show(), 2), w.ask(bob, show(), 1)
	w.run()
	w.facts = holds(season(1, 1080), season(2, 1080))
	w.arrived(show())
	w.pressDone(alice, one)
	w.later(24 * time.Hour)
	post.count(t, 0)
	w.offers(two, labelUndo) // still open, since nothing went out
	w.pressDone(bob, his)
	w.later(10 * time.Minute)
	w.later(24 * time.Hour)
	post.count(t, 1)
	got := post.got[0]
	if len(got.ID) != 32 || got.Whole || !slices.Equal(got.Seasons, []int32{1, 2}) || got.Requesters != 2 || !slices.Equal(got.Orders, []string{"70"}) ||
		got.Title.GetExternalIds()["tmdb"] != "990000101" {
		t.Fatalf("the signal is %+v", got)
	}
	for _, id := range []string{one, two, his} {
		w.is(id, done, "", textSent, "")
	}
}

func TestTwoPressesAtOnceSendOnce(t *testing.T) {
	w := newWorld(t)
	post := w.sending()
	ids := w.aMovie(alice, bob)
	// Bob's press is saved while Alice's is about to be.
	w.before = func() {
		w.pressDone(bob, ids[1])
		w.acting, w.kind = alice, kindOther
	}
	w.pressDone(alice, ids[0])
	w.clock = w.clock.Add(10*time.Minute + time.Second)
	other, events := w.server(), w.due()
	if len(events) != 2 {
		t.Fatalf("%d requests are due", len(events))
	}
	// Two servers look at the same time, and once more while it goes out.
	w.before = func() { w.hand(other, events) }
	post.onSend = func() { w.hand(w.plugin, events) }
	w.hand(w.plugin, events)
	w.later(24 * time.Hour)
	post.count(t, 1)
	if post.got[0].Requesters != 2 {
		t.Fatalf("the signal is for %d", post.got[0].Requesters)
	}
}

// One server read the request before the other claimed it for the call. That one
// then stops, so the signal goes out again.
func TestSignalOnItsWayIsLeftAlone(t *testing.T) {
	w := newWorld(t)
	post := w.sending()
	id := w.aMovie(alice)[0]
	w.pressDone(alice, id)
	w.clock = w.clock.Add(10 * time.Minute)
	other, events := w.server(), w.due()
	w.looking = func() {
		defer func() { _ = recover() }() // the call stays without an end
		post.onSend = func() { panic("the call goes on") }
		w.hand(other, events)
	}
	w.hand(w.plugin, events)
	post.count(t, 0)
	w.is(id, done, "", textUntold, "")
	w.later(3 * time.Minute)
	post.count(t, 1)
}

func TestDeclinedAndCancelledDoNotCount(t *testing.T) {
	w := newWorld(t)
	post := w.sending()
	w.facts = holds(season(1, 0), season(2, 0), season(3, 0))
	hers := w.ask(alice, show(), 1)
	w.run()
	w.approval["request"] = true
	declined, cancelled := w.ask(bob, show(), 2), w.ask(bob, show(), 3)
	w.run()
	w.press(alice, declined, "decline", kindDecline)
	w.press(bob, cancelled, "cancel", kindCancel)
	w.facts = holds(season(1, 1080), season(2, 0), season(3, 0))
	w.arrived(show())
	w.pressDone(alice, hers)
	w.later(10 * time.Minute)
	post.count(t, 1)
	if got := post.got[0]; got.Requesters != 1 || !slices.Equal(got.Seasons, []int32{1}) {
		t.Fatalf("the signal is %+v", got)
	}
}

// Whatever ends the last open request sends the signal, without a wait for the
// next look at the title.
func TestCancelOfTheLastOneSends(t *testing.T) {
	for name, end := range map[string]func(w *world, last string){
		"cancelled":               func(w *world, last string) { w.press(bob, last, "cancel", kindCancel) },
		"turned down by HolyArrs": func(w *world, _ string) { w.arr.orders[1].Step = Declined; w.later(15 * time.Minute) },
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			post := w.sending()
			hers := w.oneSeason(alice)
			w.arr.orders[0].Step = Available
			last := w.ask(bob, show(), 2)
			w.pressDone(alice, hers)
			w.later(time.Hour)
			post.count(t, 0)
			w.is(hers, done, "", toldLater, "")
			end(w, last)
			w.run()
			post.count(t, 1)
			w.is(hers, done, "", textSent, "")
		})
	}
	t.Run("lost", func(t *testing.T) {
		w := newWorld(t)
		post := w.sending()
		w.facts = holds(season(1, 0), season(2, 0))
		hers, last := w.ask(alice, show(), 1), w.ask(bob, show(), 2)
		w.facts = holds(season(1, 1080), season(2, 1080))
		w.arrived(show())
		w.pressDone(alice, hers)
		w.later(time.Hour)
		post.count(t, 0)
		w.library(holds(season(1, 1080), season(2, 0)), show())
		w.is(last, removed, "", "", "")
		w.run()
		post.count(t, 1)
	})
}

func TestPendingRequestHoldsTheSignal(t *testing.T) {
	for name, hold := range map[string]func(w *world, id string){
		"pending": func(*world, string) {},
		"attention": func(w *world, id string) {
			w.arr.fail["place"] = &Problem{Kind: Rejected, Status: 400}
			w.press(alice, id, "approve", kindApprove)
			w.run()
			w.is(id, attention, "", "", reasonRejected)
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			post := w.sending()
			hers := w.oneSeason(alice)
			w.approval["request"] = true
			other := w.ask(bob, show(), 2)
			w.run()
			hold(w, other)
			w.pressDone(alice, hers)
			w.later(48 * time.Hour)
			post.count(t, 0)
			w.is(hers, done, "", toldLater, "")
			w.offers(hers, labelUndo)
			w.dueIn(hers, 6*time.Hour)
		})
	}
}

func TestUndeliveredSignalKeepsItsID(t *testing.T) {
	w := newWorld(t)
	post := w.sending()
	ids := w.aMovie(alice, bob)
	post.lose = true // it arrives, but the plugin can't know
	w.pressDone(alice, ids[0])
	w.pressDone(bob, ids[1])
	w.later(10*time.Minute + time.Second)
	post.count(t, 1)
	minutes := []int{2, 4, 8, 16, 32, 64, 128, 256, 360, 360}
	for i, wait := range minutes {
		for _, id := range ids {
			w.is(id, done, "", textUntold, "")
			w.offers(id, "")
			w.dueIn(id, time.Duration(wait)*time.Minute)
		}
		w.plugin = w.server() // a restart loses nothing
		w.later(time.Duration(wait) * time.Minute)
		post.count(t, i+2) // one call for both requests
	}
	post.lose = false
	w.later(6 * time.Hour)
	w.later(48 * time.Hour)
	post.count(t, len(minutes)+2)
	for _, signal := range post.got {
		if signal.ID != post.got[0].ID {
			t.Fatalf("a signal changed its ID: %v", post.got)
		}
	}
	w.is(ids[0], done, "", textSent, "")
}

// While a signal does not get through, somebody else asks for the title. The
// signal is not true then, so it waits for them.
func TestUndeliveredSignalWaitsForANewRequest(t *testing.T) {
	w := newWorld(t)
	post := w.sending()
	hers := w.oneSeason(alice)
	post.fail = &Problem{Kind: Busy, Status: 503}
	w.pressDone(alice, hers)
	w.later(10 * time.Minute)
	w.is(hers, done, "", textUntold, "")
	first := w.record(hers)
	last := w.ask(bob, show(), 2)
	post.fail = nil
	w.later(24 * time.Hour)
	post.count(t, 0)
	w.is(hers, done, "", toldLater, "")
	d := dataOf(first)
	w.press(bob, last, "cancel", kindCancel)
	w.run() // without a wait for the next look at the title
	post.count(t, 1)
	if post.got[0].ID != d.Signal.ID {
		t.Fatalf("the signal %v is not %v", post.got[0].ID, d.Signal.ID)
	}
}

// While it waits like that, it can be taken back, or it would go out later for
// somebody who wants the title again.
func TestHeldSignalCanBeUndone(t *testing.T) {
	for _, kind := range []Kind{Unreachable, Unclear} {
		t.Run(fmt.Sprint(kind), func(t *testing.T) {
			w := newWorld(t)
			post := w.sending()
			hers := w.oneSeason(alice)
			post.fail = &Problem{Kind: kind}
			w.pressDone(alice, hers)
			w.later(10 * time.Minute)
			w.facts = holds(season(1, 1080), season(2, 0))
			his := w.ask(bob, show(), 2)
			w.later(time.Hour)
			post.fail = nil
			w.is(hers, done, "", toldLater, "")
			w.offers(hers, labelUndo)
			w.press(alice, hers, "undo", kindOther)
			w.facts = holds(season(1, 1080), season(2, 1080))
			w.arrived(show())
			w.pressDone(bob, his)
			w.later(24 * time.Hour)
			post.count(t, 0)
			w.is(hers, done, "", "", "")
			w.offers(hers, labelDone)
		})
	}
}

// Nothing went out while HolyArrs is down, so a press can be taken back.
func TestUndoWhileHolyArrsIsDown(t *testing.T) {
	for _, kind := range []Kind{Unreachable, Busy} {
		t.Run(fmt.Sprint(kind), func(t *testing.T) {
			w := newWorld(t)
			post := w.sending()
			id := w.aMovie(alice)[0]
			post.fail = &Problem{Kind: kind}
			w.pressDone(alice, id)
			w.later(10 * time.Minute)
			w.later(2 * time.Minute)
			w.is(id, done, "", textUntold, "")
			w.offers(id, labelUndo)
			w.dueIn(id, 4*time.Minute) // it is still tried again
			w.press(alice, id, "undo", kindOther)
			post.fail = nil
			w.later(48 * time.Hour)
			post.count(t, 0)
			w.offers(id, labelDone)
		})
	}
}

// Several requests that end while HolyArrs is down don't put off the next try.
func TestOnlyATryRaisesTheWait(t *testing.T) {
	w := newWorld(t)
	post := w.sending()
	hers := w.oneSeason(alice)
	others := []string{w.ask(bob, show(), 2), w.ask(bob, show(), 3), w.ask(bob, show(), 4)}
	w.pressDone(alice, hers)
	w.later(10 * time.Minute)
	post.fail = &Problem{Kind: Busy}
	for _, id := range others {
		w.press(bob, id, "cancel", kindCancel)
	}
	w.run()
	w.is(hers, done, "", textUntold, "")
	w.dueIn(hers, 2*time.Minute)
}

func TestLaterRequesterMakesANewSignal(t *testing.T) {
	w := newWorld(t)
	post := w.sending()
	hers := w.oneSeason(alice)
	w.pressDone(alice, hers)
	w.later(10 * time.Minute)
	post.count(t, 1)
	w.facts = holds(season(1, 1080), season(2, 0))
	his := w.ask(bob, show(), 2)
	w.later(24 * time.Hour)
	w.is(hers, done, "", "Everyone who had requested this was done with it, and HolyArrs has been told.", "") // still true
	w.facts = holds(season(1, 1080), season(2, 1080))
	w.arrived(show())
	w.pressDone(bob, his)
	w.later(10 * time.Minute)
	post.count(t, 2)
	if got := post.got[1]; got.ID == post.got[0].ID || got.Requesters != 2 || !slices.Equal(got.Seasons, []int32{1, 2}) {
		t.Fatalf("the second signal is %+v", got)
	}
}

// The host's clock may be ahead. The press must not wait for hours then, or be
// forgotten because it is due at the same time again.
func TestLookBeforeTheUndoTimeIsOver(t *testing.T) {
	w := newWorld(t)
	post := w.sending()
	id := w.aMovie(alice)[0]
	w.pressDone(alice, id)
	at := w.clock
	w.clock = at.Add(10 * time.Minute)
	events := w.due()
	w.clock = at.Add(8 * time.Minute)
	w.hand(w.plugin, events)
	post.count(t, 0)
	w.later(3*time.Minute + time.Second)
	post.count(t, 1)
}

func TestOffByDefaultSendsNothing(t *testing.T) {
	w := newWorld(t)
	id := w.aMovie(alice)[0]
	calls := w.arr.calls
	w.pressDone(alice, id)
	w.later(10 * time.Minute)
	w.dueIn(id, 6*time.Hour)
	w.later(30 * 24 * time.Hour)
	w.is(id, done, "", textPressed, "")
	w.offers(id, labelUndo)
	if d := dataOf(w.record(id)); d.DoneAt.IsZero() || d.Signal != nil || w.arr.calls != calls {
		t.Fatalf("with sending off: %+v, %d calls", d, w.arr.calls-calls)
	}
	// Turned on later, it sends what was kept.
	post := w.sending()
	w.later(6 * time.Hour)
	post.count(t, 1)
	w.is(id, done, "", textSent, "")
}

func TestTooManyRequestsForOneSignal(t *testing.T) {
	w := newWorld(t)
	post := w.sending()
	var people []person
	for i := range 51 {
		people = append(people, person{fmt.Sprint(100 + i), "main"})
	}
	ids := w.aMovie(people...)
	for i, id := range ids {
		w.pressDone(people[i], id)
	}
	w.later(10*time.Minute + time.Second)
	post.count(t, 0)
	w.is(ids[0], done, "", textPressed, "") // it does not promise to tell
	if want := "too many for one signal"; !strings.Contains(w.logged.String(), want) {
		t.Fatalf("the log does not say %q", want)
	}
}
