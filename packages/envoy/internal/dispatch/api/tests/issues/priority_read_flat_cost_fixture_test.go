//go:build !race && testhooks

package issues_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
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
	clients := storetest.DeclaredClients(t, filepath.Dir(flatCostFixturePath(t, "DISPATCH_FLAT_COST_POSTGRES")))
	smallIssues, _ := flatCostCensus(t, database)
	if smallIssues*flatCostSmallGrowth != flatCostAddedIssues {
		t.Fatalf("seed has %d issues. Growth at %d per issue must add exactly %d", smallIssues, flatCostSmallGrowth, flatCostAddedIssues)
	}

	fingerprint := flatCostFingerprint{Time: at}
	t.Log("measure the original buffer assertion before logical restore")
	requireFlatCost(t, database, clock, func(int) *store.Store {
		logFlatCostRelationPages(t, "native small", database)
		fingerprint.Small = fingerprintFlatCostTables(t, database)
		clients.DumpTo(t, database, os.Getenv("DISPATCH_FLAT_COST_BUILD_SMALL"))
		growFlatCostFixture(t, database, flatCostAddedIssues)
		logFlatCostRelationPages(t, "native large", database)
		fingerprint.Large = fingerprintFlatCostTables(t, database)
		clients.DumpTo(t, database, os.Getenv("DISPATCH_FLAT_COST_BUILD_LARGE"))
		return database
	})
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

	clients := storetest.DeclaredClients(t, filepath.Dir(flatCostFixturePath(t, "DISPATCH_FLAT_COST_POSTGRES")))
	smallDump := flatCostFixturePath(t, "DISPATCH_FLAT_COST_SMALL")
	small := clients.OpenRestored(t, smallDump)
	large := clients.OpenRestored(t, flatCostFixturePath(t, "DISPATCH_FLAT_COST_LARGE"))
	requireFlatCostFingerprint(t, "restored small fixture", small, fingerprint.Small)
	requireFlatCostFingerprint(t, "restored large fixture", large, fingerprint.Large)
	logFlatCostRelationPages(t, "restored small", small)
	logFlatCostRelationPages(t, "restored large", large)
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

func logFlatCostRelationPages(t *testing.T, phase string, database *store.Store) {
	t.Helper()
	var pages string
	if err := database.Pool.QueryRow(t.Context(), `
		select string_agg(format('%s=%s/%s', c.relname,
			pg_relation_size(c.oid) / current_setting('block_size')::int, c.relpages),
			', ' order by c.relname)
		from pg_class c
		left join pg_index i on i.indexrelid = c.oid
		join pg_class h on h.oid = coalesce(i.indrelid, c.oid)
		where h.oid in ('public.issues'::regclass, 'public.events'::regclass,
			'public.priority_nodes'::regclass, 'public.priority_tuples'::regclass,
			'public.priority_members'::regclass, 'public.project_access'::regclass)
	`).Scan(&pages); err != nil {
		t.Fatalf("read physical and estimated relation pages for %s: %v", phase, err)
	}
	t.Logf("%s actual/estimated relation pages: %s", phase, pages)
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
	rows, err := database.Pool.Query(t.Context(), `
		select format('%I.%I', n.nspname, c.relname), c.relkind = 'p',
			array(select format('%I', a.attname) from pg_attribute a
				where a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped order by a.attnum),
			case when c.relkind = 'p' then array(
				select format('%I.%I', pn.nspname, pc.relname)
				from pg_partition_tree(c.oid::regclass) p
				join pg_class pc on pc.oid = p.relid
				join pg_namespace pn on pn.oid = pc.relnamespace
				where p.isleaf
				order by format('%I.%I', pn.nspname, pc.relname) collate "C"
			) else array[]::text[] end
		from pg_class c
		join pg_namespace n on n.oid = c.relnamespace
		where c.relkind in ('r', 'p') and n.nspname not in ('pg_catalog', 'information_schema') and n.nspname !~ '^pg_'
		order by format('%I.%I', n.nspname, c.relname) collate "C"`)
	if err != nil {
		t.Fatalf("list the flat-cost fixture tables: %v", err)
	}
	type catalogEntry struct {
		name        string
		partitioned bool
		columns     []string
		leaves      []string
	}
	tables, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (catalogEntry, error) {
		var table catalogEntry
		return table, row.Scan(&table.name, &table.partitioned, &table.columns, &table.leaves)
	})
	if err != nil || len(tables) == 0 {
		t.Fatalf("list the flat-cost fixture catalog: got %d tables: %v", len(tables), err)
	}
	fingerprint := make([]flatCostTableFingerprint, len(tables))
	stored := make(map[string]int, len(tables))
	batch := &pgx.Batch{}
	for i, table := range tables {
		columns := []string{}
		for _, column := range table.columns {
			if !slices.Contains(flatCostWriteTimeColumns, table.name+"."+column) {
				columns = append(columns, column)
			}
		}
		fingerprint[i] = flatCostTableFingerprint{Table: table.name, Columns: columns}
		if table.partitioned {
			continue
		}
		stored[table.name] = i
		rows := `select '[]' as row_text from only ` + table.name
		if len(columns) > 0 {
			rows = `select row_to_json(kept)::text as row_text from (select ` + strings.Join(columns, ", ") + ` from only ` + table.name + `) kept`
		}
		batch.Queue(`select count(*), coalesce(md5(string_agg(row_text, chr(10) order by row_text collate "C")), '') from (` + rows + `) as rows`).QueryRow(func(row pgx.Row) error {
			return row.Scan(&fingerprint[i].Rows, &fingerprint[i].Digest)
		})
	}
	if err := database.Pool.SendBatch(t.Context(), batch).Close(); err != nil {
		t.Fatalf("read the flat-cost fixture fingerprint: %v", err)
	}
	// A partitioned parent has no storage. Represent its rows by all its leaf fingerprints,
	// so the leaf rows are read only once and the parent's catalog entry still participates.
	for i, table := range tables {
		if !table.partitioned {
			continue
		}
		leaves := make([]flatCostTableFingerprint, 0, len(table.leaves))
		for _, leaf := range table.leaves {
			index, ok := stored[leaf]
			if !ok {
				t.Fatalf("partition %s of %s is absent from the fixture fingerprint", leaf, table.name)
			}
			leaves = append(leaves, fingerprint[index])
			fingerprint[i].Rows += fingerprint[index].Rows
		}
		encoded, err := json.Marshal(leaves)
		if err != nil {
			t.Fatalf("encode the partition fingerprints of %s: %v", table.name, err)
		}
		hash := sha256.Sum256(encoded)
		fingerprint[i].Digest = hex.EncodeToString(hash[:])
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
