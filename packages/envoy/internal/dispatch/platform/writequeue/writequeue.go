// Package writequeue holds the writes of one transaction until its commit, so that the
// transaction does all its reads before its first write.
package writequeue

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Step adds one write to the batch that carries the queue.
type Step func(b *store.WriteBatch) error

// ErrSealed answers a write that comes too late for the queue.
var ErrSealed = errors.New("writequeue: the transaction's write queue is sealed: Commit has begun or the queue was discarded")

// ErrNoQueue answers a write where no transaction with a write queue is.
var ErrNoQueue = errors.New("writequeue: the operation needs a transaction with a write queue")

var errAfterWrites = errors.New("writequeue: Send runs no step of AfterWrites, and one waits: end the transaction with Commit")

// Hooks tie state that a caller holds outside the transaction to its commit. Each may be nil.
//
// Reads returns the context under which a read finds the writes the queue still holds.
// LastWrites writes behind every queued step, in the queue's own batch.
//
// AroundCommit calls commit once and returns its error. What it locks before that call cannot
// move between the transaction's last statement and its commit. A commit that returned an error
// may have reached the database.
//
// Discarded runs at each Discard, and where Commit rolls back a write that failed.
type Hooks struct {
	Reads        func(ctx context.Context) context.Context
	LastWrites   func(ctx context.Context) error
	AroundCommit func(ctx context.Context, commit func(context.Context) error) error
	Discarded    func()
}

// Writes is the write queue of one transaction. A nil Writes takes no write.
type Writes struct {
	tx          pgx.Tx
	hooks       Hooks
	queue       []Step
	afterWrites []Step
	sealed      bool
	batch       *store.WriteBatch
	now         *time.Time
	conditions  []func() error
}

// New returns the write queue of tx, which the caller began and Commit ends.
func New(tx pgx.Tx, hooks Hooks) *Writes {
	return &Writes{tx: tx, hooks: hooks}
}

// Tx returns the queue's transaction, for reads.
func (w *Writes) Tx() pgx.Tx { return w.tx }

// Holds reports whether the queue still takes the writes of tx.
func (w *Writes) Holds(tx pgx.Tx) bool {
	return w != nil && !w.sealed && w.tx == tx
}

// Sealed reports whether the queue takes no more writes.
func (w *Writes) Sealed() bool {
	return w != nil && w.sealed
}

// Queue holds step until Commit or Send runs the queue, in the order of the calls.
func (w *Writes) Queue(step Step) error {
	if err := w.Refusal(); err != nil {
		return err
	}
	w.queue = append(w.queue, step)
	return nil
}

// AfterWrites holds step until Commit has run the whole queue, and then sends it by itself.
func (w *Writes) AfterWrites(step Step) error {
	if err := w.Refusal(); err != nil {
		return err
	}
	w.afterWrites = append(w.afterWrites, step)
	return nil
}

// Mark is a place in a queue, for WithoutRunSince.
type Mark struct{ queued, afterWrites int }

// Mark returns the place where the next step goes.
func (w *Writes) Mark() Mark {
	return Mark{queued: len(w.queue), afterWrites: len(w.afterWrites)}
}

// WithoutRunSince makes each step queued since mark write for no run (store.WriteBatch.WithoutRun).
func (w *Writes) WithoutRunSince(mark Mark) {
	for _, steps := range [][]Step{w.queue[mark.queued:], w.afterWrites[mark.afterWrites:]} {
		for index, step := range steps {
			steps[index] = func(b *store.WriteBatch) error { return b.WithoutRun(step) }
		}
	}
}

// AsOwner runs queue, and each step that it gives the queue runs as the tables' owner under rule (store.QueueAsOwner). The
// queue runs its steps long after the call, when a role that the caller switched to for the call is gone. What queue itself
// reads keeps the role that its transaction has.
func (w *Writes) AsOwner(rule ownerrule.Rule, queue func() error) error {
	if err := w.Refusal(); err != nil {
		return err
	}
	mark := w.Mark()
	if err := queue(); err != nil {
		return err
	}
	for _, steps := range [][]Step{w.queue[mark.queued:], w.afterWrites[mark.afterWrites:]} {
		for index, step := range steps {
			steps[index] = StepAsOwner(rule, step)
		}
	}
	return nil
}

// StepAsOwner is step, run as the tables' owner under rule.
func StepAsOwner(rule ownerrule.Rule, step Step) Step {
	return func(b *store.WriteBatch) (err error) {
		store.QueueAsOwner(b, rule, func(b *store.WriteBatch) { err = step(b) })
		return err
	}
}

// Require adds a condition that the transaction must meet to commit. Commit asks it after the
// last write and read, and Send after the queue went; an error of it ends them as a failed write
// does.
func (w *Writes) Require(condition func() error) {
	w.conditions = append(w.conditions, condition)
}

func (w *Writes) unmet() error {
	for _, condition := range w.conditions {
		if err := condition(); err != nil {
			return err
		}
	}
	return nil
}

// Refusal returns the error with which Queue refuses a write now, or nil while it takes one.
func (w *Writes) Refusal() error {
	switch {
	case w == nil:
		return ErrNoQueue
	case w.sealed:
		return ErrSealed
	}
	return nil
}

// Write queues step while the queue is open. It adds step to the queue's batch in LastWrites,
// and runs it at once after that batch went.
func (w *Writes) Write(ctx context.Context, step Step) error {
	switch {
	case w == nil:
		return ErrNoQueue
	case !w.sealed:
		w.queue = append(w.queue, step)
		return nil
	case w.batch != nil:
		return step(w.batch)
	}
	return store.RunWrite(ctx, w.tx, step)
}

// ReadContext returns the context under which a read finds the writes the queue still holds.
func (w *Writes) ReadContext(ctx context.Context) context.Context {
	if w.hooks.Reads == nil {
		return ctx
	}
	return w.hooks.Reads(ctx)
}

// Now returns the transaction's time, or the one SeedNow gave.
func (w *Writes) Now(ctx context.Context) (time.Time, error) {
	if w == nil {
		return time.Time{}, ErrNoQueue
	}
	if w.now == nil {
		now, err := ReadNow(ctx, w.tx)
		if err != nil {
			return time.Time{}, err
		}
		w.now = &now
	}
	return *w.now, nil
}

// SeedNow gives Now the transaction's time where a read of the caller's already answered it.
func (w *Writes) SeedNow(now time.Time) {
	if w != nil && w.now == nil {
		w.now = &now
	}
}

// ReadNow reads the time of q's transaction.
func ReadNow(ctx context.Context, q store.Queryer) (time.Time, error) {
	var now time.Time
	if err := q.QueryRow(ctx, `select now()`).Scan(&now); err != nil {
		return time.Time{}, fmt.Errorf("read the transaction's time: %w", err)
	}
	return now, nil
}

// Send runs the queue and leaves the commit to the caller. It refuses a queue that holds a step
// of AfterWrites, which only Commit runs.
func (w *Writes) Send(ctx context.Context) error {
	if len(w.afterWrites) > 0 {
		return errAfterWrites
	}
	if err := store.RunWrite(ctx, w.tx, w.runQueue); err != nil {
		return err
	}
	return w.unmet()
}

func (w *Writes) runQueue(b *store.WriteBatch) error {
	w.sealed = true
	queue := w.queue
	w.queue = nil
	for _, step := range queue {
		if err := step(b); err != nil {
			return err
		}
	}
	return nil
}

func (w *Writes) runLastWrites(ctx context.Context, b *store.WriteBatch) error {
	if w.hooks.LastWrites == nil {
		return nil
	}
	w.batch = b
	err := w.hooks.LastWrites(w.ReadContext(ctx))
	w.batch = nil
	return err
}

func (w *Writes) sendAfterWrites(ctx context.Context) error {
	steps := w.afterWrites
	w.afterWrites = nil
	for _, step := range steps {
		if err := store.RunWrite(ctx, w.tx, step); err != nil {
			return err
		}
	}
	return nil
}

// Commit runs the queue and commits. A write that fails rolls the whole transaction back.
func (w *Writes) Commit(ctx context.Context) error {
	return w.CommitReading(ctx, nil)
}

// CommitReading is Commit with a last read of the written transaction before it commits. An
// error of read rolls the transaction back.
func (w *Writes) CommitReading(ctx context.Context, read func(context.Context, pgx.Tx) error) error {
	err := store.RunWrite(ctx, w.tx, func(b *store.WriteBatch) error {
		if err := w.runQueue(b); err != nil {
			return err
		}
		return w.runLastWrites(ctx, b)
	})
	if err == nil {
		err = w.sendAfterWrites(ctx)
	}
	if err == nil && read != nil {
		err = read(ctx, w.tx)
	}
	if err == nil {
		err = w.unmet()
	}
	if err != nil {
		_ = w.tx.Rollback(ctx)
		w.Discard()
		return err
	}
	if w.hooks.AroundCommit != nil {
		return w.hooks.AroundCommit(ctx, w.tx.Commit)
	}
	return w.tx.Commit(ctx)
}

// Discard gives up what the queue holds. It leaves the transaction to its owner, and after
// Commit it releases what the caller still holds.
func (w *Writes) Discard() {
	w.sealed = true
	w.queue = nil
	w.afterWrites = nil
	if w.hooks.Discarded != nil {
		w.hooks.Discarded()
	}
}
