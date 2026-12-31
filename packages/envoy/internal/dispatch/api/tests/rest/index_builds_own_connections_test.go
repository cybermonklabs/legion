//go:build testhooks

package rest_test

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/platform"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// TestTheOverdueCheckReadsWhileEachBackgroundBuildRuns runs each background index build of a
// worker process, the owed index build, the search index build and the meaning-vector index
// build, on a store whose shared pool the test holds as long holders would, all but the connections
// the build takes there and one. Each build queues behind a lock the test holds, and the overdue
// check starts once the build's lock watch has armed its second reading, which it arms only after
// its first reading has ended on the connection it keeps. The shared pool then has one connection
// free. The check reads through it and writes the overdue line of t_k, owed 7 hours. The owed and
// the search index build take nothing of the shared pool, which holds 3 connections. A meaning graph
// build takes one there for its statement and one for its watch, and has a watch only in a pool of
// 6 or more. Beside the watch, the graph pass sets one more timer, to read its builds' progress,
// which comes long before the watch's.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the check's lines.
func TestTheOverdueCheckReadsWhileEachBackgroundBuildRuns(t *testing.T) {
	for _, row := range []struct {
		name               string
		shared, buildTakes int
		timers             int
		setUp              func(t *testing.T, database *store.Store) (table string)
		build              func(ctx context.Context, database *store.Store) error
	}{
		{"owed index build", 3, 0, 1, func(*testing.T, *store.Store) string { return "t" },
			func(ctx context.Context, database *store.Store) error {
				_, err := database.BuildOwedIndexes(ctx, nil, nil)
				return err
			}},
		{"search index build", 3, 0, 1, func(t *testing.T, database *store.Store) string {
			if _, err := database.Pool.Exec(context.Background(), "drop index search_items_kind_written_at"); err != nil {
				t.Fatal(err)
			}
			return "search_items"
		}, func(ctx context.Context, database *store.Store) error {
			_, err := database.BuildSearchIndexes(ctx)
			return err
		}},
		{"meaning-vector index build", 6, 2, 2, func(t *testing.T, database *store.Store) string {
			ctx := context.Background()
			if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('OWNC', 'Own', 'alice')`); err != nil {
				t.Fatal(err)
			}
			if err := database.EnsureMeaningVectorPartitions(ctx); err != nil {
				t.Fatal(err)
			}
			if _, err := database.Pool.Exec(ctx, `update meaning_vectors_fill set done=true, paused=false, backup_ref='test backup'`); err != nil {
				t.Fatal(err)
			}
			return "meaning_vectors_p_ownc"
		}, func(ctx context.Context, database *store.Store) error {
			_, err := database.BuildMeaningVectorIndexes(ctx, store.GraphBuildBudget{})
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, database := owingStores(t, map[string]string{
				"29991231000001_t.up.sql":   "create table t (k integer); insert into t select generate_series(1, 10)",
				"29991231000002_t_k.up.sql": markedIndexBuild("t_k", "t (k)"),
			}, store.WithPoolSizes(store.PoolSizes{Shared: new(row.shared + store.IndexBuildConnections)}))
			since := owedHoursAgo(t, database, 29991231000002, 7)
			table := row.setUp(t, database)
			ctx := testwait.Context(t)
			held := make([]*pgxpool.Conn, row.shared-row.buildTakes-1)
			for i := range held {
				var err error
				if held[i], err = database.Pool.Acquire(ctx); err != nil {
					t.Fatalf("hold connection %d of the shared pool: %v", i+1, err)
				}
				t.Cleanup(held[i].Release)
			}
			holder, err := held[0].Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
			if _, err := holder.Exec(ctx, "lock table "+pgx.Identifier{table}.Sanitize()+" in share update exclusive mode"); err != nil {
				t.Fatalf("hold %s: %v", table, err)
			}
			start := time.Unix(0, 0).UTC()
			watchClock := clocktest.New(start)
			database.SetClockForTest(watchClock)
			done := make(chan error, 1)
			go func() { done <- row.build(ctx, database) }()
			holderPID := held[0].Conn().PgConn().PID()
			testwait.Until(t, "the build's backend to queue behind the test's lock on "+table, func() (string, bool) {
				select {
				case err := <-done:
					t.Fatalf("the build answered %v before it queued", err)
				default:
				}
				var queued bool
				if err := held[1].QueryRow(ctx, `select exists (select from pg_stat_activity
					where datname = current_database() and $1 = any(pg_blocking_pids(pid)))`, int32(holderPID)).Scan(&queued); err != nil {
					t.Fatal(err)
				}
				return fmt.Sprintf("the build queued behind the test's lock: %t", queued), queued
			})
			first := slices.MaxFunc(watchClock.AwaitArmed(t, "the build's lock watch to arm its first reading", row.timers), time.Time.Compare)
			watchClock.Set(first)
			watchClock.AwaitArmedAt(t, "the watch's second reading, which it arms only once its first has read on the connection it keeps", first.Add(first.Sub(start)))
			if stat := database.Pool.Stat(); stat.MaxConns()-stat.AcquiredConns() != 1 {
				t.Errorf("beside the %s and its lock watch %d of the shared pool's %d connections are taken, want all but one", row.name, stat.AcquiredConns(), stat.MaxConns())
			}
			records := &logtest.Recorder{}
			logtest.SetDefault(t, records)
			checkClock := clocktest.New(time.Now())
			startOverdueCheck(t, checkClock, platform.OwedIndexBuildReadsForTest(database), time.Hour, 6*time.Hour)
			checkClock.AwaitArmed(t, "the overdue check's wait after its first read", 1)
			lines := linesFor(apitest.LinesOf(records, slog.LevelError, platform.IndexBuildOverdueLineForTest), "public.t_k")
			if len(lines) != 1 {
				t.Fatalf("while the %s runs the check wrote %d overdue lines for public.t_k; want 1", row.name, len(lines))
			}
			if value, ok := attrOf(lines[0], "owed_since"); !ok || value.Kind() != slog.KindTime || !value.Time().Equal(since) {
				t.Errorf("the overdue line has owed_since %v; want %v", value, since)
			}
			if err := holder.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the build to answer once the test's lock is released", done); err != nil {
				t.Fatalf("the %s answered %v once the test's lock was released; want nil", row.name, err)
			}
		})
	}
}
