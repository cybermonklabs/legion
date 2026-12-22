package store

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

// sentCount counts the statements a pool's connections send.
type sentCount struct{ n atomic.Int64 }

func (c *sentCount) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	c.n.Add(1)
	return ctx
}

func (*sentCount) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// ImportSnapshot has a Snapshot read the snapshot another Snapshot exported: a row committed
// after the export is not in the importer's read, while a Snapshot opened after the commit reads
// it. The imported text never enters the class cache, whose entries each distinct id would take.
// It refuses, sending nothing and naming why, an id not in the exported form, a transaction that
// is no Snapshot, a savepoint, a Snapshot at a cut, and a Snapshot that has sent anything: a
// statement, a batch, or an import of its own.
func TestImportSnapshotReadsTheExportersSnapshotAndRefusesTheRest(t *testing.T) {
	t.Parallel()
	sent := &sentCount{}
	// The test holds a transaction open for each row, each on a connection of its own.
	database := openTestStoreWithPool(t, func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = sent
		config.MaxConns = 16
	})
	pool := database.Pool
	ctx := t.Context()
	if _, err := pool.Exec(ctx, `create table imported_snapshot_rows (id int)`); err != nil {
		t.Fatal(err)
	}
	count := func(t *testing.T, tx pgx.Tx) int {
		t.Helper()
		var n int
		if err := tx.QueryRow(ctx, `select count(*) from imported_snapshot_rows`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	snapshot := func(t *testing.T, ctx context.Context) pgx.Tx {
		t.Helper()
		tx, err := pool.Snapshot(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		return tx
	}
	export := func(t *testing.T) string {
		t.Helper()
		var id string
		if err := snapshot(t, ctx).QueryRow(ctx, `select pg_export_snapshot()`).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	imported := snapshot(t, ctx)

	t.Run("an import reads the exported snapshot", func(t *testing.T) {
		id := export(t)
		if _, err := pool.Exec(ctx, `insert into imported_snapshot_rows values (1)`); err != nil {
			t.Fatal(err)
		}
		if err := ImportSnapshot(ctx, imported, id); err != nil {
			t.Fatalf("import %s: %v", id, err)
		}
		if got := count(t, imported); got != 0 {
			t.Errorf("the importer reads %d rows, want 0: the row was committed after the export", got)
		}
		if got := count(t, snapshot(t, ctx)); got != 1 {
			t.Errorf("a Snapshot opened after the commit reads %d rows, want 1", got)
		}
		again := export(t)
		if again == id {
			t.Fatalf("two exports answered one id, %s", id)
		}
		if err := ImportSnapshot(ctx, snapshot(t, ctx), again); err != nil {
			t.Fatalf("import %s: %v", again, err)
		}
		statementClasses.mu.RLock()
		_, first := statementClasses.entries["set transaction snapshot '"+id+"'"]
		_, second := statementClasses.entries["set transaction snapshot '"+again+"'"]
		statementClasses.mu.RUnlock()
		if first || second {
			t.Errorf("the class cache holds an import's text (%t, %t), want neither", first, second)
		}
	})

	id := export(t)
	plain, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = plain.Rollback(context.Background()) })
	parent := snapshot(t, ctx)
	savepoint, err := parent.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	read := snapshot(t, ctx)
	count(t, read)
	batched := snapshot(t, ctx)
	batch := &pgx.Batch{}
	batch.Queue(`select 1`)
	if err := batched.SendBatch(ctx, batch).Close(); err != nil {
		t.Fatal(err)
	}
	importedOnly := snapshot(t, ctx)
	if err := ImportSnapshot(ctx, importedOnly, export(t)); err != nil {
		t.Fatal(err)
	}
	for _, refused := range []struct {
		name, reason string
		tx           pgx.Tx
		id           string
	}{
		{"an id not in the exported form", "refuses", snapshot(t, ctx), id + "'; select 1; --"},
		{"no transaction of the store's", "needs a Snapshot", nil, id},
		{"a transaction that is no Snapshot", "needs a Snapshot", plain, id},
		{"a savepoint", "is refused in a savepoint", savepoint, id},
		{"a Snapshot with a savepoint open", "must be the Snapshot's first statement", parent, id},
		{"a Snapshot at a cut", "is refused at a cut", snapshot(t, asof.WithCut(ctx, asof.CutAt(time.Now()))), id},
		{"a Snapshot that has read", "must be the Snapshot's first statement", read, id},
		{"a Snapshot that has sent a batch", "must be the Snapshot's first statement", batched, id},
		{"a Snapshot that has imported", "must be the Snapshot's first statement", importedOnly, id},
	} {
		before := sent.n.Load()
		err := ImportSnapshot(ctx, refused.tx, refused.id)
		var refusal *ImportSnapshotError
		if !errors.As(err, &refusal) || !strings.HasPrefix(refusal.Reason, refused.reason) {
			t.Errorf("%s: %v, want the refusal that %s", refused.name, err, refused.reason)
		}
		if after := sent.n.Load(); after != before {
			t.Errorf("%s: %d statements sent, want none", refused.name, after-before)
		}
	}
}
