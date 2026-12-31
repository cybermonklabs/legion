package store

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
)

const batchTurnKey int64 = 8150071

var (
	errMigrationRuns = errors.New("a migration holds its key")
	errOthersTurn    = errors.New("another batch has its turn, or the rest after it")
)

// A turn names the process as well, because each sleeps through its own rest and keeps to that of every other.
func (s *Store) keyFillTurn() string { return "the key fill " + s.process() }

func (s *Store) sessionTuplesTurn() string { return "session tuples " + s.process() }

func (s *Store) process() string {
	s.processNamed.Do(func() { s.processName = rand.Text() })
	return s.processName
}

// takeBatchTurn gives a batch its turn, so the fill and the workers of the session tuple marks share one turn in the whole
// cluster, and nobody begins a batch until the rest has passed that the pace asks for after the last one. A batch gives
// way to the migrations: it takes the key of the migration runner shared and without waiting, and while a migration runs,
// the fill waits, says 'a migration' in key_fill_control.waits_for, and tries again each second (awaitTurn). The runner
// itself never queues for its key: it tries, and sleeps up to a second between two tries (pollSessionKey). While anything
// is private, a session tuple worker takes neither turn nor key, because a mark that waits for a migration would show or
// hide its rows wrongly for that long.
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
		rest_until = clock_timestamp() + (clock_timestamp() - transaction_timestamp()) * greatest(1, 1 / duty - 1)`, by); err != nil {
		return fmt.Errorf("leave a rest after a batch: %w", err)
	}
	return nil
}

// restForAll makes the rest after the last batch as long as pause for every process, so that they keep to one pace together.
// An attempt that never got its turn leaves no rest: it would keep out whoever it waits for.
func (s *Store) restForAll(ctx context.Context, by string, pause time.Duration, batchErr error) error {
	if by == "" || errors.Is(batchErr, errOthersTurn) || errors.Is(batchErr, errMigrationRuns) || errors.Is(batchErr, errSessionTupleMarkLeft) {
		return nil
	}
	if _, err := s.Pool.Exec(ctx, `update key_fill_control set rest_by = $1, rest_until = clock_timestamp() + $2::bigint * interval '1 microsecond'
		where rest_by is not distinct from $1 or coalesce(rest_until, '-infinity') < clock_timestamp()`, by, pause.Microseconds()); err != nil {
		return fmt.Errorf("leave the rest after a batch for every process: %w", err)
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
