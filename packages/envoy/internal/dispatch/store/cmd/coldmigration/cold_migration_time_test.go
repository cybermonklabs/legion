package main

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"os"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/cmd/coldmigration/calibration"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

const databaseURLEnv = "DISPATCH_TEST_DATABASE_URL"

// A cut is due when the count in the log of coldmigration_test reaches the figure of Mark, which the
// log gives too: above the bound, coldmigration_test fails in main's own run
// (.github/workflows/main-cache.yaml) for each change that reaches the store, and a cut can have to
// wait for a deploy. A baseline takes many blocks of its own, so a cut gains little until many files
// stand after the newest baseline.
func TestAColdMigrationOfTheWholeSetStaysUnderTheBound(t *testing.T) {
	server := os.Getenv(databaseURLEnv)
	if server == "" {
		testdb.SkipOutsideCI(t, "set %s to the server to migrate on, as the target's postgres service does", databaseURLEnv)
	}
	t.Logf("the processor is %s, and the load average is %s", processorOf(readProc("cpuinfo")), lastMinuteOf(readProc("loadavg")))
	var stdout, stderr bytes.Buffer
	code := run([]string{urlFlag, server}, &stdout, &stderr)
	for _, out := range []*bytes.Buffer{&stdout, &stderr} {
		for line := range strings.Lines(out.String()) {
			t.Log(strings.TrimSuffix(line, "\n"))
		}
	}
	if code != exitWithin {
		t.Fatalf("cold migration exited %d: the lines above give the blocks and the bound, or why no measurement was taken", code)
	}
	inForce, err := calibration.InForce()
	if err != nil {
		t.Fatal(err)
	}
	if due := fmt.Sprintf("a new baseline is due at %d, the 24 s figure", inForce.Figure(24)); !strings.Contains(stdout.String(), due) {
		t.Errorf("the log lacks %q", due)
	}
}

// The store gives the open role its rights after each file of a run that begins on a database with the
// open role, and a cold migration begins on an empty one. So a replay that stopped and went on would
// count blocks that no cold migration takes, and the bound would fall.
func TestAReplayCountsOnlyTheBlocksOfAColdMigration(t *testing.T) {
	t.Parallel()
	server := os.Getenv(databaseURLEnv)
	if server == "" {
		testdb.SkipOutsideCI(t, "set %s to the server to migrate on, as the target's postgres service does", databaseURLEnv)
	}
	set := fstest.MapFS{"migrations/20261229080400_open_role.up.sql": {Data: []byte(`
create function public.dispatch_rule_is_false(pg_node_tree) returns boolean language sql as 'select false';
create function public.dispatch_equal_request_roles() returns void language plpgsql as $$
begin
  for i in 1..50 loop
    perform count(prosrc) from pg_catalog.pg_proc;
  end loop;
end
$$;`)}}
	const newest = 10
	for i := range newest {
		set[fmt.Sprintf("migrations/%d_right.up.sql", 20270101000000+i)] = &fstest.MapFile{Data: fmt.Appendf(nil, "create table public.t%d (id int); revoke all on public.t%d from public;", i, i)}
	}
	ctx := context.Background()
	var cold int64
	if err := onScratch(ctx, server, func(scratch testdb.Scratch) error {
		if _, err := migrate(ctx, scratch.URL(), func(s *store.Store) error {
			_, err := s.MigrateLoaded(ctx, func() ([]pgmigrate.Migration, error) { return pgmigrate.LoadBuilt(set, "migrations") }, pgmigrate.Through(math.MaxInt))
			return err
		}); err != nil {
			return err
		}
		var err error
		cold, err = blocksOf(ctx, server, scratch.Name)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var record calibration.Record
	if _, err := replay(ctx, server, set, newest, &record); err != nil {
		t.Fatal(err)
	}
	t.Logf("a cold migration takes %d blocks, its replay %d, and the newest %d files %d", cold, record.Replay.Blocks, newest, record.Newest.Blocks)
	if record.Replay.Blocks > cold+cold/10 {
		t.Errorf("the replay counts %d blocks, and a cold migration of the same files takes %d", record.Replay.Blocks, cold)
	}
	if record.Newest.Blocks > cold/2 {
		t.Errorf("the newest %d files count %d blocks of %d, and they make one table each", newest, record.Newest.Blocks, cold)
	}
}

func TestBlocksOfCountsSharedBufferHitsAndReads(t *testing.T) {
	t.Parallel()
	server := os.Getenv(databaseURLEnv)
	if server == "" {
		testdb.SkipOutsideCI(t, "set %s to the server to count blocks on, as the target's postgres service does", databaseURLEnv)
	}
	ctx := context.Background()
	scratch, err := testdb.CreateScratch(ctx, server, "template0", "cold_migration_blocks")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := scratch.Drop(context.Background(), server); err != nil {
			t.Error(err)
		}
	})
	worker, err := testdb.Connect(ctx, urlFlag, scratch.URL())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = worker.Close(ctx) }()
	for range 3 {
		var procedures int64
		if err := worker.QueryRow(ctx, `select count(prosrc) from pg_catalog.pg_proc`).Scan(&procedures); err != nil {
			t.Fatalf("scan the scratch database's catalog: %v", err)
		}
		if procedures == 0 {
			t.Fatal("the scratch database's catalog holds no procedures to scan")
		}
	}
	if _, err := worker.Exec(ctx, `select pg_stat_force_next_flush()`); err != nil {
		t.Fatalf("flush the worker's statistics: %v", err)
	}
	if err := worker.Close(ctx); err != nil {
		t.Fatalf("disconnect the worker: %v", err)
	}
	observer, err := testdb.Connect(ctx, urlFlag, server)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = observer.Close(ctx) }()
	if _, err := observer.Exec(ctx, "alter database "+pgx.Identifier{scratch.Name}.Sanitize()+" allow_connections false"); err != nil {
		t.Fatalf("prevent new backends from changing the scratch database's counters: %v", err)
	}
	blocks, err := blocksOf(ctx, server, scratch.Name)
	if err != nil {
		t.Fatal(err)
	}
	var hits, reads int64
	if err := observer.QueryRow(ctx, `select blks_hit, blks_read from pg_stat_database where datname = $1`, scratch.Name).Scan(&hits, &reads); err != nil {
		t.Fatalf("read the scratch database's block counters: %v", err)
	}
	if hits <= 0 || reads <= 0 {
		t.Fatalf("the scratch database counted %d shared-buffer hits and %d reads, want both positive", hits, reads)
	}
	if want := hits + reads; blocks != want {
		t.Errorf("blocksOf = %d blocks, want %d (%d shared-buffer hits + %d reads)", blocks, want, hits, reads)
	}
}
