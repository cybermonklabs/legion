package telemetry_test

import (
	"maps"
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
	beforeStageVisitRepairs     = 20261227063100
	stageVisitRepairsVersion    = 20261227063300
	ciJobsBeforeLaterMigrations = "70" + unreadCIJobFields + "\n71" + completedCIJobFields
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

	store.MigrateSchema(t)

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

// TestAStoreWithoutTheStageVisitRepairsUpgradesToAFreshOne: a store can have applied migrations with
// a higher version than stageVisitRepairsVersion before that one, so the upgrade takes it out of
// order. The upgraded store must hold the definitions of a fresh one, and compute the same visits
// for the same records, also where it stored them before.
func TestAStoreWithoutTheStageVisitRepairsUpgradesToAFreshOne(t *testing.T) {
	type outcome struct {
		definitions map[string]string
		visits      string
	}
	fill := func(t *testing.T, store *telemetrytest.Store) {
		t.Helper()
		store.GrantReaders(t)
		store.StartReader(t)
		seedPrivateRecordPublicDerivatives(t, store, privateRecordDerivativeCases)
		refreshTimeline(t, store)
		refreshSegments(t, store)
	}
	read := func(t *testing.T, store *telemetrytest.Store) outcome {
		t.Helper()
		return outcome{definitions: storeDefinitions(t, store), visits: store.Query(t, telemetrytest.Admin, "SELECT project, issue_key, "+
			"arrayMap(v -> (v.stage, v.visit, v.vid, v.started_at, v.ended_at, v.session, v.attempt, v.result), visits), "+
			"arrayMap(v -> (v.stage, v.visit, v.vid, v.started_at, v.ended_at, v.session, v.attempt, v.result), public_visits) "+
			"FROM events.issue_timeline_rows FINAL ORDER BY project, issue_key")}
	}
	var upgraded, fresh outcome
	t.Run("upgraded", func(t *testing.T) {
		store := sharedStore.Start(t, telemetrytest.EnvOptions())
		if _, err := telemetry.MigrateBefore(t.Context(), store.Client(telemetrytest.Schema), privateRecordsVersion); err != nil {
			t.Fatalf("apply the migrations before %d: %v", privateRecordsVersion, err)
		}
		repaired := storeDefinitions(t, store)["stage_visits"]
		takeOutStageVisitRepairs(t, store)
		if storeDefinitions(t, store)["stage_visits"] == repaired {
			t.Fatal("events.stage_visits still holds the repairs that this store must lack")
		}
		fill(t, store)
		if applied := store.MigrateSchema(t); len(applied) < 2 || applied[0] != stageVisitRepairsVersion || applied[1] != privateRecordsVersion {
			t.Fatalf("the upgrade applied %v, want %d and then each from %d on", applied, stageVisitRepairsVersion, privateRecordsVersion)
		}
		refreshTimeline(t, store)
		refreshSegments(t, store)
		upgraded = read(t, store)
	})
	t.Run("fresh", func(t *testing.T) {
		store := sharedStore.Start(t, telemetrytest.EnvOptions())
		store.MigrateSchema(t)
		fill(t, store)
		fresh = read(t, store)
	})
	if len(fresh.definitions) == 0 || strings.Count(fresh.visits, "\n") < len(privateRecordDerivativeCases) {
		t.Fatalf("the fresh store holds %d definitions and these visits, so there is nothing to compare:\n%s", len(fresh.definitions), fresh.visits)
	}
	for _, name := range slices.Sorted(maps.Keys(fresh.definitions)) {
		if upgraded.definitions[name] != fresh.definitions[name] {
			t.Errorf("events.%s after the upgrade:\n%s\nin a fresh store:\n%s", name, upgraded.definitions[name], fresh.definitions[name])
		}
	}
	for _, name := range slices.Sorted(maps.Keys(upgraded.definitions)) {
		if _, ok := fresh.definitions[name]; !ok {
			t.Errorf("the upgraded store holds events.%s, and a fresh one does not", name)
		}
	}
	if upgraded.visits != fresh.visits {
		t.Errorf("the stored visits after the upgrade:\n%s\nin a fresh store:\n%s", upgraded.visits, fresh.visits)
	}
}

func takeOutStageVisitRepairs(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	statements, err := telemetry.Statements(statementFile(t, beforeStageVisitRepairs))
	if err != nil {
		t.Fatal(err)
	}
	for login, statement := range map[telemetry.Login]string{
		telemetrytest.Schema: statementOf(t, statements, "VIEW events.stage_visits\n"),
		telemetrytest.Admin: "ALTER TABLE events.legion_schema_versions DELETE WHERE version > " + strconv.Itoa(beforeStageVisitRepairs) +
			" AND version <= " + strconv.Itoa(stageVisitRepairsVersion) + " SETTINGS mutations_sync = 2",
	} {
		if err := store.Client(login).Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}

func storeDefinitions(t *testing.T, store *telemetrytest.Store) map[string]string {
	t.Helper()
	const query = "SELECT name, replaceRegexpAll(create_table_query, '(, )?(fsync_after_insert|fsync_part_directory) = [01]', '') FROM system.tables WHERE database = 'events'"
	definitions := map[string]string{}
	for line := range strings.Lines(store.Query(t, telemetrytest.Admin, query)) {
		name, definition, _ := strings.Cut(strings.TrimSuffix(line, "\n"), "\t")
		definitions[name] = definition
	}
	return definitions
}
