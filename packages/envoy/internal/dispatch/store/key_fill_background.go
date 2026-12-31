package store

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
)

var (
	// ErrKeyFillPaused is FillKeysInBackground stopping before a batch because key_fill_control holds it paused.
	ErrKeyFillPaused = errors.New("the key fill is paused")
	// ErrKeyFillUnwatched is an ErrKeyFillPaused because key_fill_control.watched_until has passed.
	ErrKeyFillUnwatched = fmt.Errorf("%w: its watch has ended", ErrKeyFillPaused)
	// ErrKeyFillOlderServer is the key fill stopping before a batch because a server runs that does not record a session's
	// use. What such a server writes behind the fill lacks the project of a session that nobody recorded.
	ErrKeyFillOlderServer = errors.New("the key fill stopped itself, because a server runs that does not record a session's use")
)

const keyFillUnwatched = `coalesce(watched_until < now(), false)`

type aroundBatch func(ctx context.Context, batch func() (bool, error)) (bool, error)

// KeyFillWait answers how long to sleep after a batch: for the duty and the write-ahead log rate that key_fill_control held
// before the batch, the batch's duration and the write-ahead log that the whole cluster wrote during it.
type KeyFillWait func(duty float64, walBytesPerSecond int64, elapsed time.Duration, walBytes int64) time.Duration

// FillKeysInBackground gives the rows stored before their table had key columns what they belong to.
// It commits batches of blocks, or parts of a block that does not fit, and records each batch's
// counts and completed blocks in key_fills. A later call repeats any partly filled block.
// A table is done after a walk over all its blocks finds no row left to fill.
//
// It runs under the operator's pause and pace: it reads key_fill_control before each batch, and returns
// ErrKeyFillPaused while the fill is paused and ErrKeyFillUnwatched once its watch has ended. After
// each batch, whether or not it failed, it sleeps on c for what wait answers. It writes no batch of graph_tuples while a
// session tuple mark is left.
func (s *Store) FillKeysInBackground(ctx context.Context, log *slog.Logger, c clock.Clock, wait KeyFillWait) error {
	return s.fillKeys(ctx, log, RowSecurityClasses, inBackground(rowSecurityKeyFills(), s.keyFillTurn(), s.inTurn(c, s.pausedAndPaced(c, wait))))
}

func inBackground(fills []keyFill, turn string, around aroundBatch) []keyFill {
	for index := range fills {
		fills[index].around, fills[index].afterMarks, fills[index].turn = around, fills[index].table == filledLast, turn
	}
	return fills
}

func (s *Store) noSessionTupleMark(log *slog.Logger, table string) func(context.Context) error {
	var said time.Time
	return func(ctx context.Context) error {
		var marks int64
		var oldest string
		var madeAt time.Time
		err := s.Pool.QueryRow(ctx, `select count(*) over (), session_id, made_at from public.session_tuple_marks order by made_at, session_id limit 1`).
			Scan(&marks, &oldest, &madeAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read the session tuple marks before a key fill batch: %w", err)
		}
		if now := s.clk().Now(); said.IsZero() || now.Sub(said) >= keyFillProgressEvery {
			said = now
			log.Info("dispatch: the key fill waits until no session tuple mark is left", "table", table, "marks", marks, "oldest", oldest, "made_at", madeAt)
		}
		return errSessionTupleMarkLeft
	}
}

func (s *Store) pausedAndPaced(c clock.Clock, wait KeyFillWait) aroundBatch {
	return func(ctx context.Context, batch func() (bool, error)) (bool, error) {
		var paused, unwatched bool
		var duty float64
		var walBytesPerSecond int64
		var start string
		if err := s.Pool.QueryRow(ctx, `select paused, `+keyFillUnwatched+`, duty, wal_bytes_per_second, pg_current_wal_insert_lsn()::text from key_fill_control`).
			Scan(&paused, &unwatched, &duty, &walBytesPerSecond, &start); err != nil {
			return false, fmt.Errorf("read the key fill's pause and pace: %w", ProgressRowGone(ErrKeyFillsGone, err))
		}
		if paused {
			return false, ErrKeyFillPaused
		}
		if unwatched {
			return false, ErrKeyFillUnwatched
		}
		began := c.Now()
		done, batchErr := batch()
		if stopsKeyFill(batchErr) {
			return false, batchErr
		}
		elapsed := c.Now().Sub(began)
		var walBytes int64
		if err := s.Pool.QueryRow(ctx, `select pg_wal_lsn_diff(pg_current_wal_insert_lsn(), $1::pg_lsn)::bigint`, start).Scan(&walBytes); err != nil {
			return false, errors.Join(batchErr, fmt.Errorf("read the write-ahead log after a key fill batch: %w", err))
		}
		pause := max(wait(duty, walBytesPerSecond, elapsed, walBytes), elapsed)
		if err := s.restForAll(ctx, s.keyFillTurn(), pause, batchErr); err != nil {
			return false, errors.Join(batchErr, err)
		}
		if err := c.Sleep(ctx, pause); err != nil {
			return false, err
		}
		return done, batchErr
	}
}

func stopsKeyFill(err error) bool {
	return errors.Is(err, ErrKeyFillStrayed) || errors.Is(err, ErrKeyFillOlderServer)
}

func (s *Store) besideRecordingServers(around aroundBatch) aroundBatch {
	if around == nil {
		around = func(_ context.Context, batch func() (bool, error)) (bool, error) { return batch() }
	}
	return func(ctx context.Context, batch func() (bool, error)) (bool, error) {
		return around(ctx, func() (bool, error) {
			if err := s.everyServerRecordsSessions(ctx); err != nil {
				return false, err
			}
			return batch()
		})
	}
}

func (s *Store) everyServerRecordsSessions(ctx context.Context) error {
	var instance, commit string
	var started time.Time
	err := s.Pool.QueryRow(ctx, `select p.instance::text, p.commit, p.started_at from public.server_processes p
		where not exists (select from public.server_process_session_recording r where r.instance = p.instance and r.session_recording = 1)
		order by p.started_at, p.instance limit 1`).Scan(&instance, &commit, &started)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("read whether every server records a session's use: %w", err)
	}
	return fmt.Errorf("%w: instance %s, commit %s, started at %s", ErrKeyFillOlderServer, instance, cmp.Or(commit, "unknown"), started.UTC().Format(time.RFC3339Nano))
}

func (s *Store) walkAttempt(ctx context.Context, walk blockWalk, step *blockStep) (bool, error) {
	batch := func() (bool, error) {
		if walk.ready != nil {
			if err := walk.ready(ctx); err != nil {
				return false, err
			}
		}
		return s.walkBatch(ctx, walk, step)
	}
	if walk.around == nil {
		return batch()
	}
	return walk.around(ctx, batch)
}
