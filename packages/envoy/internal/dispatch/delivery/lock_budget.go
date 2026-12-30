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

// lockBudget is what the stores of one request may still wait for locks, all of them together.
type lockBudget struct {
	mu   sync.Mutex
	left time.Duration
}

// WithLockBudget has the stores of heads under ctx wait for locks no longer than budget, all of them together. It is for
// a request that stores a head beside its answer: it goes on without a store that gives up (lock_timeout, SQLSTATE
// 55P03), and the next read or webhook stores the head. A store without a budget waits for the pull request's own lock
// as long as another transaction holds it.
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
	// A transaction that began no budget reads its end as null, or as empty on a connection that has had one. 0 would wait
	// without end.
	restOfLockBudget = `select set_config('lock_timeout', case
		when nullif(current_setting('dispatch.lock_budget_ends', true), '') is null
			then (select reset_val from pg_settings where name = 'lock_timeout')
		else greatest(1, current_setting('dispatch.lock_budget_ends')::bigint
			- (extract(epoch from clock_timestamp()) * 1000)::bigint)::text end, true)`
)

// queueWait queues the wait that queue queues, under what is left of the budget, and leaves the rest to the statements
// after it.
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

// finishAttempt charges the budget with the whole time of an attempt that began with before left. Its later statements wait
// for locks as well, in triggers too, and nothing here can tell such a wait from their work.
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

// endWith leaves nothing of the budget where err is the end of a lock wait, which can be one after the pull request's own.
func (b *lockBudget) endWith(err error) {
	if b != nil && store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		b.mu.Lock()
		defer b.mu.Unlock()
		b.left = 0
	}
}

// queueEndOfItemLocksBound ends the bound of store.NewItemLocksSQL: the statements after it wait as those before it did.
func queueEndOfItemLocksBound(ctx context.Context, batch *pgx.Batch) {
	if lockBudgetOf(ctx) == nil {
		batch.Queue(store.EndNewItemLocksBound)
		return
	}
	batch.Queue(restOfLockBudget)
}
