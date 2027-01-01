package asof_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const importWait = 10 * time.Second

type importDeadline struct {
	begins  int
	at      time.Time
	bounded bool
}

func (d *importDeadline) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.HasPrefix(data.SQL, "begin ") {
		d.begins++
		d.at, d.bounded = ctx.Deadline()
	}
	return ctx
}

func (*importDeadline) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// A transaction that BeginImportAtOnce opens at a cut reads the snapshot another transaction
// exported, bound to the cut: a row committed after the export to a table that a read at a cut
// reads as it stands now (access_group_members) is not in it, while a transaction opened at the same
// cut without the import reads it; a project created after the cut, which the snapshot holds, is not
// in it either, since each statement reads projects through its shadow at the cut. The transaction
// is REPEATABLE READ and read-only, and its begin runs under the caller's context, whose deadline the
// bound of the wait for a connection does not shorten. A context with no cut and a snapshot id of
// another form are refused before a connection is taken.
func TestATransactionImportedAtACutReadsTheExportedSnapshotBoundToTheCut(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	ctx := testwait.Context(t)
	var cutAt time.Time
	if err := db.Pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&cutAt); err != nil {
		t.Fatal(err)
	}
	execFixture(t, ctx, db, "create a project after the cut", `insert into projects (key, name, default_assignee) values ('CUTP', 'After the cut', 'alice@d.example')`)
	execFixture(t, ctx, db, "create a group", `insert into access_groups (name, owner) values ('cut-readers', 'alice')`)
	exporter, err := db.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer exporter.Rollback(context.Background())
	var snapshot string
	if err := exporter.QueryRow(ctx, `select pg_export_snapshot()`).Scan(&snapshot); err != nil {
		t.Fatal(err)
	}
	execFixture(t, ctx, db, "add a member after the export", `insert into access_group_members (group_name, person) values ('cut-readers', 'bob')`)
	cut := asof.WithCut(ctx, asof.CutAt(cutAt))

	type reading struct {
		isolation, readOnly string
		members, projects   int
	}
	read := func(tx pgx.Tx) reading {
		t.Helper()
		var r reading
		if err := tx.QueryRow(ctx, `select current_setting('transaction_isolation'), current_setting('transaction_read_only'),
				(select count(*) from access_group_members where person = 'bob'), (select count(*) from projects where key = 'CUTP')`).
			Scan(&r.isolation, &r.readOnly, &r.members, &r.projects); err != nil {
			t.Fatalf("read in the transaction: %v", err)
		}
		return r
	}
	var present int
	if err := exporter.QueryRow(ctx, `select count(*) from projects where key = 'CUTP'`).Scan(&present); err != nil || present != 1 {
		t.Fatalf("control: the exported snapshot holds %d projects CUTP (%v), want the one created before the export", present, err)
	}

	acquire, cancel := context.WithTimeout(ctx, importWait)
	defer cancel()
	imported, err := asof.BeginImportAtOnce(cut, acquire, db.Pool, snapshot)
	if err != nil {
		t.Fatalf("BeginImportAtOnce: %v", err)
	}
	got := read(imported)
	if err := imported.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if want := (reading{"repeatable read", "on", 0, 0}); got != want {
		t.Errorf("the imported transaction reads %+v, want %+v", got, want)
	}

	var begun importDeadline
	traced := storetest.Traced(t, db.Pool, &begun, nil)
	if _, err := traced.Exec(ctx, `select 1`); err != nil {
		t.Fatal(err)
	}
	if imported, err = asof.BeginImportAtOnce(cut, acquire, traced, snapshot); err != nil {
		t.Fatalf("BeginImportAtOnce on a traced pool: %v", err)
	}
	if err := imported.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if end, bounded := cut.Deadline(); begun.begins != 1 || begun.bounded != bounded || !begun.at.Equal(end) {
		t.Errorf("the import sent %d begins, the last under the deadline %v (%t), want one under its caller's, %v (%t)",
			begun.begins, begun.at, begun.bounded, end, bounded)
	}

	plain, err := db.Pool.BeginTx(cut, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	control := read(plain)
	if err := plain.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if control.members != 1 || control.projects != 0 {
		t.Errorf("control: a transaction at the cut without the import reads %+v, want the member added after the export and no project CUTP", control)
	}

	for _, refused := range []struct {
		why      string
		ctx      context.Context
		snapshot string
		want     func(error) bool
	}{
		{"a context with no cut", ctx, snapshot, func(err error) bool { return errors.Is(err, asof.ErrImportNeedsACut) }},
		{"a snapshot id of another form", cut, snapshot + "'; select 1; --", func(err error) bool {
			var form *store.ImportSnapshotError
			return errors.As(err, &form)
		}},
	} {
		before := db.Pool.Stat().AcquireCount()
		tx, err := asof.BeginImportAtOnce(refused.ctx, acquire, db.Pool, refused.snapshot)
		if err == nil {
			_ = tx.Rollback(ctx)
		}
		if acquired := db.Pool.Stat().AcquireCount() - before; !refused.want(err) || acquired != 0 {
			t.Errorf("%s: BeginImportAtOnce answered %v after it took %d connections, want its own refusal before it takes one", refused.why, err, acquired)
		}
	}
}
