package hostedci

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// DB is what the hosted CI reads and writes need of a pool: a *store.Pool, or a test's wrapper of one.
type DB interface {
	Begin(ctx context.Context) (pgx.Tx, error)
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// The states of a facts answer and of a census request's read.
const (
	StateTerminal    = "terminal"
	StatePending     = "pending"
	StateUnknown     = "unknown"
	StateProduce     = "produce"
	StateComplete    = "complete"
	StateUnavailable = "unavailable"
)

// The reasons of an unknown facts answer and of an unavailable census.
const (
	ReasonNotSeen           = "not_seen"
	ReasonOutsideCoverage   = "outside_coverage"
	ReasonAttemptChanged    = "attempt_changed"
	ReasonMismatch          = "mismatch"
	ReasonConflict          = "conflict"
	ReasonJobNotInRun       = "job_not_in_run"
	ReasonExpired           = "expired"
	ReasonStaleRegistration = "stale_registration"
)

// MaxWaitSeconds is the longest wait a facts request may ask for.
const MaxWaitSeconds = 10

// CensusWindow is how long a census stays open for its producer, and how long before an election a
// request of its scope may have been registered to be bound to it.
const CensusWindow = 2 * time.Minute

var (
	// ErrRepositoryRefused is a facts request for a repository the caller's grant does not read.
	ErrRepositoryRefused = errors.New("hostedci: the caller's grant does not read the repository")
	// ErrScopeRefused is a census registration for a scope outside the caller's grant's census list.
	ErrScopeRefused = errors.New("hostedci: the caller's grant does not count the scope")
	// ErrNotProducer is a receipt from a caller or request that is not the census's producer.
	ErrNotProducer = errors.New("hostedci: the caller is not the census's producer")
	// ErrRequestNotFound is a census request that does not exist or that another identity registered.
	ErrRequestNotFound = errors.New("hostedci: no such census request of the caller")
	// ErrCensusNotFound is a census that does not exist.
	ErrCensusNotFound = errors.New("hostedci: no such census")
	// ErrReceiptConflict is a receipt that differs from the one the census already published.
	ErrReceiptConflict = errors.New("hostedci: the census already published another receipt")
	// ErrCensusExpired is a receipt sent after the census's deadline.
	ErrCensusExpired = errors.New("hostedci: the census's deadline has passed")
	// ErrNotServed is a facts read of a repository whose copy Dispatch cannot vouch for on this
	// deployment: no grant reads it, or no run that the CI copy lane stored names the repository in
	// exactly the lower case that the grant and the caller's token use. The job reads GitHub instead.
	ErrNotServed = errors.New("hostedci: Dispatch does not serve this repository's facts on this deployment")
)

// InputError is a request whose fields break the route's contract.
type InputError struct {
	Reason string
}

func (e *InputError) Error() string { return "hostedci: " + e.Reason }

// ReceiptError is a census receipt that breaks the census contract.
type ReceiptError struct {
	Reason string
}

func (e *ReceiptError) Error() string { return "hostedci: the receipt " + e.Reason }

// FactsRequest asks for the facts of one run attempt, or of one job of it.
type FactsRequest struct {
	Repository  string `json:"repository"`
	Workflow    string `json:"workflow"`
	Ref         string `json:"ref"`
	RunID       int64  `json:"run_id"`
	RunAttempt  int64  `json:"run_attempt"`
	JobID       *int64 `json:"job_id,omitempty"`
	WaitSeconds int    `json:"wait_seconds,omitempty"`
}

// Facts answers a FactsRequest.
type Facts struct {
	State    string   `json:"state"`
	Reason   string   `json:"reason,omitempty"`
	Run      *RunFact `json:"run,omitempty"`
	Job      *JobFact `json:"job,omitempty"`
	Coverage Coverage `json:"coverage"`
}

// RunFact is the stored state of a run attempt.
type RunFact struct {
	ID            int64      `json:"id"`
	Attempt       int64      `json:"attempt"`
	WorkflowPath  string     `json:"workflow_path"`
	HeadBranch    string     `json:"head_branch"`
	HeadSHA       string     `json:"head_sha"`
	Event         string     `json:"event"`
	Status        string     `json:"status"`
	Conclusion    string     `json:"conclusion"`
	DeliveryID    string     `json:"delivery_id"`
	EventAt       *time.Time `json:"event_at"`
	ReceivedAt    time.Time  `json:"received_at"`
	NewestAttempt int64      `json:"newest_attempt"`
}

// JobFact is the stored state of a job.
type JobFact struct {
	ID         int64      `json:"id"`
	RunID      int64      `json:"run_id"`
	RunAttempt int64      `json:"run_attempt"`
	HeadSHA    string     `json:"head_sha"`
	Status     string     `json:"status"`
	Conclusion string     `json:"conclusion"`
	DeliveryID string     `json:"delivery_id"`
	EventAt    *time.Time `json:"event_at"`
	ReceivedAt time.Time  `json:"received_at"`
}

// Coverage is what the CI copy lane's copy covers: since when it applies every delivery (the
// coverage start of ci_event_positions' row of the lane; null while none holds, as after an older
// release moved the position), the publish time of the newest message it applied, and whether the
// asked run attempt lies wholly inside the copy.
type Coverage struct {
	Since    *time.Time `json:"since"`
	Through  *time.Time `json:"through"`
	Complete bool       `json:"complete"`
}

// Scope is the workflow a census counts the dispatched runs of.
type Scope struct {
	Repository string `json:"repository"`
	Workflow   string `json:"workflow"`
	Branch     string `json:"branch"`
	Event      string `json:"event"`
}

// CensusRequest is the body of the census call: it opens caller's census request for a scope, reads
// its state again, and, with Receipt, publishes the census's receipt as its producer.
type CensusRequest struct {
	Version int             `json:"version"`
	Scope   Scope           `json:"scope"`
	Receipt json.RawMessage `json:"receipt,omitempty"`
}

// Answer is the read of a census request: produce, pending, complete or unavailable.
type Answer struct {
	State      string          `json:"state"`
	CensusID   string          `json:"census_id,omitempty"`
	RequestIDs []string        `json:"request_ids,omitempty"`
	Receipt    json.RawMessage `json:"receipt,omitempty"`
	Reason     string          `json:"reason,omitempty"`
}

// Census is a census as its receipt is judged against.
type Census struct {
	ID    string
	Scope Scope
}
