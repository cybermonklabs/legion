package events

import (
	"context"
	"io/fs"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

func TestDeliveryStateMigrationWaitsBeforeChoosingItsWatermark(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := t.Context()
	for _, file := range []string{"20270101185000_event_delivery_state_only.down.sql", "20261229085820_event_delivery_record.down.sql", "20261229085819_event_delivery_state.down.sql"} {
		body, err := fs.ReadFile(store.Migrations(), "migrations/"+file)
		if err != nil {
			t.Fatal(err)
		}
		if err := storetest.RunScript(ctx, database.Pool, string(body)); err != nil {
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
		finished <- storetest.RunScript(poolguard.ForConcurrentWorker(ctx), separate.Pool, string(body))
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
}
