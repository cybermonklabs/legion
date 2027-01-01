package delivery

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/advisorystore"
	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

const moveRetry = time.Second

var tryChangeLogLock, _ = advisorystore.TryDeliveryChangeLog().Fragment()

var tryMoveStatement = `
	select case
		when not exists (select from delivery_changes_pending) then 0
		when ` + tryChangeLogLock + ` then ` + moveBatch + `
	end`

// ChangeMover moves the waiting delivery changes into the change log for every reader of one
// process. A write of the log holds the log's lock until it commits, so a reader that waited for
// the lock would wait for another owner's open write: Move only tries. Postgres hands the lock from
// one waiting write to the next, so tries alone can be refused for ever. After a refusal the mover
// therefore waits its turn for the lock itself, once for the whole process and beside its readers.
type ChangeMover struct {
	ctx  context.Context
	pool *store.Pool
	work duty.Work

	mu      sync.Mutex
	waiting bool
	owed    bool
}

// NewChangeMover returns the mover of the process whose context is ctx. Only the end of ctx ends its
// wait for the lock, so a reader that stops, or loses its lease, leaves the others their move.
func NewChangeMover(ctx context.Context, pool *store.Pool) *ChangeMover {
	return &ChangeMover{ctx: poolguard.WithTransactionTracking(ctx), pool: pool}
}

// Move moves the waiting changes into the log unless another transaction holds the log's lock.
// Then it answers refused, and the changes left (WaitingChanges) reach the log once the lock's turn
// comes to the mover.
func (m *ChangeMover) Move(ctx context.Context) (moved int64, refused bool, err error) {
	for {
		var batch *int64
		if err := m.pool.QueryRow(ctx, tryMoveStatement, drainBatch).Scan(&batch); err != nil {
			return moved, false, fmt.Errorf("try to move the waiting delivery changes into the change log: %w", err)
		}
		if batch == nil {
			m.moveInTurn()
			return moved, true, nil
		}
		moved += *batch
		if *batch < drainBatch {
			return moved, false, nil
		}
	}
}

// Work counts the mover's own move. Its Stop refuses the next one, so that a refused Move leaves its
// changes to another process or to the next start, and its Wait waits for the one that runs, which
// the end of the mover's context ends.
func (m *ChangeMover) Work() *duty.Work { return &m.work }

func (m *ChangeMover) moveInTurn() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.owed = true
	if !m.waiting {
		m.waiting = m.work.Go(m.moveOwed)
	}
}

func (m *ChangeMover) moveOwed() {
	for m.takeOwed() {
		_, err := DrainPending(m.ctx, m.pool)
		if err == nil || m.ctx.Err() != nil {
			continue
		}
		slog.Warn("dispatch: could not move the waiting delivery changes into the change log; retrying", "error", err)
		_ = clock.Real().Sleep(m.ctx, moveRetry)
		m.mu.Lock()
		m.owed = true
		m.mu.Unlock()
	}
}

func (m *ChangeMover) takeOwed() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.waiting = m.owed && m.ctx.Err() == nil
	m.owed = false
	return m.waiting
}

// WaitingChange is a change that is not in the change log yet, so its Seq is zero. A lower ID can
// commit after a higher one.
type WaitingChange struct {
	ID int64
	Change
}

// WaitingChanges answers every change that waits for its move into the change log.
func WaitingChanges(ctx context.Context, q store.Queryer) ([]WaitingChange, error) {
	rows, err := q.Query(ctx, `
		select id, at, kind, coalesce(run_kind, ''), coalesce(repo, ''), coalesce(ref, ''), t_old, t_new
		from delivery_changes_pending
		order by id
	`)
	if err != nil {
		return nil, fmt.Errorf("read the waiting delivery changes: %w", err)
	}
	waiting, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (WaitingChange, error) {
		var change WaitingChange
		err := row.Scan(&change.ID, &change.At, &change.Kind, &change.RunKind, &change.Repo, &change.Ref, &change.TOld, &change.TNew)
		return change, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the waiting delivery changes: %w", err)
	}
	return waiting, nil
}
