package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
)

// SessionTuplesPollInterval is the idle interval of the persistent session tuple worker.
const SessionTuplesPollInterval = time.Second

// DrainSessionTuplesInBackground drains marked sessions, independently of the key fill's pause.
// Public-only databases use wait's fill pace after each step; privacy preparations, private projects,
// and restricted members disable that pace. The caller runs another pass at SessionTuplesPollInterval.
func (s *Store) DrainSessionTuplesInBackground(ctx context.Context, log *slog.Logger, c clock.Clock, wait func(time.Duration, int64) time.Duration) error {
	ctx = WithSystemWork(ctx)
	var after *string
	for {
		var session string
		err := s.Pool.QueryRow(ctx, `select session_id from public.session_tuple_marks where ($1::text is null or session_id > $1) order by session_id limit 1`, after).Scan(&session)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read a session tuple mark: %w", err)
		}
		for {
			var start string
			if err := s.Pool.QueryRow(ctx, `select pg_current_wal_insert_lsn()::text`).Scan(&start); err != nil {
				return err
			}
			began := c.Now()
			state, stepErr := s.StepSessionTuples(ctx, session)
			elapsed := c.Now().Sub(began)
			var urgent bool
			var walBytes int64
			if err := s.Pool.QueryRow(ctx, `select
				exists (select from public.projects where visibility = 'private')
				or exists (select from public.people where member_kind = 'restricted')
				or exists (select from (select distinct on(project_key) state from public.project_privacy_preparations order by project_key, revision desc) latest where state in ('preparing', 'committed')),
				pg_wal_lsn_diff(pg_current_wal_insert_lsn(), $1::pg_lsn)::bigint`, start).Scan(&urgent, &walBytes); err != nil {
				return errors.Join(stepErr, err)
			}
			if !urgent {
				if err := c.Sleep(ctx, wait(elapsed, walBytes)); err != nil {
					return errors.Join(stepErr, err)
				}
			}
			if stepErr != nil {
				log.Warn("dispatch: session tuple step failed", "session", session, "error", stepErr)
				break
			}
			if !state.Marked {
				break
			}
		}
		after = &session
	}
}

// RunSessionTuplesInBackground checks for marks at a fixed interval until ctx ends.
// It runs independently of all finite fills and requires no process-wide lease: each step locks its mark.
func (s *Store) RunSessionTuplesInBackground(ctx context.Context, log *slog.Logger, c clock.Clock, wait func(time.Duration, int64) time.Duration) {
	for ctx.Err() == nil {
		if err := s.DrainSessionTuplesInBackground(ctx, log, c, wait); err != nil && ctx.Err() == nil {
			log.Error("dispatch: session tuple walk failed", "error", err)
		}
		if c.Sleep(ctx, SessionTuplesPollInterval) != nil {
			return
		}
	}
}
