package docs

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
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

type editGate struct {
	admit  chan struct{}
	turn   chan struct{}
	mu     sync.Mutex
	users  int
	queued int
	write  sync.Mutex
}

func (g *editGate) full() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.queued >= maxQueuedConditionalEdits
}

func (s *Service) acquireEditTurn(ctx context.Context, artifactID string, conditional bool) (func(), error) {
	gate := s.joinEditGate(artifactID)
	if conditional {
		err := s.admitConditionalEdit(ctx, artifactID, gate)
		if s.afterConditionalEditAdmission != nil {
			s.afterConditionalEditAdmission(artifactID)
		}
		if err != nil {
			s.leaveEditGate(artifactID, gate)
			return nil, err
		}
	}
	return s.awaitEditTurn(ctx, artifactID, gate, conditional)
}

func (s *Service) awaitEditTurn(ctx context.Context, artifactID string, gate *editGate, conditional bool) (func(), error) {
	release := func(held bool) {
		if conditional {
			s.releaseConditionalEdit(artifactID, gate, held)
			return
		}
		if held {
			gate.turn <- struct{}{}
		}
		s.leaveEditGate(artifactID, gate)
	}
	select {
	case <-gate.turn:
		return sync.OnceFunc(func() { release(true) }), nil
	case <-ctx.Done():
		release(false)
		return nil, ctx.Err()
	}
}

func (s *Service) joinEditGate(artifactID string) *editGate {
	for {
		created := &editGate{admit: make(chan struct{}, 1), turn: make(chan struct{}, 1)}
		created.admit <- struct{}{}
		created.turn <- struct{}{}
		value, _ := s.editGates.LoadOrStore(artifactID, created)
		gate := value.(*editGate)
		gate.mu.Lock()
		if current, present := s.editGates.Load(artifactID); present && current == gate {
			gate.users++
			gate.mu.Unlock()
			return gate
		}
		gate.mu.Unlock()
	}
}

func (s *Service) leaveEditGate(artifactID string, gate *editGate) {
	gate.mu.Lock()
	gate.users--
	if gate.users == 0 {
		s.editGates.CompareAndDelete(artifactID, gate)
	}
	gate.mu.Unlock()
}

func (s *Service) admitConditionalEdit(ctx context.Context, artifactID string, gate *editGate) error {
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
	tx, err := s.store.Pool.Begin(store.WithBeforeWrite(ctx, nil))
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

func lockConditionalEditQueue(ctx context.Context, tx pgx.Tx, artifactID string) error {
	if err := store.ExecLockWait(ctx, tx, conditionalEditQueueLock, conditionalEditQueueLockNamespace, artifactID); err != nil {
		return fmt.Errorf("lock the document's conditional edit queue: %w", err)
	}
	return nil
}

func (s *Service) releaseConditionalEdit(artifactID string, gate *editGate, heldTurn bool) {
	gate.mu.Lock()
	gate.queued--
	gate.mu.Unlock()
	if heldTurn {
		gate.turn <- struct{}{}
	}
	defer s.leaveEditGate(artifactID, gate)
	ctx, cancel := s.clock.WithTimeout(poolguard.WithTransactionTracking(context.Background()), conditionalEditReleaseTimeout)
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
