package pgmigrate

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testpg"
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
