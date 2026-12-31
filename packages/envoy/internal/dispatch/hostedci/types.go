package hostedci

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/metrics"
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

// IntakeDuty is the duty hold that names the one process whose worker copies hosted CI events.
const IntakeDuty = "hosted-ci-intake"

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
	// ErrStreamMissing is a hub that lacks the CI events stream: the worker waits for its maker.
	ErrStreamMissing = errors.New("hostedci: the hub lacks the CI events stream")
	// ErrDurableMissing is a hub that lacks the durable dispatch-hosted-ci: the worker waits for the
	// topology provisioner to make it.
	ErrDurableMissing = errors.New("hostedci: the hub lacks the durable dispatch-hosted-ci")
	// ErrDurableForeign is a durable dispatch-hosted-ci that is not a pull consumer with explicit
	// acknowledgements: the worker does not serve it.
	ErrDurableForeign = errors.New("hostedci: the durable dispatch-hosted-ci is not a pull consumer with explicit acknowledgements")
	// ErrNoRepository is a worker whose grants read no repository.
	ErrNoRepository = errors.New("hostedci: no grant reads a repository")
	// ErrNotServed is a facts read of a repository whose copy Dispatch cannot vouch for on this
	// deployment: no grant reads it, the durable's filter does not name it, the worker has not read
	// the durable yet, or nothing shows that GitHub names the repository in the lower case the filter
	// matches (the worker has copied no delivery of it under that exact name, or the caller's token
	// names it in another case). The job reads GitHub instead.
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
	Name       string     `json:"name"`
	HeadSHA    string     `json:"head_sha"`
	Status     string     `json:"status"`
	Conclusion string     `json:"conclusion"`
	DeliveryID string     `json:"delivery_id"`
	EventAt    *time.Time `json:"event_at"`
	ReceivedAt time.Time  `json:"received_at"`
}

// Coverage is what the worker's copy covers: since when it copies every delivery, the publish time
// of the newest message it applied, and whether the asked run lies wholly inside the copy.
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

// CensusRequest registers a caller for the census of a scope.
type CensusRequest struct {
	Version int   `json:"version"`
	Scope   Scope `json:"scope"`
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

// Delivery is one message of the CI events stream as the worker reads it.
type Delivery struct {
	Event      string
	DeliveryID string
	Repository string
	Omitted    bool
	Run        RunEvent
	Job        JobEvent
}

// RunEvent is the run a workflow_run delivery carries.
type RunEvent struct {
	ID, Attempt                                                  int64
	WorkflowPath, HeadBranch, HeadSHA, Event, Status, Conclusion string
	StartedAt, UpdatedAt                                         *time.Time
}

// JobEvent is the job a workflow_job delivery carries.
type JobEvent struct {
	ID, RunID, RunAttempt             int64
	Name, HeadSHA, Status, Conclusion string
	StartedAt, CompletedAt            *time.Time
}

type received struct {
	seq       uint64
	published time.Time
	at        time.Time
}

// Message is one message the worker fetched, with its subject and acknowledgements.
type Message struct {
	Subject   string
	Data      []byte
	StreamSeq uint64
	Published time.Time
	Ack       func() error
	Nak       func() error
}

// Source is the durable dispatch-hosted-ci on the CI events stream: BusSource, or a test's fake.
type Source interface {
	Fetch(ctx context.Context, max int, wait time.Duration) ([]Message, error)
	Consumer(ctx context.Context) (bus.CIConsumerState, error)
	Stream(ctx context.Context) (bus.NotificationStreamState, error)
}

// IntakeOptions configure an Intake.
type IntakeOptions struct {
	Source  Source
	DB      DB
	Holds   duty.Holds
	Grants  []Grant
	Logger  *slog.Logger
	Clock   clock.Clock
	Metrics *metrics.Registry
}

// Intake is the worker job hosted-ci-intake: while it holds IntakeDuty it copies the runs and jobs of
// the enrolled repositories from the durable into PostgreSQL, committing each batch, with the
// repositories it names, before it acks any message of it, and keeps the copy's coverage. Each of
// its transactions checks the hold before it commits, so a process that lost it writes nothing.
type Intake struct {
	source    Source
	db        DB
	holds     duty.Holds
	enrolled  map[string]bool
	served    map[string]bool
	bound     bus.CIConsumerState
	log       *slog.Logger
	clock     clock.Clock
	holder    uuid.UUID
	bindEvery time.Duration
	fetchWait time.Duration
	batch     int
	meters    intakeMeters
	published map[uint64]time.Time
}

type intakeMeters struct {
	messages   *metrics.Counter
	bound      *metrics.Gauge
	unfiltered *metrics.Gauge
}
