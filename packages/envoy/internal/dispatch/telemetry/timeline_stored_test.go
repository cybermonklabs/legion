package telemetry_test

import (
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The refreshable views of the timeline: the refresh that stores each stale issue's visits and
// segments in events.issue_timeline_rows, and the reconcile that marks again each issue changed 10
// to 25 minutes before (20261222030000_issue_timeline); the CI refresh that stores each stale
// issue's CI in events.issue_ci_rows, and the mark of each issue whose stored CI moves by the clock
// (20261223060000_stored_ci_segments).
const (
	timelineRefresh   = "issue_timeline_rows_refresh"
	timelineReconcile = "timeline_changes_reconcile"
	ciRefresh         = "issue_ci_rows_refresh"
	ciDue             = "timeline_changes_ci_due"
)

// holdTimelineRefreshes moves the refreshable views' schedules to once a year, as the admin login,
// so that only the test's own runs (refreshTimeline, reconcileTimeline, refreshCI) happen and none
// lands between a test's write and its read. A stopped view (SYSTEM STOP VIEW) would refuse those
// runs too. A view that a store migrated only part way does not hold yet is left out.
func holdTimelineRefreshes(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	for _, view := range []string{timelineRefresh, timelineReconcile, ciRefresh, ciDue} {
		if count(t, store, "SELECT count() FROM system.tables WHERE database = 'events' AND name = '"+view+"'") == 0 {
			continue
		}
		if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "ALTER TABLE events."+view+" MODIFY REFRESH EVERY 1 YEAR APPEND"); err != nil {
			t.Fatalf("hold events.%s's schedule: %v", view, err)
		}
	}
}

// runRefreshable runs the refreshable view now, as its schedule would, and waits until it has
// finished, as the admin login; a run that failed fails the test.
func runRefreshable(t *testing.T, store *telemetrytest.Store, view string) {
	t.Helper()
	admin := store.Client(telemetrytest.Admin)
	for _, statement := range []string{"SYSTEM REFRESH VIEW events." + view, "SYSTEM WAIT VIEW events." + view} {
		if err := admin.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if failed := store.Query(t, telemetrytest.Admin, "SELECT exception FROM system.view_refreshes WHERE database = 'events' AND view = '"+view+"'"); failed != "" {
		t.Fatalf("events.%s's refresh failed: %s", view, failed)
	}
}

// refreshTimeline runs the refresh now (runRefreshable).
func refreshTimeline(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	runRefreshable(t, store, timelineRefresh)
}

// reconcileTimeline runs the reconcile now (runRefreshable).
func reconcileTimeline(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	runRefreshable(t, store, timelineReconcile)
}

// refreshCI runs the CI refresh now (runRefreshable).
func refreshCI(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	runRefreshable(t, store, ciRefresh)
}

// settleCI waits until the newest change is more than 10 seconds old by the server's clock, the CI
// refresh's margin, and runs the CI refresh (refreshCI): after it, a CI refresh computes again only
// the issues a new change marks, as settleTimeline does for the timeline.
func settleCI(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	testwait.Until(t, "the newest change past the CI refresh's 10-second margin", func() (string, bool) {
		got := store.Query(t, telemetrytest.Admin, "SELECT now64(3, 'UTC') > max(changed_at) + INTERVAL 10 SECOND FROM events.timeline_changes")
		return got, got == "1"
	})
	refreshCI(t, store)
}

// restoreAll marks every issue of the store changed and refreshes until every one is stored again,
// as the admin login, so the stored rows follow a view a control changed.
func restoreAll(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "INSERT INTO events.timeline_changes (project, issue_key) SELECT DISTINCT project, issue_key FROM events.issue_facts"); err != nil {
		t.Fatal(err)
	}
	refreshUntilStored(t, store)
}

// refreshIssue marks one issue changed and refreshes (refreshTimeline), as the admin login, so its
// stored row follows a view a control changed.
func refreshIssue(t *testing.T, store *telemetrytest.Store, project, issue string) {
	t.Helper()
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "INSERT INTO events.timeline_changes (project, issue_key) VALUES ('"+project+"', '"+issue+"')"); err != nil {
		t.Fatal(err)
	}
	refreshTimeline(t, store)
}

// refreshUntilStored refreshes (refreshTimeline) until no issue is stale, at most 50 times.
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

// settleTimeline waits until the newest change is more than 10 seconds old by the server's clock,
// the refresh's margin, and refreshes until no issue is stale (refreshUntilStored): each issue a
// change reached within the margin of its stored row is computed again (as the next scheduled
// refreshes would), so a refresh after it finds no issue stale but those a new change makes stale.
func settleTimeline(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	testwait.Until(t, "the newest change past the refresh's 10-second margin", func() (string, bool) {
		got := store.Query(t, telemetrytest.Admin, "SELECT now64(3, 'UTC') > max(changed_at) + INTERVAL 10 SECOND FROM events.timeline_changes")
		return got, got == "1"
	})
	refreshUntilStored(t, store)
}

// staleIssues counts the issues the refresh would compute again: those with a change from the
// refresh's mark on later than 10 seconds before their stored row was computed (the refresh's
// margin), or with no stored row. An issue whose change landed less than 10 seconds before the
// refresh that stored it stays stale, as it does for the refresh: on CI's arm64 leg the volume
// test's first refreshes ran within 10 seconds of the fill's last insert, and a count without the
// margin called the store settled while 283,660 rows of the log were still to read.
func staleIssues(t *testing.T, store *telemetrytest.Store) int {
	t.Helper()
	return count(t, store, "SELECT uniqExact(c.project, c.issue_key) FROM events.timeline_changes AS c LEFT JOIN (SELECT project, issue_key, max(computed_at) AS computed_at "+
		"FROM events.issue_timeline_rows GROUP BY project, issue_key) AS s ON s.project = c.project AND s.issue_key = c.issue_key "+
		"WHERE (c.changed_at, toString(c.project), c.issue_key) >= (SELECT max(through) FROM events.issue_timeline_rows) "+
		"AND c.changed_at > s.computed_at - INTERVAL 10 SECOND SETTINGS join_use_nulls = 0")
}

// scheduleTimelineRefresh gives the refresh the schedule the timeline migration writes, as the
// admin login: the opposite of holdTimelineRefreshes.
func scheduleTimelineRefresh(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	schedule := regexp.MustCompile(`REFRESH EVERY [0-9]+ [A-Z]+ APPEND`).FindString(timelineStatement(t, "CREATE MATERIALIZED VIEW IF NOT EXISTS events."+timelineRefresh+"\n"))
	if schedule == "" {
		t.Fatalf("events.%s's statement holds no schedule", timelineRefresh)
	}
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "ALTER TABLE events."+timelineRefresh+" MODIFY "+schedule); err != nil {
		t.Fatalf("schedule events.%s: %v", timelineRefresh, err)
	}
}

// storedAndLive answers project TL's stored visits, segments, state spans and pull requests and the
// live views' (stage_visits, issue_intervals, issue_state_spans, issue_pull_requests), each as a row
// per issue: its count and a hash of the columns that do not run to now (a visit's minutes and
// ages, an open segment's end) as the admin login. The stored segments are read through
// events.issue_timeline.
func storedAndLive(t *testing.T, store *telemetrytest.Store) (stored, live string) {
	t.Helper()
	const visits = "SELECT issue_key, count(), sum(cityHash64(stage, visit, vid, started_at, start_record, ended_at, end_record, session, return_row, " +
		"returned_to_stage, working_source, attempt)) FROM %s WHERE project = 'TL' GROUP BY issue_key ORDER BY issue_key"
	const segments = "SELECT issue_key, count(), sum(cityHash64(position, from_at, if(open, NULL, to_at), kind, segment, state, person, detail, ref)) " +
		"FROM %s WHERE project = 'TL' GROUP BY issue_key ORDER BY issue_key"
	// A span's and a pull request's columns are hashed as one tuple's text, as cityHash64 of a NULL
	// argument is NULL, which sum() would leave out.
	const spans = "SELECT issue_key, count(), sum(cityHash64(toString(tuple(field, role, step, value, started_at, ended_at)))) " +
		"FROM %s WHERE project = 'TL' GROUP BY issue_key ORDER BY issue_key"
	const pulls = "SELECT issue_key, count(), sum(cityHash64(toString(tuple(toString(repo), number, opened_at, reviewed_at, approved_at, queued_at, merged_at, " +
		"closed_at, code_owner_wait_s, queue_wait_s, awaiting_approval_since, in_queue_since, queue_removals, queue_stays)))) " +
		"FROM %s WHERE project = 'TL' GROUP BY issue_key ORDER BY issue_key"
	// The stored visits, spans and pull requests, each tuple's columns as named columns of one row
	// per element.
	const storedVisits = "(SELECT project, issue_key, v.stage AS stage, v.visit AS visit, v.vid AS vid, v.started_at AS started_at, " +
		"v.start_record AS start_record, v.ended_at AS ended_at, v.end_record AS end_record, v.session AS session, v.return_row AS return_row, " +
		"v.returned_to_stage AS returned_to_stage, v.working_source AS working_source, v.attempt AS attempt FROM events.issue_timeline_rows FINAL ARRAY JOIN visits AS v)"
	const storedSpans = "(SELECT project, issue_key, s.field AS field, s.role AS role, s.step AS step, s.value AS value, s.started_at AS started_at, " +
		"s.ended_at AS ended_at FROM events.issue_timeline_rows FINAL ARRAY JOIN spans AS s)"
	const storedPulls = "(SELECT project, issue_key, p.repo AS repo, p.number AS number, p.opened_at AS opened_at, p.reviewed_at AS reviewed_at, " +
		"p.approved_at AS approved_at, p.queued_at AS queued_at, p.merged_at AS merged_at, p.closed_at AS closed_at, p.code_owner_wait_s AS code_owner_wait_s, " +
		"p.queue_wait_s AS queue_wait_s, p.awaiting_approval_since AS awaiting_approval_since, p.in_queue_since AS in_queue_since, " +
		"p.queue_removals AS queue_removals, p.queue_stays AS queue_stays FROM events.issue_timeline_rows FINAL ARRAY JOIN pull_requests AS p)"
	stored = strings.Join([]string{store.Query(t, telemetrytest.Admin, fmt.Sprintf(visits, storedVisits)),
		store.Query(t, telemetrytest.Admin, fmt.Sprintf(segments, "events.issue_timeline")),
		store.Query(t, telemetrytest.Admin, fmt.Sprintf(spans, storedSpans)),
		store.Query(t, telemetrytest.Admin, fmt.Sprintf(pulls, storedPulls))}, "\n--\n")
	live = strings.Join([]string{store.Query(t, telemetrytest.Admin, fmt.Sprintf(visits, "events.stage_visits")),
		store.Query(t, telemetrytest.Admin, fmt.Sprintf(segments, "events.issue_intervals")),
		store.Query(t, telemetrytest.Admin, fmt.Sprintf(spans, "events.issue_state_spans")),
		store.Query(t, telemetrytest.Admin, fmt.Sprintf(pulls, "events.issue_pull_requests"))}, "\n--\n")
	return stored, live
}

// The stored timeline follows each kind of change the live view does, after the refresh: each step
// below ends with TL's stored visits and segments equal to the live views' (storedAndLive), with
// what the step changes seen in the live view. In order: GitHub's late deliveries of a pull request
// credited to TL-6, which put a stay in the merge queue in TL-6's open time (the control: the same
// with the GitHub feed of events.timeline_changes dropped, which leaves TL-6 stale); the move of
// that pull request to TL-5, which Dispatch writes on both issues, so TL-6 loses the stay and TL-5
// gains its own (the control: a move back with the Dispatch feed missing credits); a stage visit of
// TL-5 whose comment is deleted (the control: a deletion with the Dispatch feed missing
// comment.deleted, which keeps the deleted visit); a change of the project's default assignee,
// which moves TL-2's ask to another person (the control: a change with the defaults feed dropped);
// and two asks of TL-4 opened in one instant to two people, whose wait names the ask of the least
// ref and its person (the control: the claims ordered by person before ref name the other). Then
// the clock: the open segment of TL-5 runs to the time of the read, its minutes with it (the
// control: the view made again to give the stored end). Then a change whose row reached the log
// late, dated 11 minutes before, after the refresh's mark passed it: the refresh leaves it unread
// (the control), and the reconcile marks the issue again, so the next refresh stores it. Last, the
// migration's schedule: a new visit of TL-5 is in the stored timeline within 60 seconds of its
// write (the control: the stored timeline differs before any refresh).
func TestTheStoredTimelineFollowsEachChange(t *testing.T) {
	store := fixtureStore(t)
	d := func(day, hm string) string { return "2026-12-" + day + "T" + hm + ":00Z" }
	f := newTimelineFixture(t)
	f.event = 96000
	// Each step first settles the stored rows (settleTimeline), so that no earlier change makes an
	// issue stale again: an issue the step changes is then stale only through the feed of
	// events.timeline_changes that the step's input reaches, which the controls drop.
	step := func(what string, control bool, publish func()) {
		t.Helper()
		settleTimeline(t, store)
		f.publish = nil
		publish()
		f.send(store)
		refreshTimeline(t, store)
		stored, live := storedAndLive(t, store)
		switch {
		case control && stored == live:
			t.Errorf("control: TL's stored visits and segments equal the live views' after %s", what)
		case !control && stored != live:
			t.Errorf("TL's stored visits and segments differ from the live views' after %s:\nstored %s\n  live %s", what, stored, live)
		}
	}
	queueStays := func(issue string) string {
		t.Helper()
		return store.Query(t, telemetrytest.Admin, "SELECT countIf(segment = 'merge queue') FROM events.issue_intervals WHERE project = 'TL' AND issue_key = '"+issue+"'")
	}
	credit := func(issue, when, from, to string) {
		f.dispatch(issue, "issue.pull_request_attribution_changed", when, daemon, map[string]any{"repo": "acme/widgets", "number": 9, "from": from, "to": to})
	}

	step("a credit of pull request 9 to TL-6", false, func() { credit("TL-6", d("12", "11:01"), "", "TL-6") })
	restore := changedFeed(t, store, "timeline_changes_github_mv")
	step("GitHub's late deliveries of pull request 9 with the GitHub feed dropped", true, func() {
		f.pullRequest(9, "enqueued", d("12", "11:02"), d("12", "11:01"), nil, false)
		f.pullRequest(9, "dequeued", d("12", "11:08"), d("12", "11:01"), map[string]any{"reason": "REMOVED"}, false)
	})
	restore()
	step("GitHub's late deliveries of pull request 9", false, func() {
		f.pullRequest(9, "enqueued", d("12", "20:02"), d("12", "11:01"), nil, false)
		f.pullRequest(9, "dequeued", d("12", "20:08"), d("12", "11:01"), map[string]any{"reason": "REMOVED"}, false)
	})
	if got := queueStays("TL-6"); got != "1" {
		t.Errorf("TL-6 has %s merge-queue segments after pull request 9's stays, want its 1 (11:02 to 11:08)", got)
	}

	step("the move of pull request 9 from TL-6 to TL-5", false, func() {
		credit("TL-6", d("12", "21:00"), "TL-6", "TL-5")
		credit("TL-5", d("12", "21:00"), "TL-6", "TL-5")
	})
	if got := queueStays("TL-6") + " " + queueStays("TL-5"); got != "0 1" {
		t.Errorf("TL-6 and TL-5 have %s merge-queue segments after the move, want 0 and 1 (20:02 to 20:08)", got)
	}
	restore = changedFeed(t, store, "timeline_changes_facts_mv", "FROM events.issue_facts", "FROM events.issue_facts WHERE type != 'issue.pull_request_attribution_changed'")
	step("a move back of pull request 9 with the Dispatch feed missing credits", true, func() {
		credit("TL-5", d("12", "21:05"), "TL-5", "TL-6")
		credit("TL-6", d("12", "21:05"), "TL-5", "TL-6")
	})
	restore()
	restoreAll(t, store)

	testerVisits := func() string {
		t.Helper()
		return store.Query(t, telemetrytest.Admin, "SELECT count() FROM events.stage_visits WHERE project = 'TL' AND issue_key = 'TL-5' AND stage = 'tester'")
	}
	var started string
	step("a tester's visit of TL-5", false, func() {
		started = f.comment("TL-5", d("12", "20:30"), farm, "Stage started: tester tl-5-tester\nSession: ses_t5\nModel: model-b")
	})
	step("the deletion of the tester's start", false, func() {
		f.dispatch("TL-5", "comment.deleted", d("12", "20:35"), person, map[string]any{"id": started})
	})
	if got := testerVisits(); got != "0" {
		t.Errorf("TL-5 has %s tester visits after its start was deleted, want 0", got)
	}
	step("a second tester's visit of TL-5", false, func() {
		started = f.comment("TL-5", d("12", "20:40"), farm, "Stage started: tester tl-5-tester-b\nSession: ses_t5b\nModel: model-b")
	})
	restore = changedFeed(t, store, "timeline_changes_facts_mv", "FROM events.issue_facts", "FROM events.issue_facts WHERE type != 'comment.deleted'")
	step("the deletion of the second tester's start with the Dispatch feed missing deletions", true, func() {
		f.dispatch("TL-5", "comment.deleted", d("12", "20:45"), person, map[string]any{"id": started})
	})
	restore()
	restoreAll(t, store)

	step("a change of the project's default assignee", false, func() {
		f.dispatch("", "settings.project_default_assignee.updated", d("11", "09:30"), person, map[string]any{"assignee": "eve@example.com"})
	})
	const askPeople = "SELECT groupArray(person) FROM (SELECT person FROM events.person_waits WHERE project = 'TL' AND issue_key = 'TL-2' ORDER BY from_at)"
	if got := store.Query(t, telemetrytest.Admin, askPeople); got != "['dee@example.com','eve@example.com']" {
		t.Errorf("TL-2's ask waits on %s after the default's change at 09:30, want dee then eve", got)
	}
	restore = changedFeed(t, store, "timeline_changes_defaults_mv")
	step("a change of the project's default assignee with the defaults feed dropped", true, func() {
		f.dispatch("", "settings.project_default_assignee.updated", d("11", "09:20"), person, map[string]any{"assignee": "fay@example.com"})
	})
	restore()
	restoreAll(t, store)

	// Two asks of TL-4 opened in one instant, the one of the lesser ref to the later person.
	step("two asks of TL-4 opened in one instant", false, func() {
		f.ask("TL-4", "ask.opened", d("12", "09:30"), session("ses_tl4"), "ask-a", "open", "zed@example.com")
		f.ask("TL-4", "ask.opened", d("12", "09:30"), session("ses_tl4"), "ask-b", "open", "amy@example.com")
		f.ask("TL-4", "ask.answered", d("12", "09:40"), person, "ask-a", "answered", "zed@example.com")
		f.ask("TL-4", "ask.answered", d("12", "09:40"), person, "ask-b", "answered", "amy@example.com")
	})
	const tieWait = "SELECT person, ref FROM events.issue_intervals WHERE project = 'TL' AND issue_key = 'TL-4' AND segment = 'on a person'"
	if got := timelineRows(t, store, tieWait); got != "zed@example.com\task/ask-a" {
		t.Errorf("TL-4's wait on two asks opened at once names %q, want the lesser ref, ask-a, and its person, zed", got)
	}
	restore = changedView(t, store, "issue_intervals", "(c.rank, c.from_at, c.ref, c.person, c.segment, c.detail)", "(c.rank, c.from_at, c.person, c.ref, c.segment, c.detail)")
	if got := timelineRows(t, store, tieWait); got != "amy@example.com\task/ask-b" {
		t.Errorf("control: TL-4's wait, the claims ordered by person before ref, names %q, want ask-b and amy", got)
	}
	restore()

	// The clock: the stored open segment runs to the read, once the server's clock is a second past
	// the refresh.
	const openEnd = "SELECT to_at > computed_at + INTERVAL 1 SECOND, abs(dateDiff('millisecond', to_at, now64(3, 'UTC'))) < 1000, " +
		"abs(minutes - dateDiff('millisecond', from_at, to_at) / 60000) < 0.0001 FROM events.issue_timeline WHERE project = 'TL' AND issue_key = 'TL-5' AND open"
	testwait.Until(t, "the server's clock a second past TL-5's refresh", func() (string, bool) {
		got := store.Query(t, telemetrytest.Admin, "SELECT now64(3, 'UTC') > max(computed_at) + INTERVAL 1 SECOND FROM events.issue_timeline_rows WHERE project = 'TL' AND issue_key = 'TL-5'")
		return got, got == "1"
	})
	if got := timelineRows(t, store, openEnd); got != "1\t1\t1" {
		t.Errorf("TL-5's stored open segment (ends after its refresh, ends at the read, minutes to its end) reads %q, want 1 for each", got)
	}
	restore = changedView(t, store, "issue_timeline", "if(s.open, greatest(s.to_at, as_of), s.to_at) AS to_at", "s.to_at AS to_at")
	if got := timelineRows(t, store, openEnd); got == "1\t1\t1" {
		t.Errorf("control: TL-5's open segment at its stored end still reads %q", got)
	}
	restore()

	// A change whose row reached the log late: a merger's visit of TL-5 published with the Dispatch
	// feed dropped, the refresh's mark moved past it, then its row written, dated 11 minutes before.
	settleTimeline(t, store)
	restore = changedFeed(t, store, "timeline_changes_facts_mv")
	f.publish = nil
	f.comment("TL-5", d("12", "21:10"), farm, "Stage started: merger tl-5-merger\nSession: ses_m5\nModel: model-c")
	f.send(store)
	restore()
	refreshTimeline(t, store)
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "INSERT INTO events.timeline_changes (changed_at, project, issue_key) "+
		"VALUES (now64(3, 'UTC') - INTERVAL 11 MINUTE, 'TL', 'TL-5')"); err != nil {
		t.Fatal(err)
	}
	refreshTimeline(t, store)
	if stored, live := storedAndLive(t, store); stored == live {
		t.Errorf("control: TL's stored visits and segments equal the live views' after the refresh, though TL-5's change row came behind its mark")
	}
	reconcileTimeline(t, store)
	refreshTimeline(t, store)
	if stored, live := storedAndLive(t, store); stored != live {
		t.Errorf("TL's stored visits and segments differ from the live views' after the reconcile:\nstored %s\n  live %s", stored, live)
	}

	// The migration's schedule: within 60 seconds of a write.
	f.publish = nil
	f.comment("TL-5", d("12", "21:30"), farm, "Stage started: reviewer tl-5-reviewer\nSession: ses_r5\nModel: model-c")
	written := time.Now()
	f.send(store)
	if stored, live := storedAndLive(t, store); stored == live {
		t.Errorf("control: TL's stored visits and segments equal the live views' before any refresh of the new visit")
	}
	scheduleTimelineRefresh(t, store)
	testwait.Until(t, "the new visit in the stored timeline", func() (string, bool) {
		stored, live := storedAndLive(t, store)
		return stored, stored == live
	})
	took := time.Since(written)
	t.Logf("the new visit was in the stored timeline %s after its write", took.Round(time.Second))
	if took > 60*time.Second {
		t.Errorf("the new visit was in the stored timeline %s after its write, want within 60 s", took.Round(time.Second))
	}
}

// An insert of a GitHub delivery reads the credits of the pull request it names alone, so its
// reads stay the same as the stored credits grow (the copier writes about 3,000 deliveries a
// minute, and a read that grew with history would become the bus's lag). With 20,000 credit
// events stored, then 200,000 (ten times as many), one delivery of a credited pull request reads at
// most twice its first count plus a granule (8,192 rows), and marks the pull request's issue
// changed. The control is events.timeline_changes_github_mv made again without its filter on the
// inserted pull requests, which reads every credit event at the insert: at least the 200,000.
func TestAGithubDeliveryInsertReadsOnlyItsPullRequestsCredits(t *testing.T) {
	store := migratedStore(t)
	admin := store.Client(telemetrytest.Admin)
	exec := func(statement string) {
		t.Helper()
		if err := admin.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	// credit stores the credit events of count pull requests from the first'th, each to an issue
	// of project TL, as Dispatch writes them.
	credit := func(first, count int) {
		t.Helper()
		exec(fmt.Sprintf(`INSERT INTO events.dispatch_events (event_id, type, project, issue_key, artifact_id, actor_kind, actor_id, issued_at, payload, subject, project_key, owner, parties, written_at)
SELECT 8000000 + number, 'issue.pull_request_attribution_changed', 'TL', concat('TL-', toString(number)), '', 'session', 'legion-daemon',
    toDateTime64('2026-11-01 00:00:00', 3, 'UTC') + toIntervalSecond(number),
    concat('{"repo":"acme/history-', toString(number %% 50), '","number":', toString(number), ',"to":"TL-', toString(number), '"}'),
    '', 'TL', '', [], now64(3)
FROM numbers(%d, %d)`, first, count))
	}
	// deliver inserts one delivery of the pull request credited to TL-<number> and answers the rows
	// the insert read, its materialized views' reads among them (system.query_log).
	deliver := func(number int) int {
		t.Helper()
		comment := "delivery-" + uuid.NewString()
		exec(fmt.Sprintf(`INSERT INTO events.github_deliveries (fact_key, delivery_id, event_id, repository, kind, action, number, received_at, payload, subject, project_key, written_at)
SETTINGS log_comment = '%s'
SELECT '%s', '%s', '', 'acme/history-%d', 'pr', 'synchronize', %d, now64(3, 'UTC'), '{"state":"open"}', '', '', now64(3)`,
			comment, comment, comment, number%50, number))
		exec("SYSTEM FLUSH LOGS")
		return count(t, store, "SELECT sum(read_rows) FROM system.query_log WHERE type = 'QueryFinish' AND log_comment = '"+comment+"'")
	}
	changed := func(number int) int {
		t.Helper()
		return count(t, store, fmt.Sprintf("SELECT count() FROM events.timeline_changes WHERE project = 'TL' AND issue_key = 'TL-%d'", number))
	}

	credit(0, 20_000)
	before := changed(7_007)
	small := deliver(7_007)
	if changed(7_007) != before+1 {
		t.Fatalf("a delivery of the pull request credited to TL-7007 marked TL-7007 changed %d times, want once", changed(7_007)-before)
	}
	credit(20_000, 180_000)
	large := deliver(7_007)
	t.Logf("one delivery's insert read %d rows over 20,000 credit events and %d over 200,000", small, large)
	if bound := 2*small + 8_192; large > bound {
		t.Errorf("one delivery's insert read %d rows over 200,000 credit events and %d over 20,000: want at most %d", large, small, bound)
	}
	restore := changedFeed(t, store, "timeline_changes_github_mv",
		"    WHERE (repo, number) IN (SELECT repository, number FROM events.pull_request_facts)\n", "")
	whole := deliver(7_007)
	t.Logf("control: without its filter, one delivery's insert read %d rows", whole)
	if whole < 200_000 {
		t.Errorf("control: without its filter on the inserted pull requests, one delivery's insert read %d rows, want at least the 200,000 credit events", whole)
	}
	restore()
}

// dispatchRow inserts one Dispatch event into table, events.dispatch_events (the live table) or
// events.dispatch_events_history (the history load's), as the admin login. An event of no issue is
// a project's event; project_key is its project either way.
func dispatchRow(t *testing.T, store *telemetrytest.Store, table string, id int, kind, project, issue, at, payload string) {
	t.Helper()
	statement := fmt.Sprintf("INSERT INTO events.%s (event_id, type, project, issue_key, artifact_id, actor_kind, actor_id, issued_at, payload, subject, project_key, owner, parties, written_at) "+
		"VALUES (%d, '%s', '%s', '%s', '', 'user', 'ann@example.com', '%s', '%s', '', '%s', '', [], now64(3))", table, id, kind, project, issue, at, payload, project)
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), statement); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

const (
	liveEvents    = "dispatch_events"
	historyEvents = "dispatch_events_history"
)

// wholeIssue is the payload of an issue event that carries the whole issue, filed at 09:00 on
// 2026-12-15, with no assignee.
func wholeIssue(key, title string) string {
	return `{"key":"` + key + `","title":"` + title + `","status":"todo","labels":["type:docs"],"blocked_by":[],"assignee":"","created_at":"2026-12-15T09:00:00Z"}`
}

// historyCopy is one copy of an event: the project, issue and payload it names.
type historyCopy struct{ project, issue, payload string }

// historyPair inserts one event into the history table and the live table, in the order given,
// each copy with its own project, issue and payload.
func historyPair(t *testing.T, store *telemetrytest.Store, historyFirst bool, id int, kind, at string, history, live historyCopy) {
	t.Helper()
	if historyFirst {
		dispatchRow(t, store, historyEvents, id, kind, history.project, history.issue, at, history.payload)
		dispatchRow(t, store, liveEvents, id, kind, live.project, live.issue, at, live.payload)
		return
	}
	dispatchRow(t, store, liveEvents, id, kind, live.project, live.issue, at, live.payload)
	dispatchRow(t, store, historyEvents, id, kind, history.project, history.issue, at, history.payload)
}

// An event is one event by its id: where the live table and the history load both hold it, the
// narrow tables give its live row alone, whichever arrived first and whatever project or issue the
// two copies name, and an event only the history holds gives its own row. Each target is read
// through the view that reads it: events.issue_facts through events.issue_lives (and
// events.issue_lives_public as legion_reader), events.pull_request_credit_events through
// events.pull_request_credits, and events.project_default_assignees through events.person_waits,
// whose ask waits on the project's default. The copies carry other values (a title, a credited
// issue, a default assignee), so a read tells which won. The moved copies are the private-to-public
// case: the live copy names private project PRIV, the history copy public project PUB, so a history
// row that survived would show PRIV's event to legion_reader under PUB.
//
// The live copy can name no issue at all (PRIV, no issue; its history copy under PUB): the issue
// facts then hold no live row of the event, so the twins find its live copy in events.dispatch_events.
//
// Four controls, each with the views changed and fresh events: the history twins rank their rows
// above the live ones (source_rank 2), so a history-first pair of one key gives the history row; the
// superseding views are dropped, so a history-first moved pair keeps the history row; the twins find
// no live row (they look for source_rank 9), so a live-first moved pair keeps it; the twins do not
// look in events.dispatch_events, so a live-first pair whose live copy names no issue keeps it.
func TestALiveDispatchEventOutranksItsHistoryCopy(t *testing.T) {
	store := migratedStore(t)
	const filed, asked, defaulted = "2026-12-15 09:00:00", "2026-12-15 10:00:00", "2026-12-15 08:00:00"
	const credited, defaultChange = "issue.pull_request_attribution_changed", "settings.project_default_assignee.updated"
	dispatchRow(t, store, liveEvents, 9100900, "project.created", "PUB", "", filed, `{"visibility":"public"}`)
	dispatchRow(t, store, liveEvents, 9100901, "project.created", "PRIV", "", filed, `{"visibility":"private"}`)
	issue := func(project, key, title string) historyCopy { return historyCopy{project, key, wholeIssue(key, title)} }
	credit := func(project, key string, number int) historyCopy {
		return historyCopy{project, key, fmt.Sprintf(`{"repo":"acme/history","number":%d,"to":"%s"}`, number, key)}
	}
	assignee := func(project, login string) historyCopy {
		return historyCopy{project, "", `{"assignee":"` + login + `"}`}
	}
	// waitingIssue gives project an issue with no assignee and an open ask that names nobody, so
	// the ask waits on the project's default assignee.
	waitingIssue := func(project string, id int) {
		t.Helper()
		key := project + "-1"
		dispatchRow(t, store, liveEvents, id, "issue.created", project, key, filed, wholeIssue(key, key+" title"))
		dispatchRow(t, store, liveEvents, id+1, "ask.opened", project, key, asked, `{"id":"a1","kind":"question","state":"open","asked_of":""}`)
	}
	for i, project := range []string{"HA", "HB", "HC", "HE", "HF", "HG", "HH"} {
		waitingIssue(project, 9101000+10*i)
	}

	// One key: history then live, live then history, history alone.
	historyPair(t, store, true, 9100001, "issue.created", filed, issue("HX", "HX-1", "HX-1 history"), issue("HX", "HX-1", "HX-1 live"))
	historyPair(t, store, false, 9100002, "issue.created", filed, issue("HX", "HX-2", "HX-2 history"), issue("HX", "HX-2", "HX-2 live"))
	dispatchRow(t, store, historyEvents, 9100003, "issue.created", "HX", "HX-3", filed, wholeIssue("HX-3", "HX-3 history"))
	historyPair(t, store, true, 9100011, credited, asked, credit("HX", "HX-3", 1), credit("HX", "HX-1", 1))
	historyPair(t, store, false, 9100012, credited, asked, credit("HX", "HX-3", 2), credit("HX", "HX-2", 2))
	dispatchRow(t, store, historyEvents, 9100013, credited, "HX", "HX-3", asked, credit("HX", "HX-3", 3).payload)
	historyPair(t, store, true, 9100021, defaultChange, defaulted, assignee("HA", "history@example.com"), assignee("HA", "live@example.com"))
	historyPair(t, store, false, 9100022, defaultChange, defaulted, assignee("HB", "history@example.com"), assignee("HB", "live@example.com"))
	dispatchRow(t, store, historyEvents, 9100023, defaultChange, "HC", "", defaulted, assignee("HC", "history@example.com").payload)
	// Moved: the live copy names PRIV (or one project), the history copy PUB (or another), in both
	// orders.
	historyPair(t, store, true, 9100007, "issue.created", filed, issue("PUB", "PUB-7", "PUB-7 history"), issue("PRIV", "PRIV-7", "PRIV-7 live"))
	historyPair(t, store, false, 9100008, "issue.created", filed, issue("PUB", "PUB-8", "PUB-8 history"), issue("PRIV", "PRIV-8", "PRIV-8 live"))
	historyPair(t, store, true, 9100017, credited, asked, credit("PUB", "PUB-7", 7), credit("PRIV", "PRIV-7", 7))
	historyPair(t, store, false, 9100018, credited, asked, credit("PUB", "PUB-8", 8), credit("PRIV", "PRIV-8", 8))
	historyPair(t, store, true, 9100027, defaultChange, defaulted, assignee("HE", "history@example.com"), assignee("HF", "live@example.com"))
	historyPair(t, store, false, 9100028, defaultChange, defaulted, assignee("HH", "history@example.com"), assignee("HG", "live@example.com"))
	noIssue := func(copy historyCopy) historyCopy { return historyCopy{copy.project, "", copy.payload} }
	historyPair(t, store, true, 9100031, "issue.created", filed, issue("PUB", "PUB-31", "PUB-31 history"), noIssue(issue("PRIV", "PRIV-31", "PRIV-31 live")))
	historyPair(t, store, false, 9100032, "issue.created", filed, issue("PUB", "PUB-32", "PUB-32 history"), noIssue(issue("PRIV", "PRIV-32", "PRIV-32 live")))
	historyPair(t, store, true, 9100033, credited, asked, credit("PUB", "PUB-33", 33), noIssue(credit("PRIV", "PRIV-33", 33)))
	historyPair(t, store, false, 9100034, credited, asked, credit("PUB", "PUB-34", 34), noIssue(credit("PRIV", "PRIV-34", 34)))

	// Each check runs as the parts stand and again after OPTIMIZE ... FINAL merges them, since a merge
	// is where a ReplacingMergeTree keeps one row of a key.
	check := func(when string) {
		t.Helper()
		const titles = "SELECT issue_key, title FROM events.issue_lives WHERE project IN ('HX', 'PUB', 'PRIV') ORDER BY issue_key"
		if got, want := timelineRows(t, store, titles), "HX-1\tHX-1 live\nHX-2\tHX-2 live\nHX-3\tHX-3 history\nPRIV-7\tPRIV-7 live\nPRIV-8\tPRIV-8 live"; got != want {
			t.Errorf("%s, events.issue_lives, from events.issue_facts: got %q, want %q", when, got, want)
		}
		if got := store.Query(t, telemetrytest.Reader, "SELECT count() FROM events.issue_lives_public WHERE project = 'PUB'"); got != "0" {
			t.Errorf("%s, legion_reader reads %s issues of public PUB, from history copies of private PRIV's events, want 0", when, got)
		}
		const credits = "SELECT number, project, issue_key FROM events.pull_request_credits WHERE repo = 'acme/history' ORDER BY number, project"
		if got, want := timelineRows(t, store, credits), "1\tHX\tHX-1\n2\tHX\tHX-2\n3\tHX\tHX-3\n7\tPRIV\tPRIV-7\n8\tPRIV\tPRIV-8\n33\tPRIV\tPRIV-33\n34\tPRIV\tPRIV-34"; got != want {
			t.Errorf("%s, events.pull_request_credits, from events.pull_request_credit_events: got %q, want %q", when, got, want)
		}
		const people = "SELECT project, person FROM events.person_waits WHERE project IN ('HA', 'HB', 'HC', 'HE', 'HF', 'HG', 'HH') ORDER BY project"
		const wantPeople = "HA\tlive@example.com\nHB\tlive@example.com\nHC\thistory@example.com\nHE\tunknown\nHF\tlive@example.com\nHG\tlive@example.com\nHH\tunknown"
		if got := timelineRows(t, store, people); got != wantPeople {
			t.Errorf("%s, events.person_waits, from events.project_default_assignees: got %q, want %q", when, got, wantPeople)
		}
	}
	check("before a merge")
	for _, table := range []string{"issue_facts", "pull_request_credit_events", "project_default_assignees"} {
		if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "OPTIMIZE TABLE events."+table+" FINAL"); err != nil {
			t.Fatalf("merge events.%s: %v", table, err)
		}
	}
	check("after OPTIMIZE ... FINAL")

	twins := []string{"issue_facts_history_mv", "pull_request_credit_events_history_mv", "project_default_assignees_history_mv"}
	control := func(what, query, live string) {
		t.Helper()
		if got := timelineRows(t, store, query); got == live {
			t.Errorf("control: %s still gives the live answer %q", what, got)
		}
	}
	restoreAll := func(restores []func()) {
		for _, restore := range restores {
			restore()
		}
	}

	// Control 1: the twins rank history above live; a history-first pair of one key.
	var restores []func()
	for _, twin := range twins {
		restores = append(restores, changedFeed(t, store, twin, "0 AS source_rank", "2 AS source_rank"))
	}
	historyPair(t, store, true, 9100004, "issue.created", filed, issue("HX", "HX-4", "HX-4 history"), issue("HX", "HX-4", "HX-4 live"))
	historyPair(t, store, true, 9100014, credited, asked, credit("HX", "HX-3", 4), credit("HX", "HX-4", 4))
	waitingIssue("HD", 9101100)
	historyPair(t, store, true, 9100024, defaultChange, defaulted, assignee("HD", "history@example.com"), assignee("HD", "live@example.com"))
	control("with history ranked above live, events.issue_lives of HX-4", "SELECT title FROM events.issue_lives WHERE project = 'HX' AND issue_key = 'HX-4'", "HX-4 live")
	control("with history ranked above live, events.pull_request_credits of pull request 4", "SELECT issue_key FROM events.pull_request_credits WHERE repo = 'acme/history' AND number = 4", "HX-4")
	control("with history ranked above live, events.person_waits of HD", "SELECT person FROM events.person_waits WHERE project = 'HD'", "live@example.com")
	restoreAll(restores)

	// Control 2: no superseding views; a history-first moved pair.
	restores = nil
	for _, superseding := range []string{"issue_facts_superseded_mv", "pull_request_credit_events_superseded_mv", "project_default_assignees_superseded_mv"} {
		restores = append(restores, changedFeed(t, store, superseding))
	}
	historyPair(t, store, true, 9100009, "issue.created", filed, issue("PUB", "PUB-9", "PUB-9 history"), issue("PRIV", "PRIV-9", "PRIV-9 live"))
	historyPair(t, store, true, 9100019, credited, asked, credit("PUB", "PUB-9", 9), credit("PRIV", "PRIV-9", 9))
	waitingIssue("HI", 9101200)
	historyPair(t, store, true, 9100029, defaultChange, defaulted, assignee("HI", "history@example.com"), assignee("HJ", "live@example.com"))
	control("with no superseding views, events.issue_lives of PUB-9", "SELECT count() FROM events.issue_lives WHERE project = 'PUB' AND issue_key = 'PUB-9'", "0")
	control("with no superseding views, events.pull_request_credits of pull request 9 under PUB", "SELECT count() FROM events.pull_request_credits WHERE project = 'PUB' AND repo = 'acme/history' AND number = 9", "0")
	control("with no superseding views, events.person_waits of HI", "SELECT person FROM events.person_waits WHERE project = 'HI'", "unknown")
	restoreAll(restores)

	// Control 3: the twins find no live row; a live-first moved pair.
	restores = nil
	for _, twin := range twins {
		restores = append(restores, changedFeed(t, store, twin, "source_rank = 1 AND is_deleted = 0", "source_rank = 9 AND is_deleted = 0"))
	}
	historyPair(t, store, false, 9100010, "issue.created", filed, issue("PUB", "PUB-10", "PUB-10 history"), issue("PRIV", "PRIV-10", "PRIV-10 live"))
	historyPair(t, store, false, 9100020, credited, asked, credit("PUB", "PUB-10", 10), credit("PRIV", "PRIV-10", 10))
	waitingIssue("HK", 9101300)
	historyPair(t, store, false, 9100030, defaultChange, defaulted, assignee("HK", "history@example.com"), assignee("HL", "live@example.com"))
	control("with twins that find no live row, events.issue_lives of PUB-10", "SELECT count() FROM events.issue_lives WHERE project = 'PUB' AND issue_key = 'PUB-10'", "0")
	control("with twins that find no live row, events.pull_request_credits of pull request 10 under PUB", "SELECT count() FROM events.pull_request_credits WHERE project = 'PUB' AND repo = 'acme/history' AND number = 10", "0")
	control("with twins that find no live row, events.person_waits of HK", "SELECT person FROM events.person_waits WHERE project = 'HK'", "unknown")
	restoreAll(restores)

	// Control 4: the twins do not look in events.dispatch_events; a live-first pair whose live copy
	// names no issue.
	const liveNoIssue = "\n    AND event_id NOT IN (SELECT event_id FROM events.dispatch_events\n" +
		"        WHERE issue_key = '' AND event_id IN (SELECT event_id FROM events.dispatch_events_history))"
	restores = nil
	for _, twin := range []string{"issue_facts_history_mv", "pull_request_credit_events_history_mv"} {
		restores = append(restores, changedFeed(t, store, twin, liveNoIssue, ""))
	}
	historyPair(t, store, false, 9100035, "issue.created", filed, issue("PUB", "PUB-35", "PUB-35 history"), noIssue(issue("PRIV", "PRIV-35", "PRIV-35 live")))
	historyPair(t, store, false, 9100036, credited, asked, credit("PUB", "PUB-36", 36), noIssue(credit("PRIV", "PRIV-36", 36)))
	control("with twins that do not look in events.dispatch_events, events.issue_lives of PUB-35", "SELECT count() FROM events.issue_lives WHERE project = 'PUB' AND issue_key = 'PUB-35'", "0")
	control("with twins that do not look in events.dispatch_events, events.pull_request_credits of pull request 36 under PUB", "SELECT count() FROM events.pull_request_credits WHERE project = 'PUB' AND repo = 'acme/history' AND number = 36", "0")
	restoreAll(restores)
}

// A project's visibility for every view legion_reader reads counts each visibility event once, its
// live copy before its history copy (source_rank), never by the later insert. History alone: HP,
// public by a live event and private by a later event only in the history, is hidden, and HQ, public
// by an event only in the history, is shown. One event in both tables, of one project: live private
// and history public stays hidden (VP1 live first, VP3 history first), live public and history
// private stays shown (VP2 live first, VP4 history first). One event of two projects: its live copy
// makes VX (and VZ) private, its history copy VY (and VW) public, where each was made private by its
// own live event; VY and VW stay hidden, live first and history first. A race of one key: with the
// twin made to find no live row, VP5's live private copy and its later history public copy both
// reach events.project_visibility, whose merge (no version) then keeps the history row; the ranked
// copy keeps the live one, and VP5 stays hidden. A cross-key race: VY6 gets a history copy of VX6's
// event past the twin, and stays hidden. Three controls: events.public_projects reading
// events.project_visibility instead of the ranked copy shows VP5 after that merge; keeping history
// rows beside the live rows of their event shows VY6; and with no history twin of
// events.project_visibility_mv, HR, private only in the history, stays shown.
func TestAVisibilityChangeOnlyInHistoryGuardsTheReaders(t *testing.T) {
	store := migratedStore(t)
	const at = "2026-12-15 09:00:00"
	const changed = "project.access_changed"
	shown := func(project string) string {
		t.Helper()
		return store.Query(t, telemetrytest.Reader, "SELECT count() FROM events.issue_lives_public WHERE project = '"+project+"'")
	}
	withIssue := func(project string, id int) {
		t.Helper()
		dispatchRow(t, store, liveEvents, id, "issue.created", project, project+"-1", at, wholeIssue(project+"-1", project+"-1 title"))
	}
	visibility := func(project, value string) historyCopy {
		return historyCopy{project, "", `{"visibility":"` + value + `"}`}
	}
	want := func(project, count, why string) {
		t.Helper()
		if got := shown(project); got != count {
			t.Errorf("legion_reader reads %s issues of %s, %s; want %s", got, project, why, count)
		}
	}

	dispatchRow(t, store, liveEvents, 9200001, "project.created", "HP", "", at, `{"visibility":"public"}`)
	withIssue("HP", 9200002)
	if got := shown("HP"); got != "1" {
		t.Fatalf("legion_reader reads %s issues of HP, public by its live event, want 1", got)
	}
	dispatchRow(t, store, historyEvents, 9200003, changed, "HP", "", at, `{"visibility":"private"}`)
	want("HP", "0", "private by a later event only in the history")
	dispatchRow(t, store, historyEvents, 9200011, "project.created", "HQ", "", at, `{"visibility":"public"}`)
	withIssue("HQ", 9200012)
	want("HQ", "1", "public by an event only in the history")

	for i, project := range []string{"VP1", "VP2", "VP3", "VP4", "VX", "VY", "VZ", "VW", "VP5"} {
		dispatchRow(t, store, liveEvents, 9200100+i, "project.created", project, "", at, `{"visibility":"public"}`)
		withIssue(project, 9200200+i)
	}
	historyPair(t, store, false, 9200301, changed, at, visibility("VP1", "public"), visibility("VP1", "private"))
	historyPair(t, store, false, 9200302, changed, at, visibility("VP2", "private"), visibility("VP2", "public"))
	historyPair(t, store, true, 9200303, changed, at, visibility("VP3", "public"), visibility("VP3", "private"))
	historyPair(t, store, true, 9200304, changed, at, visibility("VP4", "private"), visibility("VP4", "public"))
	dispatchRow(t, store, liveEvents, 9200305, changed, "VY", "", at, `{"visibility":"private"}`)
	dispatchRow(t, store, liveEvents, 9200306, changed, "VW", "", at, `{"visibility":"private"}`)
	historyPair(t, store, false, 9200307, changed, at, visibility("VY", "public"), visibility("VX", "private"))
	historyPair(t, store, true, 9200308, changed, at, visibility("VW", "public"), visibility("VZ", "private"))
	check := func(when string) {
		t.Helper()
		want("VP1", "0", when+", live private, then the same event public in the history")
		want("VP2", "1", when+", live public, then the same event private in the history")
		want("VP3", "0", when+", the same event public in the history, then live private")
		want("VP4", "1", when+", the same event private in the history, then live public")
		want("VX", "0", when+", made private by the live copy of an event")
		want("VY", "0", when+", private by its own live event, then public by the history copy of VX's event")
		want("VZ", "0", when+", made private by the live copy of an event, after its history copy")
		want("VW", "0", when+", private by its own live event, and public by the history copy of VZ's event")
	}
	check("before a merge")
	// A merge keeps one row of a key: events.project_visibility the later insert, the ranked copy the
	// greater source_rank.
	admin := store.Client(telemetrytest.Admin)
	merge := func() {
		t.Helper()
		for _, table := range []string{"project_visibility", "project_visibility_ranked"} {
			if err := admin.Exec(t.Context(), "OPTIMIZE TABLE events."+table+" FINAL"); err != nil {
				t.Fatalf("merge events.%s: %v", table, err)
			}
		}
	}
	merge()
	check("after OPTIMIZE ... FINAL")

	// A race of one key: the twin looks for a live row of source_rank 9, finds none and keeps its
	// row, as two overlapping inserts would. The merge then keeps the history row in
	// events.project_visibility, which no read can undo there.
	restoreTwin := changedFeed(t, store, "project_visibility_history_mv", "source_rank = 1 AND is_snapshot = 0", "source_rank = 9 AND is_snapshot = 0")
	historyPair(t, store, false, 9200309, changed, at, visibility("VP5", "public"), visibility("VP5", "private"))
	restoreTwin()
	merge()
	if got := store.Query(t, telemetrytest.Admin, "SELECT groupArray(visibility) FROM events.project_visibility WHERE project_key = 'VP5' AND event_id = 9200309"); got != "['public']" {
		t.Fatalf("after the merge, events.project_visibility holds %s for VP5's event 9200309, want ['public'], the history row the merge kept", got)
	}
	want("VP5", "0", "its live private copy and its later history public copy raced, and the merge kept the history row in events.project_visibility")
	restore := changedView(t, store, "public_projects", "events.project_visibility_ranked", "events.project_visibility")
	if got := shown("VP5"); got != "1" {
		t.Errorf("control: with events.public_projects reading events.project_visibility, legion_reader reads %s issues of VP5 after the merge, want 1", got)
	}
	restore()
	// A cross-key race: VY6, public at its creation and then private by its own live event, gets a
	// history copy (public) of VX6's live private event, past a twin that finds no live row, so both
	// rows stand in the ranked copy under their two keys. The read-time filter leaves VY6's history
	// row out, and VY6 stays hidden; without the filter, that later public row shows VY6.
	for i, project := range []string{"VX6", "VY6"} {
		dispatchRow(t, store, liveEvents, 9200120+i, "project.created", project, "", at, `{"visibility":"public"}`)
		withIssue(project, 9200220+i)
	}
	dispatchRow(t, store, liveEvents, 9200310, changed, "VY6", "", at, `{"visibility":"private"}`)
	restoreTwin = changedFeed(t, store, "project_visibility_history_mv", "source_rank = 1 AND is_snapshot = 0", "source_rank = 9 AND is_snapshot = 0")
	historyPair(t, store, false, 9200311, changed, at, visibility("VY6", "public"), visibility("VX6", "private"))
	restoreTwin()
	want("VY6", "0", "private by its own live event, with a raced history copy of VX6's event that says public")
	restore = changedView(t, store, "public_projects", "OR event_id NOT IN (SELECT event_id FROM events.project_visibility_ranked FINAL WHERE is_snapshot = 0 AND source_rank = 1)", "OR 1")
	if got := shown("VY6"); got != "1" {
		t.Errorf("control: with events.public_projects keeping history rows beside the live rows of their event, legion_reader reads %s issues of VY6, want 1", got)
	}
	restore()

	restore = changedFeed(t, store, "project_visibility_history_mv")
	dispatchRow(t, store, liveEvents, 9200021, "project.created", "HR", "", at, `{"visibility":"public"}`)
	withIssue("HR", 9200022)
	dispatchRow(t, store, historyEvents, 9200023, changed, "HR", "", at, `{"visibility":"private"}`)
	if got := shown("HR"); got != "1" {
		t.Errorf("control: with no history twin of events.project_visibility_mv, legion_reader reads %s issues of HR, private only in the history, want 1 (the leak the twin closes)", got)
	}
	restore()
}

// referenceSQL answers the statements of REFERENCE.md's SQL block that starts with the line first,
// as an agent copies them from the page.
func referenceSQL(t *testing.T, first string) []string {
	t.Helper()
	page, err := os.ReadFile("REFERENCE.md")
	if err != nil {
		t.Fatal(err)
	}
	text := string(page)
	start := strings.Index(text, "\n"+first+"\n")
	if start < 0 {
		t.Fatalf("REFERENCE.md holds no SQL block that starts %q", first)
	}
	block := text[start+1:]
	block = block[:strings.Index(block, "\n```")]
	statements, err := telemetry.Statements(block)
	if err != nil {
		t.Fatalf("REFERENCE.md's block that starts %q: %v", first, err)
	}
	return statements
}

// The contract's third step, as REFERENCE.md gives it: after a history load, the repair, then the
// check, which must read 0. The test plants the race the contract leaves: with the history twins and
// the superseding views dropped, one event of each narrow table is inserted live (under PRIV, a
// private project) and then in the history (under PUB, public), so both rows stand under different
// keys, and PUB shows an issue built from PRIV's event to legion_reader; and one issue event whose
// live copy names no issue, which events.issue_facts does not take, has its history copy under PUB.
// The check (the page's own statement) then counts each such history row: it can fail. With the
// views back, as a store holds them, the page's repair statements bring each count to 0, the live
// rows stand, and legion_reader reads no issue of PUB. A pair of one key (HX-1) and an event only in
// the history (HX-2) count for nothing.
func TestTheHistoryCheckFindsACrossKeyPairUntilTheRepair(t *testing.T) {
	store := migratedStore(t)
	repair := referenceSQL(t, "-- (a)")
	check := referenceSQL(t, "SELECT 'issue_facts' AS target, count() AS pairs FROM events.issue_facts FINAL")
	if len(check) != 1 {
		t.Fatalf("REFERENCE.md's check is %d statements, want 1", len(check))
	}
	pairs := func() string {
		t.Helper()
		return timelineRows(t, store, "SELECT target, pairs FROM ("+check[0]+") ORDER BY target")
	}
	const filed, defaulted = "2026-12-15 09:00:00", "2026-12-15 08:00:00"
	const credited, defaultChange = "issue.pull_request_attribution_changed", "settings.project_default_assignee.updated"
	dispatchRow(t, store, liveEvents, 9300900, "project.created", "PUB", "", filed, `{"visibility":"public"}`)
	dispatchRow(t, store, liveEvents, 9300901, "project.created", "PRIV", "", filed, `{"visibility":"private"}`)
	historyPair(t, store, true, 9300001, "issue.created", filed,
		historyCopy{"HX", "HX-1", wholeIssue("HX-1", "HX-1 history")}, historyCopy{"HX", "HX-1", wholeIssue("HX-1", "HX-1 live")})
	dispatchRow(t, store, historyEvents, 9300002, "issue.created", "HX", "HX-2", filed, wholeIssue("HX-2", "HX-2 history"))
	const none = "issue_facts\t0\nproject_default_assignees\t0\npull_request_credit_events\t0"
	if got := pairs(); got != none {
		t.Fatalf("before any race, the check reads %q, want %q", got, none)
	}

	var restores []func()
	for _, view := range []string{"issue_facts_history_mv", "pull_request_credit_events_history_mv", "project_default_assignees_history_mv",
		"issue_facts_superseded_mv", "pull_request_credit_events_superseded_mv", "project_default_assignees_superseded_mv"} {
		restores = append(restores, changedFeed(t, store, view))
	}
	// The live copies first, then their history copies under other keys: each insert-time check
	// missed the other, as two overlapping inserts would.
	historyPair(t, store, false, 9300011, "issue.created", filed,
		historyCopy{"PUB", "PUB-11", wholeIssue("PUB-11", "PUB-11 history")}, historyCopy{"PRIV", "PRIV-11", wholeIssue("PRIV-11", "PRIV-11 live")})
	historyPair(t, store, false, 9300012, credited, filed,
		historyCopy{"PUB", "PUB-11", `{"repo":"acme/history","number":12,"to":"PUB-11"}`},
		historyCopy{"PRIV", "PRIV-11", `{"repo":"acme/history","number":12,"to":"PRIV-11"}`})
	historyPair(t, store, false, 9300013, defaultChange, defaulted,
		historyCopy{"PUB", "", `{"assignee":"history@example.com"}`}, historyCopy{"PRIV", "", `{"assignee":"live@example.com"}`})
	historyPair(t, store, false, 9300014, "issue.created", filed,
		historyCopy{"PUB", "PUB-14", wholeIssue("PUB-14", "PUB-14 history")}, historyCopy{"PRIV", "", wholeIssue("PRIV-14", "PRIV-14 live")})
	// The history copies arrived through no twin, so they are written as a twin would write them.
	admin := store.Client(telemetrytest.Admin)
	for _, statement := range []string{
		"INSERT INTO events.issue_facts (event_id, type, project, issue_key, actor_kind, actor_id, issued_at, payload, written_at, source_rank) " +
			"SELECT event_id, type, project, issue_key, actor_kind, actor_id, issued_at, payload, written_at, 0 FROM events.dispatch_events_history WHERE event_id IN (9300011, 9300014)",
		"INSERT INTO events.pull_request_credit_events (project, event_id, issued_at, payload, written_at, source_rank) " +
			"SELECT project, event_id, issued_at, payload, written_at, 0 FROM events.dispatch_events_history WHERE event_id = 9300012",
		"INSERT INTO events.project_default_assignees (project, event_id, issued_at, payload, written_at, source_rank) " +
			"SELECT project, event_id, issued_at, payload, written_at, 0 FROM events.dispatch_events_history WHERE event_id = 9300013",
	} {
		if err := admin.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	const planted = "issue_facts\t2\nproject_default_assignees\t1\npull_request_credit_events\t1"
	if got := pairs(); got != planted {
		t.Errorf("control: with a cross-key pair planted in each table and a history row whose live copy names no issue, the check reads %q, want %q", got, planted)
	}
	if got := store.Query(t, telemetrytest.Reader, "SELECT count() FROM events.issue_lives_public WHERE project = 'PUB'"); got != "2" {
		t.Errorf("control: legion_reader reads %s issues of PUB before the repair, want 2, the history copies of PRIV's events the repair removes", got)
	}
	for _, restore := range restores {
		restore()
	}

	for _, statement := range repair {
		if err := admin.Exec(t.Context(), statement); err != nil {
			t.Fatalf("REFERENCE.md's repair statement %q: %v", statement, err)
		}
	}
	if got := pairs(); got != none {
		t.Errorf("after REFERENCE.md's repair, the check reads %q, want %q", got, none)
	}
	if got := store.Query(t, telemetrytest.Reader, "SELECT count() FROM events.issue_lives_public WHERE project = 'PUB'"); got != "0" {
		t.Errorf("after the repair, legion_reader reads %s issues of PUB, want 0", got)
	}
	const lives = "SELECT issue_key, title FROM events.issue_lives WHERE project IN ('HX', 'PUB', 'PRIV') ORDER BY issue_key"
	if got, want := timelineRows(t, store, lives), "HX-1\tHX-1 live\nHX-2\tHX-2 history\nPRIV-11\tPRIV-11 live"; got != want {
		t.Errorf("after the repair, events.issue_lives gives %q, want %q", got, want)
	}
	const credit = "SELECT project, issue_key FROM events.pull_request_credits WHERE repo = 'acme/history' AND number = 12"
	if got, want := timelineRows(t, store, credit), "PRIV\tPRIV-11"; got != want {
		t.Errorf("after the repair, events.pull_request_credits of pull request 12 gives %q, want %q", got, want)
	}
}

// timelineVersion is the timeline migration's version: the store of the release before it holds
// every older migration.
const timelineVersion = 20261222030000

// The timeline migration keeps each project's stored visibility until Dispatch's next boot snapshot,
// which may be late, or never come while a later statement of the migration fails: events.public_projects
// reads the ranked copy, which the migration fills from events.project_visibility as it stands. A store
// at the release before the migration holds two projects' boot snapshot rows and no stream row of
// them: VP, made public by event 10 before the store existed and private since by a write that
// appends no event, and PB, public at event 20. After the migration, with no new snapshot, the
// history load's copy of VP's event 10 says public; VP stays hidden from legion_reader, and PB stays
// shown. The control drops the copied snapshot rows from the ranked copy, the state a migration that
// copies none would leave: VP then shows, from the history row alone, and PB drops out.
func TestTheMigrationKeepsTheStoredVisibilityUntilTheNextSnapshot(t *testing.T) {
	store := telemetrytest.Start(t, telemetrytest.EnvOptions())
	if _, err := telemetry.MigrateBefore(t.Context(), store.Client(telemetrytest.Schema), timelineVersion); err != nil {
		t.Fatalf("apply the migrations before %d: %v", timelineVersion, err)
	}
	admin := store.Client(telemetrytest.Admin)
	if err := admin.Exec(t.Context(), "INSERT INTO events.project_visibility (project_key, visibility, event_id, is_snapshot, repositories) VALUES "+
		"('VP', 'private', 10, 1, []), ('PB', 'public', 20, 1, [])"); err != nil {
		t.Fatalf("store the earlier release's snapshot rows: %v", err)
	}
	if _, err := telemetry.MigrateBefore(t.Context(), store.Client(telemetrytest.Schema), treeFactsVersion); err != nil {
		t.Fatalf("apply the migrations before %d: %v", treeFactsVersion, err)
	}
	store.GrantReaders(t)
	const copied = "SELECT groupArray((project_key, visibility, event_id, is_snapshot, source_rank)) FROM " +
		"(SELECT * FROM events.project_visibility_ranked FINAL WHERE project_key IN ('VP', 'PB') ORDER BY project_key)"
	if got, want := store.Query(t, telemetrytest.Admin, copied), "[('PB','public',20,1,1),('VP','private',10,1,1)]"; got != want {
		t.Fatalf("after the migration, events.project_visibility_ranked holds %s of VP and PB, want %s, the rows stored before it", got, want)
	}
	const at = "2026-12-15 09:00:00"
	dispatchRow(t, store, historyEvents, 10, "project.created", "VP", "", at, `{"visibility":"public"}`)
	dispatchRow(t, store, liveEvents, 9400001, "issue.created", "VP", "VP-1", at, wholeIssue("VP-1", "VP-1 title"))
	dispatchRow(t, store, liveEvents, 9400002, "issue.created", "PB", "PB-1", at, wholeIssue("PB-1", "PB-1 title"))
	shown := func(project string) string {
		t.Helper()
		return store.Query(t, telemetrytest.Reader, "SELECT count() FROM events.issue_lives_public WHERE project = '"+project+"'")
	}
	if got := shown("VP"); got != "0" {
		t.Errorf("legion_reader reads %s issues of VP, private by its stored snapshot, after a history copy of its event 10 says public; want 0", got)
	}
	if got := shown("PB"); got != "1" {
		t.Errorf("legion_reader reads %s issues of PB, public by its stored snapshot, before Dispatch's next snapshot; want 1", got)
	}

	if err := admin.Exec(t.Context(), "ALTER TABLE events.project_visibility_ranked DELETE WHERE project_key IN ('VP', 'PB') AND is_snapshot = 1 SETTINGS mutations_sync = 2"); err != nil {
		t.Fatalf("control: drop the copied snapshot rows: %v", err)
	}
	if got := shown("VP"); got != "1" {
		t.Errorf("control: with no stored row copied into events.project_visibility_ranked, legion_reader reads %s issues of VP, want 1 (the leak the copy closes)", got)
	}
	if got := shown("PB"); got != "0" {
		t.Errorf("control: with no stored row copied, legion_reader reads %s issues of PB, want 0", got)
	}
	t.Run("TreeFacts", func(t *testing.T) { checkTreeFacts(t, store) })
}
