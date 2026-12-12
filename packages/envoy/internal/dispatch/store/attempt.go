package store

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Attempt records effects and database refusals of one run of a write handler.
// Its methods may be called by concurrent work that shares the attempt.
// It records committed writes, commits without an answer and bare writing calls.
// Accepted bare Write or Copy calls count as durable even when execution fails.
type Attempt struct {
	// faults is the conflict fault a test armed on the attempt (attemptFaults); the production
	// build's is empty, and a zero-sized field last can still pad a struct, so it comes first.
	faults         attemptFaults
	mu             sync.Mutex
	durable        []string
	launches       []string
	refusals       []Refusal
	writes         int
	waits          []func(context.Context) error
	roomRecoveries []RoomRecovery
}

type attemptKey struct{}

// roomWaitKey holds the request's attempt on a context AsideFromAttempt derived.
type roomWaitKey struct{}

// WithAttempt derives a context carrying a new attempt, independent of any parent attempt.
func WithAttempt(ctx context.Context) (context.Context, *Attempt) {
	a := new(Attempt)
	return context.WithValue(ctx, attemptKey{}, a), a
}

// WithoutAttempt derives a context that carries no attempt, not even for room recoveries
// (RoomWaitAttempt): work on it is not the request's, and the runner waits for nothing it does.
func WithoutAttempt(ctx context.Context) context.Context {
	ctx = context.WithValue(ctx, attemptKey{}, (*Attempt)(nil))
	if aside, _ := ctx.Value(roomWaitKey{}).(*Attempt); aside != nil {
		ctx = context.WithValue(ctx, roomWaitKey{}, (*Attempt)(nil))
	}
	return ctx
}

// AsideFromAttempt derives a context for work a write handler runs that is not the request's own
// write, though the request waits for it. Like WithoutAttempt's, it carries no attempt: a
// transaction begun on it marks no request key, makes the attempt durable in nothing, records no
// launch or refusal on the attempt and meets no conflict fault armed on it. It keeps the request's
// attempt for room recoveries alone (RoomWaitAttempt): a document room the work fails registers
// its recovery on that attempt, so the runner waits for the room, outside every transaction,
// before it runs the request again.
func AsideFromAttempt(ctx context.Context) context.Context {
	request := RoomWaitAttempt(ctx)
	return context.WithValue(context.WithValue(ctx, attemptKey{}, (*Attempt)(nil)), roomWaitKey{}, request)
}

// AttemptFrom returns the attempt on ctx, or nil outside an attempt.
func AttemptFrom(ctx context.Context) *Attempt {
	a, _ := ctx.Value(attemptKey{}).(*Attempt)
	return a
}

// RoomWaitAttempt returns the attempt a document room that fails under ctx registers its recovery
// on (Attempt.AddRoomWait): the attempt ctx carries, else the request's attempt AsideFromAttempt
// kept, else nil.
func RoomWaitAttempt(ctx context.Context) *Attempt {
	if a := AttemptFrom(ctx); a != nil {
		return a
	}
	a, _ := ctx.Value(roomWaitKey{}).(*Attempt)
	return a
}

// MadeDurable reports whether retrying could repeat work, without copying the reasons.
func (a *Attempt) MadeDurable() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.durable) != 0
}

// Durable reports whether any work prevents the attempt from running again, and why.
func (a *Attempt) Durable() (bool, []string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.durable) != 0, slices.Clone(a.durable)
}

func (a *Attempt) recordDurable(reason string) {
	if a != nil {
		a.mu.Lock()
		a.durable = append(a.durable, reason)
		a.mu.Unlock()
	}
}

// RecordDurable records an effect that a new attempt must not repeat.
func (a *Attempt) RecordDurable(reason string) { a.recordDurable(reason) }

// RecordLaunch records work handed off without waiting for it to finish.
func (a *Attempt) RecordLaunch(what string) {
	if a != nil {
		a.mu.Lock()
		a.launches = append(a.launches, what)
		a.durable = append(a.durable, "launch: "+what)
		a.mu.Unlock()
	}
}

// Launches returns the work handed off so far, in the order it was recorded.
func (a *Attempt) Launches() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.launches)
}

// AddWait registers work the runner must wait for before running another attempt.
func (a *Attempt) AddWait(wait func(context.Context) error) {
	if a != nil {
		a.mu.Lock()
		a.waits = append(a.waits, wait)
		a.mu.Unlock()
	}
}

// Waits returns the recovery waits registered so far, in their registration order.
func (a *Attempt) Waits() []func(context.Context) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.waits)
}

// RoomRecovery describes one failed room generation the runner must wait for.
type RoomRecovery struct {
	ArtifactID  string     `json:"artifact_id"`
	Generation  uint64     `json:"generation"`
	FailedAt    time.Time  `json:"failed_at"`
	RecoveredAt *time.Time `json:"recovered_at,omitempty"`
}

// AddRoomWait registers the recovery of a failed room once per generation.
func (a *Attempt) AddRoomWait(room RoomRecovery, wait func(context.Context) (time.Time, error)) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, previous := range a.roomRecoveries {
		if previous.ArtifactID == room.ArtifactID && previous.Generation == room.Generation {
			return
		}
	}
	i := len(a.roomRecoveries)
	a.roomRecoveries = append(a.roomRecoveries, room)
	a.waits = append(a.waits, func(ctx context.Context) error {
		recovered, err := wait(ctx)
		if err == nil {
			a.mu.Lock()
			a.roomRecoveries[i].RecoveredAt = &recovered
			a.mu.Unlock()
		}
		return err
	})
}

// RoomRecoveries returns the failed rooms and the recovery times observed so far.
func (a *Attempt) RoomRecoveries() []RoomRecovery {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.roomRecoveries)
}

// WritingTransactions counts transactions that reached their first Write or Copy, even if they rolled back.
func (a *Attempt) WritingTransactions() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.writes
}

func (a *Attempt) beginWrite() int {
	if a == nil {
		return 0
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.writes++
	return a.writes
}

// RefusalPlace is the database API surface that received a conflict.
// Conflicts are recorded at statements, batch items, row reads and commit.
type RefusalPlace string

const (
	AtStatement RefusalPlace = "statement"
	AtBatchItem RefusalPlace = "batch item"
	AtRowRead   RefusalPlace = "row read"
	AtCommit    RefusalPlace = "commit"
)

// Refusal is a serialization failure or deadlock returned by PostgreSQL.
type Refusal struct {
	SQLState string       `json:"sqlstate"`
	Place    RefusalPlace `json:"place"`
	cause    *pgconn.PgError
}

// Refusals returns the conflicts the attempt saw, in order of receipt.
func (a *Attempt) Refusals() []Refusal {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.refusals)
}

// RefusedWith reports whether err wraps a PostgreSQL conflict recorded by this attempt.
func (a *Attempt) RefusedWith(err error) bool {
	if a == nil {
		return false
	}
	pg := retryableConflict(err)
	if pg == nil {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.hasRefusalLocked(pg)
}

func retryableConflict(err error) *pgconn.PgError {
	var pg *pgconn.PgError
	if errors.As(err, &pg) && retryableSQLState(pg.Code) {
		return pg
	}
	return nil
}

func retryableSQLState(code string) bool { return code == "40001" || code == "40P01" }

func (a *Attempt) hasRefusalLocked(pg *pgconn.PgError) bool {
	return slices.ContainsFunc(a.refusals, func(r Refusal) bool { return r.cause == pg })
}

func (a *Attempt) refused(err error, place RefusalPlace) {
	if a == nil || err == nil {
		return
	}
	pg := retryableConflict(err)
	if pg == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	// Scan, Rows.Err and Batch.Close can all return the same PostgreSQL answer.
	if !a.hasRefusalLocked(pg) {
		a.refusals = append(a.refusals, Refusal{SQLState: pg.Code, Place: place, cause: pg})
	}
}

// ConflictPlace specifies when the private conflict hook asks PostgreSQL to raise an error.
type ConflictPlace string

const (
	BeforeFirstWrite ConflictPlace = "before_first_write"
	BeforeStatement  ConflictPlace = "before_statement"
	CommitConflict   ConflictPlace = "commit"
)

const conflictComment = "/* dispatch conflict hook */"

func conflictSQL(state string) string {
	return conflictComment + " do $$ begin raise exception using errcode = '" + state + "'; end $$"
}

func armCommitConflict(ctx context.Context, tx pgx.Tx, state string) error {
	// The trigger is deferred, so INSERT succeeds and PostgreSQL itself refuses COMMIT.
	// A refusal rolls back the creation of these temporary objects along with the write.
	_, err := tx.Exec(ctx, conflictComment+`
		create temporary table dispatch_commit_conflict (armed boolean) on commit delete rows;
		create function pg_temp.dispatch_raise_commit_conflict() returns trigger language plpgsql as $$
		begin raise exception using errcode = '`+state+`'; end $$;
		create constraint trigger dispatch_commit_conflict after insert on dispatch_commit_conflict
		deferrable initially deferred for each row execute function pg_temp.dispatch_raise_commit_conflict();
		insert into dispatch_commit_conflict values (true)`, pgx.QueryExecModeSimpleProtocol)
	return err
}
