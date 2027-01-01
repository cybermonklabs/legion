package telemetry_test

import (
	"cmp"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/telemetry"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/telemetry/telemetrytest"
)

const claimsLinearFormer = "20261224013000_issue_lives_starting_state.up.sql"

var claimsLinearColumns = map[string]string{
	"stage_visits": "* EXCEPT (age_minutes, working_minutes, idle_minutes, starting_minutes, checks), " +
		"arrayMap(c -> (c.at, c.id, c.stage, c.session, c.check_issue, c.check, c.commit, c.verdict, c.retracted), checks), " +
		"if(open OR ended_at > now64(3, 'UTC'), NULL, working_minutes), if(open OR ended_at > now64(3, 'UTC'), NULL, idle_minutes), " +
		"if(open OR ended_at > now64(3, 'UTC'), NULL, starting_minutes)",
	"issue_intervals": "project, issue_key, issue_type, position, from_at, if(open, NULL, to_at), if(open, NULL, minutes), " +
		"kind, segment, state, person, detail, ref, open",
}

// viewControl is a change of a view's text that must change the compared view's rows: in is the view
// whose statement holds the text, a view the compared view reads (events.stage_visit_lists), or empty
// for the compared view itself.
type viewControl struct {
	what         string
	replacements []string
	in           string
}

var (
	stageVisitsWideControls = []viewControl{
		{"counts a claim state's start as its end", []string{"multiIf(e.3 = 3, 1, e.3 = 0, -1, 0)", "multiIf(e.3 = 3, 1, 0)"}, ""},
	}
	stageVisitsEdgeControls = []viewControl{
		{"reads no claim state that ends before it starts", []string{
			"arrayFilter((c, ok) -> NOT ok, claims, ordered_claims) AS disordered_claims", "arrayFilter((c, ok) -> 0, claims, ordered_claims) AS disordered_claims"}, ""},
		{"reads a visit that ends before it starts against no state but those", []string{
			"assumeNotNull(y.started_at), claims),", "assumeNotNull(y.started_at), disordered_claims),"}, ""},
	}
	issueIntervalsWideControls = []viewControl{
		{"labels a moment by a claim that starts after it", []string{"f <= b AND t > b", "t > b"}, ""},
		{"labels a moment by the bound after it", []string{"arrayFill(e -> e.2 = 0, by_time)", "arrayReverseFill(e -> e.2 = 0, by_time)"}, ""},
	}
	issueIntervalsEdgeControls = []viewControl{
		{"starts its bounds at 1970", []string{"[cuts[1]]", "[toDateTime64(0, 3, 'UTC')]"}, ""},
	}
)

func TestStageVisitsMatchTheFormerViewOnTL(t *testing.T) {
	claimViewMatchesFormer(t, "stage_visits", "TL", nil)
}

func TestStageVisitsMatchTheFormerViewOnMIX(t *testing.T) {
	claimViewMatchesFormer(t, "stage_visits", "MIX", nil)
}

func TestStageVisitsMatchTheFormerViewOnWIDE(t *testing.T) {
	claimViewMatchesFormer(t, "stage_visits", "WIDE", stageVisitsWideControls)
}

func TestStageVisitsMatchTheFormerViewOnEDGE(t *testing.T) {
	store := claimViewMatchesFormer(t, "stage_visits", "EDGE", stageVisitsEdgeControls)
	const query = "SELECT stage, vid LIKE 'check/%', arrayMap(c -> (c.id, c.request_id, c.attempt_id, c.ran), checks) " +
		"FROM events.stage_visits WHERE project = 'EDGE' AND notEmpty(checks) ORDER BY vid"
	const want = "tester\t1\t[('r1','step/s3','step/s3/EDGE-1/c1/1',true)]"
	if got := store.Query(t, telemetrytest.Admin, query); got != want {
		t.Errorf("EDGE-1's checks with their request, attempt and ran:\n got %s\nwant %s", got, want)
	}
}

func TestIssueIntervalsMatchTheFormerViewOnTL(t *testing.T) {
	claimViewMatchesFormer(t, "issue_intervals", "TL", nil)
}

func TestIssueIntervalsMatchTheFormerViewOnMIX(t *testing.T) {
	claimViewMatchesFormer(t, "issue_intervals", "MIX", nil)
}

func TestIssueIntervalsMatchTheFormerViewOnWIDE(t *testing.T) {
	claimViewMatchesFormer(t, "issue_intervals", "WIDE", issueIntervalsWideControls)
}

func TestIssueIntervalsMatchTheFormerViewOnEDGE(t *testing.T) {
	claimViewMatchesFormer(t, "issue_intervals", "EDGE", issueIntervalsEdgeControls)
}

func claimViewStore(t *testing.T, project string) *telemetrytest.Store {
	t.Helper()
	views := []string{timelineRefresh, timelineReconcile, ciRefresh, ciDue, segmentsRefresh}
	if project == "TL" {
		store := migratedStore(t)
		stopRefreshes(t, store, views...)
		timelineIssues(t).send(store)
		return store
	}
	store := migratedStoreNoReader(t)
	stopRefreshes(t, store, views...)
	fill := map[string][]string{"MIX": mixFill, "WIDE": wideFill("WIDE", 3, 3000, 40, 12, 9100000), "EDGE": edgeFill}[project]
	for _, statement := range fill {
		if err := store.Client(telemetrytest.Admin).Exec(t.Context(), statement); err != nil {
			t.Fatalf("fill %s: %v", project, err)
		}
	}
	if project == "EDGE" {
		if got := count(t, store, "SELECT count() FROM events.stage_visits WHERE project = 'EDGE' AND issue_key = 'EDGE-1'"); got != 6 {
			t.Fatalf("EDGE-1 has %d stage visits, want 6: its four step runs, its launch and its check run", got)
		}
	}
	return store
}

func claimViewMatchesFormer(t *testing.T, view, project string, controls []viewControl) *telemetrytest.Store {
	t.Helper()
	store := claimViewStore(t, project)
	viewMatchesFormer(t, store, view, claimsLinearFormer, claimsLinearColumns[view], project, controls)
	return store
}

func viewMatchesFormer(t *testing.T, store *telemetrytest.Store, view, former, columns, project string, controls []viewControl) {
	t.Helper()
	formerRows := viewRows(t, store, viewBeside(t, store, view, former, "_former"), columns, project)
	differ := func() (total, missing, extra int) {
		t.Helper()
		rows := viewRows(t, store, "events."+view, columns, project)
		for row, n := range rows {
			total += n
			extra += max(n-formerRows[row], 0)
		}
		for row, n := range formerRows {
			missing += max(n-rows[row], 0)
		}
		return total, missing, extra
	}
	rows, missing, extra := differ()
	t.Logf("events.%s of %s: %d rows; %d of the former view's rows missing, %d rows it lacks", view, project, rows, missing, extra)
	if rows == 0 {
		t.Errorf("events.%s of %s gives no row to compare", view, project)
	}
	if missing != 0 || extra != 0 {
		t.Errorf("events.%s of %s: %d of the former view's rows missing and %d rows it lacks, want none", view, project, missing, extra)
	}
	for _, control := range controls {
		changed := cmp.Or(control.in, view)
		restore := changedView(t, store, changed, control.replacements...)
		_, missing, extra := differ()
		t.Logf("control: events.%s that %s: %d of the former view's rows missing, %d rows it lacks", changed, control.what, missing, extra)
		if missing == 0 && extra == 0 {
			t.Errorf("control: events.%s that %s still gives the former view's rows of %s in events.%s", changed, control.what, project, view)
		}
		restore()
	}
}

func viewRows(t *testing.T, store *telemetrytest.Store, view, columns, project string) map[string]int {
	t.Helper()
	rows := map[string]int{}
	for line := range strings.Lines(store.Query(t, telemetrytest.Admin, "SELECT hex(sipHash128(toString(tuple(*)))), count() FROM ("+
		"SELECT "+columns+" FROM "+view+" WHERE project = '"+project+"') GROUP BY 1")) {
		row, times, _ := strings.Cut(strings.TrimSuffix(line, "\n"), "\t")
		n, err := strconv.Atoi(times)
		if err != nil {
			t.Fatalf("the rows of %s of %s answered %q", view, project, line)
		}
		rows[row] = n
	}
	return rows
}

func TestTheRefreshStoresIssuesOfManyClaimStatesAndWaitsUnder256MiB(t *testing.T) {
	const issues = 2
	store := migratedStoreNoReader(t)
	holdTimelineRefreshes(t, store)
	admin := store.Client(telemetrytest.Admin)
	for _, statement := range wideFill("WIDE", issues, 10_000, 300, 2, 9200000) {
		if err := admin.Exec(t.Context(), statement); err != nil {
			t.Fatalf("fill WIDE: %v", err)
		}
	}
	if got := count(t, store, "SELECT count() FROM events.issue_state_spans WHERE project = 'WIDE' AND issue_key = 'WIDE-1' AND field = 'claim'"); got < 9_000 {
		t.Fatalf("WIDE-1 holds %d claim spans, want at least 9,000", got)
	}
	const limit = 256 << 20
	refresh := refreshSelect(t)
	restore := viewInPlace(t, store, "issue_intervals", claimsLinearFormer)
	memory, err := readUnder(t, store, telemetrytest.Schema, refresh, limit)
	t.Logf("control: the refresh's SELECT of the %d issues with the former events.issue_intervals: %d bytes at its peak, %v", issues, memory, err)
	if !telemetry.IsCode(err, 241) {
		t.Errorf("control: the refresh's SELECT with the former events.issue_intervals under max_memory_usage %d answered %v, want its memory limit (code 241)", limit, err)
	}
	restore()
	if err := admin.Exec(t.Context(), "ALTER USER "+telemetrytest.Schema.User+" SETTINGS max_memory_usage = "+strconv.Itoa(limit)); err != nil {
		t.Fatal(err)
	}
	const computedAfterMark = "SELECT count() FROM (SELECT project, issue_key, max(changed_at) AS marked FROM events.timeline_changes WHERE project = 'WIDE' GROUP BY project, issue_key) AS c " +
		"INNER JOIN (SELECT project, issue_key, computed_at FROM events.issue_timeline_rows FINAL WHERE project = 'WIDE' AND notEmpty(segments)) AS s " +
		"ON s.project = c.project AND s.issue_key = c.issue_key WHERE s.computed_at > c.marked"
	for round := 1; round <= 2; round++ {
		if round > 1 {
			if err := admin.Exec(t.Context(), "INSERT INTO events.timeline_changes (project, issue_key) SELECT DISTINCT project, issue_key FROM events.issue_facts WHERE project = 'WIDE'"); err != nil {
				t.Fatal(err)
			}
		}
		markRefreshReads(t, store)
		refreshTimeline(t, store)
		peak := refreshPeak(t, store)
		t.Logf("refresh %d of the %d issues, its definer held to %d bytes: %d bytes at its peak", round, issues, limit, peak)
		if got := count(t, store, computedAfterMark); got != issues {
			t.Errorf("after refresh %d, %d of the %d issues have a stored row computed after their newest mark, want %d", round, got, issues, issues)
		}
	}
}

func wideFill(project string, issues, claimChanges, waits, visits, firstEvent int) []string {
	keys := make([]string, issues)
	for i := range keys {
		keys[i] = project + "-" + strconv.Itoa(i+1)
	}
	span := claimChanges * 25
	return []string{
		issuesCreated(project, firstEvent, keys),
		fmt.Sprintf(`INSERT INTO events.legion_state_events (deployment, project, state_id, run, seq, first_seq, last_seq, at, more, kind, issue_key, event, project_key, written_at)
SELECT 'wide', '%[1]s', concat(key, '-store'), 'wide-run', i, i, i,
    toDateTime64('2026-12-01 00:00:00', 3, 'UTC') + toIntervalSecond(i * 25), 0, 'change', key,
    concat('{"seq":', toString(i), ',"kind":"change","changes":[', multiIf(i = 0, '{"field":"slot","old":null,"new":0}',
        concat('{"field":"claim","role":"', ['architect', 'planner', 'implementer', 'tester'][i %% 4 + 1], '","old":null,"new":', if(i %% 97 = 0, 'null', concat('"', ['working', 'idle'][intDiv(i, 4) %% 2 + 1], '"')), '}')), ']}'),
    '%[1]s', now64(3)
FROM (SELECT concat('%[1]s-', toString(intDiv(number, %[2]d) + 1)) AS key, number %% %[2]d AS i FROM numbers(%[3]d))
SETTINGS max_block_size = 16384, max_insert_block_size = 16384, min_insert_block_size_rows = 16384, max_threads = 1`, project, claimChanges, issues*claimChanges),
		fmt.Sprintf(`INSERT INTO events.dispatch_events (event_id, type, project, issue_key, artifact_id, actor_kind, actor_id, issued_at, payload, subject, project_key, owner, parties, written_at)
SELECT %[5]d + number, if(n %% 2 = 0, 'ask.opened', 'ask.answered'), '%[1]s', concat('%[1]s-', toString(intDiv(number, %[3]d) + 1)), '', 'session', 'ses_wide',
    toDateTime64('2026-12-01 00:00:00', 3, 'UTC') + toIntervalSecond(intDiv(n, 2) * %[4]d + (n %% 2) * 600),
    concat('{"id":"a', toString(intDiv(n, 2)), '","kind":"question","state":"', if(n %% 2 = 0, 'open', 'answered'), '","asked_of":"bob@example.com"}'),
    '', '%[1]s', '', [], now64(3)
FROM (SELECT number, number %% %[3]d AS n FROM numbers(%[2]d))`, project, issues*2*waits, 2*waits, span/waits, firstEvent+100),
		fmt.Sprintf(`INSERT INTO events.dispatch_events (event_id, type, project, issue_key, artifact_id, actor_kind, actor_id, issued_at, payload, subject, project_key, owner, parties, written_at)
SELECT %[5]d + number, 'comment.created', '%[1]s', key, '', 'user', 'farm@example.com',
    toDateTime64('2026-12-01 00:00:00', 3, 'UTC') + toIntervalSecond(intDiv(n, 2) * %[4]d + (n %% 2) * 900),
    if(n %% 2 = 0, concat('{"id":"', toString(number), '","body":"Stage started: implementer ', lower(key), '-impl-', toString(intDiv(n, 2)), '\\nSession: ses_', toString(intDiv(n, 2)), '\\nModel: m"}'),
        concat('{"id":"', toString(number), '","body":"Stage ended: ', lower(key), '-impl-', toString(intDiv(n, 2)), ', exit 0"}')),
    '', '%[1]s', '', [], now64(3)
FROM (SELECT number, number %% %[3]d AS n, concat('%[1]s-', toString(intDiv(number, %[3]d) + 1)) AS key FROM numbers(%[2]d))`, project, issues*2*visits, 2*visits, span/visits, firstEvent+200000),
	}
}

var edgeFill = []string{
	issuesCreated("EDGE", 9300000, []string{"EDGE-1"}),
	`INSERT INTO events.legion_state_events (deployment, project, state_id, run, seq, first_seq, last_seq, at, more, kind, issue_key, event, project_key, written_at)
SELECT 'edge', 'EDGE', 'edge-store', 'edge-run', n, n, n, toDateTime64(e.1, 3, 'UTC'), 0, 'change', 'EDGE-1',
    concat('{"seq":', toString(n), ',"kind":"change","changes":', e.2, '}'), 'EDGE', now64(3)
FROM (SELECT arrayJoin(arrayZip(range(1, length(edges) + 1), edges)) AS z, z.1 AS n, z.2 AS e FROM (SELECT [
    ('2026-12-01 01:00:00', '[{"field":"claim","role":"implementer","old":null,"new":"working"}]'),
    ('2026-12-01 02:00:00', '[{"field":"claim","role":"implementer","old":"working","new":"idle"}]'),
    ('2026-12-01 02:00:00', '[{"field":"claim","role":"implementer","old":"idle","new":"working"}]'),
    ('2026-12-01 03:15:00', '[{"field":"claim","role":"implementer","old":"working","new":"queued"}]'),
    ('2026-12-01 04:30:00', '[{"field":"claim","role":"tester","old":null,"new":"ready"}]'),
    ('2026-12-01 05:00:00', '[{"field":"claim","role":"tester","old":"ready","new":"working"}]'),
    ('2026-12-01 06:30:00', '[{"field":"claim","role":"implementer","old":"queued","new":"launching"}]'),
    ('2030-01-01 00:00:00', '[{"field":"claim","role":"reviewer","old":null,"new":"working"}]')] AS edges))`,
	`INSERT INTO events.dispatch_records (event_id, type, project, issue_key, actor_kind, actor_id, issued_at, payload, written_at)
SELECT 9300100 + n, 'step.recorded', 'EDGE', 'EDGE-1', 'session', 'legion-daemon:EDGE', toDateTime64(e.1, 3, 'UTC'), e.2, now64(3)
FROM (SELECT arrayJoin(arrayZip(range(1, length(records) + 1), records)) AS z, z.1 AS n, z.2 AS e FROM (SELECT [
    ('2026-12-01 02:30:00', '{"id":"s1","kind":"step","role":"implementer","started_at":"2026-12-01T01:30:00Z","ended_at":"2026-12-01T02:30:00Z","session":"ses_e1","result":"passed"}'),
    ('2026-12-01 04:00:00', '{"id":"s2","kind":"step","role":"implementer","started_at":"2026-12-01T04:00:00Z","ended_at":"2026-12-01T03:30:00Z","session":"ses_e2","result":"passed"}'),
    ('2026-12-01 05:00:00', '{"id":"s3","kind":"step","role":"tester","started_at":"2026-12-01T05:00:00Z","ended_at":"2026-12-01T05:00:00Z","session":"ses_e3","result":"passed"}'),
    ('2026-12-01 09:00:00', '{"id":"s4","kind":"step","role":"reviewer","started_at":"2026-12-01T09:00:00Z","ended_at":"2031-01-01T00:00:00Z","session":"ses_e5","result":"passed"}')] AS records))`,
	`INSERT INTO events.dispatch_events (event_id, type, project, issue_key, artifact_id, actor_kind, actor_id, issued_at, payload, subject, project_key, owner, parties, written_at)
SELECT 9300200 + n, e.2, 'EDGE', 'EDGE-1', '', e.3, e.4, toDateTime64(e.1, 3, 'UTC'), e.5, '', 'EDGE', '', [], now64(3)
FROM (SELECT arrayJoin(arrayZip(range(1, length(events) + 1), events)) AS z, z.1 AS n, z.2 AS e FROM (SELECT [
    ('2026-12-01 06:00:00', 'comment.created', 'user', 'farm@example.com', '{"id":"c1","body":"Stage started: implementer edge-1-impl-1\\nSession: ses_e4\\nModel: m"}'),
    ('2026-12-01 07:00:00', 'comment.created', 'user', 'farm@example.com', '{"id":"c2","body":"Stage ended: edge-1-impl-1, exit 0"}'),
    ('2026-12-01 08:00:00', 'result.recorded', 'session', 'ses_e9', '{"result_id":"r1","issue":"EDGE-1","check_block_id":"c1","check_version":1,"when":"before_merge","verdict":"pass","role":"tester","commit_sha":"abc","request_id":"step/s3","attempt_id":"step/s3/EDGE-1/c1/1","ran":true}')] AS events))`,
	`INSERT INTO events.dispatch_events (event_id, type, project, issue_key, artifact_id, actor_kind, actor_id, issued_at, payload, subject, project_key, owner, parties, written_at)
SELECT 9300300 + n, e.2, 'EDGE', 'EDGE-2', '', 'user', 'ann@example.com', toDateTime64(e.1, 3, 'UTC'),
    concat('{"key":"EDGE-2","status":"', e.3, '","labels":["type:proof"],"blocked_by":[],"assignee":"","title":"t","created_at":"1969-12-31T22:00:00Z"}'),
    '', 'EDGE', '', [], now64(3)
FROM (SELECT arrayJoin(arrayZip(range(1, length(events) + 1), events)) AS z, z.1 AS n, z.2 AS e FROM (SELECT [
    ('1969-12-31 22:00:00', 'issue.created', 'in_progress'),
    ('1969-12-31 23:00:00', 'issue.updated', 'done')] AS events))`,
}
