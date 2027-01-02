package store

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
)

const batchTurnKey int64 = 8150071

const leastRest = 1.0 / 3

func restAfter(elapsed, paced time.Duration) time.Duration {
	return max(paced, time.Duration(float64(elapsed)*leastRest))
}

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

type walkedBlocks struct{ table, first, past string }

const (
	waitsForMigration = "a migration"
	waitsForRowOf     = "a row of "
	allOfWaitsFor     = `select string_agg(line, E'\n' order by place) from unnest(string_to_array(waits_for, E'\n')) with ordinality held(line, place)`
	linesOfWaitsFor   = allOfWaitsFor + `
		where line <> '` + waitsForMigration + `'`
)

func endBatchTurn(ctx context.Context, tx pgx.Tx, by string, walked walkedBlocks) error {
	if _, err := tx.Exec(ctx, `update key_fill_control set rest_by = $1,
		rest_until = clock_timestamp() + (clock_timestamp() - transaction_timestamp()) * greatest($5::double precision, 1 / duty - 1),
		waits_for = (`+linesOfWaitsFor+` and (starts_with(line, '`+waitsForRowOf+`' || $2::text || ', (')
			and substring(line from '\(\d+,\d+\)')::tid >= nullif($3::text, '')::tid
			and substring(line from '\(\d+,\d+\)')::tid < nullif($4::text, '')::tid) is not true)`,
		by, walked.table, walked.first, walked.past, leastRest); err != nil {
		return fmt.Errorf("leave a rest after a batch: %w", err)
	}
	return nil
}

func (s *Store) waitForRow(ctx context.Context, unfinished *unfinishedRowError, leftOut string) error {
	place, _, _ := strings.Cut(unfinished.row, " ")
	if !strings.HasPrefix(place, "(") {
		return nil
	}
	row := waitsForRowOf + unfinished.table + ", "
	if _, err := s.Pool.Exec(ctx, `update key_fill_control set waits_for = concat_ws(E'\n', (`+linesOfWaitsFor+` and not starts_with(line, $1)), $2::text)`,
		row+place, row+unfinished.row+", "+unfinished.reason+"; until it is filled, the fill leaves out "+leftOut+" and every table that takes keys from it"); err != nil {
		return fmt.Errorf("note the row that the key fill passes over: %w", err)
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
		if _, err := s.Pool.Exec(ctx, `update key_fill_control set waits_for = concat_ws(E'\n', $1::text, waits_for)
			where split_part(waits_for, E'\n', 1) is distinct from $1::text`, waitsForMigration); err != nil {
			return false, fmt.Errorf("note that the key fill waits for a migration: %w", err)
		}
	case !errors.Is(refused, errOthersTurn):
		return false, refused
	}
	return true, c.Sleep(ctx, keyFillPause)
}
