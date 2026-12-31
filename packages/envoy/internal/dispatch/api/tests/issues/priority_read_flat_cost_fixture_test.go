//go:build !race && testhooks

package issues_test

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const flatCostAddedIssues = 18_800

var verifyFreshFlatCostFixture = flag.Bool("verify-flat-cost-restore", false, "compare the restored fixture with fresh growth from the small dump")

type flatCostFingerprint struct {
	Time  time.Time
	Small []flatCostTableFingerprint
	Large []flatCostTableFingerprint
}

type flatCostTableFingerprint struct {
	Table   string
	Columns []string
	Rows    int64
	Digest  string
}

// These columns differ in the two per-row control databases of the fixture equivalence test.
var flatCostWriteTimeColumns = []string{
	"public.embeddings.next_attempt_at",
	"public.embeddings.created_at",
	"public.embeddings.pending_since",
	"public.projects.created_at",
	"public.search_coverage_issues.waited_since",
	"public.search_coverage_issues.inputs",
	"public.search_term_queue.xid",
	"public.search_upkeep_marks.xid",
	"public.search_upkeep_marks.written_at",
	"public.task_progress_owed.owed_at",
}

func buildFlatCostFixture(t *testing.T) {
	t.Helper()
	seconds, err := strconv.ParseInt(os.Getenv("DISPATCH_FLAT_COST_BUILD_TIME"), 10, 64)
	if err != nil {
		t.Fatalf("read the fixture build clock: %v", err)
	}
	at := time.Unix(seconds, 0).UTC()
	clock := clocktest.New(at)
	database := storetest.Open(t)
	handler, _, _, stop := testserver.NewStoppableTestServer(t, testserver.TestServerOptions{
		Clock: clock, DocumentClock: clock, Store: database, LeavesOwedSettlements: true,
	})
	t.Cleanup(stop)
	seedSmallPriorityWriteFixtureOnClock(t, handler, database, clock.Now)
	stop()
	database = withJITOff(t, database)
	clients := storetest.RequireClients(t, database)
	smallIssues, _ := flatCostCensus(t, database)
	if smallIssues*flatCostSmallGrowth != flatCostAddedIssues {
		t.Fatalf("seed has %d issues. Growth at %d per issue must add exactly %d", smallIssues, flatCostSmallGrowth, flatCostAddedIssues)
	}

	fingerprint := flatCostFingerprint{Time: at, Small: fingerprintFlatCostTables(t, database)}
	clients.DumpTo(t, database, os.Getenv("DISPATCH_FLAT_COST_BUILD_SMALL"))
	growFlatCostFixture(t, database, flatCostAddedIssues)
	fingerprint.Large = fingerprintFlatCostTables(t, database)
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), "set local session_replication_role = replica"); err != nil {
			return err
		}
		changed, err := tx.Exec(t.Context(), "update public.projects set name = name || ' changed in the dump' where key = 'SIDE'")
		if err != nil {
			return err
		}
		if changed.RowsAffected() != 1 {
			return fmt.Errorf("changed %d rows in the wiring control, want 1", changed.RowsAffected())
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	clients.DumpTo(t, database, os.Getenv("DISPATCH_FLAT_COST_BUILD_LARGE"))
	encoded, err := json.Marshal(fingerprint)
	if err != nil {
		t.Fatalf("encode the fixture fingerprint: %v", err)
	}
	if err := os.WriteFile(os.Getenv("DISPATCH_FLAT_COST_BUILD_FINGERPRINT"), encoded, 0o600); err != nil {
		t.Fatalf("write the fixture fingerprint: %v", err)
	}
}

func readRestoredFlatCostFixture(t *testing.T) {
	encoded, err := os.ReadFile(flatCostFixturePath(t, "DISPATCH_FLAT_COST_FINGERPRINT"))
	if err != nil {
		t.Fatalf("read the fixture fingerprint: %v", err)
	}
	var fingerprint flatCostFingerprint
	if err := json.Unmarshal(encoded, &fingerprint); err != nil {
		t.Fatalf("decode the fixture fingerprint: %v", err)
	}
	if fingerprint.Time.IsZero() {
		t.Fatal("the fixture fingerprint has no build clock")
	}

	clients := storetest.RequireClients(t, storetest.Open(t))
	smallDump := flatCostFixturePath(t, "DISPATCH_FLAT_COST_SMALL")
	small := clients.OpenRestored(t, smallDump)
	large := clients.OpenRestored(t, flatCostFixturePath(t, "DISPATCH_FLAT_COST_LARGE"))
	requireFlatCostFingerprint(t, "restored small fixture", small, fingerprint.Small)
	requireFlatCostFingerprint(t, "restored large fixture", large, fingerprint.Large)
	if *verifyFreshFlatCostFixture {
		fresh := storetest.ClockAt(t, clients.OpenRestored(t, smallDump), fingerprint.Time)
		growFlatCostFixture(t, fresh, flatCostAddedIssues)
		requireFlatCostFingerprint(t, "freshly grown large fixture", fresh, fingerprint.Large)
	}
	small = withJITOff(t, storetest.ClockAt(t, small, fingerprint.Time))
	large = withJITOff(t, storetest.ClockAt(t, large, fingerprint.Time))
	requireFlatCost(t, small, clocktest.New(fingerprint.Time), func(smallIssues int) *store.Store {
		var largeIssues int
		if err := large.Pool.QueryRow(t.Context(), "select count(*) from issues").Scan(&largeIssues); err != nil {
			t.Fatalf("count restored issues: %v", err)
		}
		if largeIssues-smallIssues != flatCostAddedIssues || smallIssues*flatCostSmallGrowth != flatCostAddedIssues {
			t.Fatalf("restored fixture has %d small and %d large issues. Want exactly %d added at %d per small issue", smallIssues, largeIssues, flatCostAddedIssues, flatCostSmallGrowth)
		}
		return large
	})
}

func flatCostFixturePath(t *testing.T, variable string) string {
	t.Helper()
	name := os.Getenv(variable)
	if name == "" {
		t.Fatalf("%s names no flat-cost fixture runfile", variable)
	}
	if filepath.IsAbs(name) {
		return name
	}
	return filepath.Join(os.Getenv("TEST_SRCDIR"), name)
}

func fingerprintFlatCostTables(t *testing.T, database *store.Store) []flatCostTableFingerprint {
	t.Helper()
	tables := flatCostCatalog(t, database)
	fingerprint := make([]flatCostTableFingerprint, len(tables))
	batch := &pgx.Batch{}
	for i, table := range tables {
		columns := []string{}
		for _, column := range table.columns {
			if !slices.Contains(flatCostWriteTimeColumns, table.name+"."+column) {
				columns = append(columns, column)
			}
		}
		fingerprint[i] = flatCostTableFingerprint{Table: table.name, Columns: columns}
		rows := `select '[]' as row_text from ` + table.name
		if len(columns) > 0 {
			rows = `select row_to_json(kept)::text as row_text from (select ` + strings.Join(columns, ", ") + ` from ` + table.name + `) kept`
		}
		batch.Queue(`select count(*), coalesce(md5(string_agg(row_text, chr(10) order by row_text collate "C")), '') from (` + rows + `) as rows`).QueryRow(func(row pgx.Row) error {
			return row.Scan(&fingerprint[i].Rows, &fingerprint[i].Digest)
		})
	}
	if err := database.Pool.SendBatch(t.Context(), batch).Close(); err != nil {
		t.Fatalf("read the flat-cost fixture fingerprint: %v", err)
	}
	return fingerprint
}

func requireFlatCostFingerprint(t *testing.T, fixture string, database *store.Store, want []flatCostTableFingerprint) {
	t.Helper()
	got := fingerprintFlatCostTables(t, database)
	if len(got) != len(want) {
		t.Fatalf("%s fingerprint has %d catalog tables, want %d", fixture, len(got), len(want))
	}
	for i, table := range got {
		expected := want[i]
		if table.Table != expected.Table || !slices.Equal(table.Columns, expected.Columns) {
			t.Fatalf("%s fingerprint catalog entry %d is %s %v, want %s %v", fixture, i, table.Table, table.Columns, expected.Table, expected.Columns)
		}
		if table.Rows != expected.Rows || table.Digest != expected.Digest {
			t.Fatalf("%s fingerprint of %s has %d rows and digest %s, want %d rows and digest %s", fixture, table.Table, table.Rows, table.Digest, expected.Rows, expected.Digest)
		}
	}
	t.Logf("%s fingerprint matched across %d catalog tables", fixture, len(got))
}
