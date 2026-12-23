package docs

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const maxQueuedConditionalEdits = 32

const conditionalEditQueueLockNamespace int32 = 0x51554555

const conditionalEditReleaseTimeout = 5 * time.Second

const (
	conditionalEditQueueLock   = `select pg_advisory_xact_lock($1, hashtext($2))`
	conditionalEditQueueOthers = `
		with gone as (
			delete from doc_conditional_edit_queue
			where artifact_id = $1 and not (process_id::text = any($2::text[]))
		)
		select coalesce(sum(queued), 0)::int from doc_conditional_edit_queue
		where artifact_id = $1 and process_id::text = any($2::text[]) and process_id <> $3::uuid`
	conditionalEditQueueWrite = `
		insert into doc_conditional_edit_queue (artifact_id, process_id, queued) values ($1, $2, $3)
		on conflict (artifact_id, process_id) do update set queued = excluded.queued`
	conditionalEditQueueClear = `
		delete from doc_conditional_edit_queue where artifact_id = $1 and process_id = $2`
)

type conditionalEditGate struct {
	admit  chan struct{}
	turn   chan struct{}
	mu     sync.Mutex
	users  int
	queued int
	write  sync.Mutex
}

func (g *conditionalEditGate) full() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.queued >= maxQueuedConditionalEdits
}

// AcquireConditionalEdit queues one conditional edit before its request acquires a database
// connection for its own transaction, keeping stale retries from exhausting pgx. The edits of one
// document are admitted one at a time in this process, each waiting in memory for the one before
// it, and take turns in the order they were admitted; at most maxQueuedConditionalEdits are
// admitted across every process at once, and one past that is refused with ErrPreconditionBusy.
// The admission is a short transaction of its own on the shared pool, so the caller must hold
// none of its connections (its request's transaction begins once this returns): under the
// document's queue lock it sums the counts of the other member processes (roomSyncMembers) and
// writes this process's own. A retry storm on one document therefore holds at most one shared
// connection per process while it waits for that lock. The returned release gives the turn to
// the next edit and writes this process's count again.
func (s *Service) AcquireConditionalEdit(ctx context.Context, artifactID string) (func(), error) {
	gate := s.joinConditionalGate(artifactID)
	if err := s.admitConditionalEdit(ctx, artifactID, gate); err != nil {
		s.leaveConditionalGate(artifactID, gate)
		return nil, err
	}
	select {
	case <-gate.turn:
		return func() { s.releaseConditionalEdit(ctx, artifactID, gate, true) }, nil
	case <-ctx.Done():
		s.releaseConditionalEdit(ctx, artifactID, gate, false)
		return nil, ctx.Err()
	}
}

func (s *Service) joinConditionalGate(artifactID string) *conditionalEditGate {
	for {
		created := &conditionalEditGate{admit: make(chan struct{}, 1), turn: make(chan struct{}, 1)}
		created.admit <- struct{}{}
		created.turn <- struct{}{}
		value, _ := s.conditionalGates.LoadOrStore(artifactID, created)
		gate := value.(*conditionalEditGate)
		gate.mu.Lock()
		if current, present := s.conditionalGates.Load(artifactID); present && current == gate {
			gate.users++
			gate.mu.Unlock()
			return gate
		}
		gate.mu.Unlock()
	}
}

func (s *Service) leaveConditionalGate(artifactID string, gate *conditionalEditGate) {
	gate.mu.Lock()
	gate.users--
	if gate.users == 0 {
		s.conditionalGates.CompareAndDelete(artifactID, gate)
	}
	gate.mu.Unlock()
}

func (s *Service) admitConditionalEdit(ctx context.Context, artifactID string, gate *conditionalEditGate) error {
	if gate.full() {
		return ErrPreconditionBusy
	}
	select {
	case <-gate.admit:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { gate.admit <- struct{}{} }()
	if gate.full() {
		return ErrPreconditionBusy
	}
	tx, err := s.store.Pool.Begin(store.WithoutBeforeCommit(ctx))
	if err != nil {
		return fmt.Errorf("begin the conditional edit queue's admission: %w", err)
	}
	defer tx.Rollback(ctx)
	if err := lockConditionalEditQueue(ctx, tx, artifactID); err != nil {
		return err
	}
	gate.write.Lock()
	defer gate.write.Unlock()
	members, err := roomSyncMembers(ctx, tx)
	if err != nil {
		return err
	}
	var others int
	if err := tx.QueryRow(ctx, conditionalEditQueueOthers, artifactID, members, s.processID).Scan(&others); err != nil {
		return fmt.Errorf("count the other processes' conditional edits: %w", err)
	}
	gate.mu.Lock()
	queued := gate.queued
	gate.mu.Unlock()
	if others+queued >= maxQueuedConditionalEdits {
		if err := tx.Commit(ctx); err != nil {
			return fmt.Errorf("commit the conditional edit queue's admission: %w", err)
		}
		return ErrPreconditionBusy
	}
	if _, err := tx.Exec(ctx, conditionalEditQueueWrite, artifactID, s.processID, queued+1); err != nil {
		return fmt.Errorf("write this process's conditional edits: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit the conditional edit queue's admission: %w", err)
	}
	gate.mu.Lock()
	gate.queued++
	gate.mu.Unlock()
	return nil
}

// lockConditionalEditQueue takes artifactID's conditional edit queue lock for the rest of tx, the
// lock every process's admissions of the document take in turn (admitConditionalEdit). The wait
// lifts the session's default statement_timeout while keeping any bound the transaction set of its
// own, and tx's later statements run under the bound in force before (store.ExecLockWait): the
// admission ahead holds the lock to its commit.
func lockConditionalEditQueue(ctx context.Context, tx pgx.Tx, artifactID string) error {
	if err := store.ExecLockWait(ctx, tx, conditionalEditQueueLock, conditionalEditQueueLockNamespace, artifactID); err != nil {
		return fmt.Errorf("lock the document's conditional edit queue: %w", err)
	}
	return nil
}

func (s *Service) releaseConditionalEdit(ctx context.Context, artifactID string, gate *conditionalEditGate, heldTurn bool) {
	gate.mu.Lock()
	gate.queued--
	gate.mu.Unlock()
	if heldTurn {
		gate.turn <- struct{}{}
	}
	defer s.leaveConditionalGate(artifactID, gate)
	ctx, cancel := s.clock.WithTimeout(context.WithoutCancel(ctx), conditionalEditReleaseTimeout)
	defer cancel()
	gate.write.Lock()
	defer gate.write.Unlock()
	gate.mu.Lock()
	queued := gate.queued
	gate.mu.Unlock()
	var err error
	if queued == 0 {
		_, err = s.store.Pool.Exec(ctx, conditionalEditQueueClear, artifactID, s.processID)
	} else {
		_, err = s.store.Pool.Exec(ctx, conditionalEditQueueWrite, artifactID, s.processID, queued)
	}
	if err != nil {
		s.log().Warn("dispatch: write this process's queued conditional edits of a document; the other processes count the last one written until the next",
			"artifact_id", artifactID, "queued", queued, "error", err)
	}
}
