package pgmigrate

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testpg"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// buildSessionSettings are the settings a pinned concurrent index session sets, in the order
// readBuildSession reads them.
var buildSessionSettings = []string{"maintenance_work_mem", "max_parallel_maintenance_workers", "lock_timeout",
	"statement_timeout", "transaction_timeout", "client_min_messages", "client_connection_check_interval"}

// readBuildSession reads conn's buildSessionSettings, each as current_setting prints it.
func readBuildSession(t *testing.T, ctx context.Context, conn *pgx.Conn) map[string]string {
	t.Helper()
	got := map[string]string{}
	for _, name := range buildSessionSettings {
		var value string
		if err := conn.QueryRow(ctx, `select current_setting($1)`, name).Scan(&value); err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		got[name] = value
	}
	return got
}

// TestAPinnedReindexSessionTakesTheBuildsMemoryAndWorkers: a session pinned for a concurrent
// rebuild takes the build's memory and parallel workers as its caller gives them, the Locking's
// IndexBuildTimeout as lock_timeout, no statement or transaction timeout, no message to its client
// below an error and no check of its client, whatever the session held before; the session starts
// from other values of each, so a pin that set nothing fails. The zero BuildSettings keeps the
// migration runner's own rule: 1GB, or the session's own memory where it is larger, and no
// parallel worker. A worker count past 8 is refused before the session is touched.
func TestAPinnedReindexSessionTakesTheBuildsMemoryAndWorkers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	url := testpg.URL(t)
	locking := Locking{IndexBuildTimeout: 400 * time.Millisecond, Clock: clocktest.New(time.Unix(0, 0).UTC())}
	unpinned := map[string]string{
		"maintenance_work_mem": "64MB", "max_parallel_maintenance_workers": "1", "lock_timeout": "7s",
		"statement_timeout": "9s", "transaction_timeout": "11s", "client_min_messages": "notice",
		"client_connection_check_interval": "1s",
	}
	prime := func(conn *pgx.Conn, memory string) {
		t.Helper()
		for name, value := range unpinned {
			if name == "maintenance_work_mem" {
				value = memory
			}
			if _, err := conn.Exec(ctx, `select set_config($1, $2, false)`, name, value); err != nil {
				t.Fatalf("set %s to %s: %v", name, value, err)
			}
		}
	}

	for _, row := range []struct {
		name          string
		sessionMemory string
		build         BuildSettings
		memory        string
		workers       string
	}{
		{"the build's own memory and workers", "64MB", BuildSettings{MaintenanceWorkMem: "2GB", ParallelWorkers: 3}, "2GB", "3"},
		{"a build memory below the session's", "4GB", BuildSettings{MaintenanceWorkMem: "512MB", ParallelWorkers: 2}, "512MB", "2"},
		{"the zero BuildSettings", "64MB", BuildSettings{}, "1GB", "0"},
		{"the zero BuildSettings beside a larger session memory", "2GB", BuildSettings{}, "2GB", "0"},
	} {
		t.Run(row.name, func(t *testing.T) {
			conn := connect(t, ctx, url)
			prime(conn, row.sessionMemory)
			before := readBuildSession(t, ctx, conn)
			if before["max_parallel_maintenance_workers"] == row.workers || before["client_min_messages"] == "error" || before["statement_timeout"] == "0" {
				t.Fatalf("control: the session starts at %v, which already holds what the pin sets", before)
			}
			if err := locking.PinConcurrentIndexSession(ctx, conn, row.build); err != nil {
				t.Fatalf("PinConcurrentIndexSession(%+v) = %v", row.build, err)
			}
			want := map[string]string{
				"maintenance_work_mem": row.memory, "max_parallel_maintenance_workers": row.workers, "lock_timeout": "400ms",
				"statement_timeout": "0", "transaction_timeout": "0", "client_min_messages": "error",
				"client_connection_check_interval": "0",
			}
			got := readBuildSession(t, ctx, conn)
			for _, name := range buildSessionSettings {
				if got[name] != want[name] {
					t.Errorf("%s = %q after the pin, want %q (it was %q)", name, got[name], want[name], before[name])
				}
			}
		})
	}

	t.Run("a worker count past 8", func(t *testing.T) {
		conn := connect(t, ctx, url)
		prime(conn, "64MB")
		err := locking.PinConcurrentIndexSession(ctx, conn, BuildSettings{ParallelWorkers: 9})
		if err == nil || !strings.Contains(err.Error(), "9") {
			t.Fatalf("PinConcurrentIndexSession with 9 workers = %v, want a refusal naming 9", err)
		}
		if got := readBuildSession(t, ctx, conn); got["lock_timeout"] != "7s" || got["max_parallel_maintenance_workers"] != "1" {
			t.Errorf("after the refusal the session reads %v, want it as it was", got)
		}
	})
}

// TestAConcurrentReindexReplacesTheIndex: the rebuild leaves a valid index of the same name on the
// same table under a new OID, the rebuild's own new index swapped in; an index named without its
// schema is refused before anything runs.
func TestAConcurrentReindexReplacesTheIndex(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := connect(t, ctx, testpg.URL(t))
	if _, err := conn.Exec(ctx, "create table things (kind text); insert into things select g::text from generate_series(1, 100) g; create index things_kind on things (kind)"); err != nil {
		t.Fatal(err)
	}
	before := indexState(t, ctx, conn, "things_kind")
	locking := Locking{Clock: clocktest.New(time.Unix(0, 0).UTC())}
	if err := locking.ExecConcurrentReindexOutlivingCancel(ctx, conn, pgx.Identifier{"things_kind"}, BuildSettings{}, nil); err == nil {
		t.Fatal("a reindex of an index named without its schema ran, want a refusal")
	}
	if got := indexState(t, ctx, conn, "things_kind"); got != before {
		t.Fatalf("after the refused reindex things_kind is %+v, want it as it was (%+v)", got, before)
	}
	if err := locking.ExecConcurrentReindexOutlivingCancel(ctx, conn, pgx.Identifier{"public", "things_kind"}, BuildSettings{ParallelWorkers: 0}, nil); err != nil {
		t.Fatalf("ExecConcurrentReindexOutlivingCancel = %v", err)
	}
	after := indexState(t, ctx, conn, "things_kind")
	if after.OID == before.OID || !after.Valid || after.Table != "things" {
		t.Errorf("after the reindex things_kind is %+v, want a valid index on things under a new OID (it was %d)", after, before.OID)
	}
}

// recordedBuild is one CREATE INDEX as recordBuildSettings' trigger saw it: the index's statement and
// the maintenance_work_mem and max_parallel_maintenance_workers of its session.
type recordedBuild struct {
	statement, memory, workers string
}

// recordBuildSettings makes an event trigger on conn's database that writes each CREATE INDEX's
// statement, maintenance_work_mem and max_parallel_maintenance_workers into built_with as the
// statement starts, and answers a read of what it wrote. Only a superuser creates an event trigger,
// so the test skips where the login is none, and fails so on GitHub Actions (testdb.SkipOutsideCI).
func recordBuildSettings(t *testing.T, ctx context.Context, conn *pgx.Conn) func() []recordedBuild {
	t.Helper()
	var superuser bool
	if err := conn.QueryRow(ctx, "select rolsuper from pg_roles where rolname = session_user").Scan(&superuser); err != nil {
		t.Fatalf("ask the server whether the test database's login is a superuser: %v", err)
	}
	if !superuser {
		testdb.SkipOutsideCI(t, "the test database's login is no superuser, and only one creates the event trigger that records each build's settings")
	}
	if _, err := conn.Exec(ctx, `create table built_with (statement text, memory text, workers text);
		create function record_build_settings() returns event_trigger language plpgsql as $fn$
		begin
			insert into built_with values (current_query(), current_setting('maintenance_work_mem'), current_setting('max_parallel_maintenance_workers'));
		end $fn$;
		create event trigger record_build_settings on ddl_command_start when tag in ('CREATE INDEX') execute function record_build_settings()`); err != nil {
		t.Fatalf("make the trigger that records each build's settings: %v", err)
	}
	return func() []recordedBuild {
		t.Helper()
		rows, err := conn.Query(ctx, "select statement, memory, workers from built_with")
		if err != nil {
			t.Fatalf("read the recorded builds: %v", err)
		}
		builds, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (recordedBuild, error) {
			var b recordedBuild
			return b, row.Scan(&b.statement, &b.memory, &b.workers)
		})
		if err != nil {
			t.Fatalf("read the recorded builds: %v", err)
		}
		if _, err := conn.Exec(ctx, "truncate built_with"); err != nil {
			t.Fatalf("empty the recorded builds: %v", err)
		}
		return builds
	}
}

// TestOnlyGraphBuildsGetSizedMemoryOrWorkers: with the session at max_parallel_maintenance_workers
// 3 and maintenance_work_mem 7MB, a migration's concurrent build, and an IndexBuild given no
// settings, run at IndexBuildMaintenanceWorkMem and no worker, as the trigger that records each
// CREATE INDEX shows; an HNSW IndexBuild given settings runs at exactly their memory and workers.
// An IndexBuild that is not using hnsw and carries settings, memory or workers alone, is refused
// before anything is sent, with an error naming the index, and so is one asking for more than 8
// workers; the trigger records nothing for any of them. Each call gives the session's 7MB and 3
// back.
func TestOnlyGraphBuildsGetSizedMemoryOrWorkers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := connect(t, ctx, testpg.URL(t))
	recorded := recordBuildSettings(t, ctx, conn)
	if _, err := conn.Exec(ctx, `create extension if not exists vector; create table things (kind text);
		create table points (v vector(3)); insert into points select array[g, g, g]::vector(3) from generate_series(1, 50) g;
		set maintenance_work_mem = '7MB';
		set max_parallel_maintenance_workers = 3`); err != nil {
		t.Fatal(err)
	}
	locking := Locking{Clock: clocktest.New(time.Unix(0, 0).UTC())}
	sessionKept := func(after string) {
		t.Helper()
		var memory, workers string
		if err := conn.QueryRow(ctx, "select current_setting('maintenance_work_mem'), current_setting('max_parallel_maintenance_workers')").Scan(&memory, &workers); err != nil || memory != "7MB" || workers != "3" {
			t.Errorf("after %s the session's maintenance_work_mem is %q and max_parallel_maintenance_workers %q (%v), want 7MB and 3", after, memory, workers, err)
		}
	}
	ranAt := func(name string, memory, workers string) {
		t.Helper()
		builds := recorded()
		if len(builds) != 1 || builds[0].memory != memory || builds[0].workers != workers {
			t.Errorf("%s: the trigger recorded %+v, want one build at maintenance_work_mem %s and %s workers", name, builds, memory, workers)
		}
	}

	if err := locking.ExecNonTransactional(ctx, conn, indexMigration(), nil); err != nil {
		t.Fatalf("ExecNonTransactional: %v", err)
	}
	ranAt("a migration's build", IndexBuildMaintenanceWorkMem, "0")
	sessionKept("a migration's build")

	plain := IndexBuild{Name: "plain hnsw build", Schema: "public", Table: "points", Index: "points_plain", Definition: "using hnsw (v vector_l2_ops)"}
	if err := locking.ExecIndexBuildOutlivingCancel(ctx, conn, plain, nil, nil); err != nil {
		t.Fatalf("the HNSW IndexBuild with no settings: %v", err)
	}
	ranAt("an HNSW IndexBuild with no settings", IndexBuildMaintenanceWorkMem, "0")
	sessionKept("an HNSW IndexBuild with no settings")

	sized := IndexBuild{Name: "sized hnsw build", Schema: "public", Table: "points", Index: "points_sized",
		Definition: "using hnsw (v vector_l2_ops) with (m = 16, ef_construction = 64)", Settings: &BuildSettings{MaintenanceWorkMem: "96MB", ParallelWorkers: 2}}
	if err := locking.ExecIndexBuildOutlivingCancel(ctx, conn, sized, nil, nil); err != nil {
		t.Fatalf("the sized HNSW IndexBuild: %v", err)
	}
	ranAt("a sized HNSW IndexBuild", "96MB", "2")
	sessionKept("a sized HNSW IndexBuild")

	for _, row := range []struct {
		name  string
		build IndexBuild
		says  string
	}{
		{"a bm25 build with memory", IndexBuild{Name: "bm25 with memory", Schema: "public", Table: "things", Index: "things_bm25_memory",
			Definition: "using bm25 (kind) with (text_config = 'english')", Settings: &BuildSettings{MaintenanceWorkMem: "96MB"}}, "using hnsw"},
		{"a bm25 build with workers", IndexBuild{Name: "bm25 with workers", Schema: "public", Table: "things", Index: "things_bm25_workers",
			Definition: "using bm25 (kind) with (text_config = 'english')", Settings: &BuildSettings{ParallelWorkers: 2}}, "using hnsw"},
		{"a btree build with settings", IndexBuild{Name: "btree with settings", Schema: "public", Table: "things", Index: "things_btree_sized",
			Definition: "(kind)", Settings: &BuildSettings{MaintenanceWorkMem: "96MB", ParallelWorkers: 1}}, "using hnsw"},
		{"an HNSW build asking for 9 workers", IndexBuild{Name: "hnsw with 9 workers", Schema: "public", Table: "points", Index: "points_nine",
			Definition: "using hnsw (v vector_l2_ops)", Settings: &BuildSettings{MaintenanceWorkMem: "96MB", ParallelWorkers: 9}}, "9"},
	} {
		err := locking.ExecIndexBuildOutlivingCancel(ctx, conn, row.build, nil, nil)
		if !errors.Is(err, ErrBuildSettingsRefused) || !strings.Contains(err.Error(), row.build.Index) || !strings.Contains(err.Error(), row.says) {
			t.Errorf("%s: ExecIndexBuildOutlivingCancel = %v, want ErrBuildSettingsRefused naming %s and %q", row.name, err, row.build.Index, row.says)
		}
		if builds := recorded(); len(builds) != 0 {
			t.Errorf("%s: the trigger recorded %+v, want nothing sent", row.name, builds)
		}
		sessionKept(row.name)
	}
}
