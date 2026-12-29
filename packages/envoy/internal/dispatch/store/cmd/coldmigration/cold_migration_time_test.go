package main

import (
	"bytes"
	"context"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testpg/testdb"
)

// databaseURLEnv names the server the target's postgres service starts (bazel/go/services.bzl).
const databaseURLEnv = "DISPATCH_TEST_DATABASE_URL"

// coldMigrationBound is the most shared-buffer blocks a cold migration of the whole set may hit or
// read: the 20 s figure of the calibration the store README records (coldmigration --calibrate),
// rounded down to a whole thousand blocks. So a cold migration within it takes at most 20 s on an
// ubuntu-24.04-arm runner, the calibration's class, at the cost a block of its slowest run, the
// one whose 20 s figure is the lowest. The count is the migration's work, not its time, so a loaded
// machine leaves it about as it is: beside 32 busy loops on 16 CPUs it moved by under 3%
// (build-cluster run 20261222T173911Z-492e4ef85236-d740).
const coldMigrationBound = 1_214_000

// A cold migration of Dispatch's whole set, on an empty database the command makes from
// template1, hits or reads at most coldMigrationBound shared-buffer blocks. The count is the
// migration's work, which a loaded machine leaves about as it is, so the test runs beside others.
// Its log prints the count of migrations, the blocks and the bound.
func TestAColdMigrationOfTheWholeSetStaysUnderTheBound(t *testing.T) {
	server := os.Getenv(databaseURLEnv)
	if server == "" {
		testdb.SkipOutsideCI(t, "set %s to the server to migrate on, as the target's postgres service does", databaseURLEnv)
	}
	var stdout, stderr bytes.Buffer
	code := run([]string{urlFlag, server, "--bound", strconv.Itoa(coldMigrationBound)}, &stdout, &stderr)
	for _, out := range []*bytes.Buffer{&stdout, &stderr} {
		for line := range strings.Lines(out.String()) {
			t.Log(strings.TrimSuffix(line, "\n"))
		}
	}
	if code != exitWithin {
		t.Fatalf("cold migration exited %d: the lines above give the blocks and the bound, or why no measurement was taken", code)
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
