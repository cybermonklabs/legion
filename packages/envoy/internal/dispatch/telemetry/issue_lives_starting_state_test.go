package telemetry_test

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

const startingStateVersion = 20261224013000

func startingStates(t *testing.T) *timelineFixture {
	f := newTimelineFixture(t)
	whole := func(key, kind, when, filed, status, closed string) {
		payload := map[string]any{"key": key, "title": key + " title", "status": status, "labels": []string{"type:proof"},
			"blocked_by": []string{}, "assignee": "ann@example.com", "created_at": filed}
		if closed != "" {
			payload["closed_at"] = closed
		}
		f.dispatch(key, kind, when, person, payload)
	}
	whole("TL-31", "issue.updated", "2026-12-19T01:45:50Z", "2026-11-02T09:00:00Z", "done", "2026-11-05T10:00:00Z")
	whole("TL-31", "issue.updated", "2026-12-19T16:54:38Z", "2026-11-02T09:00:00Z", "done", "2026-11-05T10:00:00Z")

	whole("TL-32", "issue.created", "2026-12-18T09:00:00Z", "2026-12-18T09:00:00Z", "todo", "")
	whole("TL-32", "issue.closed", "2026-12-19T12:00:00Z", "2026-12-18T09:00:00Z", "done", "2026-12-19T12:00:00Z")

	whole("TL-33", "issue.created", "2026-12-18T10:00:00Z", "2026-12-18T10:00:00Z", "todo", "")
	whole("TL-33", "issue.closed", "2026-12-18T12:00:00Z", "2026-12-18T10:00:00Z", "done", "2026-12-18T12:00:00Z")
	whole("TL-33", "issue.updated", "2026-12-19T08:00:00Z", "2026-12-18T10:00:00Z", "todo", "")
	whole("TL-33", "issue.closed", "2026-12-19T14:00:00Z", "2026-12-18T10:00:00Z", "done", "2026-12-19T14:00:00Z")

	whole("TL-34", "issue.updated", "2026-12-18T11:00:00Z", "2026-11-20T09:00:00Z", "todo", "")
	whole("TL-34", "issue.closed", "2026-12-19T15:00:00Z", "2026-11-20T09:00:00Z", "done", "2026-12-19T15:00:00Z")

	whole("TL-35", "issue.updated", "2026-12-18T13:00:00Z", "2026-11-01T09:00:00Z", "done", "2026-11-10T08:00:00Z")
	whole("TL-35", "issue.updated", "2026-12-19T09:00:00Z", "2026-11-01T09:00:00Z", "todo", "")
	whole("TL-35", "issue.closed", "2026-12-19T16:00:00Z", "2026-11-01T09:00:00Z", "done", "2026-12-19T16:00:00Z")

	whole("TL-36", "issue.updated", "2026-12-19T02:00:00Z", "2026-11-03T09:00:00Z", "done", "")
	f.comment("TL-36", "2026-12-19T03:00:00Z", farm, "Stage started: implementer tl-36-implementer\nSession: ses_impl36\nModel: model-a")

	whole("TL-37", "issue.updated", "2026-12-19T01:45:50Z", "2026-11-15T09:00:00Z", "in_progress", "")

	whole("TL-38", "issue.created", "2026-12-18T09:30:00Z", "2026-12-18T09:30:00Z", "todo", "")
	whole("TL-38", "issue.updated", "2026-12-18T10:00:00Z", "2026-12-18T09:30:00Z", "in_progress", "")

	whole("TL-39", "issue.updated", "2026-12-18T11:00:00Z", "2026-11-25T09:00:00Z", "todo", "")
	whole("TL-39", "issue.updated", "2026-12-18T12:00:00Z", "2026-11-25T09:00:00Z", "in_progress", "")

	f.dispatch("TL-40", "issue.claimed", "2026-12-19T02:30:00Z", session("ses_40"), map[string]any{"status": "in_progress"})
	whole("TL-40", "issue.updated", "2026-12-19T03:00:00Z", "2026-11-26T09:00:00Z", "todo", "")
	whole("TL-40", "issue.updated", "2026-12-19T04:00:00Z", "2026-11-26T09:00:00Z", "in_progress", "")
	return f
}

const (
	startingLivesQuery = "SELECT issue_key, status_to, arrayMap(x -> formatDateTime(x, '%m-%d %H:%i'), status_at), " +
		"formatDateTime(done_at, '%m-%d %H:%i'), done_count FROM events.issue_lives WHERE project = 'TL' ORDER BY issue_key"
	startingFinishedQuery = "SELECT period, period_start, finished FROM events.issues_finished(issues = 'TL-%', " +
		"since = '2026-11-01 00:00:00', until = '2026-12-20 00:00:00') ORDER BY period, period_start"
	startingSummariesQuery = "SELECT issue_type, finished, finished_last_7_days FROM events.issue_type_summaries(issues = 'TL-%', " +
		"since = '2026-11-01 00:00:00', until = '2026-12-20 00:00:00') ORDER BY issue_type"
	startingTimelineQuery = "SELECT issue_key, formatDateTime(min(from_at), '%m-%d %H:%i'), formatDateTime(max(to_at), '%m-%d %H:%i'), max(open) " +
		"FROM events.issue_timeline WHERE project = 'TL' AND issue_key IN ('TL-31', 'TL-36') GROUP BY issue_key ORDER BY issue_key"
	startingVisitQuery  = "SELECT stage, issue_done, open FROM events.stage_visits WHERE project = 'TL' AND issue_key = 'TL-36'"
	startingStartsQuery = "SELECT issue_key, formatDateTime(at, '%m-%d %H:%i') FROM events.first_starts WHERE project = 'TL' ORDER BY issue_key"
)

var (
	startingLives = strings.Join([]string{
		"TL-31\t['done']\t['12-19 01:45']\t11-05 10:00\t0",
		"TL-32\t['todo','done']\t['12-18 09:00','12-19 12:00']\t12-19 12:00\t1",
		"TL-33\t['todo','done','todo','done']\t['12-18 10:00','12-18 12:00','12-19 08:00','12-19 14:00']\t12-19 14:00\t2",
		"TL-34\t['todo','done']\t['12-18 11:00','12-19 15:00']\t12-19 15:00\t1",
		"TL-35\t['done','todo','done']\t['12-18 13:00','12-19 09:00','12-19 16:00']\t12-19 16:00\t1",
		"TL-36\t['done']\t['12-19 02:00']\t\\N\t0",
		"TL-37\t['in_progress']\t['12-19 01:45']\t\\N\t0",
		"TL-38\t['todo','in_progress']\t['12-18 09:30','12-18 10:00']\t\\N\t0",
		"TL-39\t['todo','in_progress']\t['12-18 11:00','12-18 12:00']\t\\N\t0",
		"TL-40\t['in_progress','todo','in_progress']\t['12-19 02:30','12-19 03:00','12-19 04:00']\t\\N\t0",
	}, "\n")
	startingFinished  = "day\t2026-12-19\t4\nweek\t2026-12-14\t4"
	startingSummaries = "proof\t4\t4"
	startingTimeline  = "TL-31\t11-02 09:00\t11-05 10:00\t0\nTL-36\t11-03 09:00\t12-19 02:00\t0"
	startingVisit     = "implementer\ttrue\t1"
	startingStarts    = "TL-38\t12-18 10:00\nTL-39\t12-18 12:00"
)

func TestIssueLivesStartingStates(t *testing.T) {
	store := sharedStore.Start(t, telemetrytest.EnvOptions())
	if _, err := telemetry.MigrateBefore(t.Context(), store.Client(telemetrytest.Schema), startingStateVersion); err != nil {
		t.Fatalf("apply the migrations before %d: %v", startingStateVersion, err)
	}
	store.GrantReaders(t)
	store.StartReader(t)
	runStoreCases(t, store,
		storeCase{"TestTheMigrationStoresAgainTheTimelinesOfDoneStartingStates", theMigrationStoresAgainTheTimelinesOfDoneStartingStates},
		storeCase{"TestAStatusFirstSeenOnALaterWriteIsNoMove", aStatusFirstSeenOnALaterWriteIsNoMove},
	)
}

// TestAStatusFirstSeenOnALaterWriteIsNoMove: an issue's first status, where the event that carries
// it is not its issue.created, is its starting state and no move. TL-31, whose first stored event
// is a write of its priority on 12-19 with the whole issue done, has as done_at its closed_at
// (11-05), done_count 0, and is no finish in events.issues_finished or
// events.issue_type_summaries, on 12-19 or on 11-05; its stored timeline ends at its close. The
// controls count their moves as before: TL-32 filed and done in the window, TL-33 done twice, TL-34
// first seen open and done in the window, TL-35 first seen done, opened again and done in the
// window (one move to done, not two). TL-36, a done starting state with no closed_at, has no
// done_at, and stays done: its timeline ends at its first event, and its open stage visit is of a
// done issue. An in_progress starting state is no start: TL-37, first seen in_progress by such a
// write, and TL-40, first seen in_progress by a claim and moved back into in_progress later, have no
// first start in events.first_starts, while TL-38, created in the store, and TL-39, first seen
// open, keep their move into in_progress as their first start.
func aStatusFirstSeenOnALaterWriteIsNoMove(t *testing.T, store *telemetrytest.Store) {
	store.MigrateSchema(t)
	holdTimelineRefreshes(t, store)
	holdTreeFactsRefresh(t, store)
	startingStates(t).send(store)
	refreshTimeline(t, store)
	refreshTreeFacts(t, store)

	for _, check := range []struct{ what, query, want string }{
		{"events.issue_lives", startingLivesQuery, startingLives},
		{"events.issues_finished", startingFinishedQuery, startingFinished},
		{"events.issue_type_summaries", startingSummariesQuery, startingSummaries},
		{"the stored timelines of TL-31 and TL-36", startingTimelineQuery, startingTimeline},
		{"TL-36's stage visit", startingVisitQuery, startingVisit},
		{"events.first_starts", startingStartsQuery, startingStarts},
	} {
		if got := timelineRows(t, store, check.query); got != check.want {
			t.Errorf("%s:\n got %s\nwant %s", check.what, got, check.want)
		}
	}
}

// TestTheMigrationStoresAgainTheTimelinesOfDoneStartingStates: on a store of the release before the
// migration, the refresh stored TL-31's and TL-36's done as a move on 12-19, so
// events.issues_finished counted six issues that day, and the tree facts' refresh stored TL-37's and
// TL-40's in_progress starting states as first starts. The migration marks the issues whose status
// is a done starting state changed, and one refresh stores them again: four finished on 12-19, and
// TL-31's stored timeline ends at its close. It stores a tree facts snapshot with the refresh's new
// query, the same text, so events.first_starts leaves TL-37 and TL-40 out before any refresh.
// Control: the migration's statements but the mark and the snapshot leave the stored rows as they
// were after a timeline refresh, and the first starts as the old snapshot gave them, though the live
// view gives the new done_at.
func theMigrationStoresAgainTheTimelinesOfDoneStartingStates(t *testing.T, store *telemetrytest.Store) {
	schema := store.Client(telemetrytest.Schema)
	holdTimelineRefreshes(t, store)
	holdTreeFactsRefresh(t, store)
	startingStates(t).send(store)
	backdateTimelineChanges(t, store)
	settleTimeline(t, store)
	refreshTreeFacts(t, store)
	before := "day\t2026-12-19\t6\nweek\t2026-12-14\t6"
	if got := timelineRows(t, store, startingFinishedQuery); got != before {
		t.Fatalf("events.issues_finished on the release before the migration:\n got %s\nwant %s", got, before)
	}
	beforeStarts := "TL-37\t12-19 01:45\nTL-38\t12-18 10:00\nTL-39\t12-18 12:00\nTL-40\t12-19 02:30"
	if got := timelineRows(t, store, startingStartsQuery); got != beforeStarts {
		t.Fatalf("events.first_starts on the release before the migration:\n got %s\nwant %s", got, beforeStarts)
	}
	beforeTimeline := timelineRows(t, store, startingTimelineQuery)

	statements, err := telemetry.Statements(statementFile(t, startingStateVersion))
	if err != nil {
		t.Fatal(err)
	}
	queryAfter := func(marker, cut string) string {
		t.Helper()
		_, query, ok := strings.Cut(statementOf(t, statements, marker), cut)
		if !ok {
			t.Fatalf("the statement with %q holds no %q", marker, cut)
		}
		return query
	}
	refreshQuery := queryAfter("ALTER TABLE events.tree_fact_rows_refresh MODIFY QUERY\n", "MODIFY QUERY\n")
	snapshotQuery := queryAfter("INSERT INTO events.tree_fact_rows (", "start_actor_id)\n")
	if snapshotQuery != refreshQuery {
		t.Errorf("the migration's snapshot query differs from the refresh's:\nrefresh: %s\nsnapshot: %s", refreshQuery, snapshotQuery)
	}
	if strings.Replace(snapshotQuery, "length(path) < 33", "length(path) < 34", 1) == refreshQuery {
		t.Error("control: a query with one changed character compares equal to the refresh's")
	}
	skipped := 0
	for _, statement := range statements {
		if strings.Contains(statement, "INSERT INTO events.timeline_changes") || strings.Contains(statement, "INSERT INTO events.tree_fact_rows (") {
			skipped++
			continue
		}
		if err := schema.Exec(t.Context(), statement); err != nil {
			t.Fatalf("control: %s: %v", statement, err)
		}
	}
	if skipped != 2 {
		t.Fatalf("control: the migration holds %d statements that mark issues changed or store a snapshot, want 2", skipped)
	}
	if got := timelineRows(t, store, startingLivesQuery); got != startingLives {
		t.Fatalf("control: events.issue_lives after the views:\n got %s\nwant %s", got, startingLives)
	}
	refreshTimeline(t, store)
	if got := timelineRows(t, store, startingFinishedQuery); got != before {
		t.Errorf("control: with no mark, events.issues_finished after a refresh:\n got %s\nwant %s", got, before)
	}
	if got := timelineRows(t, store, startingTimelineQuery); got != beforeTimeline {
		t.Errorf("control: with no mark, the stored timelines after a refresh:\n got %s\nwant %s", got, beforeTimeline)
	}
	if got := timelineRows(t, store, startingStartsQuery); got != beforeStarts {
		t.Errorf("control: with no snapshot, events.first_starts:\n got %s\nwant %s", got, beforeStarts)
	}

	if _, err := telemetry.Migrate(t.Context(), schema, func(ctx context.Context, fn func(context.Context) error) error { return fn(ctx) }); err != nil {
		t.Fatalf("apply the migration %d: %v", startingStateVersion, err)
	}
	refreshTimeline(t, store)
	if got := timelineRows(t, store, startingFinishedQuery); got != startingFinished {
		t.Errorf("events.issues_finished after the migration and one refresh:\n got %s\nwant %s", got, startingFinished)
	}
	if got := timelineRows(t, store, startingTimelineQuery); got != startingTimeline {
		t.Errorf("the stored timelines after the migration and one refresh:\n got %s\nwant %s", got, startingTimeline)
	}
	if got := timelineRows(t, store, startingStartsQuery); got != startingStarts {
		t.Errorf("events.first_starts after the migration, before a tree facts refresh:\n got %s\nwant %s", got, startingStarts)
	}
	refreshTreeFacts(t, store)
	if got := timelineRows(t, store, startingStartsQuery); got != startingStarts {
		t.Errorf("events.first_starts after a tree facts refresh:\n got %s\nwant %s", got, startingStarts)
	}
}

func backdateTimelineChanges(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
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
}
