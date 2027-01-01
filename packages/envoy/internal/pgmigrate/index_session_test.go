package pgmigrate

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testpg"
)

func TestOnlyGraphBuildsGetSizedMemoryOrWorkers(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := connect(t, ctx, testpg.URL(t))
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
		sessionKept(row.name)
	}
}
