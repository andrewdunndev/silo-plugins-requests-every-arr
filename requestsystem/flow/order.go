package flow

import (
	"context"
	"slices"
	"time"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	"github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/requestsystem"
)

const (
	// claimFor is how long a record is out of the hands of other servers
	// around a call. It is longer than any Handle call.
	claimFor   = 3 * time.Minute
	fastLook   = 2 * time.Minute // while something moves
	normalLook = 15 * time.Minute
	slowLook   = 6 * time.Hour // when only the library can tell

	minBackoff = time.Minute
	maxBackoff = 30 * time.Minute

	// trustAfter is how long the manager has to say that everything is there
	// before Silo's episode list no longer has to agree.
	trustAfter = 24 * time.Hour
)

// backoff returns the wait after another failure, twice as long each time.
func backoff(tries *int, first, last time.Duration) time.Duration {
	wait := first << min(*tries, 8)
	*tries++
	return min(wait, last)
}

// backoff is 1 to 30 minutes.
func (o *order) backoff() time.Duration { return backoff(&o.Tries, minBackoff, maxBackoff) }

// place orders what a record is for. It saves the intent first, so only the
// server whose commit went through makes the call, and a lost answer is looked
// for before anything is sent again.
func (b *batch) place(ctx context.Context, record *pluginv1.RequestRecord, d data) error {
	manager, want, o := b.settings.Manager, wantOf(record, d), &d.Order
	orders, problem := call(ctx, b, record, false, func(ctx context.Context) ([]Order, error) { return manager.Find(ctx, want) })
	if problem != nil {
		return b.failed(ctx, record, d, problem)
	}
	sentBefore := !o.Sent.IsZero()
	if sentBefore {
		if orders, err := b.unclaimed(ctx, record, d, orders); err != nil {
			return err
		} else if own := o.own(orders, want); own != nil {
			return b.adopt(ctx, record, d, *own)
		}
	} else {
		*o = order{Server: manager.Server(), Tries: o.Tries}
		o.remember(orders, want)
	}
	unsent := func() {
		if !sentBefore {
			*o = order{Tries: o.Tries}
		}
	}

	o.Sent = b.now().UTC()
	detail := textSending
	if sentBefore {
		detail = textUnclear
	}
	say(record, working, "", detail, "")
	b.after(record, claimFor)
	if code, err := b.commit(ctx, request{record, d}); code != 0 {
		unsent()
		return b.hold(ctx, record, d, code)
	} else if err != nil {
		return err
	}

	placed, problem := call(ctx, b, record, true, func(ctx context.Context) (Order, error) { return manager.Place(ctx, want) })
	if problem == nil {
		return b.adopt(ctx, record, d, placed)
	}
	switch problem.Kind {
	case Unclear:
		say(record, working, "", textUnclear, "")
		b.after(record, max(o.backoff(), claimFor))
		return b.save(ctx, record, d)
	case InLibrary:
		unsent()
		o.InLibrary = true
		say(record, working, "", textHasIt, "")
		b.after(record, slowLook)
		return b.save(ctx, record, d)
	case Unreachable, Busy:
		if !sentBefore {
			say(record, waiting, "", "", "") // it did not go out
		}
	}
	unsent()
	return b.failed(ctx, record, d, problem)
}

// unclaimed leaves out the orders that another request in Silo led to, unless
// they bring everything this one wants. The rest would never be ordered.
func (b *batch) unclaimed(ctx context.Context, record *pluginv1.RequestRecord, d data, orders []Order) ([]Order, error) {
	records, err := b.sameTitle(ctx, record.GetTitle())
	if err != nil {
		return nil, err
	}
	want := wantOf(record, d)
	for _, one := range records {
		other := dataOf(one)
		if one.GetId() == record.GetId() || other.Order.Server != d.Order.Server {
			continue
		}
		orders = slices.DeleteFunc(orders, func(found Order) bool { return !found.covers(want) && other.Order.claimed(found.ID) })
	}
	return orders, nil
}

// adopt takes an order for the record's own.
func (b *batch) adopt(ctx context.Context, record *pluginv1.RequestRecord, d data, found Order) error {
	d.Order.ID, d.Order.Tries = found.ID, 0 // also of another version, so that a cancel takes it back
	if found.FourK != d.FourK {
		return b.stop(ctx, record, d, reasonVersion)
	}
	say(record, working, labels[found.Step], "", "")
	if found.Step == Asked && !b.settings.OwnApproval {
		say(record, working, "", textSending, "") // it waits for no person
		b.after(record, 0)                        // approving it is the next step
		return b.save(ctx, record, d)
	}
	return b.show(ctx, record, d, found)
}

// follow looks how far the manager is with an order.
func (b *batch) follow(ctx context.Context, record *pluginv1.RequestRecord, d data) error {
	read := func(ctx context.Context) (Order, error) { return b.settings.Manager.Read(ctx, d.Order.ID) }
	found, problem := call(ctx, b, record, false, read)
	if problem != nil {
		return b.failed(ctx, record, d, problem)
	}
	if found.Step != Asked || b.settings.OwnApproval {
		return b.show(ctx, record, d, found)
	}
	// Approving would also overrule a no that was given meanwhile. So claim
	// the record, and read the order again right before.
	b.after(record, claimFor)
	if code, err := b.commit(ctx, request{record, d}); code != 0 {
		return b.hold(ctx, record, d, code)
	} else if err != nil {
		return err
	}
	if found, problem = call(ctx, b, record, false, read); problem != nil {
		return b.failed(ctx, record, d, problem)
	}
	if found.Step == Asked {
		if found.FourK != d.FourK {
			return b.stop(ctx, record, d, reasonVersion)
		}
		approved, err := b.approvedHere(ctx, record, found)
		if err != nil {
			return err
		}
		if approved {
			answer, problem := call(ctx, b, record, true, func(ctx context.Context) (Order, error) { return b.settings.Manager.Approve(ctx, d.Order.ID) })
			if problem != nil && (problem.Kind == Rejected || problem.Kind == Gone) {
				// Either somebody else decided first, or it can't be approved.
				// HolyArrs also says Gone when it does not find the title.
				if answer, problem = call(ctx, b, record, false, read); problem == nil && answer.Step == Asked {
					return b.stop(ctx, record, d, reasonRejected)
				}
			}
			if problem != nil {
				return b.failed(ctx, record, d, problem)
			}
			found = answer
		}
	}
	return b.show(ctx, record, d, found)
}

// approvedHere reports whether everything in an order was approved in Silo.
// The manager merges what waits there for one show, and approves all of it.
func (b *batch) approvedHere(ctx context.Context, record *pluginv1.RequestRecord, found Order) (bool, error) {
	records, err := b.sameTitle(ctx, record.GetTitle())
	if err != nil {
		return false, err
	}
	whole, seasons := false, []int32{}
	for _, one := range records {
		if !requestsystem.OpenPhase(one.GetPhase()) || one.GetApproval() == pending || dataOf(one).FourK != found.FourK {
			continue
		}
		whole = whole || len(one.GetSeasons()) == 0
		seasons = append(seasons, one.GetSeasons()...)
	}
	if found.Whole {
		return whole, nil
	}
	return len(found.Seasons) > 0 && !slices.ContainsFunc(found.Seasons, func(n int32) bool {
		return !(whole && n > 0) && !slices.Contains(seasons, n) // the whole show has no specials
	}), nil
}

// show makes a record say how far its order is.
func (b *batch) show(ctx context.Context, record *pluginv1.RequestRecord, d data, found Order) error {
	d.Order.Tries = 0
	b.after(record, normalLook)
	switch found.Step {
	case Declined:
		say(record, ended, "", "", reasonDeclined)
		b.after(record, 0) // others may have waited for this one only
	case Failed:
		return b.stop(ctx, record, d, reasonFailed)
	case Available:
		if !found.AvailableAt.IsZero() && b.now().Sub(found.AvailableAt) >= trustAfter {
			if arrived, err := b.arrive(ctx, record, d, someOfEach); err != nil || arrived {
				return err
			}
		}
		say(record, working, "", textReady, "")
	case Adding, Downloading, Importing:
		say(record, working, labels[found.Step], "", "")
		b.after(record, fastLook)
	case Unknown: // the last known state stays
		record.Phase = working
	default:
		say(record, working, labels[found.Step], "", "")
	}
	return b.save(ctx, record, d)
}

// failed saves what a failed call means for an open record.
func (b *batch) failed(ctx context.Context, record *pluginv1.RequestRecord, d data, problem *Problem) error {
	switch problem.Kind {
	case Unreachable, Busy, Unclear:
		if record.GetPhase() == waiting && d.Order.Sent.IsZero() {
			say(record, waiting, "", textWaits, "")
		} else if d.Order.ID != "" && record.GetDetail() == textSending {
			say(record, working, labels[Asked], "", "") // Silo's approval has to wait
		}
		b.after(record, d.Order.backoff())
		return b.save(ctx, record, d)
	case Forbidden, BadKey:
		return b.stop(ctx, record, d, reasonAccount)
	case Gone:
		if d.Order.ID != "" {
			return b.stop(ctx, record, d, reasonGone)
		}
	}
	return b.stop(ctx, record, d, reasonRejected)
}

// withdraw takes back the order of a request that is over, if it still waits
// for approval and nobody else needs it.
func (b *batch) withdraw(ctx context.Context, record *pluginv1.RequestRecord, d data) error {
	manager, o := b.settings.Manager, &d.Order
	finish := func() error {
		o.Withdraw = false
		b.after(record, 0) // others may have waited for this one only
		return b.save(ctx, record, d)
	}
	later := func(wait time.Duration) error {
		b.after(record, wait)
		return b.save(ctx, record, d)
	}
	again := func(problem *Problem) error {
		switch problem.Kind {
		case Unreachable, Busy, Unclear, BadKey:
			return later(o.backoff())
		}
		return finish()
	}
	if o.Server != manager.Server() {
		return finish()
	}
	b.after(record, claimFor)
	if err := b.save(ctx, record, d); err != nil {
		return err
	}
	if o.ID == "" {
		want := wantOf(record, d)
		orders, problem := call(ctx, b, record, false, func(ctx context.Context) ([]Order, error) { return manager.Find(ctx, want) })
		if problem != nil {
			return again(problem)
		}
		if orders, err := b.unclaimed(ctx, record, d, orders); err != nil {
			return err
		} else if own := o.own(orders, want); own != nil {
			o.ID = own.ID
		} else if b.now().Sub(o.Sent) < claimFor {
			return later(claimFor) // the send may still be on its way
		} else {
			return finish()
		}
	}
	may, unsure, err := b.mayWithdraw(ctx, record, o)
	switch {
	case err != nil:
		return err
	case unsure:
		return later(max(o.backoff(), claimFor))
	case !may:
		return finish()
	}
	found, problem := call(ctx, b, record, false, func(ctx context.Context) (Order, error) { return manager.Read(ctx, o.ID) })
	if problem != nil {
		return again(problem)
	}
	if found.Step != Asked {
		return finish()
	}
	if _, problem := call(ctx, b, record, true, func(ctx context.Context) (struct{}, error) { return struct{}{}, manager.Withdraw(ctx, o.ID) }); problem != nil {
		return again(problem)
	}
	return finish()
}

// mayWithdraw reports whether an order came from Silo and no open request
// needs it. unsure says that another send may still end up in it.
func (b *batch) mayWithdraw(ctx context.Context, record *pluginv1.RequestRecord, o *order) (may, unsure bool, err error) {
	records, err := b.sameTitle(ctx, record.GetTitle())
	if err != nil {
		return false, false, err
	}
	may = !slices.Contains(o.Known, o.ID) // else it was there before this request
	for _, one := range records {
		other := dataOf(one).Order
		if one.GetId() == record.GetId() || other.Server != o.Server { // of any version: the order may be of the other one
			continue
		}
		if requestsystem.OpenPhase(one.GetPhase()) {
			if other.ID == o.ID {
				return false, false, nil
			}
			if other.ID == "" && !other.Sent.IsZero() {
				return false, true, nil
			}
		}
		may = may || other.claimed(o.ID)
	}
	return may, false, nil
}
