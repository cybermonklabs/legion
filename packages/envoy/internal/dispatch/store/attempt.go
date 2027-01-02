package store

import (
	"context"
	"errors"
	"slices"
	"sync"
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
	mu       sync.Mutex
	durable  []string
	reads    int
	refusals []Refusal
	rooms    []failedRoom
	conflict attemptConflict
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
// take none of the request's steps but the Legion fence's, their waits for a turn have no limit
// (WithoutTurnRequest), and a document room that it fails holds no later attempt.
func WithoutAttempt(ctx context.Context) context.Context {
	return context.WithValue(outsideRequest(ctx), attemptKey{}, attemptUse{})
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
	if state := ReadSQLState(err); isConflict(state) {
		return state.PgError()
	}
	return nil
}

func isConflict(state SQLState) bool {
	return state.Is(pgerrcode.SerializationFailure, pgerrcode.DeadlockDetected)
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
// what came back does not say how it ended.
func CommitHadNoAnswer(err error) bool {
	return err != nil && !CommitStoredNothing(err) && !errors.Is(err, pgx.ErrTxCommitRollback) && !errors.Is(err, pgx.ErrTxClosed)
}

func (a *Attempt) bareStatement(ctx context.Context, sql string, args []any) (string, []any) {
	if writesRows(statementClasses.of(sql).class) {
		turnRequestOf(ctx).noteCommit()
		a.RecordDurable("a statement on the pool itself wrote")
	}
	if a == nil {
		return sql, args
	}
	return a.conflict.faulted(sql, args)
}

func (a *Attempt) bareBatch(ctx context.Context, batch *pgx.Batch) *pgx.Batch {
	if slices.ContainsFunc(batch.QueuedQueries, func(item *pgx.QueuedQuery) bool { return writesRows(statementClasses.of(item.SQL).class) }) {
		turnRequestOf(ctx).noteCommit()
		a.RecordDurable("a batch on the pool itself wrote")
	}
	if a == nil {
		return batch
	}
	return a.conflict.faultedBatch(batch)
}
