package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The wait before the drive appends (R8's "Before step 4"): the server's Legion state intake has
// read the stand-in whole once and recorded the read (legion_reads).

// pollEvery is how often the wait reads the server's state.
const pollEvery = 5 * time.Second

type readState struct {
	ok bool
	at *time.Time
}

func waitForRead(ctx context.Context, r *report, pool *store.Pool, project string, timeout time.Duration) error {
	started := time.Now()
	held := false
	for {
		state, err := readDaemonRead(ctx, pool, project)
		if err != nil {
			return err
		}
		fmt.Printf("WAIT %s after %s: %s\n", time.Now().UTC().Format(time.RFC3339), time.Since(started).Round(time.Second), state.summary())
		if state.ok && held {
			r.result("catchup seconds=%.0f %s", time.Since(started).Seconds(), state.summary())
			return nil
		}
		held = state.ok
		if !held {
			owed := fmt.Sprintf("a good read of %s's daemon (the stand-in)", project)
			fmt.Printf("WAIT still owed: %s\n", owed)
			if time.Since(started) > timeout {
				return fmt.Errorf("%s after %s", owed, timeout)
			}
		}
		if err := clock.Real().Sleep(ctx, pollEvery); err != nil {
			return err
		}
	}
}

func readDaemonRead(ctx context.Context, pool *store.Pool, project string) (readState, error) {
	var state readState
	err := pool.QueryRow(ctx, `select ok, read_at from legion_reads where project = $1 order by read_at desc limit 1`, project).
		Scan(&state.ok, &state.at)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return readState{}, fmt.Errorf("read the newest read of %s's daemon: %w", project, err)
	}
	return state, nil
}

// summary is one line of the state.
func (s readState) summary() string {
	if s.at == nil {
		return "daemon_read=none"
	}
	return fmt.Sprintf("daemon_read=%s ok=%t", s.at.UTC().Format(time.RFC3339), s.ok)
}
