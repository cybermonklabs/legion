package telemetry_test

import (
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

const (
	blockerWaitsStoredMigration = "20261223110000_blocker_waits_stored.up.sql"
	blockerWaitsRefresh         = "issue_blocker_wait_rows_refresh"
	blockedByEdgesRefresh       = "issue_blocked_by_edge_rows_refresh"
)

func holdBlockerRefreshes(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	for _, view := range []string{blockerWaitsRefresh, blockedByEdgesRefresh} {
		if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "ALTER TABLE events."+view+" MODIFY REFRESH EVERY 50 YEAR APPEND"); err != nil {
			t.Fatalf("hold events.%s's schedule: %v", view, err)
		}
	}
}

func refreshBlockers(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	runRefreshable(t, store, blockerWaitsRefresh)
	runRefreshable(t, store, blockedByEdgesRefresh)
}

func changedBlockerRules(t *testing.T, store *telemetrytest.Store, view string, replacements ...string) (restore func()) {
	t.Helper()
	restoreView := changedViewOf(t, store, blockerWaitsStoredMigration, view, replacements...)
	refreshBlockers(t, store)
	return func() {
		t.Helper()
		restoreView()
		refreshBlockers(t, store)
	}
}

// The migration stores each first snapshot with its refresh's own query: each INSERT's query, from
// its SELECT on, is the text of its refreshable view's query, so a read right after the migration
// answers as a refresh would. Control: the comparison finds a query that differs by one character.
func TestTheBlockerWaitsMigrationStoresItsFirstSnapshotsWithTheRefreshQueries(t *testing.T) {
	t.Parallel()
	text, err := telemetry.SchemaFiles.ReadFile("schema/" + blockerWaitsStoredMigration)
	if err != nil {
		t.Fatal(err)
	}
	migration, err := telemetry.Statements(string(text))
	if err != nil {
		t.Fatal(err)
	}
	queryOf := func(statement string) string {
		t.Helper()
		_, query, ok := strings.Cut(statement, "\nSELECT now64(3, 'UTC') AS snapshot_at,")
		if !ok {
			t.Fatalf("no snapshot query in %q", statement)
		}
		return query
	}
	for _, stored := range []struct{ refresh, table string }{
		{blockerWaitsRefresh, "issue_blocker_wait_rows"},
		{blockedByEdgesRefresh, "issue_blocked_by_edge_rows"},
	} {
		refresh := queryOf(statementOf(t, migration, "CREATE MATERIALIZED VIEW IF NOT EXISTS events."+stored.refresh+"\n"))
		first := queryOf(statementOf(t, migration, "INSERT INTO events."+stored.table+" "))
		if refresh != first {
			t.Errorf("events.%s's first snapshot's query differs from its refresh's:\nrefresh: %s\nfirst: %s", stored.table, refresh, first)
		}
		if changed := strings.Replace(first, "max_threads = 2", "max_threads = 3", 1); changed == refresh {
			t.Errorf("control: a query of events.%s with one changed character compares equal to the refresh's", stored.table)
		}
	}
}

const (
	storedWaitColumns    = "project, issue_key, blocker_project, blocker_key, blocker_known, from_at, to_at, if(open = 1, -1, hours), open"
	storedSummaryColumns = "blocker_project, blocker_key, waiters, waiter_hours, waiting_now"
	storedEdgeColumns    = "project, issue_key, blocker_key, blocker_project, from_at, to_at, open, added_event_id, added_by, removed_event_id, " +
		"removed_by, source, repo, pull_request, blocker_pull_request"
)

func storedBlockersStore(t *testing.T, fixture *timelineFixture) (store *telemetrytest.Store, differences func(old, stored, columns string) string) {
	t.Helper()
	store = migratedStore(t)
	holdBlockerRefreshes(t, store)
	fixture.send(store)
	refreshBlockers(t, store)
	store.CreateControlDatabase(t)
	admin := store.Client(telemetrytest.Admin)
	for file, views := range map[string][]string{
		versionsBlockersMigration:  {"issue_blocker_waits", "issue_blocker_waits_summary"},
		prerequisiteEdgesMigration: {"issue_blocked_by_edges"},
	} {
		for _, view := range views {
			statement := strings.Replace(migrationStatement(t, file, "CREATE OR REPLACE VIEW events."+view+"\n"),
				"VIEW events."+view+"\n", "VIEW control."+view+"\n", 1)
			statement = strings.ReplaceAll(statement, "FROM events.issue_blocker_waits(", "FROM control.issue_blocker_waits(")
			if err := admin.Exec(t.Context(), statement); err != nil {
				t.Fatalf("make control.%s: %v", view, err)
			}
		}
	}
	return store, func(old, stored, columns string) string {
		t.Helper()
		return store.Query(t, telemetrytest.Admin, fmt.Sprintf("SELECT sum(greatest(old_rows, stored_rows) - stored_rows), "+
			"sum(greatest(old_rows, stored_rows) - old_rows), sum(old_rows) FROM ("+
			"SELECT * EXCEPT (comparison_side), countIf(comparison_side = 1) AS old_rows, countIf(comparison_side = 2) AS stored_rows FROM ("+
			"SELECT %[3]s, 1 AS comparison_side FROM %[1]s UNION ALL SELECT %[3]s, 2 AS comparison_side FROM %[2]s) GROUP BY ALL)", old, stored, columns))
	}
}

// The stored waits answer as the live views of 20261222063651_versions_prompts_blockers do, made
// again in the control database, over the blockers' fixture once a refresh has stored it: every row
// and column of events.issue_blocker_waits and events.issue_blocker_waits_summary, the old rows less
// the stored ones and the stored rows less the old ones, for each pattern and window below: an open
// wait on an issue the store holds no event of (TL-14's on TL-12), a wait on a private project's
// issue (TL-15's on PV-1), and waits that the windows' since and until cut. An open wait's hours
// run to each view's own read, so each view's are held against the server's clock just before and
// just after the read. The controls: the fixture holds an open wait, a stored view whose clock is a
// minute behind, the test's whole limit, ends its open waits before the read, and a snapshot of rules
// that ignore the blocker's done differs from the live views.
func TestTheStoredBlockerWaitsEqualTheLiveViews(t *testing.T) {
	store, differences := storedBlockersStore(t, versionsBlockersIssues(t))
	for _, pattern := range []string{"TL-%", "TL-10", "TL-11", "TL-14", "TL-15", "TL-1%", "PV-%", "NONE-%"} {
		waits := "issue_blocker_waits(issues = '" + pattern + "')"
		if got := differences("control."+waits, "events."+waits, storedWaitColumns); !strings.HasPrefix(got, "0\t0\t") {
			t.Errorf("%s: old rows less stored ones, stored less old, and old rows: %q, want no difference", waits, got)
		}
		for _, window := range [][2]string{{"2026-12-14 00:00:00", "2026-12-15 00:00:00"}, {"2026-12-14 11:00:00", "2026-12-14 13:30:00"},
			{"2026-12-10 00:00:00", "2026-12-14 09:30:00"}} {
			summary := fmt.Sprintf("issue_blocker_waits_summary(issues = '%s', since = '%s', until = '%s')", pattern, window[0], window[1])
			if got := differences("control."+summary, "events."+summary, storedSummaryColumns); !strings.HasPrefix(got, "0\t0\t") {
				t.Errorf("%s: old rows less stored ones, stored less old, and old rows: %q, want no difference", summary, got)
			}
		}
	}
	if got := store.Query(t, telemetrytest.Admin, "SELECT count() FROM control.issue_blocker_waits(issues = 'TL-%') WHERE open = 1"); got == "0" {
		t.Error("control: the fixture holds no open wait, so the open waits' hours go untested")
	}; forceClocksApart(t, store)
	for _, view := range []string{"control.issue_blocker_waits", "events.issue_blocker_waits"} {
		if outside := openWaitsEndOutsideRead(t, store, view); outside != "" {
			t.Errorf("%s: an open wait's hours do not run to the view's read: %s", view, outside)
		}
	}
	restore := changedViewOf(t, store, blockerWaitsStoredMigration, "issue_blocker_waits", "    now64(3, 'UTC') AS as_of,", "    now64(3, 'UTC') - INTERVAL 1 MINUTE AS as_of,")
	if openWaitsEndOutsideRead(t, store, "events.issue_blocker_waits") == "" {
		t.Error("control: a stored view whose clock is a minute behind ends its open waits at the read")
	}
	restore()
	restore = changedBlockerRules(t, store, "issue_blocker_waits_rules", "\n            AND NOT arrayExists(x -> x.1 <= m AND m < x.2, blocker_done)", "")
	if got := differences("control.issue_blocker_waits(issues = 'TL-%')", "events.issue_blocker_waits(issues = 'TL-%')", storedWaitColumns); strings.HasPrefix(got, "0\t0\t") {
		t.Errorf("control: a snapshot of rules that ignore the blocker's done gives the live waits (%q)", got)
	}
	restore()
}

func openWaitsEndOutsideRead(t *testing.T, store *telemetrytest.Store, view string) string {
	t.Helper()
	const clock = "SELECT toUnixTimestamp64Milli(now64(3, 'UTC'))"
	before := count(t, store, clock)
	ends := strings.Fields(store.Query(t, telemetrytest.Admin, "SELECT toUnixTimestamp64Milli(from_at) + toInt64(round(hours * 3600000)) FROM "+view+"(issues = 'TL-%') WHERE open = 1"))
	after := count(t, store, clock)
	if len(ends) == 0 {
		return "it holds no open wait"
	}
	for _, end := range ends {
		at, err := strconv.Atoi(end)
		if err != nil {
			t.Fatalf("%s answered the end %q, not a time", view, end)
		}
		t.Logf("%s: an open wait ends %d ms after the clock before the read, and the read took %d ms", view, at-before, after-before)
		if at < before || at > after {
			return fmt.Sprintf("one ends %d ms after the clock before the read, which took %d ms", at-before, after-before)
		}
	}
	return ""
}

// The stored edges answer as the live view of 20261222075634_prerequisite_edges does, made again in
// the control database, over the edges' fixture once a refresh has stored it: every row and column
// of events.issue_blocked_by_edges, both ways, for each filter below, the recorded pull request
// waits among them. An edge written after the newest snapshot reaches the view at the next refresh,
// not before. The controls: the fixture holds a recorded wait, and a snapshot of rules that read no
// recorded wait differs from the live view.
func TestTheStoredBlockedByEdgesEqualTheLiveView(t *testing.T) {
	store, differences := storedBlockersStore(t, prerequisiteEdgesFixture(t))
	for _, filter := range []string{"1", "project = 'TL'", "project = 'TL' AND issue_key = 'TL-41'", "project = 'TL' AND issue_key = 'TL-42'", "project = 'PV'"} {
		old, stored := "(SELECT * FROM control.issue_blocked_by_edges WHERE "+filter+")", "(SELECT * FROM events.issue_blocked_by_edges WHERE "+filter+")"
		if got := differences(old, stored, storedEdgeColumns); !strings.HasPrefix(got, "0\t0\t") {
			t.Errorf("issue_blocked_by_edges WHERE %s: old rows less stored ones, stored less old, and old rows: %q, want no difference", filter, got)
		}
	}
	if got := store.Query(t, telemetrytest.Admin, "SELECT count() FROM control.issue_blocked_by_edges WHERE source != 'blocked_by'"); got == "0" {
		t.Error("control: the fixture holds no recorded pull request wait, so those edges go untested")
	}
	restore := changedBlockerRules(t, store, "issue_blocked_by_edges_rules", "WHERE c.issue_key != b.issue_key", "WHERE 0")
	if got := differences("control.issue_blocked_by_edges", "events.issue_blocked_by_edges", storedEdgeColumns); strings.HasPrefix(got, "0\t0\t") {
		t.Errorf("control: a snapshot of rules that read no recorded wait gives the live edges (%q)", got)
	}
	restore()

	f := newTimelineFixture(t)
	f.event = 90000
	f.issue("TL-43", "issue.created", "2026-12-16T09:00:00Z", "2026-12-16T09:00:00Z", "todo", []string{"type:proof"}, []string{"TL-40"}, "")
	f.send(store)
	const late = "SELECT count() FROM events.issue_blocked_by_edges WHERE project = 'TL' AND issue_key = 'TL-43'"
	if got := store.Query(t, telemetrytest.Admin, late); got != "0" {
		t.Errorf("an edge written after the newest snapshot reads %s rows before the next refresh, want none", got)
	}
	refreshBlockers(t, store)
	if got := store.Query(t, telemetrytest.Admin, late); got != "1" {
		t.Errorf("an edge written after the snapshot reads %s rows after the next refresh, want 1", got)
	}
	if got := differences("control.issue_blocked_by_edges", "events.issue_blocked_by_edges", storedEdgeColumns); !strings.HasPrefix(got, "0\t0\t") {
		t.Errorf("issue_blocked_by_edges after the next refresh: %q, want no difference", got)
	}
}

func forceClocksApart(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	statement := strings.Replace(migrationStatement(t, versionsBlockersMigration, "CREATE OR REPLACE VIEW events.issue_blocker_waits\n"),
		"VIEW events.issue_blocker_waits\n", "VIEW control.issue_blocker_waits\n", 1)
	for _, edit := range [][2]string{
		{"    now64(3, 'UTC') AS as_of,\n", "    (SELECT sleep(0.6)) AS before_clock,\n    now64(3, 'UTC') AS as_of,\n    (SELECT sleep(0.7)) AS after_clock,\n"},
		{"AND refused = 0\n        ) AS w", "AND refused = 0 AND before_clock = 0 AND after_clock = 0\n        ) AS w"},
	} {
		if strings.Count(statement, edit[0]) != 1 {
			t.Fatalf("FORCED: the live view holds %d of %q, want 1", strings.Count(statement, edit[0]), edit[0])
		}
		statement = strings.Replace(statement, edit[0], edit[1], 1)
	}
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), statement); err != nil {
		t.Fatalf("FORCED: make the live view slow: %v", err)
	}
	apart := store.Query(t, telemetrytest.Admin, "SELECT round(max(abs(o.hours - n.hours)) * 3600000) FROM (SELECT * FROM control.issue_blocker_waits(issues = 'TL-%') WHERE open = 1) AS o "+
		"INNER JOIN (SELECT * FROM events.issue_blocker_waits(issues = 'TL-%') WHERE open = 1) AS n USING (issue_key, blocker_key, from_at)")
	t.Logf("FORCED: in one query the two views read clocks %s ms apart", apart)
}
