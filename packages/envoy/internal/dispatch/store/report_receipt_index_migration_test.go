package store

import (
	"slices"
	"testing"

	"github.com/jackc/pgerrcode"

	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestReportReceiptIndexMigrationRecoversAnInterruptedBuild(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const index = "events_workflow_report_receipt"
	migrations := shippedMigrations(t)
	at := slices.IndexFunc(migrations, func(m pgmigrate.Migration) bool {
		build, ok := pgmigrate.ReadConcurrentIndexBuild(m.SQL)
		return ok && build.Index == index
	})
	if at < 0 {
		t.Fatalf("no concurrent build of %s in the embedded set", index)
	}
	migration := migrations[at]
	db := openMigratedTestStore(t, migration.Version-1)
	execFixture(t, ctx, db, "seed a report acceptance event", `
		insert into projects (key, name, default_assignee) values ('REPORT', 'Reports', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('REPORT-1', 'REPORT', 1, 'Report', '{"kind":"user","id":"alice"}', 'R1');
		insert into events (issue_key, seq, type, actor, payload, notify)
		values ('REPORT-1', 1, 'workflow.report.accepted', '{"kind":"session","id":"worker"}',
		        '{"receipt":"00000000-0000-4000-8000-000000000001"}', false)`)

	end, _ := holdSnapshot(t, db)
	builder := connectForTest(t, ctx, db)
	done := startStatement(t, builder, db, migration.SQL)
	pid := waitForBuild(t, db, "events", "waiting for old snapshots")
	if pid != int32(builder.PgConn().PID()) {
		t.Fatalf("pid %d builds the index, want %d", pid, builder.PgConn().PID())
	}
	execFixture(t, ctx, db, "cancel the receipt index build", `select pg_cancel_backend($1)`, pid)
	if err := testwait.Receive(t, "the interrupted receipt index build to return", done); !ReadSQLState(err).Is(pgerrcode.QueryCanceled) {
		t.Fatalf("interrupted build returned %v, want query canceled", err)
	}
	if err := end(); err != nil {
		t.Fatal(err)
	}
	leftover, valid, found := indexValidity(t, db, index)
	if !found || valid {
		t.Fatalf("after interruption the index is found=%t, valid=%t, want an invalid index", found, valid)
	}

	db.budget = SmallIndexBuildBudget
	if err := db.MigrateThrough(ctx, migration.Version); err != nil {
		t.Fatalf("record the receipt index migration: %v", err)
	}
	owed, err := db.OwedIndexes(ctx)
	if err != nil || !slices.ContainsFunc(owed, func(o OwedIndex) bool { return o.Index == index && o.Version == migration.Version }) {
		t.Fatalf("migration did not leave the interrupted index owed: %v, %v", owed, err)
	}
	if oid, valid, found := indexValidity(t, db, index); !found || valid || oid != leftover {
		t.Fatalf("migration did not leave invalid index %d for the worker: oid=%d, found=%t, valid=%t", leftover, oid, found, valid)
	}
	built, err := db.BuildOwedIndexes(ctx, nil, nil)
	if err != nil || !slices.Contains(built, IndexName{"public", index}) {
		t.Fatalf("worker did not build the receipt index: %v, %v", built, err)
	}
	rebuilt, valid, found := indexValidity(t, db, index)
	if !found || !valid || rebuilt == leftover {
		t.Fatalf("worker did not replace invalid index %d: oid=%d, found=%t, valid=%t", leftover, rebuilt, found, valid)
	}
}
