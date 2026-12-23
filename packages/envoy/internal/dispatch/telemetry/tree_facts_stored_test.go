package telemetry_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

// The stored tree facts' migration and its refreshable view, which stores a snapshot of every
// issue's tree intervals and first start in events.tree_fact_rows.
const (
	treeFactsStoredSchema = "schema/20261223065720_tree_facts_stored.up.sql"
	treeFactsRefresh      = "tree_fact_rows_refresh"
)

// refreshTreeFacts stores a snapshot of the tree facts now (runRefreshable): the stored views give
// a fact only once a refresh after its insert has stored it.
func refreshTreeFacts(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	runRefreshable(t, store, treeFactsRefresh)
}

// holdTreeFactsRefresh moves the refresh's schedule to once a year, as the admin login, so that
// only the test's own runs (refreshTreeFacts) store a snapshot, as holdTimelineRefreshes does for
// the timeline's.
func holdTreeFactsRefresh(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "ALTER TABLE events."+treeFactsRefresh+" MODIFY REFRESH EVERY 1 YEAR APPEND"); err != nil {
		t.Fatalf("hold events.%s's schedule: %v", treeFactsRefresh, err)
	}
}

// statementOf is the one statement of migration whose text holds marker, failing t where none or
// several do.
func statementOf(t *testing.T, migration []string, marker string) string {
	t.Helper()
	var found []string
	for _, statement := range migration {
		if strings.Contains(statement, marker) {
			found = append(found, statement)
		}
	}
	if len(found) != 1 {
		t.Fatalf("the migration holds %d statements with %q, want 1", len(found), marker)
	}
	return found[0]
}

// The migration stores its first snapshot with the refresh's own query: the INSERT's query, from its
// WITH RECURSIVE on, is the text of the refreshable view's query, so a read right after the
// migration answers as a refresh would. Control: the comparison finds a query that differs by one
// character.
func TestTheTreeFactsMigrationStoresItsFirstSnapshotWithTheRefreshQuery(t *testing.T) {
	t.Parallel()
	text, err := telemetry.SchemaFiles.ReadFile(treeFactsStoredSchema)
	if err != nil {
		t.Fatal(err)
	}
	migration, err := telemetry.Statements(string(text))
	if err != nil {
		t.Fatal(err)
	}
	queryOf := func(statement string) string {
		t.Helper()
		_, query, ok := strings.Cut(statement, "\nWITH RECURSIVE\n")
		if !ok {
			t.Fatalf("no WITH RECURSIVE query in %q", statement)
		}
		return query
	}
	refresh := queryOf(statementOf(t, migration, "CREATE MATERIALIZED VIEW IF NOT EXISTS events."+treeFactsRefresh+"\n"))
	first := queryOf(statementOf(t, migration, "INSERT INTO events.tree_fact_rows "))
	if refresh != first {
		t.Errorf("the first snapshot's query differs from the refresh's:\nrefresh: %s\nfirst: %s", refresh, first)
	}
	if changed := strings.Replace(first, "length(path) < 33", "length(path) < 34", 1); changed == refresh {
		t.Error("control: a query with one changed character compares equal to the refresh's")
	}
}

// The stored views answer as the live views of 20261222030200_tree_facts do, made again in the
// control database from that migration's text, over the same facts once a refresh has stored them:
// events.issue_root_paths in both scopes, through events.issue_roots and events.issue_roots_public
// too, every column and its type, for each project of the fixture and one issue at a time, at every
// time a fact of the fixture changes the trees, a millisecond before it, and before, between and
// after them all; and events.first_starts. The fixture holds an issue whose parent moves to a
// private project, which itself moves under a public one; a history-only issue; an event whose
// history copy names another issue; an event id written in the history load and the live table with
// different parents, and one written twice in the live table (the later write wins: Decision 3); a
// parent removed; an issue filed before its parent exists; a cycle; a chain past 32 links; an issue
// whose key's prefix is not its project; a fact in the future; and first starts from the history
// load, from two disagreeing copies of one event, and of no tree. One issue's read reads the stored
// table: a planted whole snapshot changes its answer, and a planted partial snapshot does not. A
// fact written after the newest snapshot reaches the stored views at the next refresh. With no whole
// snapshot left, a read fails and says so.
func TestTheStoredTreeFactsEqualTheLiveViews(t *testing.T) {
	store := migratedStore(t)
	holdTreeFactsRefresh(t, store)
	admin := store.Client(telemetrytest.Admin)
	exec := func(t *testing.T, sql string) {
		t.Helper()
		if err := admin.Exec(t.Context(), sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}

	// The live views, as 20261222030200_tree_facts made them, in the control database.
	text, err := telemetry.SchemaFiles.ReadFile(treeFactsSchema)
	if err != nil {
		t.Fatal(err)
	}
	live, err := telemetry.Statements(string(text))
	if err != nil {
		t.Fatal(err)
	}
	store.CreateControlDatabase(t)
	for _, view := range []string{"issue_root_paths", "first_starts"} {
		statement := statementOf(t, live, "CREATE OR REPLACE VIEW events."+view+"\n")
		exec(t, strings.Replace(statement, "VIEW events."+view+"\n", "VIEW control."+view+"\n", 1))
	}

	const t0, t1, t2, t3, t4, future = "2026-12-15 09:00:00", "2026-12-16 09:00:00", "2026-12-17 10:00:00.125", "2026-12-18 09:00:00.500",
		"2026-12-19 09:00:00", "2027-01-05 12:00:00"
	whole := func(parent, status string) string {
		return fmt.Sprintf(`{"parent":"%s","status":"%s","labels":[]}`, parent, status)
	}
	row := func(table string, id int, event, project, key, at, payload string) {
		t.Helper()
		dispatchRow(t, store, table, id, event, project, key, at, payload)
	}
	// row and start run on the test itself, before its subtests.
	row(liveEvents, 9700001, "project.created", "ST", "", t0, `{"visibility":"public"}`)
	row(liveEvents, 9700002, "project.created", "SP", "", t0, `{"visibility":"public"}`)
	row(liveEvents, 9700003, "project.created", "SX", "", t0, `{"visibility":"private"}`)
	// ST-2 moves under SX-1, of a private project, which moves under SP-1, of a public one.
	row(liveEvents, 9700010, "issue.created", "ST", "ST-1", t0, whole("", "todo"))
	row(liveEvents, 9700011, "issue.created", "ST", "ST-2", t0, whole("ST-1", "todo"))
	row(liveEvents, 9700012, "issue.created", "SX", "SX-1", t0, whole("", "todo"))
	row(liveEvents, 9700013, "issue.created", "SP", "SP-1", t1, whole("", "todo"))
	row(liveEvents, 9700014, "issue.updated", "ST", "ST-2", t2, whole("SX-1", "in_progress"))
	row(liveEvents, 9700015, "issue.updated", "SX", "SX-1", t3, whole("SP-1", "todo"))
	// ST-3 is in the history load alone.
	row(historyEvents, 9700020, "issue.created", "ST", "ST-3", t0, whole("ST-2", "todo"))
	row(historyEvents, 9700021, "issue.closed", "ST", "ST-3", t4, whole("ST-2", "done"))
	// The history copy of ST-4's event names another issue, and a stale history fact of it stays in
	// events.issue_facts as overlapping live and history inserts can leave it.
	row(liveEvents, 9700030, "issue.created", "ST", "ST-4", t0, whole("ST-1", "todo"))
	row(historyEvents, 9700030, "issue.created", "ST", "ST-90", t0, whole("ST-99", "todo"))
	exec(t, `INSERT INTO events.issue_facts (event_id, type, project, issue_key, issued_at, payload, source_rank)
SELECT event_id, type, project, issue_key, issued_at, payload, 0 FROM events.dispatch_events_history WHERE event_id = 9700030`)
	// One event id in both tables, the parents disagreeing: the live copy wins.
	row(historyEvents, 9700031, "issue.updated", "ST", "ST-4", t2, whole("ST-2", "todo"))
	row(liveEvents, 9700031, "issue.updated", "ST", "ST-4", t2, whole("ST-1", "todo"))
	// One event id written twice in the live table: the later write wins.
	row(liveEvents, 9700032, "issue.created", "ST", "ST-5", t1, whole("ST-1", "todo"))
	row(liveEvents, 9700032, "issue.created", "ST", "ST-5", t1, whole("ST-3", "todo"))
	// A fact in the future.
	row(liveEvents, 9700033, "issue.created", "ST", "ST-6", future, whole("ST-5", "todo"))
	// RM-2's parent is removed by a whole fact whose parent is null; RM-3's walk follows.
	row(liveEvents, 9700040, "issue.created", "RM", "RM-1", t0, whole("", "todo"))
	row(liveEvents, 9700041, "issue.created", "RM", "RM-2", t0, whole("RM-1", "todo"))
	row(liveEvents, 9700042, "issue.created", "RM", "RM-3", t0, whole("RM-2", "todo"))
	row(liveEvents, 9700043, "issue.updated", "RM", "RM-2", t3, `{"parent":null,"status":"todo","labels":[]}`)
	// EX-2 names EX-1 as its parent before EX-1 has a whole fact.
	row(liveEvents, 9700050, "issue.created", "EX", "EX-2", t0, whole("EX-1", "todo"))
	row(liveEvents, 9700051, "issue.created", "EX", "EX-1", t2, whole("", "todo"))
	// A cycle, and a chain of 34 issues.
	row(liveEvents, 9700060, "issue.created", "CY", "CY-1", t0, whole("CY-2", "todo"))
	row(liveEvents, 9700061, "issue.created", "CY", "CY-2", t0, whole("CY-1", "todo"))
	exec(t, `INSERT INTO events.dispatch_events (event_id, type, project, issue_key, issued_at, payload)
SELECT 9700100 + number, 'issue.created', 'DP', concat('DP-', toString(number)), toDateTime64('`+t1+`', 3, 'UTC'),
    concat('{"labels":[],"parent":"', if(number = 33, '', concat('DP-', toString(number + 1))), '"}')
FROM numbers(34)`)
	// An issue whose key's prefix is not its project: no tree, but a first start.
	row(liveEvents, 9700070, "issue.created", "ST", "ZZ-1", t0, whole("ST-1", "in_progress"))
	// First starts: FS-1's first is in the history load alone, by another actor than its later live
	// start; the two copies of FS-2's one start disagree on its time and actor, and the live copy wins.
	start := func(table string, id int, key, at, actor string) {
		t.Helper()
		exec(t, fmt.Sprintf(`INSERT INTO events.%s (event_id, type, project, issue_key, artifact_id, actor_kind, actor_id, issued_at, payload, subject, project_key, owner, parties, written_at)
VALUES (%d, 'issue.updated', 'FS', '%s', '', 'session', '%s', '%s', '%s', '', 'FS', '', [], now64(3))`, table, id, key, actor, at, whole("", "in_progress")))
	}
	start(historyEvents, 9700080, "FS-1", "2026-12-16 08:00:00.250", "history-actor")
	start(liveEvents, 9700081, "FS-1", "2026-12-17 08:00:00.250", "live-actor")
	start(historyEvents, 9700082, "FS-2", "2026-12-16 07:00:00.250", "history-copy")
	start(liveEvents, 9700082, "FS-2", "2026-12-16 09:00:00.250", "live-copy")
	refreshTreeFacts(t, store)

	read := func(t *testing.T, login telemetry.Login, query string) string {
		t.Helper()
		return store.Query(t, login, query)
	}
	paths := func(database, issues, at, scope string) string {
		return fmt.Sprintf("SELECT * FROM %s.issue_root_paths(issues = '%s', at = '%s', scope = '%s') ORDER BY issue_key", database, issues, at, scope)
	}
	ats := []string{"2026-12-01 00:00:00", "2026-12-23 00:00:00", "2027-03-01 00:00:00"}
	for _, at := range []string{t0, t1, t2, t3, t4, future, "2026-12-16 07:00:00.250", "2026-12-16 08:00:00.250", "2026-12-16 09:00:00.250"} {
		ats = append(ats, at, read(t, telemetrytest.Admin, fmt.Sprintf("SELECT toDateTime64('%s', 3, 'UTC') - INTERVAL 1 MILLISECOND", at)))
	}
	patterns := []string{"ST-%", "SP-%", "SX-%", "RM-%", "EX-%", "CY-%", "DP-%", "ZZ-%", "FS-%", "ST-3", "DP-0", "EX-2"}
	t.Run("Trees", func(t *testing.T) {
		rows := 0
		for _, scope := range []string{"all", "public"} {
			for _, at := range ats {
				for _, issues := range patterns {
					stored := read(t, telemetrytest.DispatchReader, paths("events", issues, at, scope))
					if want := read(t, telemetrytest.Admin, paths("control", issues, at, scope)); stored != want {
						t.Errorf("%s at %s, scope %s: stored %q, live %q", issues, at, scope, stored, want)
					}
					rows += strings.Count(stored, "\n") + min(len(stored), 1)
				}
			}
		}
		// Control: the comparison reads rows, not two empty answers.
		if rows < 500 {
			t.Errorf("control: the stored views gave %d rows over the comparison, want at least 500", rows)
		}
		const at = "2026-12-23 00:00:00"
		for _, wrapper := range []struct {
			view, scope string
			login       telemetry.Login
		}{{"issue_roots", "all", telemetrytest.DispatchReader}, {"issue_roots_public", "public", telemetrytest.Reader}} {
			stored := read(t, wrapper.login, rootsQuery(wrapper.view, "ST-%", at))
			if want := read(t, telemetrytest.Admin, paths("control", "ST-%", at, wrapper.scope)); stored != want {
				t.Errorf("events.%s: stored %q, live %q", wrapper.view, stored, want)
			}
		}
		// The cases the fixture holds, read from the stored views.
		for _, row := range []struct{ view, issues, at, want string }{
			{"issue_roots", "ST-2", t3, "ST\tST-2\tSX-1\tSP-1\t2"},
			{"issue_roots_public", "ST-2", t3, "ST\tST-2\t\tST-2\t0"},
			{"issue_roots", "ST-3", t4, "ST\tST-3\tST-2\tSP-1\t3"},
			{"issue_roots", "ST-4", t2, "ST\tST-4\tST-1\tST-1\t1"},
			{"issue_roots", "ST-5", t2, "ST\tST-5\tST-3\tSX-1\t3"},
			{"issue_roots", "RM-3", t3, "RM\tRM-3\tRM-2\tRM-2\t1"},
			{"issue_roots", "EX-2", t1, "EX\tEX-2\tEX-1\tEX-2\t0"},
			{"issue_roots", "EX-2", t2, "EX\tEX-2\tEX-1\tEX-1\t1"},
			{"issue_roots", "CY-1", t0, "CY\tCY-1\tCY-2\tCY-2\t1"},
			{"issue_roots", "DP-0", t1, "DP\tDP-0\tDP-1\tDP-32\t32"},
			{"issue_roots", "ZZ-1", t4, ""},
			{"issue_roots", "ST-6", "2026-12-23 00:00:00", ""},
		} {
			login := telemetrytest.DispatchReader
			if row.view == "issue_roots_public" {
				login = telemetrytest.Reader
			}
			if got := read(t, login, rootsQuery(row.view, row.issues, row.at)); got != row.want {
				t.Errorf("events.%s(%s) at %s: got %q, want %q", row.view, row.issues, row.at, got, row.want)
			}
		}
	})
	t.Run("Types", func(t *testing.T) {
		describe := func(table string) string {
			return read(t, telemetrytest.Admin, "DESCRIBE TABLE "+table)
		}
		const arguments = "(issues = 'ST-%', at = '2026-12-23 00:00:00', scope = 'public')"
		want := describe("control.issue_root_paths" + arguments)
		for _, table := range []string{"events.issue_root_paths" + arguments, "events.issue_roots(issues = 'ST-%', at = '2026-12-23 00:00:00')",
			"events.issue_roots_public(issues = 'ST-%', at = '2026-12-23 00:00:00')"} {
			if got := describe(table); got != want {
				t.Errorf("%s has the columns %s, want the live view's %s", table, got, want)
			}
		}
		if got, want := describe("events.first_starts"), describe("control.first_starts"); got != want {
			t.Errorf("events.first_starts has the columns %s, want the live view's %s", got, want)
		}
	})
	t.Run("FirstStarts", func(t *testing.T) {
		const starts = "SELECT * FROM %s.first_starts ORDER BY project, issue_key"
		stored := read(t, telemetrytest.DispatchReader, fmt.Sprintf(starts, "events"))
		if want := read(t, telemetrytest.Admin, fmt.Sprintf(starts, "control")); stored != want {
			t.Errorf("first starts: stored %q, live %q", stored, want)
		}
		if got, want := read(t, telemetrytest.DispatchReader, "SELECT issue_key, at, actor_id FROM events.first_starts WHERE project = 'FS' ORDER BY issue_key"),
			"FS-1\t2026-12-16 08:00:00.250\thistory-actor\nFS-2\t2026-12-16 09:00:00.250\tlive-copy"; got != want {
			t.Errorf("FS's first starts: got %q, want %q", got, want)
		}
		if got, want := read(t, telemetrytest.Reader, "SELECT issue_key FROM events.first_starts_public ORDER BY issue_key"), "ST-2\nZZ-1"; got != want {
			t.Errorf("legion_reader's first starts: got %q, want %q (the public projects' alone)", got, want)
		}
	})
	t.Run("StoredRead", func(t *testing.T) {
		// A whole snapshot newer than the refresh's, planted by hand: one issue's read gives its row.
		// Both rows of a planted snapshot carry one snapshot_at, read from the server once.
		const planted = `INSERT INTO events.tree_fact_rows (snapshot_at, snapshot_id, snapshot_rows, project, issue_key, from_at, to_at, parent, root, depth, ancestors)
VALUES ('%[4]s', '%[1]s', %[2]d, '', '', 0, 0, '', '', 0, []),
    ('%[4]s', '%[1]s', 0, 'ST', 'ST-3', '2026-01-01 00:00:00', '2299-12-31 23:59:59.999', 'ST-2', '%[3]s', 7, ['ST-2', '%[3]s'])`
		now := func() string { return read(t, telemetrytest.Admin, "SELECT now64(3, 'UTC')") }
		exec(t, fmt.Sprintf(planted, "planted-whole", 2, "PLANTED-1", now()))
		query := rootsQuery("issue_roots", "ST-3", t4)
		if got, want := read(t, telemetrytest.DispatchReader, query), "ST\tST-3\tST-2\tPLANTED-1\t7"; got != want {
			t.Errorf("after a planted whole snapshot, %s: got %q, want %q, the planted row", query, got, want)
		}
		// A newer snapshot that holds fewer rows than its header counts is not read.
		exec(t, fmt.Sprintf(planted, "planted-partial", 3, "PARTIAL-1", now()))
		if got, want := read(t, telemetrytest.DispatchReader, query), "ST\tST-3\tST-2\tPLANTED-1\t7"; got != want {
			t.Errorf("after a planted partial snapshot, %s: got %q, want %q, the newest whole snapshot's row", query, got, want)
		}
		refreshTreeFacts(t, store)
		if got, want := read(t, telemetrytest.DispatchReader, query), "ST\tST-3\tST-2\tSP-1\t3"; got != want {
			t.Errorf("after a refresh, %s: got %q, want %q", query, got, want)
		}
	})
	t.Run("NextRefresh", func(t *testing.T) {
		dispatchRow(t, store, liveEvents, 9700090, "issue.created", "ST", "ST-7", t0, whole("ST-2", "in_progress"))
		const at = "2026-12-23 00:00:00"
		query := paths("events", "ST-7", at, "all")
		if got := read(t, telemetrytest.DispatchReader, query); got != "" {
			t.Errorf("before a refresh stores ST-7, %s: got %q, want no row", query, got)
		}
		refreshTreeFacts(t, store)
		want := read(t, telemetrytest.Admin, paths("control", "ST-7", at, "all"))
		if got := read(t, telemetrytest.DispatchReader, query); got != want || want == "" {
			t.Errorf("after a refresh, %s: got %q, want the live view's %q", query, got, want)
		}
		if got := read(t, telemetrytest.DispatchReader, "SELECT issue_key FROM events.first_starts WHERE project = 'ST' AND issue_key = 'ST-7'"); got != "ST-7" {
			t.Errorf("after a refresh, ST-7's first start: got %q", got)
		}
	})
	t.Run("NoSnapshot", func(t *testing.T) {
		exec(t, "TRUNCATE TABLE events.tree_fact_rows")
		for _, query := range []string{rootsQuery("issue_roots", "ST-%", t4), "SELECT * FROM events.first_starts"} {
			_, err := store.Client(telemetrytest.DispatchReader).Query(t.Context(), query)
			if !telemetry.IsCode(err, throwIfValueIsNonZero) || !strings.Contains(err.Error(), "holds no whole snapshot") {
				t.Errorf("with no stored snapshot, %s = %v, want the error that names the missing snapshot", query, err)
			}
		}
		refreshTreeFacts(t, store)
		if got := read(t, telemetrytest.DispatchReader, "SELECT count() FROM ("+rootsQuery("issue_roots", "ST-%", t4)+")"); got == "0" {
			t.Error("after a refresh, events.issue_roots gives no row of ST")
		}
	})
}

// throwIfValueIsNonZero is ClickHouse's exception code of throwIf.
const throwIfValueIsNonZero = 395

// treeFactsMigrations are the statements of the tree facts migration and of the migration that
// stores them, in order, for a test that applies them to a store of the release before them.
func treeFactsMigrations(t *testing.T) (live, all []string) {
	t.Helper()
	var migrations [][]string
	for _, name := range []string{treeFactsSchema, treeFactsStoredSchema} {
		text, err := telemetry.SchemaFiles.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		statements, err := telemetry.Statements(string(text))
		if err != nil {
			t.Fatal(err)
		}
		migrations = append(migrations, statements)
	}
	return migrations[0], slices.Concat(migrations...)
}
