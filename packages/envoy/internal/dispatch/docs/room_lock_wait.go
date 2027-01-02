package docs

import (
	"container/list"
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roomwork"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"golang.org/x/sync/semaphore"
)

const (
	lockWaitPlaces   = 8
	lockRetryPlaces  = 6
	lockWaitSlice    = 10 * time.Millisecond
	lockWaitSliceMax = 2 * time.Second
	lockRetryRound   = 3 * time.Second
)

var lockWaitBackoff = retry.Backoff{Base: lockWaitSlice, Cap: lockWaitSliceMax}

type roomLockWaits struct {
	begin     func(context.Context) (pgx.Tx, error)
	logger    func() *slog.Logger
	lockWaits *semaphore.Weighted
	retries   *semaphore.Weighted
	mu        sync.Mutex
	retrying  list.List
}

func newRoomLockWaits(database *store.Store, logger func() *slog.Logger) *roomLockWaits {
	return &roomLockWaits{
		begin:     database.Pool.Begin,
		logger:    logger,
		lockWaits: semaphore.NewWeighted(lockWaitPlaces),
		retries:   semaphore.NewWeighted(lockRetryPlaces),
	}
}

func (r *roomLockWaits) underLock(ctx context.Context, work string, lock func(tx pgx.Tx) error, held func(ctx context.Context, tx pgx.Tx) error) error {
	return roomwork.Wait(ctx, func() error {
		locked, err := r.tryUnderLock(ctx, lockWaitSlice, work, lock, held)
		if locked || err != nil {
			return err
		}
		r.mu.Lock()
		retry := r.retrying.PushBack(struct{}{})
		r.mu.Unlock()
		defer func() {
			r.mu.Lock()
			r.retrying.Remove(retry)
			r.mu.Unlock()
		}()
		for wait := lockWaitBackoff.Next(lockWaitSlice); ; wait = lockWaitBackoff.Next(wait) {
			if locked, err := r.retryUnderLock(ctx, retry, wait, work, lock, held); locked || err != nil {
				return err
			}
		}
	})
}

func (r *roomLockWaits) retryUnderLock(
	ctx context.Context, retry *list.Element, wait time.Duration, work string, lock func(tx pgx.Tx) error, held func(context.Context, pgx.Tx) error,
) (locked bool, err error) {
	if err := r.retries.Acquire(ctx, 1); err != nil {
		return false, err
	}
	defer r.retries.Release(1)
	r.mu.Lock()
	full := r.retrying.Front() == retry
	share := lockRetryRound * (lockRetryPlaces - 1) / time.Duration(r.retrying.Len())
	r.mu.Unlock()
	if full {
		wait = lockWaitSliceMax
		defer func() {
			r.mu.Lock()
			r.retrying.MoveToBack(retry)
			r.mu.Unlock()
		}()
	} else {
		wait = max(min(wait, share), lockWaitSlice)
	}
	return r.tryUnderLock(ctx, wait, work, lock, held)
}

func (r *roomLockWaits) tryUnderLock(
	ctx context.Context, wait time.Duration, work string, lock func(tx pgx.Tx) error, held func(context.Context, pgx.Tx) error,
) (locked bool, err error) {
	if err := r.lockWaits.Acquire(ctx, 1); err != nil {
		return false, err
	}
	defer r.lockWaits.Release(1)
	begun := time.Now()
	bounded, cancel := context.WithDeadline(ctx, begun.Add(store.ServerTransactionBound))
	defer cancel()
	tx, err := r.begin(bounded)
	if err != nil {
		return false, err
	}
	defer rollbackBackgroundTx(ctx, tx)
	if err := store.LimitTransactionToDeadline(bounded, tx); err != nil {
		return false, fmt.Errorf("set the transaction limit for %s: %w", work, err)
	}
	if _, err := tx.Exec(ctx, `select set_config('lock_timeout', $1, true)`, fmt.Sprintf("%dms", wait.Milliseconds())); err != nil {
		return false, fmt.Errorf("bound a wait for a document's lock: %w", err)
	}
	err = lock(tx)
	if store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := store.LimitTransactionToDeadline(bounded, tx); err != nil {
		return true, fmt.Errorf("end the lock wait's slice for %s: %w", work, err)
	}
	return true, r.runHeld(ctx, begun, work, tx, held)
}

func (r *roomLockWaits) runHeld(ctx context.Context, begun time.Time, work string, tx pgx.Tx, held func(context.Context, pgx.Tx) error) error {
	limited, cancel := context.WithDeadline(ctx, begun.Add(store.ServerTransactionBound))
	defer cancel()
	err := held(limited, tx)
	if err == nil || limited.Err() == nil || ctx.Err() != nil {
		return err
	}
	store.ReportDeadline(limited, r.logger(), store.ServerTransactionBound, work)
	return fmt.Errorf("%w: %s did not end within %s of its transaction's start: %w", store.ErrLimitReached, work, store.ServerTransactionBound, err)
}

func (s *Service) waitRoomSettlement(ctx context.Context, room string) error {
	return s.roomReread.locks.underLock(ctx, "the wait for a document's settlement", func(tx pgx.Tx) error {
		return lockDocumentRoom(ctx, tx, room)
	}, func(context.Context, pgx.Tx) error { return nil })
}
