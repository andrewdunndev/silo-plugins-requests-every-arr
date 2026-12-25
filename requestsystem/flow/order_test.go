package flow

import (
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestLostAnswerIsNotOrderedTwice(t *testing.T) {
	w := newWorld(t)
	w.arr.lose = true
	id := w.ask(alice, show(), 1)
	w.run()
	w.is(id, working, "", textUnclear, "")
	w.dueIn(id, 3*time.Minute)
	w.count(1, 0, 0, 1)

	w.arr.lose = false
	w.later(3 * time.Minute)
	w.is(id, working, labels[Searching], "", "")
	w.count(1, 1, 0, 1) // found, and not sent a second time
}

func TestDeclinedAfterLostAnswerStaysDeclined(t *testing.T) {
	t.Run("an order of its own", func(t *testing.T) {
		w := newWorld(t)
		w.arr.lose = true
		id := w.ask(alice, movie())
		w.run()
		w.arr.orders[0].Step, w.arr.lose = Declined, false
		w.later(3 * time.Minute)
		w.is(id, ended, "", "", reasonDeclined)
		w.count(1, 0, 0, 1)
	})
	t.Run("an order that was there and waited", func(t *testing.T) {
		w := newWorld(t)
		w.arr.orders = []*Order{{ID: "5", Step: Asked, Whole: true}}
		w.arr.lose = true
		id := w.ask(alice, movie())
		w.run()
		w.arr.orders[0].Step, w.arr.lose = Declined, false
		w.later(3 * time.Minute)
		w.is(id, ended, "", "", reasonDeclined)
		w.count(1, 0, 0, 1)
	})
	t.Run("an old no does not count", func(t *testing.T) {
		w := newWorld(t)
		w.arr.orders = []*Order{{ID: "5", Step: Declined, Whole: true}}
		w.arr.fail["place"] = &Problem{Kind: Unclear, Status: 502} // and it did not work
		id := w.ask(alice, movie())
		w.run()
		delete(w.arr.fail, "place")
		w.later(3 * time.Minute)
		w.is(id, working, labels[Searching], "", "")
		w.count(1, 1, 0, 2)
	})
}

func TestTwoServersPlaceOneOrder(t *testing.T) {
	w := newWorld(t)
	other := w.server()
	id := w.ask(alice, movie())
	events := w.due()
	// The other server does the whole step while this one is about to save.
	w.before = func() { w.hand(other, events) }
	w.hand(w.plugin, events)
	w.run()
	w.count(1, 1, 0, 1)
	w.is(id, working, labels[Searching], "", "")
}

func TestTwoServersApproveOnce(t *testing.T) {
	w := newWorld(t)
	w.arr.putBack = true // so the second server still finds it waiting
	w.ask(alice, movie())
	w.hand(w.plugin, w.due())
	w.count(1, 0, 0, 1)
	other, events := w.server(), w.due()
	w.before = func() { w.hand(other, events) }
	w.hand(w.plugin, events)
	w.run()
	w.count(1, 1, 0, 1)
}

// While one server calls, the record is not due for another.
func TestCallClaimsTheRecord(t *testing.T) {
	w := newWorld(t)
	w.ask(alice, movie())
	var due []int
	look := func() { due = append(due, len(w.due())) }
	w.arr.onEnter, w.arr.onApprove = look, look
	w.run()
	if !slices.Equal(due, []int{0, 0}) {
		t.Fatalf("due during Place and Approve: %v", due)
	}
}

// An administrator of the manager says no between two looks at the order.
func TestApprovalNeverOverrulesANo(t *testing.T) {
	w := newWorld(t)
	id := w.ask(alice, movie())
	w.hand(w.plugin, w.due())
	w.before = func() { w.arr.orders[0].Step = Declined }
	w.run()
	w.is(id, ended, "", "", reasonDeclined)
	w.count(1, 0, 0, 1)
}

func TestNothingIsOrderedBeforeApproval(t *testing.T) {
	w := newWorld(t)
	w.approval["request"] = true
	id := w.ask(alice, movie())
	w.run()
	w.is(id, waiting, "", "", "")
	if w.arr.calls != 0 || w.record(id).GetApproval() != pending {
		t.Fatalf("%d calls went out, approval is %v", w.arr.calls, w.record(id).GetApproval())
	}
	w.press(bob, id, "approve", kindApprove)
	w.run()
	w.is(id, working, labels[Searching], "", "")
	w.count(1, 1, 0, 1)
	if actions := w.record(id).GetActions(); len(actions) != 1 || actions[0].GetId() != "cancel" || actions[0].GetConfirmText() != confirmOrdered {
		t.Fatalf("an ordered request offers %v", actions)
	}

	second := w.ask(alice, show())
	w.run()
	w.press(bob, second, "decline", kindDecline)
	w.later(24 * time.Hour)
	w.is(second, ended, "", "", "")
	w.count(1, 1, 0, 1)
}

// The approval can become necessary between the request and its order.
func TestApprovalNeededLaterShowsTheButtons(t *testing.T) {
	for off, wait := range map[bool]time.Duration{false: 0, true: maxBackoff} {
		w := newWorld(t)
		id := w.ask(alice, movie())
		w.approval["request"], w.off["request"] = true, off
		w.run()
		w.later(wait)
		w.is(id, waiting, "", "", "")
		w.count(0, 0, 0, 0)
		if actions := w.record(id).GetActions(); len(actions) != 3 || actions[0].GetKind() != kindApprove || actions[1].GetKind() != kindDecline {
			t.Fatalf("nobody can decide: %v", actions)
		}
	}
}

func TestLostPermissionKeepsWaiting(t *testing.T) {
	w := newWorld(t)
	id := w.ask(alice, movie())
	w.off["request"] = true
	w.run()
	w.is(id, waiting, "", textNotAllowed, "")
	w.dueIn(id, 30*time.Minute)
	w.count(0, 0, 0, 0)
	w.off["request"] = false
	w.later(30 * time.Minute)
	w.is(id, working, labels[Searching], "", "")
}

func TestSharedOrderSurvivesOneCancel(t *testing.T) {
	w := newWorld(t)
	w.settings.OwnApproval = true
	w.plugin = w.server()
	first, second := w.ask(alice, show(), 1), w.ask(bob, show(), 1)
	w.run()
	w.is(second, working, labels[Asked], "", "")
	w.count(2, 0, 0, 1)

	w.press(alice, first, "cancel", kindCancel)
	w.run()
	w.is(first, ended, "", "", "")
	w.is(second, working, labels[Asked], "", "")
	w.count(2, 0, 0, 1)

	w.press(bob, second, "cancel", kindCancel)
	w.run()
	w.is(second, ended, "", "", "")
	w.count(2, 0, 1, 0)
}

func TestCancelTakesBackOnlyWhatSiloAskedFor(t *testing.T) {
	t.Run("made by someone in the manager", func(t *testing.T) {
		w := newWorld(t)
		w.settings.OwnApproval = true
		w.plugin = w.server()
		w.arr.orders = []*Order{{ID: "5", Step: Asked, Whole: true}}
		id := w.ask(alice, movie())
		w.run()
		w.press(alice, id, "cancel", kindCancel)
		w.run()
		w.count(1, 0, 0, 1)
	})
	t.Run("under way", func(t *testing.T) {
		w := newWorld(t)
		id := w.ask(alice, movie())
		w.run()
		w.press(alice, id, "cancel", kindCancel)
		w.run()
		w.is(id, ended, "", "", "")
		w.count(1, 1, 0, 1)
	})
	t.Run("cancelled while the order goes out", func(t *testing.T) {
		w := newWorld(t)
		id := w.ask(alice, movie())
		w.arr.onPlaced = func() { w.press(alice, id, "cancel", kindCancel) }
		w.run()
		w.is(id, ended, "", "", "")
		w.count(1, 0, 1, 0)
	})
}

func TestApprovesOnlySeasonsSiloApproved(t *testing.T) {
	w := newWorld(t)
	w.arr.orders = []*Order{{ID: "5", Step: Asked, Seasons: []int32{2}}} // asked for in the manager
	first := w.ask(alice, show(), 1)
	w.run()
	w.is(first, working, labels[Asked], "", "")
	w.count(1, 0, 0, 1) // merged into seasons 1 and 2
	w.ask4K(bob, show())
	w.later(15 * time.Minute)
	w.count(2, 1, 0, 2) // approved in Silo in the other version only

	w.approval["request"] = true
	second := w.ask(bob, show(), 2)
	w.later(15 * time.Minute)
	w.count(2, 1, 0, 2) // asked for in Silo too, but not approved

	w.press(alice, second, "approve", kindApprove)
	w.later(15 * time.Minute)
	w.is(first, working, labels[Searching], "", "")
	w.count(3, 2, 0, 2)
}

// The approval of a whole show is for its regular seasons only.
func TestOrderForMoreThanTheShowIsNotApproved(t *testing.T) {
	for name, seasons := range map[string][]int32{"single episodes": nil, "specials": {0, 1}} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			id := w.ask(alice, show())
			w.arr.onPlaced = func() { w.arr.orders[0].Whole, w.arr.orders[0].Seasons = false, seasons }
			w.run()
			w.is(id, working, labels[Asked], "", "")
			w.count(1, 0, 0, 1)
		})
	}
}

// HolyArrs can put an approved request back when it could not add the title.
func TestPutBackOrderIsApprovedAgain(t *testing.T) {
	w := newWorld(t)
	w.arr.putBack = true
	id := w.ask(alice, movie())
	w.run()
	w.is(id, working, labels[Asked], "", "")
	w.arr.putBack = false
	w.later(15 * time.Minute)
	w.is(id, working, labels[Searching], "", "")
	w.count(1, 2, 0, 1)
}

// The manager made the order in the other version. It is still Silo's to take
// back, unless a request for that version needs it.
func TestPlainOrderNeverTakes4K(t *testing.T) {
	for name, tc := range map[string]struct{ shared bool }{"alone": {false}, "shared": {true}} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.settings.OwnApproval, w.settings.Offer4K = tc.shared, true
			w.plugin = w.server()
			w.arr.as4K = true
			id := w.ask(alice, movie())
			w.run()
			w.is(id, attention, "", "", reasonVersion)
			w.count(1, 0, 0, 1)
			if tc.shared {
				other := w.ask4K(bob, movie())
				w.run()
				w.is(other, working, labels[Asked], "", "")
				w.count(2, 0, 0, 1)
			}
			w.press(alice, id, "cancel", kindCancel)
			w.run()
			w.is(id, ended, "", "", "")
			if tc.shared {
				w.count(2, 0, 0, 1)
			} else {
				w.count(1, 0, 1, 0)
			}
		})
	}
}

// The manager refuses to approve. That is final if the order still waits, and
// otherwise somebody else decided first.
// HolyArrs answers 503 to an approval while its metadata server is slow.
func TestSlowApprovalIsTriedAgain(t *testing.T) {
	w := newWorld(t)
	w.arr.fail["approve"] = &Problem{Kind: Unclear, Status: 503}
	id := w.ask(alice, movie())
	w.run()
	w.is(id, working, labels[Asked], "", "")
	delete(w.arr.fail, "approve")
	w.later(time.Minute)
	w.is(id, working, labels[Searching], "", "")
	w.count(1, 1, 0, 1)
}

// A request that Silo approves itself never says that it waits for somebody,
// unless HolyArrs does not answer.
func TestSaysWaitingOnlyWhenItWaits(t *testing.T) {
	t.Run("Silo decides", func(t *testing.T) {
		w := newWorld(t)
		id := w.ask(alice, movie())
		w.hand(w.plugin, w.due())
		w.count(1, 0, 0, 1)
		w.is(id, working, "", textSending, "")
		w.arr.onApprove = func() { w.is(id, working, "", textSending, "") }
		w.run()
		w.is(id, working, labels[Searching], "", "")
		w.count(1, 1, 0, 1)
	})
	t.Run("HolyArrs is down before the approval", func(t *testing.T) {
		w := newWorld(t)
		id := w.ask(alice, movie())
		w.hand(w.plugin, w.due())
		w.arr.fail["read"] = &Problem{Kind: Unreachable}
		w.run()
		w.is(id, working, labels[Asked], "", "")
		w.count(1, 0, 0, 1)
	})
	t.Run("HolyArrs decides", func(t *testing.T) {
		w := newWorld(t)
		w.settings.OwnApproval = true
		w.plugin = w.server()
		id := w.ask(alice, movie())
		w.hand(w.plugin, w.due())
		w.is(id, working, labels[Asked], "", "")
		w.count(1, 0, 0, 1)
	})
}

func TestRefusedApprovalNeedsAttention(t *testing.T) {
	for _, kind := range []Kind{Rejected, Gone} { // Gone may be the title, and not the order
		t.Run("still waiting, "+string(kind), func(t *testing.T) {
			w := newWorld(t)
			w.arr.fail["approve"] = &Problem{Kind: kind, Status: 409}
			id := w.ask(alice, movie())
			w.run()
			w.is(id, attention, "", "", reasonRejected)
			if w.record(id).GetDueAt() != nil {
				t.Fatal("it is tried again without a person")
			}
			delete(w.arr.fail, "approve")
			w.press(alice, id, "retry", kindRetry)
			w.run()
			w.is(id, working, labels[Searching], "", "")
			w.count(1, 1, 0, 1)
		})
	}
	t.Run("declined meanwhile", func(t *testing.T) {
		w := newWorld(t)
		id := w.ask(alice, movie())
		w.hand(w.plugin, w.due())
		w.arr.onApprove = func() { w.arr.orders[0].Step = Declined }
		w.arr.fail["approve"] = &Problem{Kind: Rejected, Status: 409}
		w.run()
		w.is(id, ended, "", "", reasonDeclined)
		w.count(1, 0, 0, 1)
	})
}

func TestOtherServerNeedsAttention(t *testing.T) {
	w := newWorld(t)
	id := w.ask(alice, movie())
	w.run()
	old := w.arr
	calls := old.calls
	w.arr = &arr{name: "two"}
	w.plugin = w.server()
	w.later(15 * time.Minute)
	w.is(id, attention, "", "", reasonServer)
	if w.arr.calls != 0 || old.calls != calls {
		t.Fatalf("%d and %d calls about an order on another server", w.arr.calls, old.calls-calls)
	}
	w.press(alice, id, "retry", kindRetry)
	w.run()
	w.is(id, working, labels[Searching], "", "")
	w.count(1, 1, 0, 1)
}

func TestRetryStillLooksForALostOrder(t *testing.T) {
	w := newWorld(t)
	w.arr.lose = true
	id := w.ask(alice, movie())
	w.run()
	w.arr.lose, w.arr.fail["find"] = false, &Problem{Kind: BadKey, Status: 401}
	w.later(3 * time.Minute)
	w.is(id, attention, "", "", reasonAccount)
	delete(w.arr.fail, "find")
	w.arr.orders[0].Step = Declined
	w.press(alice, id, "retry", kindRetry)
	w.run()
	w.is(id, ended, "", "", reasonDeclined)
	w.count(1, 0, 0, 1)
}

func TestWhatPeopleReadWhenTheManagerRefuses(t *testing.T) {
	for name, test := range map[string]struct {
		kind   Kind
		reason string
	}{
		"key":      {BadKey, reasonAccount},
		"account":  {Forbidden, reasonAccount},
		"rejected": {Rejected, reasonRejected},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.arr.fail["place"] = &Problem{Kind: test.kind, Status: 400}
			id := w.ask(alice, movie())
			w.run()
			w.is(id, attention, "", "", test.reason)
			if w.record(id).GetDueAt() != nil || w.record(id).GetActions()[0].GetKind() != kindRetry {
				t.Fatalf("it waits for a person and offers %v", w.record(id).GetActions())
			}
		})
	}
	t.Run("busy", func(t *testing.T) {
		w := newWorld(t)
		w.arr.fail["place"] = &Problem{Kind: Busy, Status: 429}
		id := w.ask(alice, movie())
		w.run()
		w.is(id, waiting, "", textWaits, "") // it did not go out
	})
	t.Run("gone", func(t *testing.T) {
		w := newWorld(t)
		id := w.ask(alice, movie())
		w.run()
		w.arr.orders = nil
		w.later(15 * time.Minute)
		w.is(id, attention, "", "", reasonGone)
	})
	t.Run("in its library", func(t *testing.T) {
		w := newWorld(t)
		w.arr.fail["place"] = &Problem{Kind: InLibrary, Status: 409}
		id := w.ask(alice, movie())
		w.run()
		w.is(id, working, "", textHasIt, "")
		w.library(film(1080), movie())
		w.is(id, done, "", "", "")
	})
}

func TestUnreachableManagerIsAskedOnce(t *testing.T) {
	w := newWorld(t)
	w.arr.fail["find"] = &Problem{Kind: Unreachable}
	first, second := w.ask(alice, movie()), w.ask(bob, movie())
	w.run()
	for _, id := range []string{first, second} {
		w.is(id, waiting, "", textWaits, "")
		w.dueIn(id, time.Minute)
	}
	if w.arr.calls != 1 {
		t.Fatalf("%d calls to a manager that does not answer", w.arr.calls)
	}
	for _, wait := range []time.Duration{2, 4, 8, 16, 30, 30} {
		w.clock = w.record(first).GetDueAt().AsTime()
		w.run()
		w.dueIn(first, wait*time.Minute)
	}
	delete(w.arr.fail, "find")
	w.later(30 * time.Minute)
	w.count(2, 1, 0, 1) // both joined, approved once
	if !strings.Contains(w.logged.String(), "request 1: the library manager: unreachable (status 0)") {
		t.Fatalf("the log says %s", w.logged.String())
	}
}

func TestLastStateStaysWhileUnreachable(t *testing.T) {
	w := newWorld(t)
	id := w.ask(alice, movie())
	w.run()
	w.arr.fail["read"] = &Problem{Kind: Unreachable}
	w.later(15 * time.Minute)
	w.is(id, working, labels[Searching], "", "")
	w.dueIn(id, time.Minute)
	delete(w.arr.fail, "read")
	w.arr.orders[0].Step = Unknown
	w.later(time.Minute)
	w.is(id, working, labels[Searching], "", "")
}

func TestLooksMoreOftenWhileSomethingMoves(t *testing.T) {
	w := newWorld(t)
	id := w.ask(alice, movie())
	w.run()
	for step, wait := range map[Step]time.Duration{
		Adding: 2, Downloading: 2, Importing: 2, Searching: 15, Waiting: 15, NotOut: 15, NeedsAdmin: 15, NotFollowed: 15,
	} {
		w.arr.orders[0].Step = step
		w.later(15 * time.Minute)
		w.is(id, working, labels[step], "", "")
		w.dueIn(id, wait*time.Minute)
	}
}

// A manager that hangs costs one time limit for each call, and the rest of the
// batch waits without asking it.
func TestHangingManager(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorld(t)
		w.now = time.Now
		w.arr.hang = true
		first, second := w.ask(alice, movie()), w.ask(bob, movie())
		start := time.Now()
		w.hand(w.plugin, w.due())
		if took := time.Since(start); took != readLimit || w.arr.calls != 1 {
			t.Fatalf("%d calls took %v", w.arr.calls, took)
		}
		w.is(first, waiting, "", textWaits, "")
		w.is(second, waiting, "", textWaits, "")
	})
}

func TestLongBatchLeavesTheRest(t *testing.T) {
	w := newWorld(t)
	w.ask(alice, movie())
	w.ask(bob, movie())
	w.arr.onPlaced = func() { w.clock = w.clock.Add(startWithin + time.Second) }
	if handled := w.hand(w.plugin, w.due()); handled != 1 {
		t.Fatalf("%d events were acknowledged, want 1", handled)
	}
	w.run()
	w.count(2, 1, 0, 1)
}

// The key's rights are repaired, and the manager said no in the meantime.
func TestRetryNeverOverrulesANo(t *testing.T) {
	for name, test := range map[string]struct {
		own    bool
		method string
		kind   Kind
	}{
		"may not approve":                {false, "approve", Forbidden},
		"key rejected":                   {false, "read", BadKey},
		"key rejected, manager approves": {true, "read", BadKey},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.settings.OwnApproval = test.own
			w.plugin = w.server()
			id := w.ask(alice, movie())
			w.arr.fail[test.method] = &Problem{Kind: test.kind, Status: 403}
			w.run()
			w.later(15 * time.Minute)
			w.is(id, attention, "", "", reasonAccount)
			w.arr.orders[0].Step = Declined
			delete(w.arr.fail, test.method)
			w.press(alice, id, "retry", kindRetry)
			w.run()
			w.is(id, ended, "", "", reasonDeclined)
			w.count(1, 0, 0, 1)
		})
	}
}

func TestCancelAfterRetryTakesTheOrderBack(t *testing.T) {
	w := newWorld(t)
	w.settings.OwnApproval = true
	w.plugin = w.server()
	id := w.ask(alice, movie())
	w.run()
	w.arr.fail["read"] = &Problem{Kind: BadKey, Status: 401}
	w.later(15 * time.Minute)
	w.is(id, attention, "", "", reasonAccount)
	w.arr.fail["read"] = &Problem{Kind: Unreachable}
	w.press(alice, id, "retry", kindRetry)
	w.run()
	w.is(id, waiting, "", "", "") // the order is out, so nothing says it still has to go
	delete(w.arr.fail, "read")
	w.later(time.Minute)
	w.is(id, working, labels[Asked], "", "")
	w.press(alice, id, "cancel", kindCancel)
	w.run()
	w.is(id, ended, "", "", "")
	w.count(1, 0, 1, 0)
}

// An order that is over for good does not come back, so a retry makes another.
func TestRetryOrdersAgainWhatIsOver(t *testing.T) {
	for reason, end := range map[string]func(*arr){
		reasonGone:   func(m *arr) { m.orders = nil },
		reasonFailed: func(m *arr) { m.orders[0].Step = Failed },
		// Put back to waiting in the other version by someone in the manager.
		reasonVersion: func(m *arr) { m.orders[0].Step, m.orders[0].FourK = Asked, true },
	} {
		t.Run(reason, func(t *testing.T) {
			w := newWorld(t)
			id := w.ask(alice, movie())
			w.run()
			end(w.arr)
			w.later(15 * time.Minute)
			w.is(id, attention, "", "", reason)
			w.press(alice, id, "retry", kindRetry)
			w.run()
			w.is(id, working, labels[Searching], "", "")
			if w.arr.places != 2 {
				t.Fatalf("placed %d times, want 2", w.arr.places)
			}
		})
	}
}

// The order gets to the manager only after the cancel was handled.
func TestCancelFindsAnOrderThatLandsLate(t *testing.T) {
	t.Run("another server is still sending", func(t *testing.T) {
		w := newWorld(t)
		id := w.ask(alice, movie())
		other := w.server()
		w.arr.onEnter = func() {
			w.press(alice, id, "cancel", kindCancel)
			w.hand(other, w.due())
			w.is(id, ended, "", "", "")
			w.count(0, 0, 0, 0)
		}
		w.run()
		w.count(1, 0, 0, 1)
		w.later(24 * time.Hour)
		w.is(id, ended, "", "", "")
		w.count(1, 0, 1, 0)
	})
	t.Run("the answer was unclear", func(t *testing.T) {
		w := newWorld(t)
		w.arr.fail["place"] = &Problem{Kind: Unclear, Status: 502}
		id := w.ask(alice, movie())
		w.run()
		w.press(alice, id, "cancel", kindCancel)
		w.run()
		w.dueIn(id, claimFor)
		w.arr.orders = []*Order{{ID: "70", Step: Asked, Whole: true}}
		w.later(claimFor)
		w.count(0, 0, 1, 0)
	})
	t.Run("another request has a smaller one", func(t *testing.T) {
		w := newWorld(t)
		w.arr.fail["place"] = &Problem{Kind: Unclear, Status: 502}
		id := w.ask(alice, show(), 1, 2)
		w.run()
		delete(w.arr.fail, "place")
		w.ask(bob, show(), 1)
		w.run()
		w.press(alice, id, "cancel", kindCancel)
		w.run()
		w.arr.orders = append(w.arr.orders, &Order{ID: "71", Step: Asked, Seasons: []int32{1, 2}})
		w.later(claimFor)
		w.count(1, 1, 1, 1)
		if w.arr.orders[0].ID != "70" {
			t.Fatalf("order %s is left", w.arr.orders[0].ID)
		}
	})
	t.Run("it never lands", func(t *testing.T) {
		w := newWorld(t)
		w.arr.fail["place"] = &Problem{Kind: Unclear, Status: 502}
		id := w.ask(alice, movie())
		w.run()
		w.press(alice, id, "cancel", kindCancel)
		w.run()
		w.later(claimFor)
		if d := dataOf(w.record(id)); d.Order.Withdraw || w.record(id).GetDueAt() != nil {
			t.Fatal("it is still looked for")
		}
	})
}

// Alice's order never got to the manager. Bob's, for one season, did.
func TestNeverTakesAnotherRequestsSmallerOrder(t *testing.T) {
	for name, seasons := range map[string][]int32{"whole show": nil, "two seasons": {1, 2}} {
		for _, step := range []Step{Searching, Declined} {
			t.Run(name+", "+map[Step]string{Searching: "under way", Declined: "declined"}[step], func(t *testing.T) {
				w := newWorld(t)
				w.arr.fail["place"] = &Problem{Kind: Unclear, Status: 502}
				first := w.ask(alice, show(), seasons...)
				w.run()
				delete(w.arr.fail, "place")
				second := w.ask(bob, show(), 1)
				w.run()
				w.is(second, working, labels[Searching], "", "")
				w.arr.orders[0].Step = step
				w.later(claimFor)
				w.is(first, working, labels[Searching], "", "")
				w.count(2, 2, 0, 2)
				if !w.arr.orders[1].covers(Want{Title: show(), Seasons: seasons}) {
					t.Fatalf("the second order is %+v", w.arr.orders[1])
				}
			})
		}
	}
}

// Alice's own order became smaller, since the manager has the other season.
// Bob only joined it, so its no is also the answer to her.
func TestSmallerOrderOfItsOwnStaysDeclined(t *testing.T) {
	w := newWorld(t)
	w.settings.OwnApproval = true
	w.plugin = w.server()
	w.arr.lose = true
	w.arr.onPlaced = func() { w.arr.orders[0].Seasons = []int32{1} }
	first := w.ask(alice, show(), 1, 2)
	w.run()
	w.arr.lose = false
	second := w.ask(bob, show(), 1)
	w.run()
	w.is(second, working, labels[Asked], "", "")
	w.arr.orders[0].Step = Declined
	w.later(claimFor)
	w.is(first, ended, "", "", reasonDeclined)
	w.count(2, 0, 0, 1)
}

// Bob's send without an answer needs a person. It could have joined the order.
func TestWithdrawLooksLessAndLessOften(t *testing.T) {
	w := newWorld(t)
	w.settings.OwnApproval = true
	w.plugin = w.server()
	first := w.ask(alice, movie())
	w.run()
	w.arr.lose = true
	second := w.ask(bob, movie())
	w.run()
	w.arr.lose, w.arr.fail["find"] = false, &Problem{Kind: BadKey, Status: 401}
	w.later(claimFor)
	w.is(second, attention, "", "", reasonAccount)
	delete(w.arr.fail, "find")
	w.press(alice, first, "cancel", kindCancel)
	w.run()
	for _, wait := range []time.Duration{3, 3, 4, 8, 16, 30, 30} {
		w.dueIn(first, wait*time.Minute)
		w.clock = w.record(first).GetDueAt().AsTime()
		w.run()
	}
	w.count(2, 0, 0, 1)
	w.press(bob, second, "cancel", kindCancel)
	w.later(30 * time.Minute)
	w.count(2, 0, 1, 0)
}
