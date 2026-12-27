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
}
