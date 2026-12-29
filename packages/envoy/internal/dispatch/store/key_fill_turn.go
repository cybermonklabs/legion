package store

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
)

// batchTurnKey is the advisory key of whoever writes a batch: the background key fill, or a worker of the session tuple
// marks while everything is public. So there is one batch at a time in the whole cluster of servers.
const batchTurnKey int64 = 8150071

var (
	errMigrationRuns = errors.New("a migration holds its key")
	errOthersTurn    = errors.New("another batch has its turn, or the rest after it")
)

const keyFillTurn = "the key fill"

var sessionTuplesTurn = sync.OnceValue(func() string { return "session tuples " + rand.Text() })

// takeBatchTurn lets a batch begin only while no migration runs. The runner of the migrations never waits for its key: it
// tries, sleeps and tries again. So a batch leaves a rest behind that is as long as the batch took, and nobody else begins
// one until then. Whoever wrote the batch pauses at least as long by itself.
func takeBatchTurn(ctx context.Context, tx pgx.Tx, by string) error {
	var free, rests bool
	if err := tx.QueryRow(ctx, `select pg_try_advisory_xact_lock($1)`, batchTurnKey).Scan(&free); err != nil {
		return fmt.Errorf("take the turn of a batch: %w", err)
	}
	if !free {
		return errOthersTurn
	}
	if err := tx.QueryRow(ctx, `select exists (select from key_fill_control where rest_by <> $1 and rest_until > clock_timestamp())`, by).Scan(&rests); err != nil {
		return fmt.Errorf("read the rest after another batch: %w", err)
	}
	if rests {
		return errOthersTurn
	}
	if err := tx.QueryRow(ctx, `select pg_try_advisory_xact_lock_shared($1)`, migrationLockKey).Scan(&free); err != nil {
		return fmt.Errorf("take the key of the migrations beside a batch: %w", err)
	}
	if !free {
		return errMigrationRuns
	}
	return nil
}

func endBatchTurn(ctx context.Context, tx pgx.Tx, by string) error {
	if _, err := tx.Exec(ctx, `update key_fill_control set waits_for = null, rest_by = $1,
		rest_until = clock_timestamp() + (clock_timestamp() - transaction_timestamp())`, by); err != nil {
		return fmt.Errorf("leave a rest after a batch: %w", err)
	}
	return nil
}

func (s *Store) inTurn(c clock.Clock, around aroundBatch) aroundBatch {
	return func(ctx context.Context, batch func() (bool, error)) (bool, error) {
		for {
			done, err := around(ctx, batch)
			if again, err := s.awaitTurn(ctx, c, err); !again || err != nil {
				return done, err
			}
		}
	}
}

func (s *Store) awaitTurn(ctx context.Context, c clock.Clock, refused error) (again bool, err error) {
	switch {
	case errors.Is(refused, errMigrationRuns):
		if _, err := s.Pool.Exec(ctx, `update key_fill_control set waits_for = 'a migration' where waits_for is distinct from 'a migration'`); err != nil {
			return false, fmt.Errorf("note that the key fill waits for a migration: %w", err)
		}
	case !errors.Is(refused, errOthersTurn):
		return false, refused
	}
	return true, c.Sleep(ctx, keyFillPause)
}
