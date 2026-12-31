package delivery

import (
	"reflect"
	"testing"
	"time"
)

func TestQueueHistoryKeepsLatestFlatEntryOrder(t *testing.T) {
	t.Parallel()
	r, _ := newWindowTestReconcile(t, &windowTestCI{present: true})
	ctx := t.Context()
	at := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	want := []windowQueueEntry{
		{Number: 8, Head: "h8", Group: "g8", Position: 2, State: "QUEUED", AgainstHeld: true},
		{Number: 7, Head: "h7", Group: "g7", Position: 1, State: "AWAITING_CHECKS"},
		{Position: 3, State: "UNMERGEABLE"},
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := carryAgainstHeld(ctx, tx, "acme/widgets", want); err != nil {
		t.Fatal(err)
	}
	if err := recordQueueRead(ctx, tx, "acme/widgets", at, want); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	var entries []windowQueueEntry
	if err := r.pool.QueryRow(ctx, `select entries from merge_bot_queue_reads where repo='acme/widgets' order by read_at desc limit 1`).Scan(&entries); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(entries, want) {
		t.Fatalf("stored latest entries = %+v; want exact order and state %+v", entries, want)
	}
	var old []windowQueueEntry
	if err := r.pool.QueryRow(ctx, `select entries from merge_window_queues where repo='acme/widgets'`).Scan(&old); err != nil || !reflect.DeepEqual(old, want) {
		t.Fatalf("earlier release reads %+v, %v; want %+v", old, err, want)
	}
	if _, err := r.pool.Exec(ctx, `update merge_window_queues set read_at=$1, entries='[]' where repo='acme/widgets'`, at.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := r.pool.QueryRow(ctx, `select entries from merge_bot_queue_reads where repo='acme/widgets' order by read_at desc limit 1`).Scan(&entries); err != nil || len(entries) != 0 {
		t.Fatalf("new release after earlier writer reads %+v, %v; want empty queue", entries, err)
	}
}
