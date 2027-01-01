package messagedrop_test

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/messagedrop"
	"github.com/sjawhar/envoy/internal/testwait"
)

// stateAfterRun runs the step beside the test until the tables are gone and its last look at the fill is over.
func stateAfterRun(t *testing.T, database *store.Store) string {
	t.Helper()
	ctx, stop := context.WithCancel(testwait.Context(t))
	defer stop()
	wake, ended := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(ended)
		messagedrop.Run(ctx, database, commit, time.Hour, wake)
	}()
	testwait.Until(t, "the tables to go", func() (bool, bool) {
		stand := read[bool](t, database, tablesStand)
		return stand, !stand
	})
	select {
	case wake <- struct{}{}:
	case <-ctx.Done():
		t.Fatal("Run takes no wake after the drop")
	}
	stop()
	testwait.Receive(t, "Run", ended)
	return read[string](t, database, `select concat_ws(' ', case when paused then 'paused' else 'goes on' end, coalesce(stopped_because, '-')) from key_fill_control`)
}

func TestTheFillIsAsItWasOnceTheTablesAreGone(t *testing.T) {
	t.Parallel()
	const begun = `select count(*)::int from key_fills where started_at is not null`
	t.Run("one that stood in events", func(t *testing.T) {
		t.Parallel()
		database := migrated(t, "fill_in_events.sql")
		if state := stateAfterRun(t, database); state != "goes on -" {
			t.Errorf("the fill is now: %s", state)
		}
		if err := database.FillKeysInBackground(testwait.Context(t), slog.New(slog.DiscardHandler), clock.Real(),
			func(float64, int64, time.Duration, int64) time.Duration { return 0 }); err != nil {
			t.Fatalf("the fill does not go on: %v", err)
		}
		if left := read[string](t, database, `select coalesce(string_agg(table_name, ', '), '') from key_fills where done_at is null`); left != "" {
			t.Errorf("the fill ended and these steps have not: %s", left)
		}
	})
	t.Run("one that had not begun", func(t *testing.T) {
		t.Parallel()
		database := migrated(t, "release_one_rows.sql")
		if state := stateAfterRun(t, database); state != "paused -" {
			t.Errorf("the fill is now: %s", state)
		}
		if started := read[int](t, database, begun); started != 0 {
			t.Errorf("%d steps have a start", started)
		}
		run(t, database, `update key_fill_control set paused = false`)
	})
	t.Run("one that somebody had paused", func(t *testing.T) {
		t.Parallel()
		database := released(t, "fill_in_events.sql")
		run(t, database, `update key_fill_control set paused = true, stopped_because = null`)
		if err := database.Migrate(t.Context()); err != nil {
			t.Fatal(err)
		}
		if state := stateAfterRun(t, database); state != "paused -" {
			t.Errorf("the fill is now: %s", state)
		}
	})
}
