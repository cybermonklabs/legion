package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/internal/dispatch/sqlstate"
)

// Attempt records effects and database refusals of one run of a write handler.
// Its methods may be called by concurrent work that shares the attempt.
// It records committed writes, commits without an answer and bare writing calls.
// Accepted bare Write or Copy calls count as durable even when execution fails.
type Attempt struct {
	mu             sync.Mutex
	durable        []string
	launches       []string
	refusals       []Refusal
	writes         int
	waits          []func(context.Context) error
	roomRecoveries []RoomRecovery
	fault          atomic.Pointer[ConflictFault]
	faultFired     atomic.Bool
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
	state := sqlstate.ReadSQLState(err)
	if state.Is(pgerrcode.SerializationFailure, pgerrcode.DeadlockDetected) {
		return state.PgError()
	}
	return nil
}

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

// ConflictFault asks PostgreSQL to refuse the first matching operation in an attempt.
// Transaction is one-based among writing transactions; zero means the first.
// BeforeStatement matches the caller's original SQL, including reads before the first write.
type ConflictFault struct {
	SQLState    string
	Place       ConflictPlace
	Transaction int
	Statement   string
}

// Validate checks that the fault can be armed by the private conflict hook.
func (f ConflictFault) Validate() error {
	if !sqlstate.SQLStateOf(f.SQLState).Is(pgerrcode.SerializationFailure, pgerrcode.DeadlockDetected) {
		return errors.New("store: conflict fault needs SQLSTATE " + pgerrcode.SerializationFailure + " or " + pgerrcode.DeadlockDetected)
	}
	if f.Transaction < 0 || (f.Place == BeforeStatement && f.Statement == "") {
		return errors.New("store: conflict fault needs a positive transaction ordinal or a statement fragment")
	}
	switch f.Place {
	case BeforeFirstWrite, BeforeStatement, CommitConflict:
	default:
		return errors.New("store: unknown conflict fault place")
	}
	return nil
}

// SetConflictFault validates and arms the attempt's private test seam.
func (a *Attempt) SetConflictFault(f ConflictFault) error {
	if err := f.Validate(); err != nil {
		return err
	}
	if f.Transaction == 0 {
		f.Transaction = 1
	}
	a.fault.Store(&f)
	return nil
}

// ConflictFaultFired reports whether the store used the attempt's armed fault.
func (a *Attempt) ConflictFaultFired() bool { return a.faultFired.Load() }

func (a *Attempt) hasFault() bool { return a != nil && a.fault.Load() != nil }

func (a *Attempt) takeFault(place ConflictPlace, ordinal int, sql string) string {
	if a == nil {
		return ""
	}
	fault := a.fault.Load()
	if fault == nil || fault.Place != place {
		return ""
	}
	if place == BeforeStatement {
		if !strings.Contains(sql, fault.Statement) {
			return ""
		}
		switch {
		case ordinal < 0:
			ordinal = a.WritingTransactions() + 1
		case ordinal == 0 && a.WritingTransactions() == 0:
			// A bare read before any writing transaction can meet a first-statement fault.
			ordinal = 1
		}
	}
	if ordinal != fault.Transaction {
		return ""
	}
	if a.fault.CompareAndSwap(fault, nil) {
		a.faultFired.Store(true)
		return fault.SQLState
	}
	return ""
}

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
