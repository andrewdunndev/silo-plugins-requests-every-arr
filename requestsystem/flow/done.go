package flow

import (
	"context"
	"slices"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	"github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/requestsystem"
)

const (
	actionDone = "done"
	actionUndo = "undo"

	kindOther = pluginv1.RequestActionKind_REQUEST_ACTION_KIND_OTHER
)

// doneButton is the button of a request that arrived, nil once its signal went
// out or may have. The two have different IDs, so that a press on an old one is noticed.
func doneButton(d data) *pluginv1.RequestAction {
	id, label := actionDone, labelDone
	switch {
	case d.Signal != nil && d.Signal.State != stateHeld:
		return nil
	case !d.DoneAt.IsZero():
		id, label = actionUndo, labelUndo
	}
	// It has to name a permission. Everyone who may ask for titles has this one.
	return &pluginv1.RequestAction{Id: id, Kind: kindOther, Label: label, Permission: requestsystem.PermissionRequest}
}

// press saves that a person is done with a title, or not done after all, on
// all of their requests for it that arrived. Who else asked is only looked at
// in recount, after this is saved, so that two presses at once both count.
func (s *Server) press(ctx context.Context, req *pluginv1.RequestActionRequest, on *pluginv1.RequestRecord) (*pluginv1.RequestActionResponse, error) {
	settings := s.settings.Load()
	records, err := s.sameTitle(ctx, on.GetTitle())
	if err != nil {
		return nil, err
	}
	facts, err := s.library(ctx, on.GetTitle())
	if err != nil {
		return nil, err
	}
	var writes []*pluginv1.RequestRecordWrite
	for _, record := range records {
		if record.GetPhase() != done || !samePerson(record, on.GetAccountId(), on.GetProfileId()) {
			continue
		}
		d := dataOf(record)
		if button := doneButton(d); button == nil || button.GetId() != req.GetActionId() {
			continue
		}
		d.unpress()
		say(record, done, "", "", "")
		record.DueAt = nil
		if req.GetActionId() == actionDone {
			now := s.now()
			d.DoneAt = now.UTC().Truncate(time.Microsecond)
			if len(record.GetSeasons()) == 0 {
				d.Covers = seasonsWithFiles(facts, d.FourK)
			}
			record.Detail = pressedText(settings)
			record.DueAt = timestamppb.New(now.Add(undoFor))
		}
		draw(record, d)
		write := &pluginv1.RequestRecordWrite{Write: &pluginv1.RequestRecordWrite_Update{Update: record}}
		if record.GetId() == on.GetId() {
			writes = slices.Insert(writes, 0, write) // it must not fall to the limit below
		} else {
			writes = append(writes, write)
		}
	}
	if len(writes) == 0 || writes[0].GetUpdate().GetId() != on.GetId() {
		return staleAnswer(on.GetId()), nil
	}
	return s.answer(ctx, req, writes[:min(len(writes), requestsystem.MaxCommitWrites)]...)
}

func samePerson(record *pluginv1.RequestRecord, accountID, profileID string) bool {
	return record.GetAccountId() == accountID && record.GetProfileId() == profileID
}

func pressedText(settings *Settings) string {
	if settings.Sender == nil {
		return textPressed
	}
	return textPressed + " " + textWillTell
}

// unpress takes a press back, with all that followed from it.
func (d *data) unpress() { d.DoneAt, d.Covers, d.Signal = time.Time{}, nil, nil }

// outgrown reports whether a whole show got a season after its requester was
// done with it. A press speaks only for what was there. New episodes of a
// season that was there do not count, or a weekly show would never settle.
func (d data) outgrown(record *pluginv1.RequestRecord, facts *pluginv1.LibraryTitleFacts) bool {
	return !d.DoneAt.IsZero() && len(record.GetSeasons()) == 0 && !within(seasonsWithFiles(facts, d.FourK), d.Covers)
}

// seasonsWithFiles returns the regular seasons that have a file.
func seasonsWithFiles(facts *pluginv1.LibraryTitleFacts, fourK bool) (out []int32) {
	for _, season := range facts.GetSeasons() {
		if season.GetNumber() > 0 && seasonHas(season, fourK) {
			out = append(out, season.GetNumber())
		}
	}
	slices.Sort(out)
	return out
}

// giveBack offers the button again, because a new season arrived.
func (b *batch) giveBack(ctx context.Context, record *pluginv1.RequestRecord, d data) error {
	d.unpress()
	say(record, done, "", "", "")
	record.DueAt = nil
	return b.save(ctx, record, d)
}
