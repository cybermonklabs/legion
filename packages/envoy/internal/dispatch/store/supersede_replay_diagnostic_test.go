package store

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func supersedeReplayStage(t *testing.T, history, stage string) func(error) {
	if !strings.HasSuffix(t.Name(), "/the_embedded_set") {
		return func(error) {}
	}
	start := time.Now()
	fmt.Fprintf(os.Stderr, "supersede-replay at=%s history=%q stage=%q event=begin\n", start.UTC().Format(time.RFC3339Nano), history, stage)
	return func(err error) {
		fmt.Fprintf(os.Stderr, "supersede-replay at=%s history=%q stage=%q event=end elapsed=%s error=%v\n", time.Now().UTC().Format(time.RFC3339Nano), history, stage, time.Since(start), err)
	}
}

func supersedeReplayObserve(t *testing.T, copies *supersedeCopies) func() {
	if !strings.HasSuffix(t.Name(), "/the_embedded_set") {
		return func() {}
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		conn, err := pgx.Connect(ctx, copies.admin.String())
		if err != nil {
			fmt.Fprintf(os.Stderr, "supersede-replay observer connect error=%v\n", err)
			return
		}
		defer conn.Close(context.Background())
		tick := time.NewTicker(500 * time.Millisecond)
		defer tick.Stop()
		for range 120 {
			readCtx, stop := context.WithTimeout(ctx, 400*time.Millisecond)
			var checkpoints, activity, progress string
			err := conn.QueryRow(readCtx, `select row_to_json(c)::text,
				coalesce((select jsonb_agg(to_jsonb(a)) from (
					select pid, datname, state, backend_type, wait_event_type, wait_event,
						pg_blocking_pids(pid) as blockers, left(query, 256) as query
					from pg_stat_activity where pid <> pg_backend_pid() and state <> 'idle'
					order by pid limit 24) a), '[]'::jsonb)::text,
				coalesce((select jsonb_agg(to_jsonb(p)) from pg_stat_progress_create_index p), '[]'::jsonb)::text
				from pg_stat_checkpointer c`).Scan(&checkpoints, &activity, &progress)
			stop()
			fmt.Fprintf(os.Stderr, "supersede-replay at=%s observer checkpoints=%s activity=%s progress=%s error=%v\n", time.Now().UTC().Format(time.RFC3339Nano), checkpoints, activity, progress, err)
			if err != nil {
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	}()
	return func() { cancel(); <-done }
}
