//go:build testhooks

package messagedrop_test

import (
	"cmp"
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/messagedrop"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const commit = "this-build"

func drop(t *testing.T, database *store.Store) messagedrop.Comparison {
	t.Helper()
	compared, err := messagedrop.Drop(testwait.Context(t), database, commit)
	if err != nil {
		t.Fatalf("drop: %v", err)
	}
	return compared
}

const tablesStand = `select to_regclass('public.messages') is not null`

const startedSteps = `select coalesce(string_agg(table_name, ', ' order by table_name), '') from key_fills where started_at is not null`

const stateOfThePause = `select concat_ws(' ', case when paused then 'paused' else 'goes on' end, coalesce(stopped_because, '-')) from key_fill_control`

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
	return read[string](t, database, stateOfThePause)
}

const endedSteps = `select count(*)::int from key_fills where table_name = any($1) and started_at is not null and done_at is not null`

func TestTheTablesStandWhileAStepOfTheMessagesIsOpen(t *testing.T) {
	t.Parallel()
	database := migrated(t, "fill_in_events.sql")
	run(t, database, `update key_fills set started_at = null, done_at = null where table_name = any($1)`, store.StepsOfMessages())
	run(t, database, `create function no_step_ends() returns trigger language plpgsql as $$ begin raise exception 'no step ends now'; end $$`)
	run(t, database, `create trigger no_step_ends before insert or update on key_fills for each row execute function no_step_ends()`)
	ctx, stop := context.WithCancel(testwait.Context(t))
	defer stop()
	wake, ended := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(ended)
		messagedrop.Run(ctx, database, commit, time.Hour, wake)
	}()
	afterATry := func() {
		t.Helper()
		select {
		case wake <- struct{}{}:
		case <-ctx.Done():
			t.Fatal("Run takes no wake")
		}
	}
	afterATry()
	if stand, steps := read[bool](t, database, tablesStand), read[int](t, database, endedSteps, store.StepsOfMessages()); !stand || steps != 0 {
		t.Fatalf("where no step can end, %d have ended and the tables stand: %t, want 0 and true", steps, stand)
	}
	run(t, database, `drop trigger no_step_ends on key_fills`)
	afterATry()
	testwait.Until(t, "the tables to go", func() (bool, bool) {
		stand := read[bool](t, database, tablesStand)
		return stand, !stand
	})
	if steps := read[int](t, database, endedSteps, store.StepsOfMessages()); steps != len(store.StepsOfMessages()) {
		t.Errorf("once the tables are gone, %d steps have ended, want %d", steps, len(store.StepsOfMessages()))
	}
	stop()
	testwait.Receive(t, "Run", ended)
}

const theFillOfPosts = 20270101140100

func beginCommentsAgain(t *testing.T, database *store.Store) {
	t.Helper()
	text, err := store.MigrationText(theFillOfPosts)
	if err != nil {
		t.Fatal(err)
	}
	if err := storetest.RunScript(t.Context(), database.Pool, text); err != nil {
		t.Fatalf("run the file of the direct posts: %v", err)
	}
	const begunAgain = `select string_agg(table_name, ' ' order by table_name) from key_fills where started_at is not null and done_at is null and table_name not like 'message%'`
	if steps, state := read[string](t, database, begunAgain), read[string](t, database, stateOfThePause); steps != "comments" || state != "paused -" {
		t.Fatalf("the file of the direct posts begins %q again and leaves the fill %s", steps, state)
	}
}

func TestTheFillIsAsItWasOnceTheTablesAreGone(t *testing.T) {
	t.Parallel()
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
		database := released(t, "release_one_rows.sql")
		before := read[string](t, database, startedSteps)
		if err := database.Migrate(t.Context()); err != nil {
			t.Fatal(err)
		}
		if state := stateAfterRun(t, database); state != "paused -" {
			t.Errorf("the fill is now: %s", state)
		}
		if after := read[string](t, database, startedSteps); after != before {
			t.Errorf("the fill has the started steps %q, want %q as before the migration", after, before)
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
	t.Run("one that the file of the direct posts had paused", func(t *testing.T) {
		t.Parallel()
		database := released(t, "release_one_rows.sql")
		run(t, database, `update key_fill_control set paused = false`)
		run(t, database, `insert into key_fills (table_name, started_at, done_at) values ('comments', now(), now())`)
		beginCommentsAgain(t, database)
		if err := database.Migrate(t.Context()); err != nil {
			t.Fatal(err)
		}
		if state := stateAfterRun(t, database); state != "paused -" {
			t.Errorf("the fill is now: %s", state)
		}
		if left := read[bool](t, database, `select started_at is not null and done_at is null from key_fills where table_name = 'comments'`); !left {
			t.Error("the step of the comments does not wait for the start of the fill")
		}
		run(t, database, `update key_fill_control set paused = false`)
		if err := database.FillKeysInBackground(testwait.Context(t), slog.New(slog.DiscardHandler), clock.Real(),
			func(float64, int64, time.Duration, int64) time.Duration { return 0 }); err != nil {
			t.Fatalf("the fill does not go on after its start: %v", err)
		}
	})
	t.Run("the stops of an older build", func(t *testing.T) {
		t.Parallel()
		database := migrated(t, "release_one_rows.sql")
		drop(t, database)
		ctx, stop := context.WithCancel(testwait.Context(t))
		defer stop()
		wake, ended := make(chan struct{}), make(chan struct{})
		go func() {
			defer close(ended)
			messagedrop.Run(ctx, database, commit, time.Hour, wake)
		}()
		for _, fill := range []struct{ stopped, want string }{
			{`the key fill cannot run its step comment_deliveries_error_receipts: SQLSTATE 42P01: relation "public.messages" does not exist`, "goes on -"},
			{`the key fill cannot run its step comment_deliveries_error_author: SQLSTATE 42P01: relation "message_deliveries" does not exist`, "goes on -"},
			{`the key fill cannot run its step asks: SQLSTATE 42703: column o.message_id does not exist`, "goes on -"},
			{`the key fill cannot run its step asks: SQLSTATE 42P01: relation "public.messages_of_another" does not exist`, ""},
			{`the key fill cannot run its step asks: SQLSTATE 42P01: relation "public.issues" does not exist`, ""},
			{`the key fill cannot run its step asks: SQLSTATE 42501: permission denied for table messages`, ""},
			{"", "paused -"},
		} {
			if _, err := database.Pool.Exec(ctx, `update key_fill_control set paused = true, stopped_because = nullif($1, '')`, fill.stopped); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				select {
				case wake <- struct{}{}:
				case <-ctx.Done():
					t.Fatal("Run takes no wake")
				}
			}
			if state, want := read[string](t, database, stateOfThePause), cmp.Or(fill.want, "paused "+fill.stopped); state != want {
				t.Errorf("a fill that stopped with %q is now: %s, want: %s", fill.stopped, state, want)
			}
		}
		stop()
		testwait.Receive(t, "Run", ended)
	})
}
