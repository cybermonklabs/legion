//go:build testhooks

package search_test

import (
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
func TestMeaningVectorIndexPassBuildsAfterPartitionListFailure(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('VECT', 'Vector', 'alice')`); err != nil {
		t.Fatal(err)
	}
	if err := database.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `update meaning_vectors_fill set done=true, paused=false, backup_ref='test backup'`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `create or replace function public.meaning_vectors_partition_name(p_key text) returns text
		language plpgsql strict as $$
		begin
		  if current_query() like '%select p.key, exists (select from pg_class c%' then
		    raise exception 'controlled partition list failure';
		  end if;
		  return 'meaning_vectors_p_' || pg_catalog.lower(p_key);
		end $$`); err != nil {
		t.Fatal(err)
	}
	if err := database.EnsureMeaningVectorPartitions(ctx); err == nil || !strings.Contains(err.Error(), "controlled partition list failure") {
		t.Fatalf("control: partition maintenance error = %v", err)
	}
	search.RunMeaningVectorIndexPassForTest(ctx, database, store.GraphBuildBudget{})
	for _, kind := range store.MeaningGraphKinds {
		name := store.MeaningGraphName("meaning_vectors_p_vect", kind.Key)
		var valid bool
		if err := database.Pool.QueryRow(ctx, `select coalesce((select indisvalid and indisready and indislive from pg_index
			where indexrelid=to_regclass('public.' || $1)), false)`, name).Scan(&valid); err != nil || !valid {
			t.Fatalf("%s after maintenance failure: valid=%t error=%v", name, valid, err)
		}
	}
}

func meaningVectorGraph(t *testing.T, database *store.Store, key string) (found, valid bool) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `select to_regclass($1) is not null,
		coalesce((select indisvalid and indisready and indislive from pg_index where indexrelid = to_regclass($1)), false)`,
		"public.meaning_vectors_p_"+strings.ToLower(key)+"_issue_hnsw").Scan(&found, &valid); err != nil {
		t.Fatalf("read %s's graph: %v", key, err)
	}
	return found, valid
}

// requireThePassWaitsBeside runs a pass of the meaning-vector build (runMeaningVectorIndexPass) for
// a new project whose partition awaits its graph, beside the session that hold starts: the pass
// builds no graph, writes line once at INFO and no failure at ERROR. Once hold's end has let go, the
// next pass builds the project's graph.
func requireThePassWaitsBeside(t *testing.T, project, line string, hold func(*store.Store) (end func())) {
	t.Helper()
	database := storetest.Open(t)
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ($1, $1, 'alice')`, project); err != nil {
		t.Fatal(err)
	}
	if err := database.EnsureMeaningVectorPartitions(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, `update meaning_vectors_fill set done=true, paused=false, backup_ref='test backup'`); err != nil {
		t.Fatal(err)
	}
	end := hold(database)
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	search.RunMeaningVectorIndexPassForTest(ctx, database, store.GraphBuildBudget{})
	if found, _ := meaningVectorGraph(t, database, project); found {
		t.Fatalf("%s's graph stands after the pass beside the other session; want no build started", project)
	}
	if lines := apitest.LinesOf(records, slog.LevelInfo, line); len(lines) != 1 {
		t.Fatalf("the pass beside the other session wrote %d lines %q at INFO; want 1", len(lines), line)
	}
	for _, record := range records.Records() {
		if record.Level == slog.LevelError {
			t.Fatalf("the pass beside the other session wrote %q at ERROR; want no failure", record.Message)
		}
	}
	end()
	search.RunMeaningVectorIndexPassForTest(ctx, database, store.GraphBuildBudget{})
	if found, valid := meaningVectorGraph(t, database, project); !found || !valid {
		t.Fatalf("%s's graph found %t, valid %t after the pass once the other session let go; want it valid", project, found, valid)
	}
}

// TestAGraphThatGivesWayHidesNoFailureOfItsPass: a session cancels a graph's build, as a migration
// run does, while the build waits for a snapshot that the test holds. The pass writes at INFO that it
// starts no more builds, with the reason. Where no other graph failed, it writes at INFO that it gave
// way and nothing at ERROR. Where the graph before it failed, since a table has that graph's name, it
// writes that failure at ERROR beside the INFO line.
func TestAGraphThatGivesWayHidesNoFailureOfItsPass(t *testing.T) {
	const (
		stops   = "dispatch: the meaning graph pass starts no more builds; it ends once its builds in flight return"
		gaveWay = "dispatch: the meaning vector index build gave way to a migration; trying again at the next pass"
		failed  = "dispatch: meaning vector index build failed"
	)
	for _, row := range []struct {
		name                  string
		fails                 bool
		gaveWayAt, failuresAt int
	}{
		{"alone", false, 1, 0},
		{"beside a failure", true, 0, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			database := storetest.Open(t)
			ctx := testwait.Context(t)
			for _, statement := range []string{
				`insert into projects (key, name, default_assignee) values ('GWAY', 'GWAY', 'alice')`,
				`update meaning_vectors_fill set done=true, paused=false, backup_ref='test backup'`,
			} {
				if _, err := database.Pool.Exec(ctx, statement); err != nil {
					t.Fatal(err)
				}
			}
			if err := database.EnsureMeaningVectorPartitions(ctx); err != nil {
				t.Fatal(err)
			}
			first := store.MeaningGraphName("meaning_vectors_p_gway", store.MeaningGraphKinds[0].Key)
			cancelled := first
			if row.fails {
				if _, err := database.Pool.Exec(ctx, `create table `+first+` ()`); err != nil {
					t.Fatal(err)
				}
				cancelled = store.MeaningGraphName("meaning_vectors_p_gway", store.MeaningGraphKinds[1].Key)
			}
			holder, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig.Copy())
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Close(context.Background())
			if _, err := holder.Exec(ctx, `begin isolation level repeatable read; select 1`); err != nil {
				t.Fatal(err)
			}
			records := &logtest.Recorder{}
			logtest.SetDefault(t, records)
			ended := make(chan struct{}, 1)
			go func() {
				search.RunMeaningVectorIndexPassForTest(ctx, database, store.GraphBuildBudget{})
				ended <- struct{}{}
			}()
			testwait.UntilBeforeAnswer(t, cancelled+"'s build to wait for the snapshot and be cancelled", "the pass", ended, func() (bool, bool) {
				var done bool
				if err := database.Pool.QueryRow(ctx, `select coalesce((select pg_cancel_backend(pid) from pg_stat_progress_create_index
					where index_relid = to_regclass($1) and phase = 'waiting for old snapshots'), false)`, "public."+cancelled).Scan(&done); err != nil {
					t.Fatal(err)
				}
				return done, done
			})
			testwait.Receive(t, "the pass to end", ended)
			for _, want := range []struct {
				line  string
				level slog.Level
				count int
			}{{stops, slog.LevelInfo, 1}, {gaveWay, slog.LevelInfo, row.gaveWayAt}, {failed, slog.LevelError, row.failuresAt}} {
				if lines := apitest.LinesOf(records, want.level, want.line); len(lines) != want.count {
					t.Errorf("the pass wrote %d lines %q at %s; want %d", len(lines), want.line, want.level, want.count)
				}
			}
			for _, record := range apitest.LinesOf(records, slog.LevelError, failed) {
				record.Attrs(func(attr slog.Attr) bool {
					if attr.Key == "error" && (!strings.Contains(attr.Value.String(), first) || strings.Contains(attr.Value.String(), cancelled)) {
						t.Errorf("the failure's line says %q; want it to name %s and not %s", attr.Value.String(), first, cancelled)
					}
					return true
				})
			}
		})
	}
}

// A pass of the meaning-vector build waits while another session builds a partial index, whose
// table scan its own last wait would wait for: S builds a partial index of scanned, held in its
// scan, and the pass beside it writes the wait line.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the pass's lines.
func TestTheMeaningVectorIndexBuildWaitsForAPartialIndexBuild(t *testing.T) {
	requireThePassWaitsBeside(t, "MVWAIT", search.MeaningVectorIndexBuildDeferredLineForTest, func(database *store.Store) func() {
		return apitest.StartPartialIndexScan(t, database, "scanned_scan", "scanned")
	})
}

// A pass of the meaning-vector build that finds the build's key held, as another process's
// meaning-vector build holds it and a search index build does while it builds, writes the held
// line, which names both holders. The control is a pass that passes over the held key and writes
// no line.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the pass's lines.
func TestTheMeaningVectorIndexBuildSaysWhoHoldsItsKey(t *testing.T) {
	requireThePassWaitsBeside(t, "MVHELD", search.MeaningVectorIndexBuildHeldLineForTest, func(database *store.Store) func() {
		ctx := context.Background()
		holder, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { holder.Close(context.Background()) })
		if _, err := holder.Exec(ctx, "select pg_advisory_lock($1)", store.MeaningVectorsIndexLockKeyForTest); err != nil {
			t.Fatalf("hold the meaning vector index build's key: %v", err)
		}
		return func() {
			if _, err := holder.Exec(ctx, "select pg_advisory_unlock($1)", store.MeaningVectorsIndexLockKeyForTest); err != nil {
				t.Fatalf("free the meaning vector index build's key: %v", err)
			}
		}
	})
}
