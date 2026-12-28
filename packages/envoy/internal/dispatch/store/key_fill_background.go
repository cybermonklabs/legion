package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/clock"
)

// ErrKeyFillPaused is FillKeysInBackground stopping before a batch because key_fill_control holds it paused.
var ErrKeyFillPaused = errors.New("the key fill is paused")

type aroundBatch func(ctx context.Context, batch func() (bool, error)) (bool, error)

// KeyFillWait answers how long to sleep after a batch: for the duty and the write-ahead log rate that key_fill_control held
// before the batch, the batch's duration and the write-ahead log that the whole cluster wrote during it.
type KeyFillWait func(duty float64, walBytesPerSecond int64, elapsed time.Duration, walBytes int64) time.Duration

// FillKeysInBackground is FillKeys under the operator's pause and pace. It reads key_fill_control before each
// batch, and returns ErrKeyFillPaused while the fill is paused. After each batch, whether or not it failed, it
// sleeps on c for what wait answers.
func (s *Store) FillKeysInBackground(ctx context.Context, log *slog.Logger, c clock.Clock, wait KeyFillWait) error {
	fills, around := rowSecurityKeyFills(), s.pausedAndPaced(c, wait)
	for index := range fills {
		fills[index].around = around
	}
	return s.fillKeys(ctx, log, RowSecurityClasses, fills)
}

func (s *Store) pausedAndPaced(c clock.Clock, wait KeyFillWait) aroundBatch {
	return func(ctx context.Context, batch func() (bool, error)) (bool, error) {
		var paused bool
		var duty float64
		var walBytesPerSecond int64
		var start string
		if err := s.Pool.QueryRow(ctx, `select paused, duty, wal_bytes_per_second, pg_current_wal_insert_lsn()::text from key_fill_control`).
			Scan(&paused, &duty, &walBytesPerSecond, &start); err != nil {
			return false, fmt.Errorf("read the key fill's pause and pace: %w", progressRowGone(ErrKeyFillsGone, err))
		}
		if paused {
			return false, ErrKeyFillPaused
		}
		began := c.Now()
		done, batchErr := batch()
		elapsed := c.Now().Sub(began)
		var walBytes int64
		if err := s.Pool.QueryRow(ctx, `select pg_wal_lsn_diff(pg_current_wal_insert_lsn(), $1::pg_lsn)::bigint`, start).Scan(&walBytes); err != nil {
			return false, errors.Join(batchErr, fmt.Errorf("read the write-ahead log after a key fill batch: %w", err))
		}
		if err := c.Sleep(ctx, wait(duty, walBytesPerSecond, elapsed, walBytes)); err != nil {
			return false, err
		}
		return done, batchErr
	}
}

func (s *Store) walkAttempt(ctx context.Context, walk blockWalk, step *blockStep) (bool, error) {
	if walk.around == nil {
		return s.walkBatch(ctx, walk, step)
	}
	return walk.around(ctx, func() (bool, error) { return s.walkBatch(ctx, walk, step) })
}
