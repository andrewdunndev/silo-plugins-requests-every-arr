package flow

import (
	"encoding/json"
	"slices"
	"time"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	"github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/requestsystem"
)

const (
	waiting   = pluginv1.RequestPhase_REQUEST_PHASE_WAITING
	working   = pluginv1.RequestPhase_REQUEST_PHASE_WORKING
	attention = pluginv1.RequestPhase_REQUEST_PHASE_ATTENTION
	done      = pluginv1.RequestPhase_REQUEST_PHASE_DONE
	ended     = pluginv1.RequestPhase_REQUEST_PHASE_ENDED
	removed   = pluginv1.RequestPhase_REQUEST_PHASE_REMOVED

	pending = pluginv1.RequestApproval_REQUEST_APPROVAL_PENDING
)

// data is a record's private data.
type data struct {
	FourK bool  `json:"fourk,omitempty"`
	Order order `json:"order,omitzero"`
	// DoneAt is when the requester was done with the title, zero before that.
	// Covers are the seasons of a whole show that had a file then.
	DoneAt time.Time `json:"done_at,omitzero"`
	Covers []int32   `json:"covers,omitempty"`
	Signal *signal   `json:"signal,omitempty"`
}

// order is what the plugin did about a record at the manager. Sent is saved
// before the call that places the order, so an order without an ID may exist.
type order struct {
	Server string `json:"server,omitempty"`
	// Known are the orders for the title before the first send. The send could
	// still end up in those also listed in Joinable.
	Known    []string  `json:"known,omitempty"`
	Joinable []string  `json:"joinable,omitempty"`
	Sent     time.Time `json:"sent,omitzero"`
	ID       string    `json:"id,omitempty"`
	Tries    int       `json:"tries,omitempty"`
	// InLibrary: the manager has the title and made no order.
	InLibrary bool `json:"in_library,omitempty"`
	// Withdraw: the request is over and the order still has to be taken back.
	Withdraw bool `json:"withdraw,omitempty"`
}

// request is a record with its private data, read or about to be written.
type request struct {
	record *pluginv1.RequestRecord
	d      data
}

func dataOf(record *pluginv1.RequestRecord) (out data) {
	_ = json.Unmarshal(record.GetData(), &out) // draw wrote it, and the host keeps it as it was or fails
	return out
}

func wantOf(record *pluginv1.RequestRecord, d data) Want {
	return Want{Title: record.GetTitle(), Seasons: record.GetSeasons(), FourK: d.FourK}
}

// draw writes the private data into a record, and the buttons that go with its
// phase. A client has its own words for all but the one of a finished request.
func draw(record *pluginv1.RequestRecord, d data) {
	record.Data, _ = json.Marshal(d) // nothing in it can fail
	record.Actions = nil
	if button := doneButton(d); record.GetPhase() == done && button != nil {
		record.Actions = append(record.Actions, button)
	}
	if !requestsystem.OpenPhase(record.GetPhase()) {
		return
	}
	if record.GetApproval() == pending {
		record.Actions = append(record.Actions,
			&pluginv1.RequestAction{Id: "approve", Kind: pluginv1.RequestActionKind_REQUEST_ACTION_KIND_APPROVE, Style: "primary"},
			&pluginv1.RequestAction{Id: "decline", Kind: pluginv1.RequestActionKind_REQUEST_ACTION_KIND_DECLINE, Style: "danger"})
	}
	if record.GetPhase() == attention {
		record.Actions = append(record.Actions, &pluginv1.RequestAction{Id: "retry", Kind: pluginv1.RequestActionKind_REQUEST_ACTION_KIND_RETRY, Style: "primary"})
	}
	confirm := confirmCancel
	if !d.Order.Sent.IsZero() {
		confirm = confirmOrdered
	}
	record.Actions = append(record.Actions, &pluginv1.RequestAction{
		Id: "cancel", Kind: pluginv1.RequestActionKind_REQUEST_ACTION_KIND_CANCEL, Style: "danger", ConfirmText: confirm,
	})
}

// say sets the phase of a record and what it says: label, detail, reason.
func say(record *pluginv1.RequestRecord, phase pluginv1.RequestPhase, label, detail, reason string) {
	record.Phase, record.Label, record.Detail, record.Reason = phase, label, detail, reason
}

// covers reports whether an order brings everything that is wanted.
func (o Order) covers(w Want) bool {
	return o.Whole || len(w.Seasons) > 0 && within(w.Seasons, o.Seasons)
}

// narrows reports whether an order is for some of the seasons that are wanted.
// A manager that already has the others makes such an order.
func (o Order) narrows(w Want) bool {
	return !o.Whole && len(o.Seasons) > 0 && (len(w.Seasons) == 0 || within(o.Seasons, w.Seasons))
}

func within(part, all []int32) bool {
	return !slices.ContainsFunc(part, func(n int32) bool { return !slices.Contains(all, n) })
}

// remember notes the orders that exist before the first send. A send can join
// one that waits for approval, or an open one that covers everything.
func (o *order) remember(orders []Order, w Want) {
	for _, one := range orders {
		o.Known = append(o.Known, one.ID)
		if one.Step == Asked || one.Step.open() && one.covers(w) {
			o.Joinable = append(o.Joinable, one.ID)
		}
	}
}

// claimed reports whether another request for the title led to an order: it has
// the order, and the order was not there before it asked.
func (o *order) claimed(id string) bool {
	return o.ID == id && !slices.Contains(o.Known, id)
}

// own finds the order a send without an answer ended up in, nil if there is
// none. An open one is taken first. One that is over counts only if the send
// could have led to it: a request that was turned down is not made again.
func (o *order) own(orders []Order, w Want) *Order {
	fresh := func(one Order) bool { return !slices.Contains(o.Known, one.ID) }
	for _, fits := range []func(Order) bool{
		func(one Order) bool { return one.covers(w) && one.Step.open() },
		func(one Order) bool { return one.covers(w) && (fresh(one) || slices.Contains(o.Joinable, one.ID)) },
		func(one Order) bool { return one.narrows(w) && fresh(one) },
	} {
		if at := slices.IndexFunc(orders, func(one Order) bool { return one.FourK == w.FourK && fits(one) }); at >= 0 {
			return &orders[at]
		}
	}
	return nil
}
