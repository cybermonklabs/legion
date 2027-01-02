package cancel

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const Channel = "dispatch_merge_group_cancel"

const Retention = 72 * time.Hour

const QueueRefPrefix = "refs/heads/gh-readonly-queue/"

type Entry struct {
	Repo, Workflow string
}

type Action string

const (
	ChecksRequested Action = "checks_requested"
	Destroyed       Action = "destroyed"
)

// Outcome is a pass's decision of an event. A repeat of its delivery reopens a failed event at
// the stored issuance or a later one, a handed-off event only at a later issuance, and a
// cancelled or kept event never (RecordEvent).
type Outcome string

const (
	// OutcomeCancelled is an event whose every force-cancel was accepted.
	OutcomeCancelled Outcome = "cancelled"
	// OutcomeKept is an event whose decision cancels no run.
	OutcomeKept Outcome = "kept"
	// OutcomeHandedOff is an event that complete reads, the event itself or the settings leave to
	// CI's own act: the asking run not listed by the bound, no base ref in the event, no
	// actions: write grant, or no setting that covers the event.
	OutcomeHandedOff Outcome = "handed_off"
	// OutcomeFailed is an event whose pass ended before it could decide on complete reads or
	// before every force-cancel was accepted: a failed or rate-limited request, a snapshot that
	// read no base, a refused force-cancel, or a bound or the deadline passed first.
	OutcomeFailed Outcome = "failed"
)

func (o Outcome) valid() bool {
	switch o {
	case OutcomeCancelled, OutcomeKept, OutcomeHandedOff, OutcomeFailed:
		return true
	}
	return false
}

type CallState string

const (
	CallAttempting CallState = "attempting"
	CallAnswered   CallState = "answered"
	CallUnknown    CallState = "unknown"
)

var ErrNotOwner = errors.New("merge group cancel: the owner token does not hold the event")

type DB interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Begin(ctx context.Context) (pgx.Tx, error)
}

type Delivery struct {
	Key                                string
	GUID                               string
	Repo, Workflow                     string
	Action                             Action
	HeadRef, HeadSHA, BaseRef, BaseSHA string
	Reason                             string
	IssuedAt                           time.Time
}

type Recorded int

const (
	EventInserted Recorded = iota + 1
	EventReopened
	EventUnchanged
)

func (r Recorded) String() string {
	switch r {
	case EventInserted:
		return "inserted"
	case EventReopened:
		return "reopened"
	case EventUnchanged:
		return "unchanged"
	}
	return "unrecorded"
}

type RefSnapshot struct {
	At           time.Time
	Branch, Base string
}

type Event struct {
	ID              int64
	DeliveryKey     string
	GUID            string
	Repo            string
	Workflow        string
	Action          Action
	HeadRef         string
	HeadSHA         string
	BaseRef         string
	BaseSHA         string
	Reason          string
	IssuedAt        time.Time
	ReceivedAt      time.Time
	NextDueAt       time.Time
	First, Second   *RefSnapshot
	Owner           string
	ClaimExpiresAt  time.Time
	RequestDeadline time.Time
	WaitingWorker   string
	DecidedAt       time.Time
	Outcome         Outcome
}

type Claimed struct {
	Event
	PreviousOwner string
}

type Progress struct {
	NextDueAt     time.Time
	First, Second *RefSnapshot
}

type Call struct {
	Repo        string
	RunID       int64
	GUID        string
	State       CallState
	Owner       string
	AttemptedAt time.Time
	Status      int
	AnsweredAt  time.Time
}

func (c Call) Accepted() bool {
	return c.State == CallAnswered && acceptedStatus(c.Status)
}

func acceptedStatus(status int) bool {
	return status == http.StatusAccepted || status == http.StatusConflict
}
