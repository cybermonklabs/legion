// Package sessionmove moves a session from the listener's path to the native one. The session's
// record says at each moment who serves it and what comes next, so a run that is cut anywhere is
// gone on with by the next one. The package reaches the network only through Records, OldSide and
// SignIn.
package sessionmove

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// The ways in which Records answers that it has no record to give or did not write one. Any other
// error is a call whose effect nobody can tell.
var (
	// ErrNoRecords is a hub that keeps no records of moves.
	ErrNoRecords = errors.New("the hub keeps no records of moves")
	// ErrNotReturned is a record that the store lists and does not return.
	ErrNotReturned = errors.New("the store lists the record and does not return it")
	// ErrDenied is a login without the right to the call.
	ErrDenied = errors.New("the hub refused the call")
	// ErrRevision is a write that was not made, since the record is no longer the one that was read.
	ErrRevision = errors.New("the record changed since it was read")
)

// Records is the store of the sessions' records.
type Records interface {
	// Read answers an Entry with the revision 0 where the store lists no record of the session.
	Read(ctx context.Context, sessionID string) (Entry, error)
	// Write stores record in place of the one at revision, 0 for none, and answers its revision.
	Write(ctx context.Context, record native.Transfer, revision uint64) (uint64, error)
}

// OldState is what the listener's path holds of a session.
type OldState struct {
	// Log is the identity of the log, and First the number of its first message.
	Log   string
	First uint64
	// Place is nil where neither the session's consumer nor a note of its place in this log stands, and
	// Lost says why.
	Place *Place
	Lost  native.FloorUnknownReason
	// PlaceErr is why the place could not be read, and ListErr why the topics could not.
	PlaceErr, ListErr error
	// Changing is an operation on the session's consumer that has not ended.
	Changing bool
	Topics   []string
	// Lanes holds each of Topics that is a controller's notice lane.
	Lanes map[string]Lane
}

// Place is the last number of the log that the old side has settled.
type Place struct {
	Seq    uint64
	Source native.StartSource
}

// Lane is how many messages the log holds for a notice lane, or why nobody can tell.
type Lane struct {
	Held uint64
	Err  error
}

// OldSide reads what the listener's path holds of a session. It changes nothing.
type OldSide interface {
	// Look fails where the log itself could not be read.
	Look(ctx context.Context, sessionID string) (OldState, error)
	// Gone reports whether the session has no consumer any more.
	Gone(ctx context.Context, sessionID string) (bool, error)
}

// The answers for a session's path beside the two sides.
const (
	PathNone    = "none"
	PathUnknown = "unknown"
)

// Change is a change of path that the sign-in service has recorded. Ended says that no login from
// before it can still live.
type Change struct {
	TransferID string
	Place      uint64
	Link       string
	At         time.Time
	Side       native.Side
	Ended      bool
}

// Path is what the sign-in service holds of a session. Programs is nil where the session's program
// has not said what it can run, and Changes are in the order of their places.
type Path struct {
	Path     string
	Link     string
	Programs []native.Side
	Offered  bool
	Changes  []Change
}

func (p Path) newest() *Change {
	if len(p.Changes) == 0 {
		return nil
	}
	return &p.Changes[len(p.Changes)-1]
}

// Request asks for the path To in place of the one whose link is After.
type Request struct {
	TransferID string
	To         native.Side
	After      string
}

// Answer is the path as it is now, and the change that the request made or repeats.
type Answer struct {
	Path   string
	Change Change
}

// Refused is a refusal of the sign-in service, by its code. Path is the session's path as it is
// now, and "" where the refusal names none.
type Refused struct {
	Code string
	Path string
}

func (r *Refused) Error() string {
	return fmt.Sprintf("the sign-in service refused the request: %s", r.Code)
}

// Unanswered is a request that has no answer yet: the same one may be sent again, after Again where
// the service gave a time. Closed says that the service answered and takes no request for now.
type Unanswered struct {
	Closed bool
	Again  time.Duration
	Err    error
}

func (u *Unanswered) Error() string { return u.Err.Error() }

func (u *Unanswered) Unwrap() error { return u.Err }

// SignIn is the sign-in service, which holds each session's path. Each error is a Refused or an
// Unanswered; any other counts as an Unanswered.
type SignIn interface {
	Read(ctx context.Context, sessionID string) (Path, error)
	Change(ctx context.Context, sessionID string, request Request) (Answer, error)
}
