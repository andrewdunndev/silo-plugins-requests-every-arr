package flow

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	"github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/requestsystem"
)

const (
	// startWithin is how long one Handle call starts new work. The host ends
	// the call after two minutes and hands over again what is left.
	startWithin = 90 * time.Second

	readLimit  = 10 * time.Second // of one call to the manager
	writeLimit = 20 * time.Second
)

// errChanged means someone else wrote a record since it was read.
var errChanged = errors.New("a request changed meanwhile")

// batch is the work of one Handle call.
type batch struct {
	*Server
	settings *Settings
	down     bool // the manager did not answer: ask no more in this call
}

// Handle takes what changed in the library and the records that are due. An
// event it leaves out of its answer comes again.
func (s *Server) Handle(ctx context.Context, req *pluginv1.HandleRequestEventsRequest) (*pluginv1.HandleRequestEventsResponse, error) {
	b := &batch{Server: s, settings: s.settings.Load()}
	out := &pluginv1.HandleRequestEventsResponse{}
	start := s.now()
	var failed error
	for _, event := range req.GetEvents() {
		if s.now().Sub(start) > startWithin {
			break
		}
		var err error
		switch e := event.GetEvent().(type) {
		case *pluginv1.RequestEvent_RecordDue:
			err = b.recordDue(ctx, e.RecordDue)
		case *pluginv1.RequestEvent_LibraryChanged:
			err = b.libraryChanged(ctx, e.LibraryChanged)
		default:
			// Nothing to do: the host deletes the records of a person who is
			// gone, and a request outlives its place on a watchlist.
		}
		if err != nil {
			log.Printf("requests: an event failed and will come again: %v", err)
			failed = errors.Join(failed, err)
			continue
		}
		out.HandledIds = append(out.HandledIds, event.GetId())
	}
	if len(out.GetHandledIds()) == 0 && failed != nil {
		return nil, failed
	}
	return out, nil
}

// recordDue does the next step for one record, on the record as it is now.
func (b *batch) recordDue(ctx context.Context, due *pluginv1.RequestRecordRef) error {
	if b.settings.Manager == nil {
		return errors.New("the library manager is not set up")
	}
	for range 3 {
		records, err := b.host().GetRecords(ctx, []string{due.GetId()})
		if err != nil || len(records) == 0 {
			return err
		}
		record := records[0]
		if record.GetRevision() != due.GetRevision() && (record.GetDueAt() == nil || record.GetDueAt().AsTime().After(b.now())) {
			return nil // another server took this step
		}
		if err := b.step(ctx, record); !errors.Is(err, errChanged) {
			return err
		}
	}
	return errChanged
}

func (b *batch) step(ctx context.Context, record *pluginv1.RequestRecord) error {
	d := dataOf(record)
	switch {
	case requestsystem.OpenPhase(record.GetPhase()):
	case d.Order.Withdraw:
		return b.withdraw(ctx, record, d)
	case record.GetPhase() == done && (d.DoneAt.IsZero() || d.Signal != nil && d.Signal.State == stateSent):
		return nil
	default:
		return b.recount(ctx, record)
	}
	if arrived, err := b.arrive(ctx, record, d, complete); err != nil || arrived {
		return err
	}
	o := &d.Order
	switch {
	case record.GetApproval() == pending:
		record.Detail, record.DueAt = "", nil
		return b.save(ctx, record, d) // with the buttons to decide
	case record.GetPhase() == attention:
		return nil
	case o.Server != "" && o.Server != b.settings.Manager.Server():
		return b.stop(ctx, record, d, reasonServer)
	case o.InLibrary: // no order to follow or server to compare: only the library ends it
		b.after(record, slowLook)
		return b.save(ctx, record, d)
	case o.ID == "":
		return b.place(ctx, record, d)
	}
	return b.follow(ctx, record, d)
}

// today is the date episodes are compared with.
func (s *Server) today() string { return s.now().UTC().Format(time.DateOnly) }

func (b *batch) after(record *pluginv1.RequestRecord, wait time.Duration) {
	record.DueAt = timestamppb.New(b.now().Add(wait))
}

// commit writes records, all or none, and takes over what the host decides
// about them. A code comes with the error if the host does not let one go on.
func (b *batch) commit(ctx context.Context, all ...request) (pluginv1.RequestCommitProblemCode, error) {
	writes := make([]*pluginv1.RequestRecordWrite, len(all))
	for i, one := range all {
		draw(one.record, one.d)
		writes[i] = &pluginv1.RequestRecordWrite{Write: &pluginv1.RequestRecordWrite_Update{Update: one.record}}
	}
	records, problem, err := b.host().Commit(ctx, writes, "")
	switch {
	case err != nil:
		return 0, err
	case problem.GetCode() == codeStale:
		return 0, errChanged
	case problem.GetCode() == codeApproval, problem.GetCode() == codePermission:
		return problem.GetCode(), fmt.Errorf("nothing was saved: %v", problem.GetCode())
	case problem != nil:
		return 0, fmt.Errorf("nothing was saved: %v", problem.GetCode())
	}
	for i, saved := range records {
		all[i].record.Revision, all[i].record.Approval = saved.GetRevision(), saved.GetApproval()
	}
	return 0, nil
}

// save is commit for a record that waits when it may not go on.
func (b *batch) save(ctx context.Context, record *pluginv1.RequestRecord, d data) error {
	code, err := b.commit(ctx, request{record, d})
	if code != 0 {
		return b.hold(ctx, record, d, code)
	}
	return err
}

// hold keeps a record waiting that the host does not let go on. The host only
// puts it on the approvers' list with a write, so this one is needed. The next
// look then adds the buttons to decide.
func (b *batch) hold(ctx context.Context, record *pluginv1.RequestRecord, d data, code pluginv1.RequestCommitProblemCode) error {
	say(record, waiting, "", "", "")
	b.after(record, 0)
	if code == codePermission {
		record.Detail = textNotAllowed
		b.after(record, maxBackoff)
	}
	_, err := b.commit(ctx, request{record, d}) // a request may always wait
	return err
}

// stop asks a person to step in.
func (b *batch) stop(ctx context.Context, record *pluginv1.RequestRecord, d data, reason string) error {
	say(record, attention, "", "", reason)
	record.DueAt = nil
	return b.save(ctx, record, d)
}

// sameTitle returns every request for a title, whoever made it. The host
// matches on any shared ID, so the TMDB ID is checked again.
func (s *Server) sameTitle(ctx context.Context, title *pluginv1.RequestTitle) ([]*pluginv1.RequestRecord, error) {
	records, err := s.host().FindRecordsByTitle(ctx, title, false)
	return slices.DeleteFunc(records, func(record *pluginv1.RequestRecord) bool {
		return record.GetTitle().GetMediaType() != title.GetMediaType() || record.GetTitle().GetExternalIds()["tmdb"] != title.GetExternalIds()["tmdb"]
	}), err
}

// library returns what the whole server has of a title.
func (s *Server) library(ctx context.Context, title *pluginv1.RequestTitle) (*pluginv1.LibraryTitleFacts, error) {
	facts, err := s.host().LibraryFacts(ctx, []*pluginv1.RequestTitle{title})
	if err != nil {
		return nil, err
	}
	return facts[0], nil
}

// call asks the manager something, with a time limit. Once it did not answer,
// the rest of the batch is told so without asking.
func call[T any](ctx context.Context, b *batch, record *pluginv1.RequestRecord, write bool, ask func(context.Context) (T, error)) (T, *Problem) {
	var none T
	if b.down {
		return none, &Problem{Kind: Unreachable}
	}
	limit := readLimit
	if write {
		limit = writeLimit
	}
	limited, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	out, err := ask(limited)
	if err == nil {
		return out, nil
	}
	problem, ok := errors.AsType[*Problem](err)
	if !ok { // nothing is known, so nothing is promised, and its text stays here
		problem = &Problem{Kind: Unreachable}
		if write {
			problem.Kind = Unclear
		}
	}
	b.down = problem.Kind == Unreachable || limited.Err() != nil
	log.Printf("requests: request %s: %v", record.GetId(), problem)
	return none, problem
}
