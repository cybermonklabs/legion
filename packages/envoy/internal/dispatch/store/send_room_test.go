package store

import (
	"context"
	"runtime"
	"strings"
	"testing"
)

// TestALargeTextIsCopiedTwiceOnANewConnection sends a write phase with two large texts on a
// connection that has prepared none of its statements: pgx sends the preparations first and then
// drops the buffer they stood in.
//
//nolint:paralleltest // it reads the whole process's heap statistics (runtime.ReadMemStats, TotalAlloc) around the send, which the parallel tests' allocations would move.
func TestALargeTextIsCopiedTwiceOnANewConnection(t *testing.T) {
	ctx := context.Background()
	tx, err := openTestStore(t).Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin a transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `create temporary table sent_texts (position int, body text, form jsonb)`); err != nil {
		t.Fatalf("create the table the write phase inserts into: %v", err)
	}

	first, second := strings.Repeat("é", 300<<10), `"`+strings.Repeat("b", 400<<10)+`"`
	var batch WriteBatch
	batch.Queue("insert a text", `insert into sent_texts (position, body) values ($1, $2)`+strings.Repeat(" ", 2<<10), 1, first)
	batch.Queue("insert a form", `insert into sent_texts (position, form) values ($1, $2)`, 2, second)
	batch.Queue("insert a short text", `insert into sent_texts (position, body) values ($1, $2)`, 3, strings.Repeat("c", 16<<10))
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	err = batch.Send(ctx, tx)
	runtime.ReadMemStats(&after)
	if err != nil {
		t.Fatalf("send the write phase: %v", err)
	}
	sent := len(first) + len(second)
	if copies := float64(after.TotalAlloc-before.TotalAlloc) / float64(sent); copies > 2.3 {
		t.Errorf("sending two texts of %d bytes together allocated %.2f bytes for each of their bytes, want at most 2.3", sent, copies)
	}

	var body, form string
	if err := tx.QueryRow(ctx, `select (select body from sent_texts where position = 1), (select form::text from sent_texts where position = 2)`).Scan(&body, &form); err != nil {
		t.Fatalf("read the texts back: %v", err)
	}
	if body != first || form != second {
		t.Errorf("the table holds texts of %d and %d bytes, want the %d and %d sent", len(body), len(form), len(first), len(second))
	}
}
