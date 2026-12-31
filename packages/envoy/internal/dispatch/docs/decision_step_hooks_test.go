//go:build testhooks

package docs

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/advisorystore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// On the smallest shared pool, a pass of the step and another caller are served while meaning graphs
// build, however long the builds run: a transaction older than the builds holds each in its wait
// before its index turns valid. The step has nodes to write, whose table the test holds, so it holds
// its lock's connection and its statement's at once, and the caller gets a connection once the step's
// statement ends. The graph pass's own session is one of the index builds' pool, so only its builds
// count here. A second build in flight would take the connection of the step's statement: with one
// CPU it could start once the first build only waits, and with two at once.
func TestTheStepAndACallerAreServedWhileMeaningGraphsBuild(t *testing.T) {
	t.Parallel()
	const phaseRead = 10 * time.Second
	shared := store.PoolTable()[slices.IndexFunc(store.PoolTable(), func(row store.PoolRow) bool { return row.Name == "shared" })].Floor
	for _, cpus := range []int{1, 2} {
		t.Run(fmt.Sprintf("%d CPUs", cpus), func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := storetest.Open(t)
			ask, _ := seedUnmarkedAsk(t, database, "OWED")
			seedUnmarkedAsk(t, database, "OTHER")
			if err := database.EnsureMeaningVectorPartitions(ctx); err != nil {
				t.Fatal(err)
			}
			if _, err := database.Pool.Exec(ctx, `update meaning_vectors_fill set done = true, paused = false, requires_backup = false`); err != nil {
				t.Fatal(err)
			}
			process := storetest.Reopened(t, database, func(config *pgxpool.Config) {
				config.MaxConns, config.MinConns, config.MinIdleConns = int32(shared), 0, 0
			})
			fake := clocktest.New(time.Unix(0, 0).UTC())
			process.SetClockForTest(fake)
			older, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = older.Rollback(context.Background()) }()
			if _, err := older.Exec(ctx, `select 1`); err != nil {
				t.Fatal(err)
			}
			built := make(chan error, 1)
			go func() {
				_, err := process.BuildMeaningVectorIndexes(ctx, store.GraphBuildBudget{CPUs: cpus})
				built <- err
			}()
			reading := testwait.ReadingContext(t)
			read := func(query string, args ...any) int {
				t.Helper()
				var count int
				if err := database.Pool.QueryRow(reading, query, args...).Scan(&count); err != nil {
					t.Fatalf("read the graph builds: %v", err)
				}
				return count
			}
			const building = `select count(*) from pg_stat_progress_create_index where datname = current_database()`
			fake.AwaitArmedAt(t, "the pass to start every build it may at once", fake.Now().Add(phaseRead))
			testwait.Until(t, "a build to wait for the older transaction", func() (int, bool) {
				waiting := read(building + ` and phase = 'waiting for old snapshots'`)
				return waiting, waiting > 0
			})
			if cpus == 1 {
				fake.Advance(phaseRead)
				testwait.Until(t, "the pass to read that its build only waits", func() (int, bool) {
					passed := read(`select count(*) from pg_stat_activity where datname = current_database() and application_name = $1
						and state = 'idle' and query like '%pg_stat_progress_create_index%'`, store.MaintenanceIndexBuildApplication)
					return passed, passed > 0 || read(building) > 1
				})
			}

			nodes, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = nodes.Rollback(context.Background()) }()
			if _, err := nodes.Exec(ctx, `lock table graph_nodes in share mode`); err != nil {
				t.Fatal(err)
			}
			ticked, served := make(chan error, 1), make(chan error, 1)
			go func() { ticked <- NewDecisionStep(process, catchUpCommit, nil).Tick(ctx) }()
			testwait.Until(t, "the step's statement to wait for the table of the nodes", func() (int, bool) {
				waiting, err := storetest.LockWaiters(reading, nodes)
				if err != nil {
					t.Fatal(err)
				}
				locked := read(`select count(*) from pg_locks where locktype = 'advisory' and granted and objsubid = 1
					and database = (select oid from pg_database where datname = current_database())
					and (classid::bigint << 32) + objid::bigint = $1`, advisorystore.DecisionStepKey)
				if builds := read(building); waiting == 0 && locked > 0 && builds+1 >= shared {
					t.Fatalf("the step holds its lock's connection and its statement can get none of the pool's %d: the graph builds in flight (%d) hold the others until they end", shared, builds)
				}
				return waiting, waiting > 0
			})
			go func() { served <- process.Pool.QueryRow(ctx, `select 1`).Scan(new(int)) }()
			if err := nodes.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the step's pass beside the graph builds", ticked); err != nil {
				t.Errorf("the step's pass beside the graph builds: %v", err)
			}
			if err := testwait.Receive(t, "another caller beside the step and the graph builds", served); err != nil {
				t.Errorf("another caller beside the step and the graph builds: %v", err)
			}
			if !askNodeStands(t, database, ask) {
				t.Error("the step's pass left the ask with no node")
			}
			select {
			case err := <-built:
				t.Fatalf("control: the graph pass ended (%v) before the older transaction did", err)
			default:
			}
			if err := older.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the graph pass once the older transaction ended", built); err != nil {
				t.Errorf("the graph pass once the older transaction ended: %v", err)
			}
		})
	}
}
