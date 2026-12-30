package telemetry_test

import (
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

const (
	laterMigrationsStart        = startingStateVersion
	newestMigrationsStart       = 20261227063300
	ciJobsBeforeLaterMigrations = "70" + unreadCIJobFields + "\n71" + completedCIJobFields

	// Two more tests, each in its own target, send the migrations from one of these versions on again: the
	// first ends before the second starts, and the second has no end.
	runAgainFromDerivedViews = 20261229030000
	runAgainFromCITimeouts   = repositoryCITimeoutsVersion
)

func storedRows(t *testing.T, store *telemetrytest.Store) map[string]int {
	t.Helper()
	const tables = "SELECT name, if(engine = 'ReplicatedMergeTree', '', ' FINAL') FROM system.tables WHERE database = 'events' AND engine LIKE '%MergeTree'"
	rows := map[string]int{}
	for table := range strings.Lines(store.Query(t, telemetrytest.Admin, tables)) {
		name, final, _ := strings.Cut(strings.TrimSuffix(table, "\n"), "\t")
		rows[name] = count(t, store, "SELECT count() FROM events."+name+final)
	}
	return rows
}

func requireUnknownHoleOfTL2(t *testing.T, store *telemetrytest.Store, when string, views ...string) {
	t.Helper()
	for _, view := range views {
		if got := store.Query(t, telemetrytest.Admin, strings.Replace(unknownSegmentsQuery, "%s", view, 1)); got != unknownHoleSegments {
			t.Fatalf("%s, TL-2's segments in %s:\n got %s\nwant %s", when, view, got, unknownHoleSegments)
		}
	}
}

func TestLaterMigrationsKeepTheStoredRowsAndTypeNewOnes(t *testing.T) {
	store := sharedStore.Start(t, telemetrytest.EnvOptions())
	if _, err := telemetry.MigrateBefore(t.Context(), store.Client(telemetrytest.Schema), laterMigrationsStart); err != nil {
		t.Fatalf("apply the migrations before %d: %v", laterMigrationsStart, err)
	}
	t.Logf("this test applies every migration from %d on: when its whole target takes more than 20 s on a calm machine, move laterMigrationsStart to a prepared state with a later cutoff (docs/testing/bazel-test-services.md), "+
		"once no open pull request holds a migration below it, since no test would apply that file over stored rows", laterMigrationsStart)
	store.GrantReaders(t)
	store.StartReader(t)
	exec := func(statements ...string) {
		t.Helper()
		for _, statement := range statements {
			if err := store.Client(telemetrytest.Admin).Exec(t.Context(), statement); err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
		}
	}
	timelineIssues(t).send(store)
	insertBusIn(t, store, ciJobDelivery(t, 71, "completed"))
	exec(
		"SYSTEM STOP TTL MERGES",
		unknownHole,
		"INSERT INTO events.ci_jobs SELECT * REPLACE (70 AS job_id, 0 AS steps_read, '' AS runner_group_name, '' AS default_branch, [] AS steps) "+
			"FROM events.ci_jobs WHERE name = 'build-71'",
	)
	if got := store.Query(t, telemetrytest.Admin, ciJobFieldsQuery); got != ciJobsBeforeLaterMigrations {
		t.Fatalf("events.ci_jobs' jobs before the later migrations:\n%s\nwant:\n%s", got, ciJobsBeforeLaterMigrations)
	}
	refreshIssue(t, store, "TL", "TL-2")
	exec("SYSTEM STOP VIEW events." + timelineRefresh)
	requireUnknownHoleOfTL2(t, store, "before the later migrations", "events.issue_timeline")
	before := storedRows(t, store)
	for _, table := range []string{"dispatch_events", "issue_facts", "legion_state_events", "state_unknown_intervals", "timeline_changes", "issue_timeline_rows", "github_deliveries", "ci_jobs"} {
		if before[table] == 0 {
			t.Fatalf("events.%s holds no row before the later migrations, so this test cannot see one lost", table)
		}
	}

	migrations, err := telemetry.EmbeddedSchema()
	if err != nil {
		t.Fatal(err)
	}
	var later []int
	for _, migration := range migrations {
		if migration.Version >= laterMigrationsStart {
			later = append(later, migration.Version)
		}
	}
	if applied := store.MigrateSchema(t); len(applied) < 2 || !slices.Equal(applied, later) {
		t.Fatalf("one pass applied the migrations %v, want each one from %d on, two or more, in order: %v", applied, laterMigrationsStart, later)
	}

	after := storedRows(t, store)
	for table, rows := range before {
		if kept, ok := after[table]; !ok || kept < rows {
			t.Errorf("events.%[1]s held %[2]d rows before the later migrations and holds %[3]d after them (table still there: %[4]t): a migration keeps the rows that the store holds; "+
				"where one removes rows on purpose, lower before[%[1]q] by them here, where one drops the table, delete it from before, and give the reason in the commit message", table, rows, kept, ok)
		}
	}
	requireUnknownHoleOfTL2(t, store, "after the later migrations", "events.issue_timeline", "events.issue_intervals")

	insertBusIn(t, store, ciJobDelivery(t, 72, "completed"))
	want := ciJobsBeforeLaterMigrations + "\n72" + completedCIJobFields
	if got := store.Query(t, telemetrytest.Admin, ciJobFieldsQuery); got != want {
		t.Errorf("events.ci_jobs' jobs, 70 and 71 stored before the later migrations and 72 after them:\n%s\nwant:\n%s", got, want)
	}
	deliveries := parsedFieldsDeliveries(t, "after")
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "INSERT INTO events.bus_in (stream, subject, body) FORMAT JSONEachRow\n"+busRows(t, deliveries)); err != nil {
		t.Fatalf("insert the deliveries after the later migrations: %v", err)
	}
	if rows := count(t, store, "SELECT count() FROM events.github_deliveries WHERE startsWith(fact_key, 'github.after-')"); rows != len(deliveries) {
		t.Errorf("events.github_deliveries holds %d of the %d deliveries sent after the later migrations", rows, len(deliveries))
	}
	requireParsedFieldsEqualTheLiveParse(t, store, "for deliveries after the later migrations")
	requireParsedFieldsHiddenFromTheReader(t, store)
}

// TestEachLaterMigrationRunsAgainOverWhatItMade: the runner records a version after the last
// statement of its file, so after a statement that failed it sends the whole file again. The store
// holds no row: a second send can repair what the first did wrong to rows, so
// TestLaterMigrationsKeepTheStoredRowsAndTypeNewOnes, which reads them, sends each file once.
func TestEachLaterMigrationRunsAgainOverWhatItMade(t *testing.T) {
	requireMigrationsRunAgain(t, laterMigrationsStart, newestMigrationsStart)
}

// TestEachNewestMigrationRunsAgainOverWhatItMade takes the migrations from newestMigrationsStart on,
// where TestEachLaterMigrationRunsAgainOverWhatItMade stops, so each file is in one of the two.
func TestEachNewestMigrationRunsAgainOverWhatItMade(t *testing.T) {
	requireMigrationsRunAgain(t, newestMigrationsStart, math.MaxInt)
}

func requireMigrationsRunAgain(t *testing.T, from, before int) {
	t.Helper()
	store := sharedStore.Start(t, telemetrytest.EnvOptions())
	schema := store.Client(telemetrytest.Schema)
	migrations, err := telemetry.EmbeddedSchema()
	if err != nil {
		t.Fatal(err)
	}
	var older []string
	repeated := 0
	for _, migration := range migrations {
		if migration.Version < from {
			older = append(older, strconv.Itoa(migration.Version))
			continue
		}
		if migration.Version >= before {
			break
		}
		if repeated == 0 {
			requirePreparedStoreHolds(t, store, older)
		}
		repeated++
		if _, err := telemetry.MigrateBefore(t.Context(), schema, migration.Version+1); err != nil {
			t.Fatalf("apply %s: %v", migration.Name, err)
		}
		statements, err := telemetry.Statements(migration.SQL)
		if err != nil {
			t.Fatal(err)
		}
		for index, statement := range statements {
			if err := schema.Exec(t.Context(), statement); err != nil {
				t.Fatalf("%s, statement %d of %d, sent again over what the file made: %v\n"+
					"write it so that it can run again (IF NOT EXISTS, OR REPLACE): after one failed statement the runner sends the whole file again", migration.Name, index+1, len(statements), err)
			}
		}
	}
	if repeated == 0 {
		t.Fatalf("no migration from %d on and before %d ran again", from, before)
	}
}

func requirePreparedStoreHolds(t *testing.T, store *telemetrytest.Store, want []string) {
	t.Helper()
	if count(t, store, "SELECT count() FROM system.tables WHERE database = 'events' AND name = 'legion_schema_versions'") == 0 {
		return
	}
	applied := strings.Fields(store.Query(t, telemetrytest.Admin, "SELECT version FROM events.legion_schema_versions FINAL ORDER BY version"))
	if !slices.Equal(applied, want) {
		t.Fatalf("the prepared store has applied\n%v\nwant every migration before the first that this test takes, and no other:\n%v\n"+
			"give the target a state of bazel/clickhouse/BUILD.bazel whose cutoff is that migration", applied, want)
	}
}

// runMigrationsAgain sends each migration whose version is at least from and less than before a second
// time, over what the file made: the runner records a version after the last statement of its file, so
// after a statement that failed it sends the whole file again. The store holds no row: a second send can
// repair what the first did wrong to rows, so TestLaterMigrationsKeepTheStoredRowsAndTypeNewOnes, which
// reads them, sends each file once. Its prepared store can stop before from: the first file that it takes
// brings in the migrations between.
func runMigrationsAgain(t *testing.T, from, before int) {
	t.Helper()
	store := sharedStore.Start(t, telemetrytest.EnvOptions())
	schema := store.Client(telemetrytest.Schema)
	migrations, err := telemetry.EmbeddedSchema()
	if err != nil {
		t.Fatal(err)
	}
	sent := 0
	for _, migration := range migrations {
		if migration.Version < from || migration.Version >= before {
			continue
		}
		sent++
		if _, err := telemetry.MigrateBefore(t.Context(), schema, migration.Version+1); err != nil {
			t.Fatalf("apply %s: %v", migration.Name, err)
		}
		statements, err := telemetry.Statements(migration.SQL)
		if err != nil {
			t.Fatal(err)
		}
		for index, statement := range statements {
			if err := schema.Exec(t.Context(), statement); err != nil {
				t.Fatalf("%s, statement %d of %d, sent again over what the file made: %v\n"+
					"write it so that it can run again (IF NOT EXISTS, OR REPLACE): after one failed statement the runner sends the whole file again", migration.Name, index+1, len(statements), err)
			}
		}
	}
	if sent == 0 {
		t.Errorf("no migration from %d to before %d ran again", from, before)
	}
}

func TestEachMigrationFromTheDerivedViewsRunsAgainOverWhatItMade(t *testing.T) {
	runMigrationsAgain(t, runAgainFromDerivedViews, runAgainFromCITimeouts)
}

func TestEachMigrationFromTheCITimeoutsRunsAgainOverWhatItMade(t *testing.T) {
	runMigrationsAgain(t, runAgainFromCITimeouts, math.MaxInt)
}
