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
)

// Attempt is one run of a write route's handler. A transaction of a Pool, and a statement sent on the
// Pool itself, record on the attempt of their context what decides whether the handler may run again:
// each thing that they made durable, and each refusal with SQLSTATE 40001 or 40P01. An attempt that
// runs inside another, as a write that a handler makes through a route of its own, passes on to the
// outer one what it made durable and the rooms that it failed. A nil Attempt records nothing.
type Attempt struct {
	outer    *Attempt
	fault    atomic.Pointer[ConflictFault]
	mu       sync.Mutex
	durable  []string
	reads    int
	refusals []Refusal
	writes   int
	fired    bool
	rooms    []failedRoom
}

type failedRoom struct {
	RoomRecovery
	wait func(context.Context) (time.Time, error)
}

type attemptKey struct{}

type attemptUse struct {
	attempt   *Attempt
	roomsOnly bool
}

// WithAttempt is ctx under a new attempt, which every transaction and statement of a Pool under it
// records on.
func WithAttempt(ctx context.Context) (context.Context, *Attempt) {
	attempt := &Attempt{outer: AttemptFrom(ctx)}
	return context.WithValue(ctx, attemptKey{}, attemptUse{attempt: attempt}), attempt
}

// WithoutAttempt is ctx for work that outlives the attempt: it records nothing on it, its transactions
// take none of the request's steps, and a document room that it fails holds no later attempt.
func WithoutAttempt(ctx context.Context) context.Context {
	return context.WithValue(withoutCommitSteps(ctx), attemptKey{}, attemptUse{})
}

func asideFromAttempt(ctx context.Context) context.Context {
	attempt := RoomAttemptFrom(ctx)
	if attempt == nil {
		return ctx
	}
	return context.WithValue(ctx, attemptKey{}, attemptUse{attempt: attempt, roomsOnly: true})
}

// AttemptFrom is the attempt that work under ctx records on, and nil under none and beside one
// (AsideFromRequest).
func AttemptFrom(ctx context.Context) *Attempt {
	if use, _ := ctx.Value(attemptKey{}).(attemptUse); !use.roomsOnly {
		return use.attempt
	}
	return nil
}

// RoomAttemptFrom is the attempt whose next one waits for work under ctx: for each document room that it
// fails (AwaitRoom) and each read that it starts (StartRead). Work beside the attempt (AsideFromRequest)
// keeps it.
func RoomAttemptFrom(ctx context.Context) *Attempt {
	use, _ := ctx.Value(attemptKey{}).(attemptUse)
	return use.attempt
}

// RecordDurable says that the attempt did what a second run would do again: it committed a write, or
// started work that outlives it. No new attempt follows it.
func (a *Attempt) RecordDurable(reason string) {
	for ; a != nil; a = a.outer {
		a.mu.Lock()
		a.durable = append(a.durable, reason)
		a.mu.Unlock()
	}
}

// StartRead counts a read that runs beside the attempt's handler until ended is called. No new attempt
// follows one that ends while such a read still runs. Take the attempt with RoomAttemptFrom, so that a
// read of work beside the attempt counts too.
func (a *Attempt) StartRead() (ended func()) {
	count := func(by int) {
		for a := a; a != nil; a = a.outer {
			a.mu.Lock()
			a.reads += by
			a.mu.Unlock()
		}
	}
	count(1)
	return func() { count(-1) }
}

// Durable is each reason why no new attempt may follow this one.
func (a *Attempt) Durable() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	reasons := slices.Clone(a.durable)
	if a.reads > 0 {
		reasons = append(reasons, "a read that it started still runs")
	}
	return reasons
}

// RoomRecovery is a document room that an attempt failed. RecoveredAt is nil until the wait for the
// room has seen it come back.
type RoomRecovery struct {
	ArtifactID  string     `json:"artifact_id"`
	Generation  uint64     `json:"generation"`
	FailedAt    time.Time  `json:"failed_at"`
	RecoveredAt *time.Time `json:"recovered_at,omitempty"`
}

// AwaitRoom has a new attempt start only after wait, which answers when the failed room came back.
func (a *Attempt) AwaitRoom(room RoomRecovery, wait func(context.Context) (time.Time, error)) {
	for ; a != nil; a = a.outer {
		a.mu.Lock()
		if !slices.ContainsFunc(a.rooms, func(held failedRoom) bool {
			return held.ArtifactID == room.ArtifactID && held.Generation == room.Generation
		}) {
			a.rooms = append(a.rooms, failedRoom{RoomRecovery: room, wait: wait})
		}
		a.mu.Unlock()
	}
}

// RoomsRecovered waits until each room that the attempt failed has come back.
func (a *Attempt) RoomsRecovered(ctx context.Context) error {
	for i := 0; ; i++ {
		a.mu.Lock()
		if i == len(a.rooms) {
			a.mu.Unlock()
			return nil
		}
		wait := a.rooms[i].wait
		a.mu.Unlock()
		recovered, err := wait(ctx)
		if err != nil {
			return err
		}
		a.mu.Lock()
		a.rooms[i].RecoveredAt = &recovered
		a.mu.Unlock()
	}
}

// Rooms is each document room that the attempt failed.
func (a *Attempt) Rooms() []RoomRecovery {
	a.mu.Lock()
	defer a.mu.Unlock()
	rooms := make([]RoomRecovery, len(a.rooms))
	for i, room := range a.rooms {
		rooms[i] = room.RoomRecovery
	}
	return rooms
}

// WritingTransactions is how many of the attempt's transactions sent a write.
func (a *Attempt) WritingTransactions() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.writes
}

func (a *Attempt) beginWrite() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.writes++
	return a.writes
}

// RefusalPlace is where an attempt met a refusal.
type RefusalPlace string

const (
	// AtStatement is a refusal that the call which sent the statement returned.
	AtStatement RefusalPlace = "statement"
	// AtBatchItem is a refusal that the results of a batch returned.
	AtBatchItem RefusalPlace = "batch item"
	// AtRowRead is a refusal that reading a row returned.
	AtRowRead RefusalPlace = "row read"
	// AtCommit is a refusal of the COMMIT.
	AtCommit RefusalPlace = "commit"
)

// Refusal is a serialization failure (40001) or a deadlock (40P01) that Postgres ended a statement or a
// commit of the attempt with.
type Refusal struct {
	SQLState string       `json:"sqlstate"`
	Place    RefusalPlace `json:"place"`
	cause    *pgconn.PgError
}

// Refusals is each refusal that the attempt met, in order.
func (a *Attempt) Refusals() []Refusal {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.refusals)
}

// RefusedWith is whether err wraps a refusal that this attempt met. The same SQLSTATE from a
// transaction beside the attempt is not one.
func (a *Attempt) RefusedWith(err error) bool {
	if a == nil || err == nil {
		return false
	}
	refused := conflictOf(err)
	if refused == nil {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.holdsRefusal(refused)
}

func conflictOf(err error) *pgconn.PgError {
	if state := ReadSQLState(err); state.conflict() {
		return state.PgError()
	}
	return nil
}

func (s SQLState) conflict() bool {
	return s.Is(pgerrcode.SerializationFailure, pgerrcode.DeadlockDetected)
}

func (a *Attempt) holdsRefusal(refused *pgconn.PgError) bool {
	return slices.ContainsFunc(a.refusals, func(held Refusal) bool { return held.cause == refused })
}

func (a *Attempt) refused(err error, place RefusalPlace) {
	if a == nil || err == nil {
		return
	}
	refused := conflictOf(err)
	if refused == nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.holdsRefusal(refused) {
		a.refusals = append(a.refusals, Refusal{SQLState: refused.Code, Place: place, cause: refused})
	}
}

// CommitHadNoAnswer is whether err leaves open that the transaction committed: its COMMIT was sent, and
// neither Postgres nor pgx said how it ended.
func CommitHadNoAnswer(err error) bool {
	var refused *pgconn.PgError
	var neverSent *BeforeCommitError
	return err != nil && !errors.As(err, &refused) && !errors.As(err, &neverSent) && !pgconn.SafeToRetry(err) &&
		!errors.Is(err, pgx.ErrTxCommitRollback) && !errors.Is(err, pgx.ErrTxClosed)
}

// ConflictPlace is where a ConflictFault strikes.
type ConflictPlace string

const (
	// BeforeFirstWrite raises the fault in place of the transaction's first write.
	BeforeFirstWrite ConflictPlace = "before_first_write"
	// BeforeStatement raises the fault in place of the first statement that holds the fault's fragment.
	BeforeStatement ConflictPlace = "before_statement"
	// CommitConflict has Postgres refuse the COMMIT.
	CommitConflict ConflictPlace = "commit"
)

// ConflictFault is a conflict that a test arms on an attempt. Transaction names the attempt's
// transaction that writes, counted from 1; zero names the first. Statement is BeforeStatement's
// fragment, which a statement on the Pool itself can hold too.
type ConflictFault struct {
	SQLState    string
	Place       ConflictPlace
	Transaction int
	Statement   string
}

// Validate refuses a fault that could strike nowhere.
func (f ConflictFault) Validate() error {
	switch {
	case !SQLStateOf(f.SQLState).conflict():
		return errors.New("sqlstate must be 40001 or 40P01")
	case f.Place != BeforeFirstWrite && f.Place != BeforeStatement && f.Place != CommitConflict:
		return errors.New("place must be before_first_write, before_statement or commit")
	case f.Transaction < 0 || (f.Place == BeforeStatement && f.Transaction != 0):
		return errors.New("transaction must be 1 or more, and before_statement takes none")
	case (f.Place == BeforeStatement) != (f.Statement != ""):
		return errors.New("before_statement needs the fragment of a statement, and no other place takes one")
	}
	return nil
}

// ArmConflict has the attempt meet fault once.
func (a *Attempt) ArmConflict(fault ConflictFault) error {
	if err := fault.Validate(); err != nil {
		return err
	}
	if fault.Transaction == 0 {
		fault.Transaction = 1
	}
	a.fault.Store(&fault)
	return nil
}

// ConflictFired is whether the armed fault struck.
func (a *Attempt) ConflictFired() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.fired
}

func (a *Attempt) strike(place ConflictPlace, transaction int, sql string) (sqlstate string) {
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
	} else if fault.Transaction != transaction {
		return ""
	}
	if !a.fault.CompareAndSwap(fault, nil) {
		return ""
	}
	a.mu.Lock()
	a.fired = true
	a.mu.Unlock()
	return fault.SQLState
}

func (a *Attempt) faulted(sql string, args []any) (string, []any) {
	if sqlstate := a.strike(BeforeStatement, 0, sql); sqlstate != "" {
		return raiseConflict(sqlstate), nil
	}
	return sql, args
}

func (a *Attempt) faultedBatch(batch *pgx.Batch) *pgx.Batch {
	if a == nil || a.fault.Load() == nil {
		return batch
	}
	for i, item := range batch.QueuedQueries {
		if sqlstate := a.strike(BeforeStatement, 0, item.SQL); sqlstate != "" {
			return conflictingBatch(batch, i, sqlstate)
		}
	}
	return batch
}

func (a *Attempt) bareStatement(sql string, args []any) (string, []any) {
	if a == nil {
		return sql, args
	}
	if writesRows(statementClasses.of(sql).class) {
		a.RecordDurable("a statement on the pool itself wrote")
	}
	return a.faulted(sql, args)
}

func (a *Attempt) bareBatch(batch *pgx.Batch) *pgx.Batch {
	if a == nil {
		return batch
	}
	if slices.ContainsFunc(batch.QueuedQueries, func(item *pgx.QueuedQuery) bool { return writesRows(statementClasses.of(item.SQL).class) }) {
		a.RecordDurable("a batch on the pool itself wrote")
	}
	return a.faultedBatch(batch)
}

func conflictingBatch(batch *pgx.Batch, at int, sqlstate string) *pgx.Batch {
	items := slices.Clone(batch.QueuedQueries)
	items[at] = &pgx.QueuedQuery{SQL: raiseConflict(sqlstate), Fn: items[at].Fn}
	return &pgx.Batch{QueuedQueries: items}
}

const conflictHookComment = "/* dispatch conflict hook */ "

func raiseConflict(sqlstate string) string {
	return conflictHookComment + "do $$ begin raise exception using errcode = '" + sqlstate + "'; end $$"
}

func refuseCommit(ctx context.Context, tx pgx.Tx, sqlstate string) error {
	_, err := tx.Exec(ctx, conflictHookComment+`
		create temporary table dispatch_commit_conflict (armed boolean) on commit drop;
		create function pg_temp.dispatch_raise_commit_conflict() returns trigger language plpgsql as $$
		begin raise exception using errcode = '`+sqlstate+`'; end $$;
		create constraint trigger dispatch_commit_conflict after insert on dispatch_commit_conflict
		deferrable initially deferred for each row execute function pg_temp.dispatch_raise_commit_conflict();
		insert into dispatch_commit_conflict values (true)`, pgx.QueryExecModeSimpleProtocol)
	return err
}
