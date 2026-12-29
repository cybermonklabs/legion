package docs

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs/roomwork"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	lockWaitPlaces   = 8
	lockRetryPlaces  = 6
	lockWaitSlice    = 10 * time.Millisecond
	lockWaitSliceMax = 2 * time.Second
	lockRetryRound   = 3 * time.Second
)

func (r *roomReread) underLock(ctx context.Context, lock, held func(tx pgx.Tx) error) error {
	return roomwork.Wait(ctx, func() error {
		locked, err := r.tryUnderLock(ctx, lockWaitSlice, lock, held)
		if locked || err != nil {
			return err
		}
		r.retrying.Add(1)
		defer r.retrying.Add(-1)
		for wait := lockWaitSlice; ; {
			share := lockRetryRound * lockRetryPlaces / time.Duration(r.retrying.Load())
			wait = max(min(2*wait, lockWaitSliceMax, share), lockWaitSlice)
			if locked, err := r.retryUnderLock(ctx, wait, lock, held); locked || err != nil {
				return err
			}
		}
	})
}

func (r *roomReread) retryUnderLock(ctx context.Context, wait time.Duration, lock, held func(tx pgx.Tx) error) (locked bool, err error) {
	if err := r.retries.Acquire(ctx, 1); err != nil {
		return false, err
	}
	defer r.retries.Release(1)
	return r.tryUnderLock(ctx, wait, lock, held)
}

func (r *roomReread) tryUnderLock(ctx context.Context, wait time.Duration, lock, held func(tx pgx.Tx) error) (locked bool, err error) {
	if err := r.lockWaits.Acquire(ctx, 1); err != nil {
		return false, err
	}
	defer r.lockWaits.Release(1)
	tx, err := r.service.store.Pool.Begin(ctx)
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
	return s.roomReread.underLock(ctx, func(tx pgx.Tx) error {
		return lockDocumentRoom(ctx, tx, room)
	}, func(pgx.Tx) error { return nil })
}
