package telemetry_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// result adds a result recorded on issue by worker (a person where worker is empty) against check
// of checkIssue at commit, with role, the role Dispatch stored for the recording session, as
// Dispatch appends it: result.recorded on the check's issue, its payload naming the issue it was
// recorded on (model.CheckResultEventPayload). It answers the result's id.
func (f *timelineFixture) result(issue, checkIssue, when, worker, role, check, commit, verdict string) string {
	f.t.Helper()
	id := uuid.NewString()
	actor := person
	if worker != "" {
		actor = session(worker)
	}
	f.dispatch(checkIssue, "result.recorded", when, actor, f.payload(model.CheckResultEventPayload{ResultID: id, Issue: issue,
		CheckIssue: checkIssue, CheckArtifactID: uuid.NewString(), CheckBlockID: check, CheckVersion: 1, When: "before_merge",
		Verdict: verdict, Role: role, CommitSHA: commit}))
	return id
}

// retraction adds result.retracted of the result id, recorded on issue against check of checkIssue.
func (f *timelineFixture) retraction(issue, checkIssue, when, worker, id, check, commit string) {
	f.t.Helper()
	f.dispatch(checkIssue, "result.retracted", when, session(worker), f.payload(model.CheckResultRetractedEventPayload{ResultID: id,
		Issue: issue, CheckIssue: checkIssue, CheckBlockID: check, CommitSHA: commit, Reason: "The run read the wrong commit."}))
}

// payload is value as the JSON object Dispatch writes of it.
func (f *timelineFixture) payload(value any) map[string]any {
	f.t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		f.t.Fatal(err)
	}
	var payload map[string]any
	if err := json.Unmarshal(data, &payload); err != nil {
		f.t.Fatal(err)
	}
	return payload
}

//nolint:paralleltest // migratedStore leases one shared event store and refuses concurrent tests.
func TestACheckResultIsItsRecordingIssuesOwn(t *testing.T) {
	timelineRefreshRetryProof(t, true)
}

//nolint:paralleltest // migratedStore leases one shared event store and refuses concurrent tests.
func TestAResultRecordedOnAPrivateIssueReachesNoPublicView(t *testing.T) {
	timelineRefreshRetryProof(t, false)
}

//nolint:paralleltest // migratedStore leases one shared event store and refuses concurrent tests.
func TestAVisitLinksTheNextComparableCheck(t *testing.T) {
	store, before := stoppedTimelineCheckStore(t)
	visitLinksTheNextComparableCheck(t, store)
	checkTimelineRefreshCompletions(t, store, before, 1)
}

//nolint:paralleltest // migratedStore leases one shared event store and refuses concurrent tests.
func TestCheckResultsKeepTheRowIssueFactsKeeps(t *testing.T) {
	store, before := stoppedTimelineCheckStore(t)
	checkResultsKeepTheRowIssueFactsKeeps(t, store)
	checkTimelineRefreshCompletions(t, store, before, 0)
}

type timelineCheckRefreshEvent struct {
	queryID, kind, exceptionCode, exception string
}

func stoppedTimelineCheckStore(t *testing.T) (*telemetrytest.Store, []timelineCheckRefreshEvent) {
	t.Helper()
	store := migratedStore(t)
	holdTimelineRefreshes(t, store)
	admin := store.Client(telemetrytest.Admin)
	started := time.Now()
	for _, command := range []string{"STOP", "WAIT"} {
		for _, view := range []string{timelineRefresh, timelineReconcile, ciRefresh, ciDue} {
			statement := "SYSTEM " + command + " VIEW events." + view
			if err := admin.Exec(t.Context(), statement); err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
		}
	}
	t.Logf("the held timeline views stopped and drained in %s", time.Since(started))
	requireTimelineCheckViewsStopped(t, store)
	return store, timelineCheckRefreshEvents(t, store)
}

func requireTimelineCheckViewsStopped(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	got := store.Query(t, telemetrytest.Admin, "SELECT view, status FROM system.view_refreshes WHERE database = 'events' "+
		"AND view IN ('"+timelineRefresh+"', '"+timelineReconcile+"', '"+ciRefresh+"', '"+ciDue+"') ORDER BY view")
	const want = "issue_ci_rows_refresh\tDisabled\nissue_timeline_rows_refresh\tDisabled\n" +
		"timeline_changes_ci_due\tDisabled\ntimeline_changes_reconcile\tDisabled"
	t.Logf("the held timeline refresh inventory:\n%s", got)
	if got != want {
		t.Fatalf("the held timeline refresh inventory:\n got %s\nwant %s", got, want)
	}
}

func refreshCheckTimeline(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	admin := store.Client(telemetrytest.Admin)
	for _, command := range []string{"REFRESH", "START", "WAIT"} {
		statement := "SYSTEM " + command + " VIEW events." + timelineRefresh
		if err := admin.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if failed := store.Query(t, telemetrytest.Admin, "SELECT exception FROM system.view_refreshes WHERE database = 'events' AND view = '"+timelineRefresh+"'"); failed != "" {
		t.Fatalf("events.%s's refresh failed: %s", timelineRefresh, failed)
	}
	for _, command := range []string{"STOP", "WAIT"} {
		statement := "SYSTEM " + command + " VIEW events." + timelineRefresh
		if err := admin.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	requireTimelineCheckViewsStopped(t, store)
}

func timelineCheckRefreshEvents(t *testing.T, store *telemetrytest.Store) []timelineCheckRefreshEvent {
	t.Helper()
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "SYSTEM FLUSH LOGS"); err != nil {
		t.Fatalf("flush timeline refresh events: %v", err)
	}
	rows := store.Query(t, telemetrytest.Admin, "SELECT DISTINCT query_id, type, exception_code, exception FROM system.query_log "+
		"WHERE startsWith(log_comment, 'refresh of events."+timelineRefresh+"') "+
		"AND ((type = 'QueryFinish' AND exception_code = 0 AND query_kind = 'Insert' "+
		"AND has(tables, 'events."+timelineRefresh+"')) "+
		"OR type IN ('ExceptionBeforeStart', 'ExceptionWhileProcessing')) ORDER BY query_id, type, exception_code, exception")
	var events []timelineCheckRefreshEvent
	for line := range strings.Lines(rows) {
		fields := strings.SplitN(strings.TrimSuffix(line, "\n"), "\t", 4)
		if len(fields) != 4 || fields[0] == "" {
			t.Fatalf("invalid timeline refresh event: %q", line)
		}
		events = append(events, timelineCheckRefreshEvent{queryID: fields[0], kind: fields[1], exceptionCode: fields[2], exception: fields[3]})
	}
	return events
}

func checkTimelineRefreshCompletions(t *testing.T, store *telemetrytest.Store, before []timelineCheckRefreshEvent, want int) {
	t.Helper()
	baseline := make(map[[2]string]struct{}, len(before))
	for _, event := range before {
		baseline[[2]string{event.queryID, event.kind}] = struct{}{}
	}
	var completed []string
	for _, event := range timelineCheckRefreshEvents(t, store) {
		if _, existed := baseline[[2]string{event.queryID, event.kind}]; existed {
			continue
		}
		if event.kind != "QueryFinish" {
			t.Errorf("timeline refresh failed after the Disabled barrier: %s, query ID %s, exception code %s: %s",
				event.kind, event.queryID, event.exceptionCode, event.exception)
			continue
		}
		completed = append(completed, event.queryID)
	}
	t.Logf("timeline refresh completions after the Disabled barrier: %d, query IDs %v; baseline refresh events %v", len(completed), completed, before)
	if len(completed) != want {
		t.Errorf("timeline refresh completions after the Disabled barrier: got %d, want %d", len(completed), want)
	}
}

func timelineRefreshRetryProof(t *testing.T, beforeStart bool) {
	t.Helper()
	store, _ := stoppedTimelineCheckStore(t)
	admin := store.Client(telemetrytest.Admin)
	exec := func(statement string) {
		t.Helper()
		if err := admin.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	exec("DROP VIEW events." + timelineRefresh + " SYNC")
	exec("CREATE TABLE events.timeline_retry_guard (fail UInt8) ENGINE = Memory")
	exec("CREATE TABLE events.timeline_retry_output (n UInt8) ENGINE = Memory")
	exec("INSERT INTO events.timeline_retry_guard VALUES (0)")
	query := "SELECT toUInt8(throwIf(fail != 0, 'timeline retry processing proof')) AS n FROM events.timeline_retry_guard"
	wantType := "ExceptionWhileProcessing"
	if beforeStart {
		query = "SELECT fail AS n FROM events.timeline_retry_guard"
		wantType = "ExceptionBeforeStart"
	}
	exec("CREATE MATERIALIZED VIEW events." + timelineRefresh + " REFRESH EVERY 1 YEAR APPEND TO events.timeline_retry_output EMPTY DEFINER = CURRENT_USER SQL SECURITY DEFINER AS " + query)
	exec("SYSTEM STOP VIEW events." + timelineRefresh)
	exec("SYSTEM WAIT VIEW events." + timelineRefresh)
	requireTimelineCheckViewsStopped(t, store)
	baseline := timelineCheckRefreshEvents(t, store)
	baselineIDs := make(map[string]bool, len(baseline))
	for _, event := range baseline {
		baselineIDs[event.queryID] = true
	}
	if beforeStart {
		exec("DROP TABLE events.timeline_retry_guard SYNC")
	} else {
		exec("TRUNCATE TABLE events.timeline_retry_guard SYNC")
		exec("INSERT INTO events.timeline_retry_guard VALUES (1)")
	}
	exec("SYSTEM TEST VIEW events." + timelineRefresh + " SET FAKE TIME '2050-01-01 00:00:00'")
	exec("SYSTEM START VIEW events." + timelineRefresh)
	failed := testwait.Until(t, "the scheduled refresh to record its real failure", func() ([]timelineCheckRefreshEvent, bool) {
		events := timelineCheckRefreshEvents(t, store)
		for _, event := range events {
			if !baselineIDs[event.queryID] && event.kind == wantType {
				return events, true
			}
		}
		return events, false
	})
	t.Logf("NATIVE_FAILURE want=%s events=%v", wantType, failed)
	failedState := testwait.Until(t, "the failed attempt to be reconciled into the view state", func() (string, bool) {
		answer := store.Query(t, telemetrytest.Admin, "SELECT status, exception, retry FROM system.view_refreshes WHERE database = 'events' AND view = '"+timelineRefresh+"'")
		parts := strings.Split(answer, "\t")
		return answer, len(parts) == 3 && parts[0] == "Scheduled" && parts[1] != "" && parts[2] == "1"
	})
	t.Logf("NATIVE_FAILED_STATE %s", failedState)
	if beforeStart {
		exec("CREATE TABLE events.timeline_retry_guard (fail UInt8) ENGINE = Memory")
	} else {
		exec("TRUNCATE TABLE events.timeline_retry_guard SYNC")
	}
	exec("INSERT INTO events.timeline_retry_guard VALUES (0)")
	exec("SYSTEM TEST VIEW events." + timelineRefresh + " SET FAKE TIME '2050-01-01 00:00:01'")
	recovered := testwait.Until(t, "the automatic retry to succeed and clear its error", func() (string, bool) {
		answer := store.Query(t, telemetrytest.Admin, "SELECT status, exception, retry, toUInt64(last_success_time) FROM system.view_refreshes WHERE database = 'events' AND view = '"+timelineRefresh+"'")
		rows := store.Query(t, telemetrytest.Admin, "SELECT count() FROM events.timeline_retry_output")
		parts := strings.Split(answer, "\t")
		return answer + " output=" + rows, len(parts) == 4 && parts[1] == "" && parts[2] == "0" && parts[3] != "0" && parts[3] != "\\N" && rows == "1"
	})
	t.Logf("NATIVE_RECOVERED automatic retry; zero manual REFRESH requests; fixed per-view clock advanced one second: %s", recovered)
	exec("SYSTEM WAIT VIEW events." + timelineRefresh)
	exec("SYSTEM STOP VIEW events." + timelineRefresh)
	exec("SYSTEM WAIT VIEW events." + timelineRefresh)
	requireTimelineCheckViewsStopped(t, store)
	exec("SYSTEM FLUSH LOGS")
	terminal, err := admin.Query(t.Context(), "SELECT query_id, type, exception_code, exception, query_kind, tables, log_comment FROM system.query_log WHERE startsWith(log_comment, 'refresh of events."+timelineRefresh+"') AND type IN ('QueryFinish', 'ExceptionBeforeStart', 'ExceptionWhileProcessing') ORDER BY event_time_microseconds, query_id FORMAT JSONEachRow")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("NATIVE_TERMINAL %s", terminal)
	t.Logf("NATIVE_REJECTION next; expected successful completion count 1 with retained %s", wantType)
	checkTimelineRefreshCompletions(t, store, baseline, 1)
}

func TestEveryCheckRunHasItsStageRecord(t *testing.T) {
	store := migratedStore(t)
	holdTimelineRefreshes(t, store)
	everyCheckRunHasItsStageRecord(t, store)
}

func TestCheckRunsKeepTheirStageRecordsThroughTheOneTimeFill(t *testing.T) {
	store := migratedStore(t)
	holdTimelineRefreshes(t, store)
	checkRunsKeepTheirStageRecordsThroughTheOneTimeFill(t, store)
}

func TestAPrivateChecksResultReachesNoPublicVisit(t *testing.T) {
	store := migratedStore(t)
	holdTimelineRefreshes(t, store)
	privateChecksResultReachesNoPublicVisit(t, store)
}

// Every check run has its stage record (INFRA-979 plan row 73; gap 7 of INFRA-9398's telemetry
// gaps, where a merger's session ran checks with no tester visit): a result recorded against a
// check joins the stage visit it was recorded in, and a result recorded in no visit is a visit of
// its own. TL-31's tester step holds its tester's result and hand-off, and the merger's step its
// merger's two results, one of them retracted; the merger's later results at two revisions, after
// its step ended, are two check runs of the merger (one per revision), and a session that holds no
// role records one more, a check run of stage `check`. A person's result is a check run of no
// session. A reviewer's hand-off with no visit is a visit of its own, as before. TL-32 is a child
// whose tester runs its parent TL-33's check: Dispatch appends the result on TL-33, and it joins
// the tester's visit on TL-32, where it was recorded, and makes no visit on TL-33; a person's
// result after that visit is a check run, and TL-32's later return marks the tester's visit, not
// the check run. Every result and every hand-off is in exactly one visit. The one-time fill
// REFERENCE.md gives refills events.check_results, and the stored rows carry the checks and
// hand-offs as the live view gives them. The controls: the view with no result (as #11906's view,
// which reads none: the check runs do not appear), one whose results join no visit, one whose
// returns may mark a check run, and the results keyed by the check's issue, which moves TL-32's
// tester's result to TL-33.
func checkRunsFixture(t *testing.T, store *telemetrytest.Store) (visits func() string, wantVisits string) {
	f := newTimelineFixture(t)
	d := func(hm string) string { return "2026-12-20T" + hm + ":00Z" }
	const a, b, c = "aaaaaaaa", "bbbbbbbb", "cccccccc"
	for _, key := range []string{"TL-31", "TL-32", "TL-33"} {
		f.issue(key, "issue.created", d("09:00"), d("09:00"), "todo", []string{"type:spec-change"}, []string{}, "ann@example.com")
	}
	f.record("TL-31", d("10:30"), map[string]any{"id": "step-31t", "kind": "step", "role": "tester", "started_at": d("10:00"),
		"ended_at": d("10:30"), "result": "passed", "session": "ses_t31", "attempt": 1})
	f.record("TL-31", d("11:30"), map[string]any{"id": "step-31m", "kind": "merge", "role": "merger", "started_at": d("11:00"),
		"ended_at": d("11:30"), "result": "passed", "session": "ses_m31", "attempt": 4})
	f.result("TL-31", "TL-31", d("10:10"), "ses_t31", "tester", "unit", a, "pass")
	f.result("TL-31", "TL-31", d("11:05"), "ses_m31", "merger", "unit", b, "pass")
	retracted := f.result("TL-31", "TL-31", d("11:10"), "ses_m31", "merger", "live", b, "fail")
	f.retraction("TL-31", "TL-31", d("11:20"), "ses_m31", retracted, "live", b)
	f.result("TL-31", "TL-31", d("12:00"), "ses_m31", "merger", "unit", b, "pass")
	f.result("TL-31", "TL-31", d("12:05"), "ses_m31", "merger", "live", b, "pass")
	f.result("TL-31", "TL-31", d("12:10"), "ses_m31", "merger", "unit", c, "fail")
	f.result("TL-31", "TL-31", d("12:20"), "ses_x31", "", "unit", c, "pass")
	f.result("TL-31", "TL-31", d("12:30"), "", "", "live", c, "pass")
	f.handoff("TL-31", d("10:30"), "ses_t31", "test")
	f.handoff("TL-31", d("13:00"), "ses_r31", "review")
	f.comment("TL-32", d("09:05"), session("ses_t32"), "Testing notes.")
	f.result("TL-32", "TL-33", d("09:20"), "ses_t32", "tester", "parent", a, "pass")
	f.handoff("TL-32", d("09:30"), "ses_t32", "test")
	f.result("TL-32", "TL-32", d("09:40"), "", "", "unit", a, "pass")
	f.comment("TL-32", d("09:45"), person, "Return 1: tests\n\nRecord: none\n\nThe parent's check passed on the wrong head.")
	f.send(store)
	refreshTimeline(t, store)

	const checksQuery = "SELECT issue_key, stage, visit, vid LIKE 'check/%', formatDateTime(started_at, '%H:%i'), start_record, " +
		"formatDateTime(ended_at, '%H:%i'), end_record, session, step_id, attempt, length(handoff_ids), " +
		"arrayMap(x -> (formatDateTime(x.at, '%H:%i'), x.stage, x.session, x.check_issue, x.check, x.commit, x.verdict, x.retracted), checks) " +
		"FROM events.stage_visits WHERE project = 'TL' AND issue_key = '%s' ORDER BY stage, vid LIKE 'check/%', visit"
	visits = func() string {
		t.Helper()
		var rows []string
		for _, key := range []string{"TL-31", "TL-32", "TL-33"} {
			if got := timelineRows(t, store, on(checksQuery, key)); got != "" {
				rows = append(rows, got)
			}
		}
		return strings.Join(rows, "\n")
	}
	wantVisits = strings.Join([]string{
		"TL-31\tcheck\t1\t1\t\\N\tmissing\t12:20\tcheck\tses_x31\t\t\\N\t0\t[('12:20','','ses_x31','TL-31','unit','cccccccc','pass',false)]",
		"TL-31\tcheck\t2\t1\t\\N\tmissing\t12:30\tcheck\t\t\t\\N\t0\t[('12:30','','','TL-31','live','cccccccc','pass',false)]",
		"TL-31\tmerger\t1\t0\t11:00\tstep\t11:30\tstep\tses_m31\tstep-31m\t4\t0\t" +
			"[('11:05','merger','ses_m31','TL-31','unit','bbbbbbbb','pass',false),('11:10','merger','ses_m31','TL-31','live','bbbbbbbb','fail',true)]",
		"TL-31\tmerger\t1\t1\t\\N\tmissing\t12:05\tcheck\tses_m31\t\t\\N\t0\t" +
			"[('12:00','merger','ses_m31','TL-31','unit','bbbbbbbb','pass',false),('12:05','merger','ses_m31','TL-31','live','bbbbbbbb','pass',false)]",
		"TL-31\tmerger\t2\t1\t\\N\tmissing\t12:10\tcheck\tses_m31\t\t\\N\t0\t[('12:10','merger','ses_m31','TL-31','unit','cccccccc','fail',false)]",
		"TL-31\treviewer\t1\t0\t\\N\tmissing\t13:00\thandoff\tses_r31\t\t\\N\t1\t[]",
		"TL-31\ttester\t1\t0\t10:00\tstep\t10:30\tstep\tses_t31\tstep-31t\t1\t1\t[('10:10','tester','ses_t31','TL-31','unit','aaaaaaaa','pass',false)]",
		"TL-32\tcheck\t1\t1\t\\N\tmissing\t09:40\tcheck\t\t\t\\N\t0\t[('09:40','','','TL-32','unit','aaaaaaaa','pass',false)]",
		"TL-32\ttester\t1\t0\t09:05\tfirst_record\t09:30\thandoff\tses_t32\t\t\\N\t1\t[('09:20','tester','ses_t32','TL-33','parent','aaaaaaaa','pass',false)]",
	}, "\n")
	return visits, wantVisits
}

func everyCheckRunHasItsStageRecord(t *testing.T, store *telemetrytest.Store) {
	visits, wantVisits := checkRunsFixture(t, store)
	if got := visits(); got != wantVisits {
		t.Errorf("events.stage_visits of TL-31 to TL-33:\n got %s\nwant %s", got, wantVisits)
	}
	// TL-32's return marks the tester's visit, the newest ended before it but the check run, which no
	// return marks.
	const returnsQuery = "SELECT stage, return_row, return_number FROM events.stage_visits WHERE project = 'TL' AND issue_key = 'TL-32' AND return_row != ''"
	if got, want := timelineRows(t, store, returnsQuery), "tester\ttests\t1"; got != want {
		t.Errorf("TL-32's return (stage, row, number): got %q, want %q", got, want)
	}
	restore := changedView(t, store, "stage_visits", "if(startsWith(y.vid, 'check/'), no_time, ifNull(y.ended_at, no_time))", "ifNull(y.ended_at, no_time)")
	if got := timelineRows(t, store, returnsQuery); got != "check\ttests\t1" {
		t.Errorf("control: events.stage_visits whose returns may mark a check run gives TL-32's return %q, want the check run's", got)
	}
	restore()
	// Every result recorded on an issue is in exactly one of its visits, and so is every hand-off.
	const coverageQuery = "SELECT count(), uniqExact(r.result_id), countIf(v.n = 1) FROM (SELECT issue_key, result_id FROM events.check_results FINAL " +
		"WHERE project = 'TL' AND type = 'result.recorded') AS r LEFT JOIN (SELECT issue_key, c.id AS result_id, count() AS n FROM events.stage_visits " +
		"ARRAY JOIN checks AS c WHERE project = 'TL' AND issue_key IN ('TL-31', 'TL-32', 'TL-33') GROUP BY issue_key, result_id) AS v " +
		"ON v.issue_key = r.issue_key AND v.result_id = r.result_id"
	if got, want := store.Query(t, telemetrytest.Admin, coverageQuery), "10\t10\t10"; got != want {
		t.Errorf("results recorded, distinct, in exactly one visit: got %q, want %q", got, want)
	}
	const handoffsQuery = "SELECT count(), countIf(v.n = 1) FROM (SELECT issue_key, record_id FROM events.issue_facts FINAL " +
		"WHERE project = 'TL' AND type = 'handoff.recorded') AS h LEFT JOIN (SELECT issue_key, id AS record_id, count() AS n FROM events.stage_visits " +
		"ARRAY JOIN handoff_ids AS id WHERE project = 'TL' AND issue_key IN ('TL-31', 'TL-32', 'TL-33') GROUP BY issue_key, record_id) AS v " +
		"ON v.issue_key = h.issue_key AND v.record_id = h.record_id"
	if got, want := store.Query(t, telemetrytest.Admin, handoffsQuery), "3\t3"; got != want {
		t.Errorf("hand-offs, in exactly one visit: got %q, want %q", got, want)
	}
	for _, control := range []struct {
		what         string
		replacements []string
	}{
		{"reads no result", []string{"type = 'result.recorded') AS recorded", "type = 'result.recorded' AND 0) AS recorded"}},
		{"joins no result to a visit", []string{"arrayMap(c -> arrayLastIndex(x -> x.started_at IS NOT NULL", "arrayMap(c -> 0 * arrayLastIndex(x -> x.started_at IS NOT NULL"}},
	} {
		restore := changedView(t, store, "stage_visits", control.replacements...)
		if got := visits(); got == wantVisits {
			t.Errorf("control: events.stage_visits that %s still gives the visits of TL-31 to TL-33", control.what)
		}
		restore()
	}
	// The control of the view that reads no result is the view before this change: it gives no
	// check run, the visit of TL-31's roleless session above among them.
	restore = changedView(t, store, "stage_visits", "type = 'result.recorded') AS recorded", "type = 'result.recorded' AND 0) AS recorded")
	if got := timelineRows(t, store, "SELECT count() FROM events.stage_visits WHERE project = 'TL' AND issue_key = 'TL-31' AND session = 'ses_x31'"); got != "0" {
		t.Errorf("control: events.stage_visits with no result gives %s visits of the roleless session, want 0", got)
	}
	restore()
}

func checkRunsKeepTheirStageRecordsThroughTheOneTimeFill(t *testing.T, store *telemetrytest.Store) {
	visits, wantVisits := checkRunsFixture(t, store)
	refill := func() {
		t.Helper()
		refillCheckResults(t, store)
	}
	// Keyed by the check's issue, the child's result is TL-33's, a check run there, and TL-32's
	// visit holds none.
	restoreFeed := changedFeed(t, store, "check_results_mv", "if(f.result_issue = '', f.issue_key, f.result_issue) AS issue_key", "f.issue_key AS issue_key")
	refill()
	if got := visits(); got == wantVisits || !strings.Contains(got, "TL-33\ttester\t1\t1") {
		t.Errorf("control: results keyed by the check's issue still give the visits of TL-31 to TL-33, or no check run on TL-33:\n%s", got)
	}
	restoreFeed()
	refill()
	if got := visits(); got != wantVisits {
		t.Errorf("events.stage_visits of TL-31 to TL-33 after the one-time fill:\n got %s\nwant %s", got, wantVisits)
	}

	refreshUntilStored(t, store)
	const storedQuery = "SELECT issue_key, v.stage, v.visit, v.handoff_ids, v.checks FROM events.issue_timeline_rows FINAL ARRAY JOIN visits AS v " +
		"WHERE project = 'TL' ORDER BY issue_key, v.stage, v.vid"
	const liveQuery = "SELECT issue_key, stage, visit, handoff_ids, checks FROM events.stage_visits WHERE project = 'TL' ORDER BY issue_key, stage, vid"
	if stored, live := store.Query(t, telemetrytest.Admin, storedQuery), store.Query(t, telemetrytest.Admin, liveQuery); stored != live {
		t.Errorf("the stored visits' checks differ from the live view's:\nstored %s\n  live %s", stored, live)
	}

	// REFERENCE.md's read of a day's hand-offs and check results, as Dispatch's login reads it: every
	// one has its stage record; two hand-offs and six results are visits of their own.
	day := referenceSQL(t, "-- Each hand-off and check result of a day, with the stage record it has.")
	if len(day) != 1 {
		t.Fatalf("REFERENCE.md's read of a day is %d statements, want 1", len(day))
	}
	query := strings.NewReplacer("'ACME'", "'TL'", "2026-12-21 00:00:00", "2026-12-20 00:00:00", "2026-12-22 00:00:00", "2026-12-21 00:00:00").Replace(day[0])
	if got, want := timelineRows(t, store, query), "check result\t10\t10\t6\nhand-off\t3\t3\t2"; got != want {
		t.Errorf("TL's hand-offs and check results of 2026-12-20 (recorded, with a stage record, a visit of their own): got %q, want %q", got, want)
	}
}

// refillCheckResults runs the one-time fill REFERENCE.md gives (its statements as an agent copies
// them) over an emptied events.check_results, as the admin login: the store's result events reach
// it again through events.issue_facts.
func refillCheckResults(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	statements := append([]string{"TRUNCATE TABLE events.check_results"},
		referenceSQL(t, "-- The result events stored before 20261222150341_check_attempts.")...)
	for _, statement := range statements {
		if err := store.Client(telemetrytest.Admin).Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
}

// dispatchIn adds Dispatch's event kind of issue in project, as dispatch does in the fixture's.
func (f *timelineFixture) dispatchIn(project, issue, kind, when string, actor model.Actor, payload map[string]any) {
	f.t.Helper()
	f.event++
	data, err := json.Marshal(model.Event{ID: f.event, Project: project, IssueKey: &issue, Type: kind, Actor: actor, CreatedAt: f.at(when), Payload: payload})
	if err != nil {
		f.t.Fatal(err)
	}
	f.publish = append(f.publish, telemetrytest.Publish{Route: "dispatch-outbox", Event: data})
}

// A check result is a record of the issue it was recorded on, in that issue's own project, never
// of its check's: a tester of private PRIV-3 records a result against the check of public PUB-1,
// which Dispatch appends on PUB-1. legion_reader reads no visit of it through
// events.stage_visits_public; PRIV-3's own visits hold it, a check run there; the change feed
// marks (PRIV, PRIV-3) changed and never (PUB, PRIV-3); and the refresh stores PRIV-3's row with
// that visit. The control is the materialized view that keys the result by its check's project
// (the event's), which gives a public visit `PUB PRIV-3` holding the private issue's check, marks
// (PUB, PRIV-3) changed and leaves PRIV-3's visits empty.
func checkResultIsItsRecordingIssuesOwn(t *testing.T, store *telemetrytest.Store) {
	if err := telemetry.StoreSnapshot(t.Context(), store.Client(telemetrytest.Schema), []telemetry.Visibility{
		{Project: "PUB", EventID: 1, Visibility: model.ProjectPublic}, {Project: "PRIV", EventID: 1, Visibility: "private"}}); err != nil {
		t.Fatal(err)
	}
	f := newTimelineFixture(t)
	const when = "2026-12-20T10:00:00Z"
	f.dispatchIn("PUB", "PUB-1", "issue.created", when, person, map[string]any{"key": "PUB-1", "title": "public", "status": "todo",
		"labels": []string{"type:spec-change"}, "blocked_by": []string{}, "assignee": "", "created_at": when})
	f.dispatchIn("PRIV", "PRIV-3", "issue.created", when, person, map[string]any{"key": "PRIV-3", "title": "private", "status": "todo",
		"labels": []string{"type:spec-change"}, "blocked_by": []string{}, "assignee": "", "created_at": when})
	f.dispatchIn("PUB", "PUB-1", "result.recorded", "2026-12-20T10:30:00Z", session("ses_priv3"), f.payload(model.CheckResultEventPayload{
		ResultID: uuid.NewString(), Issue: "PRIV-3", CheckIssue: "PUB-1", CheckArtifactID: uuid.NewString(), CheckBlockID: "cross-private",
		CheckVersion: 1, When: "before_merge", Verdict: "pass", Role: "tester", CommitSHA: "aaaaaaaa"}))
	f.send(store)
	refreshCheckTimeline(t, store)

	const public = "SELECT project, issue_key, stage, arrayMap(c -> c.check, checks) FROM events.stage_visits_public WHERE project IN ('PUB', 'PRIV') ORDER BY project, issue_key"
	const private = "SELECT stage, vid LIKE 'check/%', arrayMap(c -> (c.check_issue, c.check), checks) FROM events.stage_visits WHERE project = 'PRIV' AND issue_key = 'PRIV-3'"
	const changes = "SELECT DISTINCT project, issue_key FROM events.timeline_changes WHERE issue_key = 'PRIV-3' ORDER BY project"
	const stored = "SELECT project, issue_key, length(visits) FROM events.issue_timeline_rows FINAL WHERE issue_key = 'PRIV-3' ORDER BY project"
	const wantPrivate = "tester\t1\t[('PUB-1','cross-private')]"
	if got := store.Query(t, telemetrytest.Reader, public); got != "" {
		t.Errorf("legion_reader reads public visits %q, want none", got)
	}
	if got := timelineRows(t, store, private); got != wantPrivate {
		t.Errorf("PRIV-3's visits (stage, check run, checks): got %q, want %q", got, wantPrivate)
	}
	if got, want := store.Query(t, telemetrytest.Admin, changes), "PRIV\tPRIV-3"; got != want {
		t.Errorf("the change feed's marks of PRIV-3: got %q, want %q", got, want)
	}
	if got, want := store.Query(t, telemetrytest.Admin, stored), "PRIV\tPRIV-3\t1"; got != want {
		t.Errorf("the stored rows of PRIV-3 (project, issue, visits): got %q, want %q", got, want)
	}

	truncateChanges := func() {
		t.Helper()
		if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "TRUNCATE TABLE events.timeline_changes"); err != nil {
			t.Fatal(err)
		}
	}
	restore := changedFeed(t, store, "check_results_mv", "if(f.result_issue = '', f.project, splitByChar('-', f.result_issue)[1]) AS project", "f.project AS project")
	truncateChanges()
	refillCheckResults(t, store)
	refreshCheckTimeline(t, store)
	if got, want := store.Query(t, telemetrytest.Reader, public), "PUB\tPRIV-3\ttester\t['cross-private']"; got != want {
		t.Errorf("control: with results keyed by their check's project, legion_reader reads public visits %q, want %q", got, want)
	}
	if got := timelineRows(t, store, private); got != "" {
		t.Errorf("control: with results keyed by their check's project, PRIV-3's visits are %q, want none", got)
	}
	if got, want := store.Query(t, telemetrytest.Admin, changes), "PUB\tPRIV-3"; got != want {
		t.Errorf("control: with results keyed by their check's project, the change feed marks PRIV-3 %q, want %q", got, want)
	}
	restore()
	truncateChanges()
	refillCheckResults(t, store)
	if got := timelineRows(t, store, private); got != wantPrivate {
		t.Errorf("PRIV-3's visits after the fill: got %q, want %q", got, wantPrivate)
	}
	if got, want := store.Query(t, telemetrytest.Admin, changes), "PRIV\tPRIV-3"; got != want {
		t.Errorf("the change feed's marks of PRIV-3 after the fill: got %q, want %q", got, want)
	}
}

const checkAttemptsVersion = 20261222150341

func sendResultsRecordedOnAPrivateAndAPublicIssue(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	if err := telemetry.StoreSnapshot(t.Context(), store.Client(telemetrytest.Schema), []telemetry.Visibility{
		{Project: "PUB", EventID: 1, Visibility: model.ProjectPublic}, {Project: "PRIV", EventID: 1, Visibility: "private"}}); err != nil {
		t.Fatal(err)
	}
	f := newTimelineFixture(t)
	const when = "2026-12-20T10:00:00Z"
	for _, key := range []string{"PUB-1", "PUB-2", "PRIV-3"} {
		f.dispatchIn(strings.Split(key, "-")[0], key, "issue.created", when, person, map[string]any{"key": key, "title": key, "status": "todo",
			"labels": []string{"type:spec-change"}, "blocked_by": []string{}, "assignee": "", "created_at": when})
	}
	result := func(issue, worker, at, commit string) string {
		t.Helper()
		id := uuid.NewString()
		f.dispatchIn("PUB", "PUB-1", "result.recorded", at, session(worker), f.payload(model.CheckResultEventPayload{
			ResultID: id, Issue: issue, CheckIssue: "PUB-1", CheckArtifactID: uuid.NewString(), CheckBlockID: "unit",
			CheckVersion: 1, When: "before_merge", Verdict: "pass", Role: "tester", CommitSHA: commit}))
		return id
	}
	private := result("PRIV-3", "ses_priv3", "2026-12-20T10:30:00Z", "privatesha3")
	f.dispatchIn("PUB", "PUB-1", "result.retracted", "2026-12-20T10:40:00Z", session("ses_priv3"), f.payload(model.CheckResultRetractedEventPayload{
		ResultID: private, Issue: "PRIV-3", CheckIssue: "PUB-1", CheckBlockID: "unit", CommitSHA: "privatesha3", Reason: "The run read the wrong commit."}))
	result("PUB-2", "ses_pub2", "2026-12-20T11:00:00Z", "publicsha2")
	f.send(store)
	const trusted = "SELECT recorded_on, recorded_by, commit_sha, retracted FROM events.issue_check_results WHERE project = 'PUB' AND issue_key = 'PUB-1' ORDER BY recorded_at"
	if got, want := timelineRows(t, store, trusted), "PRIV-3\tsession:ses_priv3\tprivatesha3\t1\nPUB-2\tsession:ses_pub2\tpublicsha2\t0"; got != want {
		t.Fatalf("PUB-1's check results as Dispatch's login reads them:\n got %s\nwant %s", got, want)
	}
}

func legionReaderReadsThePublicResultAlone(t *testing.T, store *telemetrytest.Store, views ...string) {
	t.Helper()
	for _, view := range views {
		project := "project"
		if view == "dispatch_events_public" {
			project = "project_key"
		}
		rows := store.Query(t, telemetrytest.Reader, "SELECT formatRowNoNewline('TSV', *) FROM events."+view+" WHERE "+project+" IN ('PUB', 'PRIV')")
		for _, leak := range []string{"PRIV-3", "ses_priv3", "privatesha3"} {
			if strings.Contains(rows, leak) {
				t.Errorf("legion_reader reads %s, of the result recorded on private PRIV-3, in events.%s:\n%s", leak, view, rows)
			}
		}
		if !strings.Contains(rows, "ses_pub2") {
			t.Errorf("control: legion_reader reads nothing of the result recorded on public PUB-2 in events.%s:\n%s", view, rows)
		}
	}
}

func resultRecordedOnAPrivateIssueReachesNoPublicView(t *testing.T, store *telemetrytest.Store) {
	sendResultsRecordedOnAPrivateAndAPublicIssue(t, store)
	refreshCheckTimeline(t, store)
	legionReaderReadsThePublicResultAlone(t, store, "dispatch_events_public", "issue_check_results_public", "issue_events_public", "stage_visits_public")
}

func TestAResultStoredBeforeCheckAttemptsReachesNoPublicView(t *testing.T) {
	store := sharedStore.Start(t, telemetrytest.EnvOptions())
	if _, err := telemetry.MigrateBefore(t.Context(), store.Client(telemetrytest.Schema), checkAttemptsVersion); err != nil {
		t.Fatalf("apply the migrations before %d: %v", checkAttemptsVersion, err)
	}
	store.GrantReaders(t)
	store.StartReader(t)
	sendResultsRecordedOnAPrivateAndAPublicIssue(t, store)
	store.MigrateSchema(t)
	holdTimelineRefreshes(t, store)
	const stored = "SELECT (SELECT uniqExact(event_id) FROM events.issue_facts WHERE type IN ('result.recorded', 'result.retracted')), (SELECT count() FROM events.check_results)"
	if got, want := store.Query(t, telemetrytest.Admin, stored), "3\t0"; got != want {
		t.Fatalf("the result events in events.issue_facts and the rows of events.check_results after the upgrade: got %q, want %q", got, want)
	}
	legionReaderReadsThePublicResultAlone(t, store, "dispatch_events_public", "issue_check_results_public", "issue_events_public")
}

// A result recorded on public PUB-3 against the check of private PRIV-1 (review 11958's case) is
// an event Dispatch appends on PRIV-1, a private project's row: Dispatch's login reads it in
// PUB-3's visits, but legion_reader reads nothing of it. PUB-3's tester visit, which the first
// such result joined, stays public with its checks empty; the check run the second makes is left
// out whole; a check run of public PUB-1's check stays, numbered 1 among PUB's check runs. PUB-4
// has no visit but a check run of PRIV-1's check: its segments, live and stored, read as if the
// private result did not exist (`no stage`), for legion_reader and for Dispatch's login alike, as
// events.issue_intervals reads no check run. The controls: the public view as #11906 made it,
// every column of every row of a public project, which shows `PUB PUB-3
// [('PRIV-1','private-check-id','bbbbbbbb','pass')]`; and events.issue_intervals reading the
// check runs, which gives PUB-4 a `before first stage`.
func privateChecksResultReachesNoPublicVisit(t *testing.T, store *telemetrytest.Store) {
	if err := telemetry.StoreSnapshot(t.Context(), store.Client(telemetrytest.Schema), []telemetry.Visibility{
		{Project: "PUB", EventID: 1, Visibility: model.ProjectPublic}, {Project: "PRIV", EventID: 1, Visibility: "private"}}); err != nil {
		t.Fatal(err)
	}
	f := newTimelineFixture(t)
	d := func(hm string) string { return "2026-12-20T" + hm + ":00Z" }
	for _, key := range []string{"PUB-1", "PUB-3", "PUB-4", "PRIV-1"} {
		project := strings.Split(key, "-")[0]
		f.dispatchIn(project, key, "issue.created", d("09:00"), person, map[string]any{"key": key, "title": key, "status": "todo",
			"labels": []string{"type:spec-change"}, "blocked_by": []string{}, "assignee": "", "created_at": d("09:00")})
	}
	result := func(issue, checkIssue, when, check, commit string) {
		t.Helper()
		f.dispatchIn(strings.Split(checkIssue, "-")[0], checkIssue, "result.recorded", when, session("ses_"+issue), f.payload(model.CheckResultEventPayload{
			ResultID: uuid.NewString(), Issue: issue, CheckIssue: checkIssue, CheckArtifactID: uuid.NewString(), CheckBlockID: check,
			CheckVersion: 1, When: "before_merge", Verdict: "pass", Role: "tester", CommitSHA: commit}))
	}
	f.dispatchIn("PUB", "PUB-3", "comment.created", d("10:00"), session("ses_PUB-3"), map[string]any{"id": uuid.NewString(), "body": "Testing notes."})
	result("PUB-3", "PRIV-1", d("10:30"), "private-check-id", "bbbbbbbb")
	f.dispatchIn("PUB", "PUB-3", "handoff.recorded", d("11:00"), session("ses_PUB-3"), map[string]any{"handoff_id": uuid.NewString(), "phase": "test", "version": 1})
	result("PUB-3", "PRIV-1", d("12:00"), "private-check-id", "bbbbbbbb")
	result("PUB-3", "PUB-1", d("12:10"), "open-check", "cccccccc")
	result("PUB-4", "PRIV-1", d("12:30"), "private-check-id", "bbbbbbbb")
	f.send(store)
	refreshTimeline(t, store)

	const segments = "SELECT position, kind, segment FROM events.%s WHERE project = 'PUB' AND issue_key = 'PUB-4' ORDER BY position"
	const noStage = "1\twait\tno stage"
	for _, read := range []struct {
		view  string
		login telemetry.Login
	}{
		{"issue_intervals", telemetrytest.DispatchReader}, {"issue_intervals_public", telemetrytest.Reader}, {"issue_timeline_public", telemetrytest.Reader},
	} {
		if got := store.Query(t, read.login, strings.Replace(segments, "events.%s", "events."+read.view, 1)); got != noStage {
			t.Errorf("PUB-4's segments from events.%s: got %q, want %q", read.view, got, noStage)
		}
	}
	if got := timelineRows(t, store, "SELECT count() FROM events.stage_visits WHERE project = 'PUB' AND issue_key = 'PUB-4' AND vid LIKE 'check/%'"); got != "1" {
		t.Errorf("PUB-4's check runs as Dispatch's login reads them: got %s, want 1", got)
	}
	restoreIntervals := changedView(t, store, "issue_intervals", "FROM events.stage_visits\n                WHERE NOT startsWith(vid, 'check/')\n", "FROM events.stage_visits\n")
	refreshIssue(t, store, "PUB", "PUB-4")
	if got := store.Query(t, telemetrytest.Reader, strings.Replace(segments, "events.%s", "events.issue_intervals_public", 1)); got == noStage {
		t.Errorf("control: events.issue_intervals reading check runs still gives PUB-4's public segments %q", got)
	}
	restoreIntervals()
	refreshIssue(t, store, "PUB", "PUB-4")

	const visits = "SELECT project, issue_key, stage, visit, vid LIKE 'check/%', arrayMap(c -> (c.check_issue, c.check, c.commit, c.verdict), checks) " +
		"FROM events.%s WHERE project = 'PUB' AND issue_key = 'PUB-3' ORDER BY stage, vid LIKE 'check/%', visit, ended_at"
	trusted := strings.Replace(visits, "events.%s", "events.stage_visits", 1)
	public := strings.Replace(visits, "events.%s", "events.stage_visits_public", 1)
	wantTrusted := strings.Join([]string{
		"PUB\tPUB-3\ttester\t1\t0\t[('PRIV-1','private-check-id','bbbbbbbb','pass')]",
		"PUB\tPUB-3\ttester\t1\t1\t[('PRIV-1','private-check-id','bbbbbbbb','pass')]",
		"PUB\tPUB-3\ttester\t1\t1\t[('PUB-1','open-check','cccccccc','pass')]",
	}, "\n")
	if got := timelineRows(t, store, trusted); got != wantTrusted {
		t.Errorf("PUB-3's visits as Dispatch's login reads them:\n got %s\nwant %s", got, wantTrusted)
	}
	const wantPublic = "PUB\tPUB-3\ttester\t1\t0\t[]\nPUB\tPUB-3\ttester\t1\t1\t[('PUB-1','open-check','cccccccc','pass')]"
	if got := store.Query(t, telemetrytest.Reader, public); got != wantPublic {
		t.Errorf("PUB-3's visits as legion_reader reads them:\n got %s\nwant %s", got, wantPublic)
	}
	restore := changedView(t, store, "stage_visits_public",
		"arrayFilter(c -> has(public_keys, splitByChar('-', c.check_issue)[1]), v.checks) AS checks", "v.checks AS checks",
		"\nWHERE NOT startsWith(v.vid, 'check/') OR has(public_keys, splitByChar('-', v.checks[1].check_issue)[1])", "")
	if got := store.Query(t, telemetrytest.Reader, public); !strings.Contains(got, "('PRIV-1','private-check-id','bbbbbbbb','pass')") {
		t.Errorf("control: the public view of every column of a public project's rows gives PUB-3's visits with nothing of PRIV-1:\n%s", got)
	}
	restore()
}

// events.check_results keeps exactly the row events.issue_facts keeps. A result's history copy
// names check issue PA-1 and its live copy PB-1 (the check's issue moved), both recorded on R-5:
// the live copy's superseding row hides the history row's key in events.issue_facts, and with the
// check's project and issue in events.check_results' key it hides the history row there alone, so
// R-5's visit holds the live copy. The history load's repair (REFERENCE.md's step (b)) then writes
// the superseding row again, after the live row, as an agent runs it. The control is the table
// keyed by the recording issue and the event id alone, where the superseding row and the live row
// share a key: the later superseding row deletes the live result there, while events.issue_facts
// keeps it.
func checkResultsKeepTheRowIssueFactsKeeps(t *testing.T, store *telemetrytest.Store) {
	schema := store.Client(telemetrytest.Schema)
	for _, statement := range []string{
		strings.NewReplacer("events.check_results (", "events.check_results_control (",
			"ORDER BY (project, issue_key, event_id, check_project, check_issue)", "ORDER BY (project, issue_key, event_id)").
			Replace(timelineStatement(t, "CREATE TABLE IF NOT EXISTS events.check_results (")),
		strings.Replace(timelineStatement(t, "CREATE MATERIALIZED VIEW IF NOT EXISTS events.check_results_mv "),
			"events.check_results_mv TO events.check_results\n", "events.check_results_control_mv TO events.check_results_control\n", 1),
	} {
		if err := schema.Exec(t.Context(), statement); err != nil {
			t.Fatalf("control: %s: %v", statement, err)
		}
	}
	payload := func(checkIssue string) string {
		return `{"result_id":"r-5-1","issue":"R-5","check_issue":"` + checkIssue + `","check_artifact_id":"a","check_block_id":"unit",` +
			`"check_version":1,"when":"before_merge","verdict":"pass","role":"tester","commit_sha":"aaaaaaaa"}`
	}
	historyPair(t, store, true, 9300001, "result.recorded", "2026-12-15 10:00:00",
		historyCopy{"PA", "PA-1", payload("PA-1")}, historyCopy{"PB", "PB-1", payload("PB-1")})
	for _, statement := range referenceSQL(t, "-- (a)") {
		if strings.HasPrefix(statement, "-- (b)\nINSERT INTO events.issue_facts ") {
			if err := store.Client(telemetrytest.Admin).Exec(t.Context(), statement); err != nil {
				t.Fatalf("REFERENCE.md's repair statement %q: %v", statement, err)
			}
		}
	}

	if got, want := store.Query(t, telemetrytest.Admin, "SELECT project, issue_key FROM events.issue_facts FINAL WHERE event_id = 9300001"), "PB\tPB-1"; got != want {
		t.Errorf("events.issue_facts keeps %q of the result, want %q", got, want)
	}
	const kept = "SELECT check_project, check_issue FROM events.%s FINAL WHERE project = 'R' AND issue_key = 'R-5'"
	if got, want := store.Query(t, telemetrytest.Admin, strings.Replace(kept, "%s", "check_results", 1)), "PB\tPB-1"; got != want {
		t.Errorf("events.check_results keeps %q of the result, want %q", got, want)
	}
	if got, want := timelineRows(t, store, "SELECT arrayMap(c -> c.check_issue, checks) FROM events.stage_visits WHERE project = 'R' AND issue_key = 'R-5'"), "['PB-1']"; got != want {
		t.Errorf("R-5's visit holds the checks %q, want %q", got, want)
	}
	if got := store.Query(t, telemetrytest.Admin, strings.Replace(kept, "%s", "check_results_control", 1)); got == "PB\tPB-1" {
		t.Errorf("control: the table keyed by the recording issue and the event id alone still keeps the live row alone")
	}
}

// Each finished visit links to the next comparable check attempt: the first result recorded after
// the visit ended that answers a check the visit holds a result of, at the same revision (the
// same pull request's same head). On TL-51: tester A's unit and live checks at H1 are next run by
// tester B (linked, B's result); B's are next run by two check runs at one time (ambiguous); C's
// unit check at H2 is never run again (none); implementer E holds no result (no_head); F is open
// (open). G ran private PRIV-9's check and TL-51's unit check at H3, and a later session ran
// both again, the private one first: Dispatch's login reads G linked to the private result, and
// legion_reader reads it linked to the public one, as if the private result did not exist.
// Controls: comparable without the head (C then links to B's successors), no ambiguity rule (B
// links to one of two), and the public twin reading the trusted successor (it then names the
// private result).
func visitLinksTheNextComparableCheck(t *testing.T, store *telemetrytest.Store) {
	if err := telemetry.StoreSnapshot(t.Context(), store.Client(telemetrytest.Schema), []telemetry.Visibility{
		{Project: "TL", EventID: 1, Visibility: model.ProjectPublic}, {Project: "PRIV", EventID: 1, Visibility: "private"}}); err != nil {
		t.Fatal(err)
	}
	f := newTimelineFixture(t)
	d := func(hm string) string { return "2026-12-20T" + hm + ":00Z" }
	f.issue("TL-51", "issue.created", d("09:00"), d("09:00"), "todo", []string{"type:spec-change"}, []string{}, "ann@example.com")
	step := func(id, role, start, end, worker string) {
		t.Helper()
		payload := map[string]any{"id": id, "kind": "step", "role": role, "started_at": d(start), "session": worker, "attempt": 1}
		if end != "" {
			payload["ended_at"], payload["result"] = d(end), "passed"
		}
		f.record("TL-51", d(start), payload)
	}
	step("a", "tester", "10:00", "10:30", "ses_a")
	step("b", "tester", "11:00", "11:30", "ses_b")
	step("c", "reviewer", "12:00", "12:30", "ses_c")
	step("e", "implementer", "14:00", "14:30", "ses_e")
	step("f", "tester", "15:00", "", "ses_f")
	step("g", "tester", "16:00", "16:30", "ses_g")
	result := func(checkIssue, when, worker, role, check, commit string) string {
		t.Helper()
		id := uuid.NewString()
		f.dispatchIn(strings.Split(checkIssue, "-")[0], checkIssue, "result.recorded", d(when), session(worker), f.payload(model.CheckResultEventPayload{
			ResultID: id, Issue: "TL-51", CheckIssue: checkIssue, CheckArtifactID: uuid.NewString(), CheckBlockID: check,
			CheckVersion: 1, When: "before_merge", Verdict: "pass", Role: role, CommitSHA: commit}))
		return id
	}
	result("TL-51", "10:10", "ses_a", "tester", "unit", "h1")
	result("TL-51", "10:15", "ses_a", "tester", "live", "h1")
	b := result("TL-51", "11:10", "ses_b", "tester", "unit", "h1")
	result("TL-51", "12:10", "ses_c", "reviewer", "unit", "h2")
	result("TL-51", "13:00", "ses_d1", "tester", "unit", "h1")
	result("TL-51", "13:00", "ses_d2", "tester", "unit", "h1")
	result("TL-51", "15:10", "ses_f", "tester", "unit", "h1")
	result("PRIV-9", "16:10", "ses_g", "tester", "private", "h3")
	result("TL-51", "16:20", "ses_g", "tester", "unit", "h3")
	private := result("PRIV-9", "17:00", "ses_h", "tester", "private", "h3")
	public := result("TL-51", "17:30", "ses_h", "tester", "unit", "h3")
	f.send(store)
	refreshCheckTimeline(t, store)

	const query = "SELECT stage, next_check.state, next_check.id, formatDateTime(next_check.at, '%H:%i') FROM events.%s " +
		"WHERE project = 'TL' AND issue_key = 'TL-51' AND NOT startsWith(vid, 'check/') ORDER BY started_at"
	trusted := strings.Replace(query, "events.%s", "events.stage_visits", 1)
	publicQuery := strings.Replace(query, "events.%s", "events.stage_visits_public", 1)
	rows := func(g string) string {
		return strings.Join([]string{"tester\tlinked\t" + b + "\t11:10", "tester\tambiguous\t\t\\N", "reviewer\tnone\t\t\\N",
			"implementer\tno_head\t\t\\N", "tester\topen\t\t\\N", "tester\tlinked\t" + g}, "\n")
	}
	wantTrusted, wantPublic := rows(private+"\t17:00"), rows(public+"\t17:30")
	if got := timelineRows(t, store, trusted); got != wantTrusted {
		t.Errorf("TL-51's next checks as Dispatch's login reads them:\n got %s\nwant %s", got, wantTrusted)
	}
	if got := store.Query(t, telemetrytest.Reader, publicQuery); got != wantPublic {
		t.Errorf("TL-51's next checks as legion_reader reads them:\n got %s\nwant %s", got, wantPublic)
	}
	for _, control := range []struct {
		what         string
		replacements []string
	}{
		{"takes any head as comparable", []string{"has(ks, (c.check_issue, c.check, c.commit))", "has(arrayMap(k -> (k.1, k.2), ks), (c.check_issue, c.check))"}},
		{"has no ambiguity", []string{"length(cs) > 1 AND cs[2].at = cs[1].at", "0"}},
	} {
		restore := changedView(t, store, "stage_visits", control.replacements...)
		if got := timelineRows(t, store, trusted); got == wantTrusted {
			t.Errorf("control: events.stage_visits that %s still gives TL-51's next checks", control.what)
		}
		restore()
	}
	restore := changedView(t, store, "stage_visits_public", "has(public_keys, splitByChar('-', c.check_issue)[1])", "1")
	if got := store.Query(t, telemetrytest.Reader, publicQuery); !strings.Contains(got, private) {
		t.Errorf("control: the public twin computing the next check from every project's results gives G no private successor:\n%s", got)
	}
	restore()
}

// legion_reader reads each visit's next comparable check from the public projects at the read, as
// the live public rule did, not as the refresh found them: PUB-1's tester visit holds results of a
// check of OTHER-1 and of PUB-2 at one revision, each run again later (OTHER-1's first, at 11:10,
// PUB-2's at 11:20); PUB-3's holds OTHER-1's alone. While OTHER is public, PUB-1 links to OTHER-1's
// 11:10 result and PUB-3 to the same. Once a newer snapshot makes OTHER private, with no refresh
// after it, PUB-1 links to PUB-2's 11:20 result, the first still public, and PUB-3 has no head left
// (no_head), as Dispatch's login reads the live rule over the same rows. The review of #12679
// found the stored view giving PUB-1 and PUB-3 OTHER-1's private result after the change.
func TestAPrivateCheckProjectLeavesNoNextCheckInAPublicVisit(t *testing.T) {
	store := migratedStoreNoReader(t)
	holdTimelineRefreshes(t, store)
	snapshot := func(event uint64, other string) {
		t.Helper()
		if err := telemetry.StoreSnapshot(t.Context(), store.Client(telemetrytest.Schema), []telemetry.Visibility{
			{Project: "PUB", EventID: event, Visibility: model.ProjectPublic}, {Project: "OTHER", EventID: event, Visibility: other}}); err != nil {
			t.Fatal(err)
		}
	}
	snapshot(100, model.ProjectPublic)
	admin := store.Client(telemetrytest.Admin)
	for _, statement := range []string{
		`INSERT INTO events.issue_facts (event_id, type, project, issue_key, actor_kind, actor_id, issued_at, payload, written_at) VALUES
(1, 'issue.created', 'PUB', 'PUB-1', 'user', 'ann@example.com', '2026-12-20 09:00:00', '{"key":"PUB-1","status":"in_progress","labels":["type:proof"],"created_at":"2026-12-20T09:00:00Z"}', now64(3)),
(2, 'issue.created', 'PUB', 'PUB-3', 'user', 'ann@example.com', '2026-12-20 09:00:00', '{"key":"PUB-3","status":"in_progress","labels":["type:proof"],"created_at":"2026-12-20T09:00:00Z"}', now64(3))`,
		`INSERT INTO events.dispatch_records (event_id, type, project, issue_key, actor_kind, actor_id, issued_at, payload, written_at) VALUES
(3, 'step.recorded', 'PUB', 'PUB-1', 'session', 'legion-daemon:PUB', '2026-12-20 10:30:00', '{"id":"a","kind":"step","role":"tester","started_at":"2026-12-20T10:00:00Z","ended_at":"2026-12-20T10:30:00Z","session":"ses_a","attempt":1,"result":"passed"}', now64(3)),
(4, 'step.recorded', 'PUB', 'PUB-3', 'session', 'legion-daemon:PUB', '2026-12-20 10:30:00', '{"id":"c","kind":"step","role":"tester","started_at":"2026-12-20T10:00:00Z","ended_at":"2026-12-20T10:30:00Z","session":"ses_c","attempt":1,"result":"passed"}', now64(3))`,
		`INSERT INTO events.check_results (project, issue_key, event_id, type, actor_kind, actor_id, issued_at, result_id, check_project, check_issue, check_id, commit_sha, verdict, role, written_at) VALUES
('PUB', 'PUB-1', 5, 'result.recorded', 'session', 'ses_a', '2026-12-20 10:10:00', 'result-a-other', 'OTHER', 'OTHER-1', 'unit', 'head1', 'pass', 'tester', now64(3)),
('PUB', 'PUB-1', 6, 'result.recorded', 'session', 'ses_a', '2026-12-20 10:12:00', 'result-a-pub', 'PUB', 'PUB-2', 'unit', 'head1', 'pass', 'tester', now64(3)),
('PUB', 'PUB-1', 7, 'result.recorded', 'session', 'ses_b', '2026-12-20 11:10:00', 'result-b-other', 'OTHER', 'OTHER-1', 'unit', 'head1', 'pass', 'tester', now64(3)),
('PUB', 'PUB-1', 8, 'result.recorded', 'session', 'ses_d', '2026-12-20 11:20:00', 'result-d-pub', 'PUB', 'PUB-2', 'unit', 'head1', 'pass', 'tester', now64(3)),
('PUB', 'PUB-3', 9, 'result.recorded', 'session', 'ses_c', '2026-12-20 10:10:00', 'result-c-other', 'OTHER', 'OTHER-1', 'unit', 'head3', 'pass', 'tester', now64(3)),
('PUB', 'PUB-3', 10, 'result.recorded', 'session', 'ses_e', '2026-12-20 11:10:00', 'result-e-other', 'OTHER', 'OTHER-1', 'unit', 'head3', 'pass', 'tester', now64(3))`,
	} {
		if err := admin.Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	refreshTimeline(t, store)

	const public = "SELECT issue_key, vid, arrayMap(c -> c.check_issue, checks), next_check.state, next_check.id, next_check.at " +
		"FROM events.stage_visits_public WHERE project = 'PUB' AND NOT startsWith(vid, 'check/') ORDER BY issue_key, vid"
	const live = "WITH (SELECT groupArray(project_key) FROM events.public_projects) AS public_keys " +
		"SELECT issue_key, vid, arrayMap(c -> c.check_issue, arrayFilter(c -> has(public_keys, splitByChar('-', c.check_issue)[1]), checks)), " +
		"public_next_check.state, public_next_check.id, public_next_check.at " +
		"FROM events.stage_visits WHERE project = 'PUB' AND NOT startsWith(vid, 'check/') ORDER BY issue_key, vid"
	before := "PUB-1\tstep/a\t['OTHER-1','PUB-2']\tlinked\tresult-b-other\t2026-12-20 11:10:00.000\n" +
		"PUB-3\tstep/c\t['OTHER-1']\tlinked\tresult-e-other\t2026-12-20 11:10:00.000"
	if got := store.Query(t, telemetrytest.Reader, public); got != before {
		t.Errorf("PUB's next checks while OTHER is public:\n got %s\nwant %s", got, before)
	}
	snapshot(101, model.ProjectPrivate)
	after := "PUB-1\tstep/a\t['PUB-2']\tlinked\tresult-d-pub\t2026-12-20 11:20:00.000\n" +
		"PUB-3\tstep/c\t[]\tno_head\t\t\\N"
	if got := timelineRows(t, store, live); got != after {
		t.Fatalf("control: the live public rule after OTHER turned private:\n got %s\nwant %s", got, after)
	}
	if got := store.Query(t, telemetrytest.Reader, public); got != after {
		t.Errorf("PUB's next checks after OTHER turned private, before any refresh:\n got %s\nwant %s", got, after)
	}
}
