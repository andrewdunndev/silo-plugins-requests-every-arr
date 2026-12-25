// Package flow is a request system for Silo that hands its orders to one
// library manager. It keeps one record for each person and request, and all of
// its state in those records. The manager is reached through Manager, so the
// package knows nothing of its API.
package flow

import (
	"context"
	"fmt"
	"sync/atomic"
	"time"

	pluginv1 "github.com/Silo-Server/silo-plugin-sdk/pkg/pluginproto/silo/plugin/v1"
)

// Host is the part of runtimehost.RequestSystemClient in use.
type Host interface {
	GetRecords(ctx context.Context, ids []string) ([]*pluginv1.RequestRecord, error)
	FindRecordsByTitle(ctx context.Context, title *pluginv1.RequestTitle, openOnly bool) ([]*pluginv1.RequestRecord, error)
	Commit(ctx context.Context, writes []*pluginv1.RequestRecordWrite, actToken string) ([]*pluginv1.RequestRecord, *pluginv1.RequestCommitProblem, error)
	LibraryFacts(ctx context.Context, titles []*pluginv1.RequestTitle) ([]*pluginv1.LibraryTitleFacts, error)
	LibraryFactsFor(ctx context.Context, accountID, profileID string, titles []*pluginv1.RequestTitle) ([]*pluginv1.LibraryTitleFacts, error)
}

// Want is what a person asked for. No seasons means the whole show, or the
// movie.
type Want struct {
	Title   *pluginv1.RequestTitle
	Seasons []int32
	FourK   bool
}

// Order is a request as the manager has it. A movie is always whole. An order
// that is neither whole nor for whole seasons, such as one for single episodes,
// has Whole false and no Seasons: the plugin then neither approves it nor takes
// it for its own.
type Order struct {
	ID      string
	Step    Step
	FourK   bool
	Whole   bool
	Seasons []int32
	// AvailableAt is when the manager first had everything, zero if unknown.
	AvailableAt time.Time
}

// Step is how far the manager is with an order.
type Step int

// The steps of an order. Unknown is one the adapter has no word for.
const (
	Unknown Step = iota
	Asked        // waits for approval in the manager
	Adding
	Searching
	Downloading
	Importing
	Waiting // for a release that fits
	NotOut
	NeedsAdmin
	NotFollowed // the manager was told not to look for it
	Available
	Declined
	Failed
)

func (s Step) open() bool { return s != Available && s != Declined && s != Failed }

// Manager is the library manager. An error it returns should be a *Problem.
type Manager interface {
	// Server names the server by a hash, with neither its address nor a key.
	Server() string
	// Find returns every order for the title and version, declined ones too.
	Find(ctx context.Context, w Want) ([]Order, error)
	// Place orders it. It must join an open order and never make a second.
	Place(ctx context.Context, w Want) (Order, error)
	Read(ctx context.Context, id string) (Order, error)
	Approve(ctx context.Context, id string) (Order, error)
	// Withdraw takes back an order that still waits for approval, and no other.
	// It must refuse, with Rejected, if anyone but the plugin's own account is
	// on the order: only the manager can tell that somebody made or joined it
	// there, and this package may ask to withdraw such an order.
	Withdraw(ctx context.Context, id string) error
}

// Problem is why a call to the manager failed. It has no room for text from
// outside, so none can reach a record, an answer or the log.
type Problem struct {
	Kind   Kind
	Status int // HTTP status, 0 without an answer
}

func (p *Problem) Error() string {
	return fmt.Sprintf("the library manager: %s (status %d)", p.Kind, p.Status)
}

// Kind sorts problems by what to do about them.
type Kind string

// The kinds of problems. Unreachable and Busy promise that a write did not
// happen. Unclear says that it may have.
const (
	Unreachable Kind = "unreachable"
	Busy        Kind = "busy"
	Unclear     Kind = "unclear"
	Rejected    Kind = "rejected"
	Forbidden   Kind = "forbidden"
	BadKey      Kind = "bad key"
	Gone        Kind = "gone"
	InLibrary   Kind = "in library" // it has the title already, and no order for it
)

// Server is the request system.
type Server struct {
	pluginv1.UnimplementedRequestSystemServer
	host     func() Host
	now      func() time.Time
	settings atomic.Pointer[Settings]
}

// New returns a request system that is not ready until Configure is called.
func New(host func() Host, now func() time.Time) *Server {
	s := &Server{host: host, now: now}
	s.settings.Store(&Settings{})
	return s
}
