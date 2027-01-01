package docs

import (
	"container/list"
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/semaphore"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs/roomwork"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/retry"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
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
	store     *store.Store
	lockWaits *semaphore.Weighted
	retries   *semaphore.Weighted
	mu        sync.Mutex
	retrying  list.List
}

func newRoomLockWaits(database *store.Store) *roomLockWaits {
	return &roomLockWaits{
		store:     database,
		lockWaits: semaphore.NewWeighted(lockWaitPlaces),
		retries:   semaphore.NewWeighted(lockRetryPlaces),
	}
}

func (r *roomLockWaits) underLock(ctx context.Context, lock, held func(tx pgx.Tx) error) error {
	return roomwork.Wait(ctx, func() error {
		locked, err := r.tryUnderLock(ctx, lockWaitSlice, lock, held)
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
			if locked, err := r.retryUnderLock(ctx, retry, wait, lock, held); locked || err != nil {
				return err
			}
		}
	})
}

func (r *roomLockWaits) retryUnderLock(ctx context.Context, retry *list.Element, wait time.Duration, lock, held func(tx pgx.Tx) error) (locked bool, err error) {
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
	return r.tryUnderLock(ctx, wait, lock, held)
}

func (r *roomLockWaits) tryUnderLock(ctx context.Context, wait time.Duration, lock, held func(tx pgx.Tx) error) (locked bool, err error) {
	if err := r.lockWaits.Acquire(ctx, 1); err != nil {
		return false, err
	}
	defer r.lockWaits.Release(1)
	tx, err := r.store.Pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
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
	return true, held(tx)
}

func (s *Service) waitRoomSettlement(ctx context.Context, room string) error {
	return s.roomReread.locks.underLock(ctx, func(tx pgx.Tx) error {
		return lockDocumentRoom(ctx, tx, room)
	}, func(pgx.Tx) error { return nil })
}
