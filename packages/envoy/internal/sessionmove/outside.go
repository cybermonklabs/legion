// Package sessionmove moves a session from the listener's path to the native one, and back. The
// session's record says at each moment who serves it and what comes next, so a run that is cut
// anywhere is gone on with by the next one. The package reaches the network only through Records,
// OldSide, NewSide and SignIn.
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
)

// ErrChanging is a place that has no answer yet, since the listener is changing the session's consumer.
// The listener's record of the consumer's names holds the place meanwhile. A listener that died leaves
// the change unfinished until another one serves the session.
var ErrChanging = errors.New("the listener is changing the session's consumer")

// ErrOldEnd is a place that has no answer yet, since the hub names an end of the log before it: a
// server can answer with an old state of the log, and only later answers tell that from a loss.
var ErrOldEnd = errors.New("the hub names an end of the log before the session's place, and it takes about 2 minutes to tell whether the log lost messages")

// ErrBadRow is a ListErr that stays until somebody repairs the session's row of topics: the store has no
// such row, or what it holds does not decode.
var ErrBadRow = errors.New("the store holds no row of topics that can be read")

// Records is the store of the sessions' records. Read answers an Entry with the revision 0 where the
// store lists none for the session, and Write stores a record in place of the one at revision, 0 for
// none. Writable says without a write whether the login may write the session's record. Sessions names every session
// with a record.
type Records interface {
	Read(ctx context.Context, sessionID string) (Entry, error)
	Write(ctx context.Context, record native.Transfer, revision uint64) (uint64, error)
	Writable(ctx context.Context, sessionID string) error
	Sessions(ctx context.Context) ([]string, error)
}

// OldState is what the listener's path holds of a session. Log is the identity of the log, and First
// the number of its first message. Place is nil where neither the session's consumer nor a note of its
// place in this log stands, and Lost says why. PlaceErr and ListErr are why the place and the topics
// could not be read: PlaceErr is ErrChanging while an operation on the session's consumer has not
// ended, and ErrOldEnd while nobody can tell whether the log lost the message at the place. Lanes
// holds each of Topics that is a controller's notice lane. TopicsStay is the number of the stay for which the
// listener took Topics over from the session's record, 0 where it took none, and Told what it has told the agent of a
// way back. Regained holds each of Topics that the session lost with its way back and whose loss its agent has not
// heard of yet.
type OldState struct {
	Log               string
	First             uint64
	Place             *Place
	Lost              native.FloorUnknownReason
	PlaceErr, ListErr error
	Topics            []string
	Lanes             map[string]Lane
	TopicsStay        uint64
	Told              Told
	Regained          []string
}

// Told is the listener's note that its letter to the agent about the return with the number Stay is out, with the two
// times that the letter names (native.TransferStart.MissingSince). It is zero while the letter is still to be sent.
type Told struct {
	Stay                   uint64
	LostSince, WentToSince time.Time
}

// Place is the last number of the log that the old side has settled. Stay is the number of the stay that it belongs
// to, and 0 where it names none.
type Place struct {
	Seq    uint64
	Source native.StartSource
	Stay   uint64
}

// Lane is how many messages the log holds for a notice lane, or why nobody can tell.
type Lane struct {
	Held uint64
	Err  error
}

// OldSide reads what the listener's path holds of a session, and changes nothing. Look fails where the
// log itself could not be read, and Gone says whether the session has no consumer any more. CanName says
// whether the path can make a consumer for a session with that id, and Brings whether it brings the topic to it.
type OldSide interface {
	Look(ctx context.Context, sessionID string) (OldState, error)
	Gone(ctx context.Context, sessionID string) (bool, error)
	CanName(sessionID string) bool
	Brings(sessionID, topic string) bool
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

// TryAgain is the Code of an Unanswered whose service reads no path now, as after a restore of its paths.
const TryAgain = "try_again"

const rateLimited = "RATE_LIMITED"

// Unanswered is a request that has no answer yet: the same one may be sent again, after Again where
// the service gave a time. Closed says that the service answered and takes no request for now, and Code is the word
// that it answered with, or http_ and the status where its answer held none, and "" where it gave no answer.
type Unanswered struct {
	Code   string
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

// Operator is the sign-in service for the operator's own login, which it answers also while it is in the mode after a
// restore of its paths. NewLink gives the path that stands, whose link is after, a new link, so that no earlier
// request for the session counts any more. Restore stores a path and is taken in that mode alone. Changed gives the
// sessions whose path has changed, each with its newest change alone and without the path's link, in pages: next is
// the session after which the next page starts, "" at the last one. Each error is as SignIn's.
type Operator interface {
	Read(ctx context.Context, sessionID string) (Path, error)
	NewLink(ctx context.Context, sessionID string, path native.Side, after string) (link string, err error)
	Restore(ctx context.Context, sessionID string, request Restore) error
	Changed(ctx context.Context, after string) (page []ChangedPath, next string, err error)
}

// ChangedPath is a session whose path has changed.
type ChangedPath struct {
	Session string
	Path    Path
}
