package store

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

//nolint:paralleltest // it replaces the process-wide logger to read the warning.
func TestAnUnfinishedRepairGoesToTheEndAndBlamesNoTransaction(t *testing.T) {
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	seedOwnerToRepair(t, ctx, db, repairedDocument, 8)
	seedOwnerToRepair(t, ctx, db, documentBehind, 1)
	execFixture(t, ctx, db, "age both entries", `update meaning_vectors_owner_repairs set queued_at = clock_timestamp() - interval '11 minutes'`)
	slowCopies(t, ctx, db, "0.3", `if new.id like '%#b01' and new.owner_id = '`+documentBehind+`' then raise exception 'unreachable'; end if;`)
	repairs := meaningVectorOwnerRepairs{pool: db.Pool, hold: time.Millisecond, turn: time.Millisecond, pass: 700 * time.Millisecond}
	if n, err := repairs.run(ctx, 1); err != nil || n != 0 {
		t.Fatalf("a short pass: repaired %d, %v; want the long owner begun and not done", n, err)
	}
	if queued := queuedOwners(t, ctx, db); !slices.Equal(queued, []string{documentBehind, repairedDocument}) {
		t.Errorf("after the pass the queue is %q, want the unfinished owner last", queued)
	}
	open, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = open.Rollback(context.WithoutCancel(ctx)) }()
	readerSQL(t, open, `select pg_current_xact_id()`)
	if _, err := repairs.run(ctx, 2); err != nil {
		t.Fatal(err)
	}
	var logs logtest.Buffer
	logtest.SetDefault(t, slog.NewTextHandler(&logs, nil))
	if _, err := repairs.run(ctx, 2); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(logs.String(), "meaning vector owner repair stalled") {
		t.Errorf("an owner whose repair goes on over several passes is reported as held up by a transaction: %s", logs.String())
	}
}
