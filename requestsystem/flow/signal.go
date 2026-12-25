package flow

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log"
	"slices"
	"strings"
	"time"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	"github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/requestsystem"
)

// Signal says that everyone who requested a title is done with it. It names
// none of them.
type Signal struct {
	// ID is the same each time a signal is sent again. An answer can get lost,
	// so the receiver has to merge by it.
	ID    string
	Title *pluginv1.RequestTitle
	// Whole: somebody requested the movie or the whole show. For a show,
	// Seasons still has what the signal is about.
	Whole      bool
	Seasons    []int32
	Requesters int
	Orders     []string // the manager's IDs
}

// Sender takes signals to the manager. No error ends a signal: it is sent
// again until one call works.
type Sender interface {
	Send(ctx context.Context, signal Signal) error
}

const (
	stateSending = "sending" // a call is under way, or nobody knows how it went
	stateHeld    = "held"    // no call is under way, so a press can be taken back
	stateSent    = "sent"

	undoFor     = 10 * time.Minute // a press can be taken back before a signal goes out
	recheck     = 6 * time.Hour    // while a press is kept
	firstResend = 2 * time.Minute
	lastResend  = 6 * time.Hour
)

// signal is kept on every record it is about. It is saved before the call, so
// a plugin that stops in between sends the same one again.
type signal struct {
	ID    string `json:"id"`
	State string `json:"state"`
	Tries int    `json:"tries,omitempty"`
}

// recount looks whether everyone who requested a title is done with it, and
// then sends the signal. due is the record that made it look: one that was
// pressed, or one that is over and may have been the last to wait for.
func (b *batch) recount(ctx context.Context, due *pluginv1.RequestRecord) error {
	records, err := b.sameTitle(ctx, due.GetTitle())
	if err != nil {
		return err
	}
	facts, err := b.library(ctx, due.GetTitle())
	if err != nil {
		return err
	}
	everyone := facts.GetPresent()
	var all []request
	for _, record := range records {
		if record.GetPhase() == ended || record.GetPhase() == removed {
			continue
		}
		if record.GetId() == due.GetId() && record.GetRevision() != due.GetRevision() {
			return errChanged // another server may be sending right now
		}
		d := dataOf(record)
		switch {
		case record.GetPhase() != done || d.DoneAt.IsZero():
			everyone = false
		case d.outgrown(record, facts):
			if record.GetId() == due.GetId() {
				return b.giveBack(ctx, record, d)
			}
			everyone = false
		default:
			all = append(all, request{record, d})
			everyone = everyone && (d.Signal != nil || b.undoLeft(d) <= 0)
		}
	}
	at := slices.IndexFunc(all, func(one request) bool { return one.record.GetId() == due.GetId() })
	text := pressedText(b.settings)
	if everyone && len(all) > requestsystem.MaxCommitWrites {
		log.Printf("requests: request %s: everyone is done with its title, but it has %d requests, too many for one signal", due.GetId(), len(all))
		everyone, text = false, textPressed
	}
	if everyone && len(all) > 0 && b.settings.Sender != nil {
		return b.tell(ctx, all, at >= 0)
	}
	if at < 0 {
		return nil
	}
	return b.lookAgain(ctx, all[at], text)
}

func (b *batch) undoLeft(d data) time.Duration { return d.DoneAt.Add(undoFor).Sub(b.now()) }

// lookAgain keeps a press until the next look at its title. A signal that did
// not get through waits too: with a new request it is not true for now. The
// record was due, which it is only after the time for a call.
func (b *batch) lookAgain(ctx context.Context, one request, text string) error {
	say(one.record, done, "", text, "")
	if one.d.Signal != nil {
		one.d.Signal.State, one.d.Signal.Tries = stateHeld, 0
	}
	wait := recheck
	if left := b.undoLeft(one.d); one.d.Signal == nil && left > 0 {
		// The clock that handed this over is ahead of this one. The same time
		// again would not count as a new one, so it has to be another.
		wait = left + time.Minute
	}
	b.after(one.record, wait)
	return b.save(ctx, one.record, one.d)
}

// tell sends the signal for the requests of a title, which are all pressed.
// member says that one of them was due, and not another one that is over.
func (b *batch) tell(ctx context.Context, all []request, member bool) error {
	current := all[0].d.Signal
	if slices.ContainsFunc(all, func(one request) bool {
		return one.d.Signal == nil || current == nil || one.d.Signal.ID != current.ID
	}) {
		current = &signal{ID: signalID(all)} // somebody was done since the last one
	} else if current.State == stateSent || !member && (current.State == stateSending || current.Tries > 0) {
		// It is out, or a call is under way, or the last one failed (Tries > 0)
		// and has set when it goes out again.
		return nil
	}
	message := b.message(all, current.ID)
	for i := range all {
		all[i].d.Signal = &signal{ID: current.ID, State: stateSending, Tries: current.Tries}
		say(all[i].record, done, "", textUntold, "")
		b.after(all[i].record, claimFor)
	}
	// Only the server whose commit went through makes the call.
	if _, err := b.commit(ctx, all...); err != nil {
		return err
	}
	_, problem := call(ctx, b, all[0].record, true, func(ctx context.Context) (struct{}, error) {
		return struct{}{}, b.settings.Sender.Send(ctx, message)
	})
	for range 3 {
		if err := b.told(ctx, message, problem); !errors.Is(err, errChanged) {
			return err
		}
	}
	return errChanged // the same signal goes out again
}

// told saves how the call for a signal went, on the records as they are now.
func (b *batch) told(ctx context.Context, message Signal, problem *Problem) error {
	records, err := b.sameTitle(ctx, message.Title)
	if err != nil {
		return err
	}
	var all []request
	for _, record := range records {
		d := dataOf(record)
		if record.GetPhase() != done || d.Signal == nil || d.Signal.ID != message.ID {
			continue
		}
		if problem == nil {
			d.Signal.State = stateSent
			say(record, done, "", textSent, "")
			record.DueAt = nil
		} else {
			if problem.Kind == Unreachable || problem.Kind == Busy {
				d.Signal.State = stateHeld // it did not go out
			}
			b.after(record, backoff(&d.Signal.Tries, firstResend, lastResend))
		}
		all = append(all, request{record, d})
	}
	if len(all) == 0 {
		return nil // the files are gone, or a new season is there
	}
	_, err = b.commit(ctx, all...)
	return err
}

// message puts together what a signal says.
func (b *batch) message(all []request, id string) Signal {
	out := Signal{ID: id, Title: all[0].record.GetTitle()}
	people := map[[2]string]bool{}
	for _, one := range all {
		people[[2]string{one.record.GetAccountId(), one.record.GetProfileId()}] = true
		out.Whole = out.Whole || len(one.record.GetSeasons()) == 0
		out.Seasons = append(append(out.Seasons, one.record.GetSeasons()...), one.d.Covers...)
		if o := one.d.Order; o.ID != "" && o.Server == b.settings.Manager.Server() {
			out.Orders = append(out.Orders, o.ID)
		}
	}
	out.Requesters = len(people)
	slices.Sort(out.Seasons)
	out.Seasons = slices.Compact(out.Seasons)
	slices.Sort(out.Orders)
	out.Orders = slices.Compact(out.Orders)
	return out
}

// signalID names a set of presses. A signal that is sent again keeps its ID,
// also if one of them has dropped out since.
func signalID(all []request) string {
	parts := make([]string, len(all))
	for i, one := range all {
		parts[i] = one.record.GetId() + " " + one.d.DoneAt.Format(time.RFC3339Nano)
	}
	slices.Sort(parts)
	sum := sha256.Sum256([]byte(strings.Join(parts, "\n")))
	return hex.EncodeToString(sum[:16])
}
