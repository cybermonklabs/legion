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
	startingVisitQuery = "SELECT stage, issue_done, open FROM events.stage_visits WHERE project = 'TL' AND issue_key = 'TL-36'"
)

var (
	startingLives = strings.Join([]string{
		"TL-31\t['done']\t['12-19 01:45']\t11-05 10:00\t0",
		"TL-32\t['todo','done']\t['12-18 09:00','12-19 12:00']\t12-19 12:00\t1",
		"TL-33\t['todo','done','todo','done']\t['12-18 10:00','12-18 12:00','12-19 08:00','12-19 14:00']\t12-19 14:00\t2",
		"TL-34\t['todo','done']\t['12-18 11:00','12-19 15:00']\t12-19 15:00\t1",
		"TL-35\t['done','todo','done']\t['12-18 13:00','12-19 09:00','12-19 16:00']\t12-19 16:00\t1",
		"TL-36\t['done']\t['12-19 02:00']\t\\N\t0",
	}, "\n")
	startingFinished  = "day\t2026-12-19\t4\nweek\t2026-12-14\t4"
	startingSummaries = "proof\t4\t4"
	startingTimeline  = "TL-31\t11-02 09:00\t11-05 10:00\t0\nTL-36\t11-03 09:00\t12-19 02:00\t0"
	startingVisit     = "implementer\ttrue\t1"
)

// TestAStatusFirstSeenOnALaterWriteIsNoMove: an issue's first status, where the event that carries
// it is not its issue.created, is its starting state and no move. TL-31, whose first stored event
// is a write of its priority on 12-19 with the whole issue done, has as done_at its closed_at
// (11-05), done_count 0, and is no finish in events.issues_finished or
// events.issue_type_summaries, on 12-19 or on 11-05; its stored timeline ends at its close. The
// controls count their moves as before: TL-32 filed and done in the window, TL-33 done twice, TL-34
// first seen open and done in the window, TL-35 first seen done, opened again and done in the
// window (one move to done, not two). TL-36, a done starting state with no closed_at, has no
// done_at, and stays done: its timeline ends at its first event, and its open stage visit is of a
// done issue.
func TestAStatusFirstSeenOnALaterWriteIsNoMove(t *testing.T) {
	store := migratedStore(t)
	holdTimelineRefreshes(t, store)
	startingStates(t).send(store)
	refreshTimeline(t, store)

	for _, check := range []struct{ what, query, want string }{
		{"events.issue_lives", startingLivesQuery, startingLives},
		{"events.issues_finished", startingFinishedQuery, startingFinished},
		{"events.issue_type_summaries", startingSummariesQuery, startingSummaries},
		{"the stored timelines of TL-31 and TL-36", startingTimelineQuery, startingTimeline},
		{"TL-36's stage visit", startingVisitQuery, startingVisit},
	} {
		if got := timelineRows(t, store, check.query); got != check.want {
			t.Errorf("%s:\n got %s\nwant %s", check.what, got, check.want)
		}
	}
}

// TestTheMigrationStoresAgainTheTimelinesOfDoneStartingStates: on a store of the release before the
// migration, the refresh stored TL-31's and TL-36's done as a move on 12-19, so
// events.issues_finished counted six issues that day. The migration marks the issues whose status
// is a done starting state changed, and one refresh stores them again: four finished on 12-19, and
// TL-31's stored timeline ends at its close. Control: the migration's statements but the mark leave
// the stored rows as they were after a refresh, though the live view gives the new done_at.
func TestTheMigrationStoresAgainTheTimelinesOfDoneStartingStates(t *testing.T) {
	store := telemetrytest.Start(t, telemetrytest.EnvOptions())
	schema := store.Client(telemetrytest.Schema)
	if _, err := telemetry.MigrateBefore(t.Context(), schema, startingStateVersion); err != nil {
		t.Fatalf("apply the migrations before %d: %v", startingStateVersion, err)
	}
	store.GrantReaders(t)
	store.StartReader(t)
	holdTimelineRefreshes(t, store)
	startingStates(t).send(store)
	settleTimeline(t, store)
	before := "day\t2026-12-19\t6\nweek\t2026-12-14\t6"
	if got := timelineRows(t, store, startingFinishedQuery); got != before {
		t.Fatalf("events.issues_finished on the release before the migration:\n got %s\nwant %s", got, before)
	}
	beforeTimeline := timelineRows(t, store, startingTimelineQuery)

	statements, err := telemetry.Statements(statementFile(t, startingStateVersion))
	if err != nil {
		t.Fatal(err)
	}
	marks := 0
	for _, statement := range statements {
		if strings.Contains(statement, "INSERT INTO events.timeline_changes") {
			marks++
			continue
		}
		if err := schema.Exec(t.Context(), statement); err != nil {
			t.Fatalf("control: %s: %v", statement, err)
		}
	}
	if marks != 1 {
		t.Fatalf("control: the migration holds %d statements that mark issues changed, want 1", marks)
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
}
