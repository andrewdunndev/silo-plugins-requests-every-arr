package flow

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/prototext"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
	"google.golang.org/protobuf/types/known/timestamppb"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
	"github.com/Silo-Server/silo-plugin-sdk/pkg/pluginsdk/requestsystem"
)

const (
	actToken = "TOKENTOKENTOKENTOKENTOKEN2" // what the host's look like
	// secret stands for text of the manager that must not get anywhere.
	secret = "http://manager.invalid/?key=abc123"

	kindCreate  = pluginv1.RequestActionKind_REQUEST_ACTION_KIND_CREATE
	kindApprove = pluginv1.RequestActionKind_REQUEST_ACTION_KIND_APPROVE
	kindDecline = pluginv1.RequestActionKind_REQUEST_ACTION_KIND_DECLINE
	kindCancel  = pluginv1.RequestActionKind_REQUEST_ACTION_KIND_CANCEL
	kindRetry   = pluginv1.RequestActionKind_REQUEST_ACTION_KIND_RETRY

	notNeeded = pluginv1.RequestApproval_REQUEST_APPROVAL_NOT_NEEDED
	granted   = pluginv1.RequestApproval_REQUEST_APPROVAL_GRANTED
	declined  = pluginv1.RequestApproval_REQUEST_APPROVAL_DECLINED
)

type person struct{ account, profile string }

var (
	alice = person{"7", "alice"}
	bob   = person{"8", "bob"}
)

// silo stands in for the host: revisions, unique keys, permissions, approval,
// and records that are due. A batch is committed whole or not at all.
type silo struct {
	t        *testing.T
	records  []*pluginv1.RequestRecord
	facts    *pluginv1.LibraryTitleFacts
	acting   person
	kind     pluginv1.RequestActionKind
	now      func() time.Time
	approval map[string]bool // permissions that need approval
	off      map[string]bool // permissions nobody holds
	approved map[string][]string
	before   func() // runs once, just before the next commit
	looking  func() // runs once, just before the next look at a title
	tick     func() // moves the clock a little, as time does
	seen     []string
}

func (s *silo) GetRecords(_ context.Context, ids []string) (out []*pluginv1.RequestRecord, _ error) {
	for _, record := range s.records {
		if slices.Contains(ids, record.GetId()) {
			out = append(out, proto.CloneOf(record))
		}
	}
	return out, nil
}

func (s *silo) FindRecordsByTitle(_ context.Context, title *pluginv1.RequestTitle, openOnly bool) (out []*pluginv1.RequestRecord, _ error) {
	once(&s.looking)
	for _, record := range slices.Backward(s.records) {
		if record.GetTitle().GetExternalIds()["tmdb"] == title.GetExternalIds()["tmdb"] && (!openOnly || requestsystem.OpenPhase(record.GetPhase())) {
			out = append(out, proto.CloneOf(record))
		}
	}
	return out, nil
}

func (s *silo) LibraryFacts(context.Context, []*pluginv1.RequestTitle) ([]*pluginv1.LibraryTitleFacts, error) {
	return []*pluginv1.LibraryTitleFacts{proto.CloneOf(s.facts)}, nil
}

func (s *silo) LibraryFactsFor(context.Context, string, string, []*pluginv1.RequestTitle) ([]*pluginv1.LibraryTitleFacts, error) {
	facts := proto.CloneOf(s.facts)
	facts.Settling = false // only told for the whole server
	return []*pluginv1.LibraryTitleFacts{facts}, nil
}

// once runs what a test hooked in, one time.
func once(hook *func()) {
	if run := *hook; run != nil {
		*hook = nil
		run()
	}
}

func problemOf(code pluginv1.RequestCommitProblemCode) *pluginv1.RequestCommitProblem {
	return &pluginv1.RequestCommitProblem{Code: code}
}

func (s *silo) Commit(_ context.Context, writes []*pluginv1.RequestRecordWrite, given string) ([]*pluginv1.RequestRecord, *pluginv1.RequestCommitProblem, error) {
	once(&s.before)
	s.tick()
	var out []*pluginv1.RequestRecord
	for _, write := range writes {
		if err := requestsystem.ValidateRecordWrite(write); err != nil {
			s.t.Fatal(err)
		}
		next, old := proto.CloneOf(write.GetUpdate()), &pluginv1.RequestRecord{Approval: notNeeded}
		if create := write.GetCreate(); create != nil {
			if given != actToken {
				s.t.Fatal("a create without the token")
			}
			next = proto.CloneOf(create)
			next.Id, next.AccountId, next.ProfileId = strconv.Itoa(len(s.records)+len(out)+1), s.acting.account, s.acting.profile
			next.CreatedAt = timestamppb.New(s.now())
		} else {
			old = s.record(next.GetId())
			if old.GetRevision() != next.GetRevision() {
				return nil, problemOf(codeStale), nil
			}
		}
		if problem := s.rules(old, next, given != ""); problem != nil {
			return nil, problem, nil
		}
		next.Revision = old.GetRevision() + 1
		out = append(out, next)
	}
	for _, record := range out {
		at, _ := strconv.Atoi(record.GetId())
		if at > len(s.records) {
			s.records = append(s.records, nil)
		}
		s.records[at-1] = proto.CloneOf(record)
		s.seen = append(s.seen, prototext.Format(record)+string(record.GetData()))
	}
	return out, nil, nil
}

// rules are Silo's (internal/requestsystem/rules.go), for one write.
func (s *silo) rules(old, next *pluginv1.RequestRecord, person bool) *pluginv1.RequestCommitProblem {
	next.Approval = old.GetApproval()
	was, is := old.GetPhase(), next.GetPhase()
	if (was == done || was == removed) && is != done && is != removed || was == ended && is != ended {
		s.t.Fatalf("a request went from %v to %v", was, is)
	}
	uses := append([]string{requestsystem.PermissionRequest}, next.GetPermissions()...)
	if person && s.kind == kindApprove {
		next.Approval, s.approved[next.GetId()] = granted, uses
	}
	if person && s.kind == kindDecline {
		next.Approval = declined
	}
	delivered := is == working || is == done || is == removed
	want := Want{Title: next.GetTitle(), Seasons: next.GetSeasons()}
	if requestsystem.OpenPhase(was) && is == done && len(uses) == 1 && complete(s.facts, want, s.now().Format(time.DateOnly)) {
		if next.Approval == pending {
			next.Approval = notNeeded
		}
	} else if is != ended && was != working && was != done && was != removed {
		for _, key := range uses {
			if s.off[key] && (delivered || was == 0) {
				return problemOf(codePermission)
			}
			if s.approval[key] && !slices.Contains(s.approved[next.GetId()], key) {
				next.Approval = pending
			}
		}
		if next.Approval == pending && delivered {
			return problemOf(codeApproval)
		}
	}
	if requestsystem.OpenPhase(is) {
		for _, held := range s.records {
			if held.GetId() != next.GetId() && requestsystem.OpenPhase(held.GetPhase()) &&
				slices.ContainsFunc(held.GetUniqueKeys(), func(key string) bool { return slices.Contains(next.GetUniqueKeys(), key) }) {
				return problemOf(codeDuplicate)
			}
		}
	}
	return nil
}

func (s *silo) record(id string) *pluginv1.RequestRecord {
	at, _ := strconv.Atoi(id)
	return s.records[at-1]
}

// arr is a library manager that merges as HolyArrs does. It can lose answers,
// hang, refuse, and decide for itself.
type arr struct {
	name                       string
	orders                     []*Order
	places, approves, withdraw int
	calls                      int

	fail      map[string]error // by method: what it answers instead of working
	lose      bool             // Place works, and its answer gets lost
	hang      bool             // no call answers
	as4K      bool             // a plain order is made as a 4K one
	putBack   bool             // Approve leaves the order waiting
	onEnter   func()           // runs once, while a Place is on its way
	onPlaced  func()           // runs once, after Place worked
	onApprove func()           // runs once, before Approve answers
}

func (m *arr) Server() string { return m.name }

func (m *arr) enter(ctx context.Context, method string) error {
	m.calls++
	if m.hang {
		<-ctx.Done()
		return fmt.Errorf("Get %q: %w", secret, ctx.Err())
	}
	return m.fail[method]
}

func (m *arr) order(id string) *Order {
	if at := slices.IndexFunc(m.orders, func(o *Order) bool { return o.ID == id }); at >= 0 {
		return m.orders[at]
	}
	return nil
}

func (m *arr) Find(ctx context.Context, w Want) (out []Order, _ error) {
	if err := m.enter(ctx, "find"); err != nil {
		return nil, err
	}
	for _, o := range slices.Backward(m.orders) {
		if o.FourK == w.FourK {
			out = append(out, *o)
		}
	}
	return out, nil
}

func (m *arr) Place(ctx context.Context, w Want) (Order, error) {
	if err := m.enter(ctx, "place"); err != nil {
		return Order{}, err
	}
	once(&m.onEnter)
	m.places++
	version := w.FourK || m.as4K
	at := slices.IndexFunc(m.orders, func(o *Order) bool { return o.FourK == version && o.Step.open() && o.covers(w) })
	if at < 0 {
		if at = slices.IndexFunc(m.orders, func(o *Order) bool { return o.FourK == version && o.Step == Asked }); at >= 0 {
			m.orders[at].Seasons = append(m.orders[at].Seasons, w.Seasons...)
			m.orders[at].Whole = len(w.Seasons) == 0
		}
	}
	if at < 0 {
		at = len(m.orders)
		m.orders = append(m.orders, &Order{ID: strconv.Itoa(at + 70), Step: Asked, FourK: version, Whole: len(w.Seasons) == 0, Seasons: slices.Clone(w.Seasons)})
	}
	once(&m.onPlaced)
	if m.lose {
		return Order{}, fmt.Errorf("Post %q: connection reset", secret)
	}
	return *m.orders[at], nil
}

func (m *arr) Read(ctx context.Context, id string) (Order, error) {
	if err := m.enter(ctx, "read"); err != nil {
		return Order{}, err
	}
	if o := m.order(id); o != nil {
		return *o, nil
	}
	return Order{}, &Problem{Kind: Gone, Status: 404}
}

func (m *arr) Approve(ctx context.Context, id string) (Order, error) {
	once(&m.onApprove)
	if err := m.enter(ctx, "approve"); err != nil {
		return Order{}, err
	}
	m.approves++
	o := m.order(id)
	if !m.putBack {
		o.Step = Searching
	}
	return *o, nil
}

func (m *arr) Withdraw(ctx context.Context, id string) error {
	if err := m.enter(ctx, "withdraw"); err != nil {
		return err
	}
	m.withdraw++ // also one that must not happen
	if o := m.order(id); o == nil || o.Step != Asked {
		return errors.New("the order does not wait for approval")
	}
	m.orders = slices.DeleteFunc(m.orders, func(o *Order) bool { return o.ID == id })
	return nil
}

// receiver takes signals. An answer it loses is one for a signal that arrived.
type receiver struct {
	got    []Signal
	fail   error  // what it answers instead of taking one
	lose   bool   // it takes the signal, and its answer gets lost
	onSend func() // runs once, while a signal is on its way
}

func (r *receiver) Send(_ context.Context, signal Signal) error {
	once(&r.onSend)
	if r.fail != nil {
		return r.fail
	}
	r.got = append(r.got, signal)
	if r.lose {
		return fmt.Errorf("Post %q: connection reset", secret)
	}
	return nil
}

// world is one Silo with a manager and a clock.
type world struct {
	*silo
	arr      *arr
	settings Settings
	plugin   *Server
	clock    time.Time
	logged   bytes.Buffer
}

func newWorld(t *testing.T) *world {
	w := &world{clock: time.Date(2030, 1, 10, 12, 0, 0, 0, time.UTC), arr: &arr{name: "one", fail: map[string]error{}}}
	w.silo = &silo{
		t: t, facts: &pluginv1.LibraryTitleFacts{}, now: func() time.Time { return w.clock },
		tick:     func() { w.clock = w.clock.Add(time.Microsecond) },
		approval: map[string]bool{}, off: map[string]bool{}, approved: map[string][]string{},
	}
	w.plugin = w.server()
	log.SetOutput(&w.logged)
	t.Cleanup(func() {
		log.SetOutput(os.Stderr)
		w.checkTexts()
	})
	return w
}

// server is another Silo server's copy of the plugin.
func (w *world) server() *Server {
	s := New(func() Host { return w.silo }, func() time.Time { return w.now() })
	w.settings.Manager = w.arr
	s.Configure(w.settings)
	return s
}

// checkTexts looks through everything a test wrote, answered and logged.
func (w *world) checkTexts() {
	for _, text := range append(w.seen, w.logged.String()) {
		if strings.Contains(text, "abc123") || strings.Contains(text, "manager.invalid") || strings.Contains(text, actToken) {
			w.t.Errorf("text of the manager or the token got out: %s", text)
		}
	}
	for _, record := range w.records {
		for _, text := range []string{record.GetLabel(), record.GetDetail(), record.GetReason()} {
			if badWords.MatchString(text) {
				w.t.Errorf("a record says %q", text)
			}
		}
	}
}

// badWords speak to the reader, or of a deletion.
var badWords = regexp.MustCompile(`(?i)\b(you|your|yours|yourself)\b|delet|remov|eras`)

func (w *world) act(who person, req *pluginv1.RequestActionRequest) *pluginv1.RequestActionResponse {
	w.t.Helper()
	w.acting, w.kind = who, req.GetKind()
	req.Interactive, req.Viewer = true, &pluginv1.RequestViewer{AccountId: who.account, ProfileId: who.profile}
	if !req.GetPreview() {
		req.ActToken = actToken
	}
	response, err := w.plugin.Act(w.t.Context(), req)
	if err == nil {
		err = requestsystem.ValidateActionResponse(response)
	}
	if err != nil {
		w.t.Fatal(err)
	}
	w.seen = append(w.seen, prototext.Format(response))
	return response
}

func movie() *pluginv1.RequestTitle {
	return &pluginv1.RequestTitle{MediaType: "movie", ExternalIds: map[string]string{"tmdb": "990000001"}, Name: "Paper Lantern", Year: 2003}
}

func show() *pluginv1.RequestTitle {
	return &pluginv1.RequestTitle{MediaType: "series", ExternalIds: map[string]string{"tmdb": "990000101"}, Name: "Tin Harbor", Year: 2019}
}

func (w *world) ask(who person, title *pluginv1.RequestTitle, seasons ...int32) string {
	w.t.Helper()
	return w.created(w.act(who, &pluginv1.RequestActionRequest{Kind: kindCreate, ActionId: "create", Title: title, Seasons: seasons}))
}

func (w *world) ask4K(who person, title *pluginv1.RequestTitle) string {
	w.t.Helper()
	return w.created(w.act(who, &pluginv1.RequestActionRequest{Kind: kindCreate, ActionId: "create", Title: title, Values: version4K()}))
}

func version4K() *structpb.Struct {
	return &structpb.Struct{Fields: map[string]*structpb.Value{idVersion: structpb.NewStringValue(fourK)}}
}

func (w *world) created(response *pluginv1.RequestActionResponse) string {
	w.t.Helper()
	if len(response.GetDone().GetRecordIds()) != 1 {
		w.t.Fatalf("the request was not taken: %v", response)
	}
	return response.GetDone().GetRecordIds()[0]
}

func (w *world) press(who person, id, action string, kind pluginv1.RequestActionKind) {
	w.t.Helper()
	if response := w.act(who, &pluginv1.RequestActionRequest{Kind: kind, ActionId: action, RecordId: id}); response.GetDone() == nil {
		w.t.Fatalf("%s was not taken: %v", action, response)
	}
}

func (w *world) due() (events []*pluginv1.RequestEvent) {
	for _, record := range w.records {
		if at := record.GetDueAt(); at != nil && !at.AsTime().After(w.now()) {
			events = append(events, &pluginv1.RequestEvent{
				Id:    fmt.Sprintf("due:%s:%d", record.GetId(), at.AsTime().UnixMicro()),
				Event: &pluginv1.RequestEvent_RecordDue{RecordDue: &pluginv1.RequestRecordRef{Id: record.GetId(), Revision: record.GetRevision()}},
			})
		}
	}
	return events
}

// hand gives events to a server and clears what it is done with, as the host
// does. It returns how many it acknowledged.
func (w *world) hand(s *Server, events []*pluginv1.RequestEvent) int {
	w.t.Helper()
	response, err := s.Handle(w.t.Context(), &pluginv1.HandleRequestEventsRequest{Events: events})
	if err != nil {
		w.t.Fatal(err)
	}
	for _, event := range events {
		if ref := event.GetRecordDue(); ref != nil && slices.Contains(response.GetHandledIds(), event.GetId()) {
			record := w.record(ref.GetId())
			if at := record.GetDueAt(); at != nil && event.GetId() == fmt.Sprintf("due:%s:%d", record.GetId(), at.AsTime().UnixMicro()) {
				record.DueAt = nil
			}
		}
	}
	return len(response.GetHandledIds())
}

// run hands over what is due until nothing is.
func (w *world) run() {
	w.t.Helper()
	for range 20 {
		events := w.due()
		if len(events) == 0 {
			return
		}
		w.hand(w.plugin, events)
	}
	w.t.Fatal("the plugin does not come to rest")
}

func (w *world) later(d time.Duration) {
	w.t.Helper()
	w.clock = w.clock.Add(d)
	w.run()
}

func (w *world) library(facts *pluginv1.LibraryTitleFacts, title *pluginv1.RequestTitle) {
	w.t.Helper()
	w.facts = facts
	w.hand(w.plugin, []*pluginv1.RequestEvent{{Id: "library", Event: &pluginv1.RequestEvent_LibraryChanged{LibraryChanged: title}}})
}

// is checks what a record shows.
func (w *world) is(id string, phase pluginv1.RequestPhase, label, detail, reason string) {
	w.t.Helper()
	r := w.record(id)
	if r.GetPhase() != phase || r.GetLabel() != label || r.GetDetail() != detail || r.GetReason() != reason {
		w.t.Fatalf("request %s is %v %q %q %q, want %v %q %q %q", id, r.GetPhase(), r.GetLabel(), r.GetDetail(), r.GetReason(), phase, label, detail, reason)
	}
}

func (w *world) dueIn(id string, want time.Duration) {
	w.t.Helper()
	if got := w.record(id).GetDueAt().AsTime().Sub(w.now()).Round(time.Second); got != want {
		w.t.Fatalf("request %s is due in %v, want %v", id, got, want)
	}
}

// count checks how often the manager was asked to do something.
func (w *world) count(places, approves, withdrawn, orders int) {
	w.t.Helper()
	if m := w.arr; m.places != places || m.approves != approves || m.withdraw != withdrawn || len(m.orders) != orders {
		w.t.Fatalf("placed %d, approved %d, withdrew %d, %d orders; want %d, %d, %d, %d",
			m.places, m.approves, m.withdraw, len(m.orders), places, approves, withdrawn, orders)
	}
}

// season makes a season whose episodes have the given heights, 0 for no file.
// Every episode aired, but for those of a negative height.
func season(number int32, heights ...int32) *pluginv1.LibrarySeasonFacts {
	out := &pluginv1.LibrarySeasonFacts{Number: number}
	for i, height := range heights {
		episode := &pluginv1.LibraryEpisodeFacts{Number: int32(i + 1), AirDate: "2029-12-01"}
		if height < 0 {
			episode.AirDate = "2030-02-01"
		}
		if height > 0 {
			episode.Files = []*pluginv1.LibraryFileFacts{{Height: height}}
		}
		out.Episodes = append(out.Episodes, episode)
	}
	return out
}

func holds(seasons ...*pluginv1.LibrarySeasonFacts) *pluginv1.LibraryTitleFacts {
	return &pluginv1.LibraryTitleFacts{Present: true, Seasons: seasons}
}

func film(height int32) *pluginv1.LibraryTitleFacts {
	return &pluginv1.LibraryTitleFacts{Present: true, Files: []*pluginv1.LibraryFileFacts{{Height: height}}}
}
