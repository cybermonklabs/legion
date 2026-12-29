package telemetry_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

const (
	treeFactsStoredSchema = "schema/20261223065720_tree_facts_stored.up.sql"
	treeFactsRefresh      = "tree_fact_rows_refresh"
)

func refreshTreeFacts(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	runRefreshable(t, store, treeFactsRefresh)
}

func holdTreeFactsRefresh(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "ALTER TABLE events."+treeFactsRefresh+" MODIFY REFRESH EVERY 50 YEAR APPEND"); err != nil {
		t.Fatalf("hold events.%s's schedule: %v", treeFactsRefresh, err)
	}
}

func stopAndGuardRefreshes(t *testing.T, store *telemetrytest.Store, views ...string) {
	t.Helper()
	stopRefreshes(t, store, views...)
	admin := store.Client(telemetrytest.Admin)
	for _, view := range views {
		if err := admin.Exec(t.Context(), "SYSTEM WAIT VIEW events."+view); err != nil {
			t.Fatalf("WAIT events.%s: %v", view, err)
		}
	}
	const catalog = "SELECT database, name, if(target_table = '', '', concat(target_database, '.', target_table)) AS target, create_table_query AS query " +
		"FROM system.tables WHERE create_table_query != '' AND database IN ('control', 'events') FORMAT JSONEachRow"
	answer, err := admin.Query(t.Context(), catalog)
	if err != nil {
		t.Fatalf("%s: %v", catalog, err)
	}
	type object struct{ Database, Name, Target, Query string }
	objects := map[string]object{}
	for line := range strings.Lines(answer) {
		var o object
		if err := json.Unmarshal([]byte(line), &o); err != nil {
			t.Fatalf("%s: %q: %v", catalog, line, err)
		}
		objects[o.Database+"."+o.Name] = o
	}
	stale, mentions := map[string]bool{}, map[string]*regexp.Regexp{}
	mark := func(name string) {
		database, table, _ := strings.Cut(name, ".")
		identifier := func(s string) string { return "(" + regexp.QuoteMeta(s) + "|`" + regexp.QuoteMeta(s) + "`)" }
		stale[name] = true
		mentions[name] = regexp.MustCompile("(^|[^\\w.`])(" + identifier(database) + `\.` + identifier(table) + "|`" + regexp.QuoteMeta(name) + "`)($|[^\\w`])")
	}
	readsStale := func(query string) bool {
		for name, mention := range mentions {
			if _, table, _ := strings.Cut(name, "."); strings.Contains(query, table) && mention.MatchString(query) {
				return true
			}
		}
		return false
	}
	for _, view := range views {
		target := objects["events."+view].Target
		if target == "" {
			t.Fatalf("events.%s writes no table", view)
		}
		mark(target)
	}
	for grown := true; grown; {
		grown = false
		for name, o := range objects {
			if stale[name] || !stale[o.Target] && !readsStale(o.Query) {
				continue
			}
			mark(name)
			if o.Target != "" && !stale[o.Target] {
				mark(o.Target)
			}
			grown = true
		}
	}
	names := slices.Sorted(maps.Keys(stale))
	quoted := make([]string, len(names))
	for i, name := range names {
		database, table, _ := strings.Cut(name, ".")
		quoted[i] = "`" + database + "`.`" + table + "`"
	}
	t.Logf("each read of %s fails: a refresh this test stopped no longer keeps their rows", strings.Join(names, ", "))
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := admin.Exec(ctx, "DROP ROW POLICY IF EXISTS stopped_refresh ON "+strings.Join(quoted, ", ")); err != nil {
			t.Errorf("drop the row policies on %v: %v", names, err)
		}
	})
	for i, name := range names {
		if err := admin.Exec(t.Context(), "CREATE ROW POLICY OR REPLACE stopped_refresh ON "+quoted[i]+
			" USING (SELECT throwIf(1, 'a refresh this test stopped no longer keeps the rows of "+name+"')) = 0 TO ALL"); err != nil {
			t.Fatalf("make each read of %s fail: %v", name, err)
		}
	}
}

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
// time a fact of the fixture changes the trees, a millisecond before it, before, between and after
// them all, and at the first and the last instant a DateTime64(3) holds; and events.first_starts. The fixture holds an issue whose parent moves to a
// private project, which itself moves under a public one; a history-only issue; an event whose
// history copy names another issue; an event id written in the history load and the live table with
// different parents, and one written twice in the live table (the later write wins: Decision 3); a
// parent removed; an issue filed before its parent exists; a cycle; a chain past 32 links; an issue
// whose key's prefix is not its project; a fact in the future; and first starts from the history
// load of an issue the live table already holds, from two disagreeing copies of one event, and of no
// tree. One issue's read reads the stored table: a planted whole snapshot changes its answer, and a
// planted partial snapshot does not. A fact written after the newest snapshot reaches the stored
// views at the next refresh. With no whole snapshot left, every read fails and says so, one that
// filters by project and issue too, through either login and either public view. The refreshes the
// case reads nothing of are stopped, and each read fails of a table one of them writes, of a view or
// materialized view in events or control that names or fills such a table when they stop, and of a
// table such a view fills, so no check can read rows that no refresh keeps.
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
	stopAndGuardRefreshes(t, store, timelineRefresh, timelineReconcile, ciRefresh, ciDue, segmentsRefresh, blockerWaitsRefresh, blockedByEdgesRefresh)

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
	row := dispatchValues
	start := func(id int, key, at, actor string) string {
		return fmt.Sprintf("(%d, 'issue.updated', 'FS', '%s', '', 'session', '%s', '%s', '%s', '', 'FS', '', [], now64(3))", id, key, actor, at, whole("", "in_progress"))
	}
	insertDispatchRows(t, store, liveEvents,
		row(9700030, "issue.created", "ST", "ST-4", t0, whole("ST-1", "todo")),
		row(9700076, "issue.created", "FS", "FS-1", t0, whole("", "todo")),
		row(9700077, "issue.created", "FS", "FS-2", t0, whole("", "todo")))
	insertDispatchRows(t, store, historyEvents,
		row(9700020, "issue.created", "ST", "ST-3", t0, whole("ST-2", "todo")),
		row(9700021, "issue.closed", "ST", "ST-3", t4, whole("ST-2", "done")),
		row(9700030, "issue.created", "ST", "ST-90", t0, whole("ST-99", "todo")),
		row(9700031, "issue.updated", "ST", "ST-4", t2, whole("ST-2", "todo")),
		start(9700080, "FS-1", "2026-12-16 08:00:00.250", "history-actor"),
		start(9700082, "FS-2", "2026-12-16 07:00:00.250", "history-copy"))
	insertDispatchRows(t, store, liveEvents,
		row(9700001, "project.created", "ST", "", t0, `{"visibility":"public"}`),
		row(9700002, "project.created", "SP", "", t0, `{"visibility":"public"}`),
		row(9700003, "project.created", "SX", "", t0, `{"visibility":"private"}`),
		row(9700010, "issue.created", "ST", "ST-1", t0, whole("", "todo")),
		row(9700011, "issue.created", "ST", "ST-2", t0, whole("ST-1", "todo")),
		row(9700012, "issue.created", "SX", "SX-1", t0, whole("", "todo")),
		row(9700013, "issue.created", "SP", "SP-1", t1, whole("", "todo")),
		row(9700014, "issue.updated", "ST", "ST-2", t2, whole("SX-1", "in_progress")),
		row(9700015, "issue.updated", "SX", "SX-1", t3, whole("SP-1", "todo")),
		row(9700031, "issue.updated", "ST", "ST-4", t2, whole("ST-1", "todo")),
		row(9700032, "issue.created", "ST", "ST-5", t1, whole("ST-1", "todo")),
		row(9700033, "issue.created", "ST", "ST-6", future, whole("ST-5", "todo")),
		row(9700040, "issue.created", "RM", "RM-1", t0, whole("", "todo")),
		row(9700041, "issue.created", "RM", "RM-2", t0, whole("RM-1", "todo")),
		row(9700042, "issue.created", "RM", "RM-3", t0, whole("RM-2", "todo")),
		row(9700043, "issue.updated", "RM", "RM-2", t3, `{"parent":null,"status":"todo","labels":[]}`),
		row(9700050, "issue.created", "EX", "EX-2", t0, whole("EX-1", "todo")),
		row(9700051, "issue.created", "EX", "EX-1", t2, whole("", "todo")),
		row(9700060, "issue.created", "CY", "CY-1", t0, whole("CY-2", "todo")),
		row(9700061, "issue.created", "CY", "CY-2", t0, whole("CY-1", "todo")),
		row(9700070, "issue.created", "ST", "ZZ-1", t0, whole("ST-1", "in_progress")),
		start(9700081, "FS-1", "2026-12-17 08:00:00.250", "live-actor"),
		start(9700082, "FS-2", "2026-12-16 09:00:00.250", "live-copy"))
	exec(t, `INSERT INTO events.issue_facts (event_id, type, project, issue_key, issued_at, payload, source_rank)
SELECT event_id, type, project, issue_key, issued_at, payload, 0 FROM events.dispatch_events_history WHERE event_id = 9700030`)
	insertDispatchRows(t, store, liveEvents, row(9700032, "issue.created", "ST", "ST-5", t1, whole("ST-3", "todo")))
	exec(t, `INSERT INTO events.dispatch_events (event_id, type, project, issue_key, issued_at, payload)
SELECT 9700100 + number, 'issue.created', 'DP', concat('DP-', toString(number)), toDateTime64('`+t1+`', 3, 'UTC'),
    concat('{"labels":[],"parent":"', if(number = 33, '', concat('DP-', toString(number + 1))), '"}')
FROM numbers(34)`)
	refreshTreeFacts(t, store)

	read := func(t *testing.T, login telemetry.Login, query string) string {
		t.Helper()
		return store.Query(t, login, query)
	}
	paths := func(database, issues, at, scope string) string {
		return fmt.Sprintf("SELECT * FROM %s.issue_root_paths(issues = '%s', at = '%s', scope = '%s') ORDER BY issue_key", database, issues, at, scope)
	}
	ats := []string{"1900-01-01 00:00:00.000", "2026-12-01 00:00:00", "2026-12-23 00:00:00", "2027-03-01 00:00:00", "2299-12-31 23:59:59.999"}
	for _, at := range []string{t0, t1, t2, t3, t4, future, "2026-12-16 07:00:00.250", "2026-12-16 08:00:00.250", "2026-12-16 09:00:00.250"} {
		ats = append(ats, at, read(t, telemetrytest.Admin, fmt.Sprintf("SELECT toDateTime64('%s', 3, 'UTC') - INTERVAL 1 MILLISECOND", at)))
	}
	patterns := []string{"ST-%", "SP-%", "SX-%", "RM-%", "EX-%", "CY-%", "DP-%", "ZZ-%", "FS-%", "ST-3", "DP-0", "EX-2"}
	t.Run("Trees", func(t *testing.T) {
		type comparison struct {
			issues, at, scope, stored, live string
			err                             error
		}
		var comparisons []*comparison
		for _, scope := range []string{"all", "public"} {
			for _, at := range ats {
				for _, issues := range patterns {
					comparisons = append(comparisons, &comparison{issues: issues, at: at, scope: scope})
				}
			}
		}
		answer := func(login telemetry.Login, query string) (string, error) {
			got, err := store.Client(login).Query(t.Context(), query+" FORMAT TabSeparated")
			return strings.TrimSuffix(got, "\n"), err
		}
		work := make(chan *comparison)
		var readers sync.WaitGroup
		for range 4 {
			readers.Go(func() {
				for c := range work {
					if c.stored, c.err = answer(telemetrytest.DispatchReader, paths("events", c.issues, c.at, c.scope)); c.err == nil {
						c.live, c.err = answer(telemetrytest.Admin, paths("control", c.issues, c.at, c.scope))
					}
				}
			})
		}
		for _, c := range comparisons {
			work <- c
		}
		close(work)
		readers.Wait()
		rows := 0
		for _, c := range comparisons {
			if c.err != nil {
				t.Fatalf("%s at %s, scope %s: %v", c.issues, c.at, c.scope, c.err)
			}
			if c.stored != c.live {
				t.Errorf("%s at %s, scope %s: stored %q, live %q", c.issues, c.at, c.scope, c.stored, c.live)
			}
			rows += strings.Count(c.stored, "\n") + min(len(c.stored), 1)
		}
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
		for _, row := range []struct{ view, issues, at, want string }{
			{"issue_roots", "ST-2", t3, "ST\tST-2\tSX-1\tSP-1\t2"},
			{"issue_roots_public", "ST-2", t3, "ST\tST-2\t\tST-2\t0"},
			{"issue_roots", "ST-3", t4, "ST\tST-3\tST-2\tSP-1\t3"},
			{"issue_roots", "ST-4", t2, "ST\tST-4\tST-1\tST-1\t1"},
			{"issue_roots", "ST-90", t4, "ST\tST-90\tST-99\tST-90\t0"},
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
		const planted = `INSERT INTO events.tree_fact_rows (snapshot_at, snapshot_id, snapshot_rows, project, issue_key, from_at, to_at, parent, root, depth, ancestors)
VALUES ('%[4]s', '%[1]s', %[2]d, '', '', 0, 0, '', '', 0, []),
    ('%[4]s', '%[1]s', 0, 'ST', 'ST-3', '2026-01-01 00:00:00', NULL, 'ST-2', '%[3]s', 7, ['ST-2', '%[3]s'])`
		now := func() string { return read(t, telemetrytest.Admin, "SELECT now64(3, 'UTC')") }
		exec(t, fmt.Sprintf(planted, "planted-whole", 2, "PLANTED-1", now()))
		query := rootsQuery("issue_roots", "ST-3", t4)
		if got, want := read(t, telemetrytest.DispatchReader, query), "ST\tST-3\tST-2\tPLANTED-1\t7"; got != want {
			t.Errorf("after a planted whole snapshot, %s: got %q, want %q, the planted row", query, got, want)
		}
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
		for _, read := range []struct {
			login telemetry.Login
			query string
		}{
			{telemetrytest.DispatchReader, rootsQuery("issue_roots", "ST-%", t4)},
			{telemetrytest.DispatchReader, rootsQuery("issue_roots", "ST-2", t4)},
			{telemetrytest.DispatchReader, "SELECT * FROM events.first_starts"},
			{telemetrytest.DispatchReader, "SELECT * FROM events.first_starts WHERE project = 'ST' AND issue_key = 'ST-2'"},
			{telemetrytest.Reader, rootsQuery("issue_roots_public", "ST-2", t4)},
			{telemetrytest.Reader, "SELECT * FROM events.first_starts_public WHERE project = 'ST' AND issue_key = 'ST-2'"},
		} {
			_, err := store.Client(read.login).Query(t.Context(), read.query)
			if !telemetry.IsCode(err, throwIfValueIsNonZero) || !strings.Contains(err.Error(), "holds no whole snapshot") {
				t.Errorf("with no stored snapshot, %s as %s = %v, want the error that names the missing snapshot", read.query, read.login.User, err)
			}
		}
		refreshTreeFacts(t, store)
		if got := read(t, telemetrytest.DispatchReader, "SELECT count() FROM ("+rootsQuery("issue_roots", "ST-%", t4)+")"); got == "0" {
			t.Error("after a refresh, events.issue_roots gives no row of ST")
		}
	})
}

// A reader the store's roles do not cover reads the stored views right with ClickHouse's query
// condition cache on: a login of readonly = 1, as a team's dashboard login is, with direct grants on
// the two public views and no Legion role, reads (1) a snapshot that replaced one it read before, from
// the same merged part of events.tree_fact_rows whose granule the earlier read found no matching row
// in, and (2) a project made public after a read that found its rows private, from the same snapshot,
// through events.issue_roots_public and events.first_starts_public; and (3) a tree changed by a fact,
// after a refresh, as the live view gives it; and (4) no read of the views takes a granule from the
// cache: a read repeated three times finds no entry (QueryConditionCacheHits 0), since each read
// of events.tree_fact_rows requires a snapshot of the last day by now64, a condition ClickHouse
// does not keep. Controls: the login reads with the cache on and readonly = 1, the read before each
// change looked the cache up (its QueryConditionCacheMisses), and the admin login's read of the same
// rows by a condition with no now64, repeated, finds its entry.
func TestTheStoredTreeFactsReadRightWithTheQueryConditionCacheOn(t *testing.T) {
	store := migratedStore(t)
	holdTreeFactsRefresh(t, store)
	admin := store.Client(telemetrytest.Admin)
	exec := func(t *testing.T, sql string) {
		t.Helper()
		if err := admin.Exec(t.Context(), sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	probe := telemetry.Login{User: "tree_cache_probe", Password: "probe"}
	t.Cleanup(func() {
		if err := admin.Exec(context.Background(), "DROP USER IF EXISTS "+probe.User); err != nil {
			t.Errorf("drop %s: %v", probe.User, err)
		}
	})
	exec(t, "CREATE USER "+probe.User+" IDENTIFIED WITH sha256_password BY '"+probe.Password+"' SETTINGS readonly = 1")
	exec(t, "GRANT SELECT ON events.issue_roots_public, SELECT ON events.first_starts_public TO "+probe.User)
	read := func(t *testing.T, login telemetry.Login, query string) string {
		t.Helper()
		return store.Query(t, login, query)
	}
	if got := read(t, probe, "SELECT getSetting('readonly'), getSetting('use_query_condition_cache')"); got != "1\ttrue" {
		t.Fatalf("control: %s reads with readonly and use_query_condition_cache %q, want 1 and true", probe.User, got)
	}
	marked := func(query string) (string, string) {
		comment := "tree-cache-" + uuid.NewString()
		return query + " /* " + comment + " */", comment
	}
	cacheUsed := func(t *testing.T, comment string) bool {
		t.Helper()
		exec(t, "SYSTEM FLUSH LOGS")
		return read(t, telemetrytest.Admin, "SELECT ProfileEvents['QueryConditionCacheMisses'] + ProfileEvents['QueryConditionCacheHits'] > 0 "+
			"FROM system.query_log WHERE position(query, '"+comment+"') > 0 AND type = 'QueryFinish' AND user = '"+probe.User+"'") == "1"
	}
	const t0, t1, at = "2026-12-15 09:00:00", "2026-12-16 09:00:00", "2026-12-20 00:00:00"
	whole := func(parent, status string) string {
		return fmt.Sprintf(`{"parent":"%s","status":"%s","labels":[]}`, parent, status)
	}
	dispatchRow(t, store, liveEvents, 9800001, "project.created", "PB", "", t0, `{"visibility":"public"}`)
	dispatchRow(t, store, liveEvents, 9800002, "project.created", "PR", "", t0, `{"visibility":"private"}`)
	dispatchRow(t, store, liveEvents, 9800010, "issue.created", "PB", "PB-1", t0, whole("", "todo"))
	dispatchRow(t, store, liveEvents, 9800011, "issue.created", "PR", "PR-1", t0, whole("", "in_progress"))
	refreshTreeFacts(t, store)

	t.Run("NewSnapshot", func(t *testing.T) {
		at2 := read(t, telemetrytest.Admin, "SELECT now64(3, 'UTC')")
		exec(t, fmt.Sprintf(`INSERT INTO events.tree_fact_rows (snapshot_at, snapshot_id, snapshot_rows, project, issue_key, from_at, to_at, parent, root, depth, ancestors)
VALUES ('%[1]s', 'second', 0, 'PB', 'PB-1', '%[2]s', NULL, '', 'PB-1', 0, []), ('%[1]s', 'second', 0, 'PB', 'PB-2', '%[2]s', NULL, 'PB-1', 'PB-1', 1, ['PB-1'])`, at2, t0))
		exec(t, "OPTIMIZE TABLE events.tree_fact_rows FINAL")
		query := rootsQuery("issue_roots_public", "PB-2", at)
		first, comment := marked(query)
		if got := read(t, probe, first); got != "" {
			t.Fatalf("before the second snapshot is whole, %s: got %q, want no row", query, got)
		}
		if !cacheUsed(t, comment) {
			t.Errorf("control: %s's read of %s did not look the query condition cache up", probe.User, query)
		}
		exec(t, fmt.Sprintf(`INSERT INTO events.tree_fact_rows (snapshot_at, snapshot_id, snapshot_rows, project, issue_key, from_at, to_at)
VALUES ('%s', 'second', 3, '', '', 0, 0)`, at2))
		if got, want := read(t, probe, query), "PB\tPB-2\tPB-1\tPB-1\t1"; got != want {
			t.Errorf("once the second snapshot is whole, %s: got %q, want %q, its row", query, got, want)
		}
	})
	t.Run("MadePublic", func(t *testing.T) {
		refreshTreeFacts(t, store)
		roots := rootsQuery("issue_roots_public", "PR-%", at)
		const starts = "SELECT issue_key FROM events.first_starts_public WHERE project = 'PR'"
		for _, query := range []string{roots, starts} {
			first, comment := marked(query)
			if got := read(t, probe, first); got != "" {
				t.Fatalf("while PR is private, %s: got %q, want no row", query, got)
			}
			if !cacheUsed(t, comment) {
				t.Errorf("control: %s's read of %s did not look the query condition cache up", probe.User, query)
			}
		}
		dispatchRow(t, store, liveEvents, 9800003, "project.access_changed", "PR", "", t1, `{"visibility":"public"}`)
		if got, want := read(t, probe, roots), "PR\tPR-1\t\tPR-1\t0"; got != want {
			t.Errorf("once PR is public, %s: got %q, want %q", roots, got, want)
		}
		if got, want := read(t, probe, starts), "PR-1"; got != want {
			t.Errorf("once PR is public, %s: got %q, want %q", starts, got, want)
		}
	})
	t.Run("NoReuse", func(t *testing.T) {
		hits := func(t *testing.T, comment string) string {
			t.Helper()
			exec(t, "SYSTEM FLUSH LOGS")
			return read(t, telemetrytest.Admin, "SELECT groupArray(ProfileEvents['QueryConditionCacheHits']) FROM (SELECT * FROM system.query_log "+
				"WHERE position(query, '"+comment+"') > 0 AND type = 'QueryFinish' AND query NOT LIKE '%system.query_log%' ORDER BY event_time_microseconds)")
		}
		for _, query := range []string{rootsQuery("issue_roots_public", "PB-%", at), "SELECT * FROM events.first_starts_public WHERE project = 'PR'"} {
			marked, comment := marked(query)
			for range 3 {
				read(t, probe, marked)
			}
			if got := hits(t, comment); got != "[0,0,0]" {
				t.Errorf("%s read three times as %s took granules from the query condition cache %s times, want [0,0,0]", query, probe.User, got)
			}
		}
		control, comment := marked("SELECT * FROM events.tree_fact_rows WHERE snapshot_rows = 0 AND project = 'PB' AND issue_key = 'PB-1'")
		for range 3 {
			read(t, telemetrytest.Admin, control)
		}
		exec(t, "SYSTEM FLUSH LOGS")
		reads, hit := 0, 0
		answer := read(t, telemetrytest.Admin, "SELECT count(), sum(ProfileEvents['QueryConditionCacheHits']) FROM system.query_log "+
			"WHERE position(query, '"+comment+"') > 0 AND type = 'QueryFinish' AND query NOT LIKE '%system.query_log%'")
		if _, err := fmt.Sscanf(answer, "%d\t%d", &reads, &hit); err != nil || reads != 3 || hit == 0 {
			t.Errorf("control: three reads of the same rows by a condition with no now64 gave %q finished reads and cache hits (%v), want 3 reads and some hits", answer, err)
		}
	})
	t.Run("NextRefresh", func(t *testing.T) {
		query := rootsQuery("issue_roots_public", "PB-%", at)
		before := read(t, probe, query)
		dispatchRow(t, store, liveEvents, 9800012, "issue.created", "PB", "PB-3", t1, whole("PB-1", "todo"))
		refreshTreeFacts(t, store)
		if got, want := read(t, probe, query), before+"\nPB\tPB-3\tPB-1\tPB-1\t1"; got != want {
			t.Errorf("after a refresh that stores PB-3, %s: got %q, want %q", query, got, want)
		}
	})
}

const throwIfValueIsNonZero = 395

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
