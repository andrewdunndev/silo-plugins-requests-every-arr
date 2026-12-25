package flow

import (
	"context"
	"errors"
	"slices"

	"google.golang.org/protobuf/types/known/timestamppb"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	"github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/requestsystem"
)

const (
	codeStale      = pluginv1.RequestCommitProblemCode_REQUEST_COMMIT_PROBLEM_CODE_STALE
	codeDuplicate  = pluginv1.RequestCommitProblemCode_REQUEST_COMMIT_PROBLEM_CODE_DUPLICATE
	codePermission = pluginv1.RequestCommitProblemCode_REQUEST_COMMIT_PROBLEM_CODE_PERMISSION
	codeLimit      = pluginv1.RequestCommitProblemCode_REQUEST_COMMIT_PROBLEM_CODE_LIMIT
	codeApproval   = pluginv1.RequestCommitProblemCode_REQUEST_COMMIT_PROBLEM_CODE_APPROVAL
)

// Act saves what a person decided. The manager is only called from Handle.
func (s *Server) Act(ctx context.Context, req *pluginv1.RequestActionRequest) (*pluginv1.RequestActionResponse, error) {
	if req.GetKind() == pluginv1.RequestActionKind_REQUEST_ACTION_KIND_CREATE {
		return s.create(ctx, req)
	}
	records, err := s.host().GetRecords(ctx, []string{req.GetRecordId()})
	if err != nil {
		return nil, err
	}
	// Revisions are not compared, since every look at an order raises them.
	// What counts is that the record still offers the action.
	if len(records) == 0 || !slices.ContainsFunc(records[0].GetActions(), func(offered *pluginv1.RequestAction) bool {
		return offered.GetId() == req.GetActionId() && offered.GetKind() == req.GetKind()
	}) {
		return staleAnswer(req.GetRecordId()), nil
	}
	record := records[0]
	d := dataOf(record)
	if req.GetKind() == kindOther && !samePerson(record, req.GetViewer().GetAccountId(), req.GetViewer().GetProfileId()) {
		return refused("not_requester", refusedOther), nil // the host also shows it to the household and to approvers
	}
	if req.GetPreview() { // no action on a record needs input
		return formAnswer(&pluginv1.RequestForm{Title: formChange}), nil
	}
	if req.GetKind() == kindOther {
		return s.press(ctx, req, record)
	}
	record.DueAt = timestamppb.New(s.now())
	switch req.GetKind() {
	case pluginv1.RequestActionKind_REQUEST_ACTION_KIND_APPROVE:
		// The host grants it with this commit, because of the token.
		record.Approval = pluginv1.RequestApproval_REQUEST_APPROVAL_GRANTED
	case pluginv1.RequestActionKind_REQUEST_ACTION_KIND_DECLINE, pluginv1.RequestActionKind_REQUEST_ACTION_KIND_CANCEL:
		say(record, ended, "", "", "") // and due, since it may be the last one that others waited for
		d.Order.Withdraw = !d.Order.Sent.IsZero()
	case pluginv1.RequestActionKind_REQUEST_ACTION_KIND_RETRY:
		// An order that may still stand is looked at before anything is sent
		// again. The manager could have turned it down meanwhile, and a new
		// one would overrule that.
		over := slices.Contains([]string{reasonGone, reasonFailed, reasonVersion}, record.GetReason())
		if manager := s.settings.Load().Manager; over || manager != nil && d.Order.Server != manager.Server() {
			d.Order = order{}
		}
		say(record, waiting, "", "", "")
		d.Order.Tries = 0
	}
	draw(record, d)
	return s.answer(ctx, req, &pluginv1.RequestRecordWrite{Write: &pluginv1.RequestRecordWrite_Update{Update: record}})
}

func (s *Server) create(ctx context.Context, req *pluginv1.RequestActionRequest) (*pluginv1.RequestActionResponse, error) {
	settings := s.settings.Load()
	title, viewer := req.GetTitle(), req.GetViewer()
	if settings.Manager == nil {
		return refused("not_ready", textNotSetUp), nil
	}
	want := chosen(req)
	facts, err := s.host().LibraryFactsFor(ctx, viewer.GetAccountId(), viewer.GetProfileId(), []*pluginv1.RequestTitle{title})
	if err != nil {
		return nil, err
	}
	switch {
	case req.GetPreview():
		return formAnswer(createForm(req, want, facts[0], s.today(), settings.Offer4K)), nil
	case len(want.Seasons) > maxPicked:
		return refused("too_many_seasons", refusedMany), nil
	case complete(facts[0], want, s.today()):
		return refused(requestsystem.RefusedAvailable, refusedHere), nil
	}
	record := &pluginv1.RequestRecord{
		Title: title, Seasons: want.Seasons, Phase: waiting, UniqueKeys: uniqueKeys(want, viewer),
		// Due at once: only the saved record says whether it needs approval.
		DueAt: timestamppb.New(s.now()),
	}
	if want.FourK {
		record.Permissions = []string{requestsystem.Permission4K} // the host can't see what is ordered
	}
	draw(record, data{FourK: want.FourK})
	return s.answer(ctx, req, &pluginv1.RequestRecordWrite{Write: &pluginv1.RequestRecordWrite_Create{Create: record}})
}

// answer commits what a person decided, all of it or nothing. The token ties it
// to them.
func (s *Server) answer(ctx context.Context, req *pluginv1.RequestActionRequest, writes ...*pluginv1.RequestRecordWrite) (*pluginv1.RequestActionResponse, error) {
	records, problem, err := s.host().Commit(ctx, writes, req.GetActToken())
	if err != nil {
		return nil, err
	}
	switch problem.GetCode() {
	case codeStale:
		return staleAnswer(req.GetRecordId()), nil
	case codeDuplicate:
		return refused(requestsystem.RefusedRequested, refusedOpen), nil
	case codeLimit:
		return refused("limit", refusedLimit), nil
	case codeApproval:
		return refused("needs_approval", refusedApproval), nil
	case codePermission:
		return refused("not_allowed", refusedPermission), nil
	}
	if problem != nil {
		return nil, errors.New("the host did not save a request")
	}
	saved := &pluginv1.RequestDone{}
	for _, record := range records {
		saved.RecordIds = append(saved.RecordIds, record.GetId())
	}
	return &pluginv1.RequestActionResponse{Result: &pluginv1.RequestActionResponse_Done{Done: saved}}, nil
}

func formAnswer(form *pluginv1.RequestForm) *pluginv1.RequestActionResponse {
	return &pluginv1.RequestActionResponse{Result: &pluginv1.RequestActionResponse_Form{Form: form}}
}

func staleAnswer(id string) *pluginv1.RequestActionResponse {
	return &pluginv1.RequestActionResponse{Result: &pluginv1.RequestActionResponse_Stale{Stale: &pluginv1.RequestStale{RecordId: id}}}
}

func refused(code, message string) *pluginv1.RequestActionResponse {
	return &pluginv1.RequestActionResponse{Result: &pluginv1.RequestActionResponse_Refused{Refused: &pluginv1.RequestRefused{Code: code, Message: message}}}
}
