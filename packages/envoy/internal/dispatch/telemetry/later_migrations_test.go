package telemetry_test

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/telemetry"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/telemetry/telemetrytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
)

const ciJobsBeforeLaterMigrations = "70" + unreadCIJobFields + "\n71" + completedCIJobFields

func laterMigrations(t *testing.T, store *telemetrytest.Store) []pgmigrate.Migration {
	t.Helper()
	if store.Query(t, telemetrytest.Admin, "SELECT count() FROM system.tables WHERE database = 'events' AND name = 'legion_schema_versions'") == "0" {
		t.Fatal("the store holds no migration: this test needs its target's prepared store, which only the first test of a process gets, so repeat it with --runs_per_test and not with -test.count")
	}
	migrations, err := telemetry.EmbeddedSchema()
	if err != nil {
		t.Fatal(err)
	}
	versions := strings.Fields(store.Query(t, telemetrytest.Admin, "SELECT version FROM events.legion_schema_versions FINAL"))
	later := slices.DeleteFunc(slices.Clone(migrations), func(migration pgmigrate.Migration) bool {
		return slices.Contains(versions, strconv.Itoa(migration.Version))
	})
	if len(later) == 0 {
		t.Fatal("the prepared store holds every migration, so this test applies none")
	}
	names := make([]string, len(later))
	for index, migration := range later {
		names[index] = migration.Name
	}
	t.Logf("%d later migrations: %s. The prepared store holds the files that the change's base has; where the change adds none, or the run names no base, it lacks the base's two newest", len(later), strings.Join(names, ", "))
	return later
}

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

// TestLaterMigrationsKeepTheStoredRowsAndTypeNewOnes runs the later migrations over stored rows.
// It and TestEachLaterMigrationRunsAgainOverWhatItMade both start from state_change_base, so they
// apply what a running store has yet to apply, and their time grows with the migrations of one
// change, not with the schema.
// This test refreshes the timeline once before the migrations and, to save time, not after them.
// In ci the base is main's side of the tested merge, so an old branch adds none of main's files,
// and in a merge group it is the main commit under the group, so the new files of the whole group
// run together.
// After its merge a migration runs over stored rows once more, in the run of the push to main,
// whose base is the last main commit that passed; after that only while it is one of the two
// newest and the change adds none.
// The test stores its rows at the base's schema, so a change's migration does not meet rows that
// an older release stored, for example from before a column existed.
// An edit of an older file is neither tested over them nor sent a second time: a store that has
// recorded the version skips the file (migrate in telemetry/migrate.go), so the edit reaches only
// a store that has yet to apply it.
// Such a store can hold rows, as production does between the file's merge and its deploy, so write
// an edit of a file that is not deployed yet as a new migration if it changes what happens to rows.
// A plain local run names no base, so it applies the two newest files; to test the files of a
// change alone there, stage the base as the header of bazel/change_base.bzl shows.
func TestLaterMigrationsKeepTheStoredRowsAndTypeNewOnes(t *testing.T) {
	store := sharedStore.Start(t, telemetrytest.EnvOptions())
	later := laterMigrations(t, store)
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
		t.Fatalf("events.ci_jobs' jobs before the later migrations:\n%s\nwant:\n%s\n"+
			"where a migration that main now has changed how these jobs read, set ciJobsBeforeLaterMigrations to what they read after it", got, ciJobsBeforeLaterMigrations)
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

	applied := store.MigrateSchema(t)
	lacked := make([]int, len(later))
	for index, migration := range later {
		lacked[index] = migration.Version
	}
	if !slices.Equal(applied, lacked) {
		t.Errorf("the runner applied the versions %v, want each that the prepared store lacks, in order: %v", applied, lacked)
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
// statement of its file, so after a statement that failed it sends the whole file again. The test
// stores no event rows: a second send can repair what the first did wrong to rows, so
// TestLaterMigrationsKeepTheStoredRowsAndTypeNewOnes, which reads them, sends each file once.
func TestEachLaterMigrationRunsAgainOverWhatItMade(t *testing.T) {
	store := sharedStore.Start(t, telemetrytest.EnvOptions())
	schema := store.Client(telemetrytest.Schema)
	for _, migration := range laterMigrations(t, store) {
		if err := telemetry.Apply(t.Context(), schema, migration); err != nil {
			t.Fatal(err)
		}
		if err := telemetry.Apply(t.Context(), schema, migration); err != nil {
			t.Fatalf("sent again over what the file made: %v\n"+
				"write it so that it can run again (IF NOT EXISTS, OR REPLACE): after one failed statement the runner sends the whole file again", err)
		}
	}
}
