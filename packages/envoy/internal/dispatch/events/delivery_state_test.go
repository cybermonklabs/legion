package events

import (
	"context"
	"io/fs"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

func TestDeliveryStateSeedWaitsForALowerIDToCommit(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	if _, err := database.Pool.Exec(ctx, `alter table events disable trigger event_delivery_insert;
		update event_delivery_rollout set seeded = false, cursor_id = 0`); err != nil {
		t.Fatal(err)
	}
	writer, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback(context.Background())
	var lower, higher int64
	if err := writer.QueryRow(ctx, `insert into events (seq, type, actor, payload, notify)
		values (1, 'test.delivery_seed', '{"kind":"system","id":"test"}', '{}', false) returning id`).Scan(&lower); err != nil {
		t.Fatal(err)
	}
	if err := database.Pool.QueryRow(ctx, `insert into events (seq, type, actor, payload, notify)
		values (2, 'test.delivery_seed', '{"kind":"system","id":"test"}', '{}', false) returning id`).Scan(&higher); err != nil {
		t.Fatal(err)
	}
	if lower >= higher {
		t.Fatalf("lower id %d, higher id %d", lower, higher)
	}
	if _, err := database.Pool.Exec(ctx, `update event_delivery_rollout set through_id = $1`, higher); err != nil {
		t.Fatal(err)
	}
	horizon := NewHorizon(database.Pool)
	for range 2 {
		if done, err := SeedDeliveryState(ctx, database, horizon, 1); err != nil || done {
			t.Fatalf("seed while lower writer is open: done %t, %v", done, err)
		}
	}
	var cursor int64
	if err := database.Pool.QueryRow(ctx, `select cursor_id from event_delivery_rollout`).Scan(&cursor); err != nil || cursor >= lower {
		t.Fatalf("cursor %d passed uncommitted id %d: %v", cursor, lower, err)
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `alter table events enable trigger event_delivery_insert`); err != nil {
		t.Fatal(err)
	}
	for range 4 {
		done, err := SeedDeliveryState(ctx, database, horizon, 1)
		if err != nil {
			t.Fatal(err)
		}
		if done {
			var count int
			if err := database.Pool.QueryRow(ctx, `select count(*) from event_delivery_state where id = any($1::bigint[])`, []int64{lower, higher}).Scan(&count); err != nil || count != 2 {
				t.Fatalf("seeded %d of the two committed rows: %v", count, err)
			}
			return
		}
	}
	t.Fatal("seeding did not finish after both writers committed")
}

func TestDeliveryStateSeedResumesBoundedPagesAndKeepsTheBridgeCurrent(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	if _, err := database.Pool.Exec(ctx, `
		insert into events (seq, type, actor, payload, notify)
		select n, 'test.delivery_seed', '{"kind":"system","id":"test"}', '{}', false from generate_series(1, 5) n;
		delete from event_delivery_queue;
		delete from event_delivery_state;
		update event_delivery_rollout set cursor_id = 0, through_id = (select max(id) from events), seeded = false`); err != nil {
		t.Fatal(err)
	}
	var newest int64
	if err := database.Pool.QueryRow(ctx, `select max(id) from events`).Scan(&newest); err != nil {
		t.Fatal(err)
	}
	if done, err := database.SeedDeliveryState(ctx, newest, 2); err != nil || done {
		t.Fatalf("first page done %t: %v", done, err)
	}
	var count int
	if err := database.Pool.QueryRow(ctx, `select count(*) from event_delivery_state`).Scan(&count); err != nil || count != 2 {
		t.Fatalf("first bounded page copied %d rows: %v", count, err)
	}
	if _, err := database.Pool.Exec(ctx, `update events set published_at = now(), owed_keys = '{}', owed_seq = 5 where id = $1`, newest); err != nil {
		t.Fatal(err)
	}
	resumed := storetest.SecondProcess(t, database)
	for range 3 {
		done, err := resumed.SeedDeliveryState(ctx, newest, 2)
		if err != nil {
			t.Fatal(err)
		}
		if done {
			var equal bool
			if err := database.Pool.QueryRow(ctx, `select count(*) = 5 and bool_and(
				(e.published_at, e.owed_keys, e.owed_seq) is not distinct from (s.published_at, s.owed_keys, s.owed_seq))
				from events e join event_delivery_state s using (id)`).Scan(&equal); err != nil || !equal {
				t.Fatalf("resumed seed differs from legacy rows: %t, %v", equal, err)
			}
			return
		}
	}
	t.Fatal("bounded resumed seed did not finish")
}

func TestDeliveryStateSeedRejectsAnInvalidBatch(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	for _, size := range []int{0, -1, 1001} {
		if _, err := SeedDeliveryState(t.Context(), database, NewHorizon(database.Pool), size); err == nil {
			t.Fatalf("batch size %d was accepted", size)
		}
	}
}

func TestDeliveryStateSeedWaitsForAnOldPublisherUpdate(t *testing.T) {
	t.Parallel()
	for _, finish := range []string{"commit", "rollback"} {
		t.Run(finish, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			ctx := t.Context()
			var id int64
			if err := database.Pool.QueryRow(ctx, `insert into events (seq, type, actor, payload, notify)
				values (1, 'test.delivery_seed', '{"kind":"system","id":"test"}', '{}', false) returning id`).Scan(&id); err != nil {
				t.Fatal(err)
			}
			if _, err := database.Pool.Exec(ctx, `delete from event_delivery_queue;
				delete from event_delivery_state;
				update event_delivery_rollout set seeded = false, cursor_id = 0, through_id = (select max(id) from events)`); err != nil {
				t.Fatal(err)
			}
			writer, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer writer.Rollback(context.Background())
			if _, err := writer.Exec(ctx, `update events set published_at = now(), attempt_count = 3,
				next_attempt_at = now() + interval '1 hour', published_destinations = array['notifications.agent.seed'],
				publish_error = 'old publisher', refused_destinations = '{"notifications.agent.refused":"invalid"}',
				owed_keys = '{}', owed_seq = 1 where id = $1`, id); err != nil {
				t.Fatal(err)
			}
			separate := storetest.Reopened(t, database, func(config *pgxpool.Config) {
				config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
			})
			var pid uint32
			if err := separate.Pool.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
				t.Fatal(err)
			}
			type result struct {
				done bool
				err  error
			}
			finished := make(chan result, 1)
			go func() {
				done, err := separate.SeedDeliveryState(poolguard.ForConcurrentWorker(ctx), id, 1)
				finished <- result{done, err}
			}()
			if got, early := storetest.WaitForQueuedBehind(t, writer, pid, finished); early {
				t.Fatalf("seed did not wait for the old publisher: done=%t %v", got.done, got.err)
			}
			if finish == "commit" {
				err = writer.Commit(ctx)
			} else {
				err = writer.Rollback(ctx)
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := testwait.Receive(t, "the seed to finish after the old publisher", finished); got.err != nil || !got.done {
				t.Fatalf("seed after %s: done=%t %v", finish, got.done, got.err)
			}
			var equal, complete bool
			var queued int
			if err := database.Pool.QueryRow(ctx, `select
				(e.published_at, e.attempt_count, e.next_attempt_at, e.published_destinations, e.publish_error,
				 e.refused_destinations, e.owed_keys, e.owed_seq) is not distinct from
				(s.published_at, s.attempt_count, s.next_attempt_at, s.published_destinations, s.publish_error,
				 s.refused_destinations, s.owed_keys, s.owed_seq),
				s.published_at is not null, (select count(*) from event_delivery_queue where id = e.id)
				from events e join event_delivery_state s using (id) where e.id = $1`, id).Scan(&equal, &complete, &queued); err != nil {
				t.Fatal(err)
			}
			wantQueue := 1
			if finish == "commit" {
				wantQueue = 0
			}
			if !equal || complete != (finish == "commit") || queued != wantQueue {
				t.Fatalf("seed after %s: equal=%t complete=%t queued=%d, want %d", finish, equal, complete, queued, wantQueue)
			}
		})
	}
}

func TestDeliveryStateMigrationWaitsBeforeChoosingItsWatermark(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	for _, file := range []string{"20261229093646_outbox_task_reconciliations.down.sql", "20261229085820_event_delivery_record.down.sql", "20261229085819_event_delivery_state.down.sql"} {
		body, err := fs.ReadFile(store.Migrations(), "migrations/"+file)
		if err != nil {
			t.Fatal(err)
		}
		if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, string(body))
			return err
		}); err != nil {
			t.Fatalf("rollback %s: %v", file, err)
		}
	}
	writer, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback(context.Background())
	const appendEvent = `insert into events (seq, type, actor, payload, notify)
		values ($1, 'test.delivery_seed', '{"kind":"system","id":"test"}', '{}', false) returning id`
	var lower, higher, highest int64
	if err := writer.QueryRow(ctx, appendEvent, 1).Scan(&lower); err != nil {
		t.Fatal(err)
	}
	if err := database.Pool.QueryRow(ctx, appendEvent, 2).Scan(&higher); err != nil {
		t.Fatal(err)
	}
	if err := writer.QueryRow(ctx, appendEvent, 3).Scan(&highest); err != nil {
		t.Fatal(err)
	}
	if lower >= higher || higher >= highest {
		t.Fatalf("event ids are not in append order: %d/%d/%d", lower, higher, highest)
	}
	body, err := fs.ReadFile(store.Migrations(), "migrations/20261229085819_event_delivery_state.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	separate := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
	})
	var pid uint32
	if err := separate.Pool.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	finished := make(chan error, 1)
	go func() {
		worker := poolguard.ForConcurrentWorker(ctx)
		finished <- pgx.BeginFunc(worker, separate.Pool, func(tx pgx.Tx) error {
			_, err := tx.Exec(worker, string(body))
			return err
		})
	}()
	if err, early := storetest.WaitForQueuedBehind(t, writer, pid, finished); early {
		t.Fatalf("migration did not wait for the old event writer: %v", err)
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the migration to finish after the event writer", finished); err != nil {
		t.Fatal(err)
	}
	var through int64
	if err := database.Pool.QueryRow(ctx, `select through_id from event_delivery_rollout`).Scan(&through); err != nil || through != highest {
		t.Fatalf("migration watermark=%d, want committed highest id %d: %v", through, highest, err)
	}
	if done, err := database.SeedDeliveryState(ctx, highest, 16); err != nil || !done {
		t.Fatalf("seed after migration: done=%t %v", done, err)
	}
	var total, seeded int
	if err := database.Pool.QueryRow(ctx, `select count(*), count(s.id)
		from events e left join event_delivery_state s using (id)`).Scan(&total, &seeded); err != nil || total != 3 || seeded != total {
		t.Fatalf("migration seeded %d of %d events: %v", seeded, total, err)
	}
}
