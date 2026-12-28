package timelinefixture

import (
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

const (
	timelineRefresh   = "issue_timeline_rows_refresh"
	timelineReconcile = "timeline_changes_reconcile"
	ciRefresh         = "issue_ci_rows_refresh"
	ciDue             = "timeline_changes_ci_due"
	segmentsRefresh   = "visit_segment_rows_refresh"
)

const refreshFailed = 730

func holdTimelineRefreshes(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	holdRefreshes(t, store, timelineRefresh, timelineReconcile, ciRefresh, ciDue, segmentsRefresh)
}

func holdRefreshes(t *testing.T, store *telemetrytest.Store, views ...string) {
	t.Helper()
	for _, view := range views {
		if count(t, store, "SELECT count() FROM system.tables WHERE database = 'events' AND name = '"+view+"'") == 0 {
			continue
		}
		admin := store.Client(telemetrytest.Admin)
		if err := admin.Exec(t.Context(), "ALTER TABLE events."+view+" MODIFY REFRESH EVERY 50 YEAR APPEND"); err != nil {
			t.Fatalf("hold events.%s's schedule: %v", view, err)
		}
		if err := admin.Exec(t.Context(), "SYSTEM WAIT VIEW events."+view); telemetry.IsCode(err, refreshFailed) {
			runRefreshable(t, store, view)
		} else if err != nil {
			t.Fatalf("wait for events.%s's refresh: %v", view, err)
		}
	}
}

func runRefreshable(t *testing.T, store *telemetrytest.Store, view string) {
	t.Helper()
	admin := store.Client(telemetrytest.Admin)
	stateQuery := "SELECT status, exception FROM system.view_refreshes WHERE database = 'events' AND view = '" + view + "'"
	requireEnabled := func() string {
		state := store.Query(t, telemetrytest.Admin, stateQuery)
		status, failure, found := strings.Cut(state, "\t")
		if !found || status == "" || status == "Disabled" || strings.Contains(state, "\n") {
			t.Fatalf("events.%s has no enabled refresh in system.view_refreshes: %q", view, state)
		}
		return failure
	}
	requireEnabled()
	for _, statement := range []string{"SYSTEM REFRESH VIEW events." + view, "SYSTEM WAIT VIEW events." + view} {
		if err := admin.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if failed := requireEnabled(); failed != "" {
		t.Fatalf("events.%s's refresh failed: %s", view, failed)
	}
}

// needViews names held views the case refreshes, in the order their rows flow, on a store whose
// server holds its refreshable views from its start (telemetrytest.Store.HoldsViews); on another
// store it does nothing. Each must be held, and starts with the case's first refresh of it
// (refreshView). A view no case named stays held, and runRefreshable refuses it.
func needViews(t *testing.T, store *telemetrytest.Store, views ...string) {
	t.Helper()
	if !store.HoldsViews() {
		return
	}
	for _, view := range views {
		state := store.Query(t, telemetrytest.Admin, "SELECT status FROM system.view_refreshes WHERE database = 'events' AND view = '"+view+"'")
		if state != "Disabled" {
			t.Fatalf("events.%s is not held on a store that holds its refreshable views: %q in system.view_refreshes", view, state)
		}
	}
	store.StartAtRefresh(views...)
}

// refreshView refreshes view: as its start, where needViews named it and it has not started, and
// otherwise with runRefreshable.
func refreshView(t *testing.T, store *telemetrytest.Store, view string) {
	t.Helper()
	if store.TakeStart(view) {
		startRefreshable(t, store, view)
		return
	}
	runRefreshable(t, store, view)
}

// startRefreshable runs a held view's first refresh, and starts the view with it. A held view keeps
// a refresh asked of it until it starts, and runs that refresh as it starts; with its schedule
// held first, the start runs no other. After the refresh it checks the view as runRefreshable does.
func startRefreshable(t *testing.T, store *telemetrytest.Store, view string) {
	t.Helper()
	admin := store.Client(telemetrytest.Admin)
	for _, statement := range []string{
		"ALTER TABLE events." + view + " MODIFY REFRESH EVERY 50 YEAR APPEND",
		"SYSTEM REFRESH VIEW events." + view,
		"SYSTEM START VIEW events." + view,
		"SYSTEM WAIT VIEW events." + view,
	} {
		if err := admin.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	state := store.Query(t, telemetrytest.Admin, "SELECT status, exception FROM system.view_refreshes WHERE database = 'events' AND view = '"+view+"'")
	status, failure, found := strings.Cut(state, "\t")
	if !found || status == "" || status == "Disabled" || strings.Contains(state, "\n") {
		t.Fatalf("events.%s has no enabled refresh in system.view_refreshes after its start: %q", view, state)
	}
	if failure != "" {
		t.Fatalf("events.%s's refresh failed: %s", view, failure)
	}
}

func refreshTimeline(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	refreshView(t, store, timelineRefresh)
}

func refreshUntilStored(t *testing.T, store *telemetrytest.Store) int {
	t.Helper()
	for refreshes := 1; refreshes <= 50; refreshes++ {
		refreshTimeline(t, store)
		if staleIssues(t, store) == 0 {
			return refreshes
		}
	}
	t.Fatalf("%d issues still stale after 50 refreshes", staleIssues(t, store))
	return 0
}

func backdateTimelineChanges(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	const rows = "SELECT count() FROM events.timeline_changes"
	before := count(t, store, rows)
	first := store.Query(t, telemetrytest.Admin, "SELECT min(changed_at) FROM events.timeline_changes")
	admin := store.Client(telemetrytest.Admin)
	for _, statement := range []string{
		"INSERT INTO events.timeline_changes (changed_at, project, issue_key, reconciled) " +
			"SELECT changed_at - INTERVAL 1 HOUR, project, issue_key, reconciled FROM events.timeline_changes",
		"DELETE FROM events.timeline_changes WHERE changed_at >= '" + first + "'",
	} {
		if err := admin.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if after := count(t, store, rows); after != before {
		t.Fatalf("moving the timeline changes one hour back left %d of %d", after, before)
	}
}

func staleIssues(t *testing.T, store *telemetrytest.Store) int {
	t.Helper()
	return count(t, store, "SELECT uniqExact(c.project, c.issue_key) FROM events.timeline_changes AS c LEFT JOIN (SELECT project, issue_key, max(computed_at) AS computed_at "+
		"FROM events.issue_timeline_rows GROUP BY project, issue_key) AS s ON s.project = c.project AND s.issue_key = c.issue_key "+
		"WHERE (c.changed_at, toString(c.project), c.issue_key) >= (SELECT max(through) FROM events.issue_timeline_rows) "+
		"AND c.changed_at > s.computed_at - INTERVAL 10 SECOND SETTINGS join_use_nulls = 0")
}

func migratedStoreWith(t *testing.T, options telemetrytest.Options) *telemetrytest.Store {
	t.Helper()
	store := telemetrytest.Start(t, options)
	store.Migrate(t)
	store.GrantReaders(t)
	return store
}

func count(t *testing.T, store *telemetrytest.Store, query string) int {
	t.Helper()
	answer := store.Query(t, telemetrytest.Admin, query)
	n, err := strconv.Atoi(answer)
	if err != nil {
		t.Fatalf("%s answered %q, not a count", query, answer)
	}
	return n
}
