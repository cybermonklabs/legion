package store

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMeaningVectorRepairPassesARunningGraphAndItsOldSnapshotWait(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := openLabelTestStore(t)
	readyMeaningFill(t, ctx, db)
	execFixture(t, ctx, db, "hold the graph in its heap scan", `create function public.repair_graph_kind(k text) returns boolean language plpgsql immutable
		as $$ begin perform pg_advisory_xact_lock_shared(4242); return k = 'a'; end $$`)
	graph := graphTestBuild(t, ctx, db, "repair_graph", 20, 65, "repair_graph_kind(k)")
	execFixture(t, ctx, db, "leave an INVALID index for the pass to drop", `create index repair_graph_graph on repair_graph (k);
		update pg_index set indisvalid = false where indexrelid = 'repair_graph_graph'::regclass`)
	other := testdb.OtherLogin(t, db.Pool.Config().ConnConfig)
	execFixture(t, ctx, db, "let the other login hold the graph's table", `grant select on repair_graph to `+other.Config().User)
	snapshot, err := other.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = snapshot.Rollback(context.Background()) }()
	readerSQL(t, snapshot, `select 1`)
	reader, err := other.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reader.Rollback(context.Background()) }()
	readerSQL(t, reader, `select * from repair_graph limit 1`)
	release := holdKey(t, ctx, db, `select pg_advisory_lock(4242)`, false)
	defer release()
	fake := underLocking(db, 5*time.Second)
	const lockBound = time.Hour
	ended := make(chan error, 1)
	go func() {
		_, err := db.runMeaningGraphBuilds(ctx, GraphBuildBudget{lockTimeout: lockBound}, awaiting(graph))
		ended <- err
	}()
	var pid int32
	testwait.Until(t, "the graph pass to drop its leftover beside a reader", func() (int32, bool) {
		if err := db.Pool.QueryRow(ctx, `select coalesce((select pid from pg_stat_activity where datname = current_database()
			and query ilike 'drop index concurrently%repair_graph_graph%' and wait_event_type = 'Lock' limit 1), 0)`).Scan(&pid); err != nil {
			t.Fatal(err)
		}
		return pid, pid != 0
	})
	fake.AwaitArmedAt(t, "the graph's lock watch", fake.Now().Add(lockBound/25))
	fake.Advance(lockBound / 25)
	fake.AwaitArmedAt(t, "the graph's next lock-watch tick", fake.Now().Add(lockBound/25))
	pass := func(stage string) {
		t.Helper()
		execFixture(t, ctx, db, "queue an owner during "+stage, `insert into meaning_vectors_owner_repairs (kind, owner_id) values ('issue', 'missing')`)
		repairRun(t, db, MeaningVectorOwnerRepairBatch, 1)
		var graphXID, coordinatorXID bool
		if err := db.Pool.QueryRow(ctx, `select
			coalesce((select backend_xid is not null from pg_stat_activity where pid = $1), false),
			coalesce((select bool_or(backend_xid is not null) from pg_stat_activity where datname = current_database()
				and application_name = $2 and pid <> $1), false)`, pid, MaintenanceIndexBuildApplication).Scan(&graphXID, &coordinatorXID); err != nil {
			t.Fatal(err)
		}
		t.Logf("%s: graph xid=%t; coordinator xid=%t", stage, graphXID, coordinatorXID)
	}
	pass("graph pass dropping its INVALID leftover")
	if err := reader.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	pid = awaitIndexBuildPhase(t, db, graph.Index.Index, "building index")
	pass("graph scan with its coordinator and lock watch")
	release()
	awaitIndexBuildPhase(t, db, graph.Index.Index, "waiting for old snapshots")
	pass("graph wait for old snapshots")
	if err := snapshot.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the graph after the old snapshot ends", ended); err != nil {
		t.Fatal(err)
	}
}
