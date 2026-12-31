package delivery

import (
	"context"
	"sync"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type lockBudgetKey struct{}

type lockBudget struct {
	mu   sync.Mutex
	left time.Duration
}

// WithLockBudget has each store of a head under ctx wait for a lock no longer than what is left of budget, which every
// wait reduces. A statement that takes several locks can wait that long for each of them. It is for a request that stores
// a head beside its answer: it goes on without a store that gives up (lock_timeout, SQLSTATE 55P03), and the next read or
// webhook stores the head. A store without a budget waits for the pull request's own lock as long as another transaction
// holds it.
// Results and checks reads, result saves and status writes use it; a plan binding must commit and takes no budget.
func WithLockBudget(ctx context.Context, budget time.Duration) context.Context {
	return context.WithValue(ctx, lockBudgetKey{}, &lockBudget{left: budget})
}

func lockBudgetOf(ctx context.Context) *lockBudget {
	budget, _ := ctx.Value(lockBudgetKey{}).(*lockBudget)
	return budget
}

const (
	startLockBudget = `select set_config('lock_timeout', $1::bigint::text, true),
		set_config('dispatch.lock_budget_ends', ((extract(epoch from clock_timestamp()) * 1000)::bigint + $1)::text, true)`
	restOfLockBudget = `select set_config('lock_timeout', case
		when nullif(current_setting('dispatch.lock_budget_ends', true), '') is null
			then (select reset_val from pg_settings where name = 'lock_timeout')
		else greatest(1, current_setting('dispatch.lock_budget_ends')::bigint
			- (extract(epoch from clock_timestamp()) * 1000)::bigint)::text end, true)`
)

func (b *lockBudget) queueWait(batch *pgx.Batch, queue func()) {
	if b == nil {
		queue()
		return
	}
	b.mu.Lock()
	left := b.left
	b.mu.Unlock()
	batch.Queue(startLockBudget, max(store.AtLeastMilliseconds(left), 1))
	queue()
	batch.Queue(restOfLockBudget)
}

func (b *lockBudget) spend(waited time.Duration) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.left = max(b.left-waited, 0)
}

func (b *lockBudget) remaining() time.Duration {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.left
}

func (b *lockBudget) finishAttempt(before, elapsed time.Duration, err error) {
	b.mu.Lock()
	b.left = min(b.left, max(before-elapsed, 0))
	b.mu.Unlock()
	b.endWith(err)
}

func (b *lockBudget) wait(ctx context.Context, tx pgx.Tx, wait func() error) error {
	if b == nil {
		return wait()
	}
	began := time.Now()
	defer func() { b.spend(time.Since(began)) }()
	if _, err := tx.Exec(ctx, startLockBudget, max(store.AtLeastMilliseconds(b.remaining()), 1)); err != nil {
		return err
	}
	if err := wait(); err != nil {
		b.endWith(err)
		return err
	}
	_, err := tx.Exec(ctx, restOfLockBudget)
	return err
}

func (b *lockBudget) endWith(err error) {
	if b != nil && store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		b.mu.Lock()
		defer b.mu.Unlock()
		b.left = 0
	}
}

func queueEndOfItemLocksBound(ctx context.Context, batch *pgx.Batch) {
	if lockBudgetOf(ctx) == nil {
		batch.Queue(store.EndNewItemLocksBound)
		return
	}
	batch.Queue(restOfLockBudget)
}
