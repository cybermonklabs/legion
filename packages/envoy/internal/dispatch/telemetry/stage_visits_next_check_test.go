package telemetry_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/eventstoreaccess"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

const checkStepsFormer = "20261227063000_check_attempt_request_fields.up.sql"

const checkStepsColumns = "* EXCEPT (age_minutes)"

var (
	nextCheckControls = []viewControl{
		{"counts the results of one check at one time as one", []string{"least(-n.3, 2)", "1"}, ""},
		{"takes a result of the instant the visit ended", []string{"(k, ended, toInt64(j)", "(k, ended - INTERVAL 1 MILLISECOND, toInt64(j)"}, ""},
		{"takes the next result of any check", []string{" AND n.1 = e.1", ""}, ""},
	}
	checkJoinControls = []viewControl{
		{"joins a result to the oldest visit that holds it", []string{"arrayLastIndex((started_at", "arrayFirstIndex((started_at"}, "stage_visit_lists"},
		{"gives a visit its results newest first", []string{"arraySort(r -> (r.1, r.2), ", "arraySort(r -> (r.1, r.2 > 0, -toInt64(r.2)), "}, "stage_visit_lists"},
		{"makes one check run of all the results that joined no visit", []string{"arraySplit(x -> x.2 = 1, ", "arraySplit(x -> x.2 = 0, "}, "stage_visit_lists"},
	}
)

func TestStageVisitsHoldTheFormerViewsChecks(t *testing.T) {
	store := checkStepsStore(t, false)
	viewMatchesFormer(t, store, "stage_visits", checkStepsFormer, checkStepsColumns, "NXT", checkJoinControls)
	const query = "SELECT countIf(started_at IS NULL AND notEmpty(checks)) > 0, countIf(started_at IS NOT NULL AND notEmpty(checks)) > 0, uniqExact(stage), sum(length(checks)) " +
		"FROM events.stage_visits_former WHERE project = 'NXT'"
	if got, want := store.Query(t, telemetrytest.Admin, query), "1\t1\t4\t384"; got != want {
		t.Errorf("NXT's visits (check runs, visits with results, stages, results): got %q, want %q", got, want)
	}
}

func TestStageVisitsGiveTheFormerViewsNextChecks(t *testing.T) {
	store := checkStepsStore(t, false)
	viewMatchesFormer(t, store, "stage_visits", checkStepsFormer, checkStepsColumns, "NXT", nextCheckControls)
	nextCheckStates(t, store, "stage_visits_former", "next_check")
	nextCheckStates(t, store, "stage_visits_former", "public_next_check")
	if got := count(t, store, "SELECT countIf(next_check != public_next_check) FROM events.stage_visits_former WHERE project = 'NXT'"); got == 0 {
		t.Error("no visit of NXT has a private project's result as its next check")
	}
}

func TestPublicStageVisitsGiveTheFormerViewsNextChecks(t *testing.T) {
	store := checkStepsStore(t, true)
	refreshTimeline(t, store)
	viewMatchesFormer(t, store, "stage_visits_public", checkStepsFormer, checkStepsColumns, "NXT", nextCheckControls)
	nextCheckStates(t, store, "stage_visits_public_former", "next_check")
}

func TestACheckHeavyIssuesVisitsReadInMemoryThatFollowsTheirSum(t *testing.T) {
	const visits, results = 300, 3000
	store := migratedStoreNoReader(t)
	holdTimelineRefreshes(t, store)
	if err := telemetry.StoreSnapshot(t.Context(), store.Client(telemetrytest.Schema), []telemetry.Visibility{
		{Project: "HVY", EventID: 1, Visibility: model.ProjectPublic}}); err != nil {
		t.Fatal(err)
	}
	for _, statement := range checkHeavyFill(visits, results) {
		if err := store.Client(telemetrytest.Admin).Exec(t.Context(), statement); err != nil {
			t.Fatalf("fill HVY: %v", err)
		}
	}
	bounded := func(what, view string, login eventstoreaccess.Login, query string, limit int) {
		t.Helper()
		restore := viewInPlace(t, store, view, checkStepsFormer)
		memory, err := readUnder(t, store, login, query, limit)
		t.Logf("control: %s with the former events.%s: %d bytes at its peak, %v", what, view, memory, err)
		if !eventstoreaccess.IsCode(err, 241) {
			t.Errorf("control: %s with the former events.%s under max_memory_usage %d answered %v, want its memory limit (code 241)", what, view, limit, err)
		}
		restore()
		memory, err = readUnder(t, store, login, query, limit)
		t.Logf("%s: %d bytes at its peak", what, memory)
		if err != nil {
			t.Errorf("%s under max_memory_usage %d: %v", what, limit, err)
		}
	}
	bounded("the refresh's SELECT", "stage_visits", telemetrytest.Schema, refreshSelect(t), 384<<20)
	refreshTimeline(t, store)
	const stored = "SELECT count(), sum(length(checks)) FROM events.stage_visits_public WHERE project = 'HVY'"
	if got, want := store.Query(t, telemetrytest.Reader, stored), fmt.Sprintf("%d\t%d", visits, results); got != want {
		t.Fatalf("HVY-1's stored visits and their results: got %q, want %q", got, want)
	}
	bounded("legion_reader's read of HVY", "stage_visits_public", telemetrytest.Reader,
		"SELECT issue_key, vid, started_at, ended_at FROM events.stage_visits_public WHERE project = 'HVY'", 64<<20)
}

func checkHeavyFill(visits, results int) []string {
	return []string{
		issuesCreated("HVY", 9500000, []string{"HVY-1"}),
		fmt.Sprintf(`INSERT INTO events.dispatch_records (event_id, type, project, issue_key, actor_kind, actor_id, issued_at, payload, written_at)
SELECT 9500100 + number, 'step.recorded', 'HVY', 'HVY-1', 'session', 'legion-daemon:HVY', started,
    concat('{"id":"', toString(number), '","kind":"step","role":"tester","session":"ses_', toString(number), '","attempt":1,"result":"passed","started_at":"',
        formatDateTime(started, '%%FT%%TZ'), '","ended_at":"', formatDateTime(started + INTERVAL 30 MINUTE, '%%FT%%TZ'), '"}'), now64(3)
FROM (SELECT number, toDateTime64('2026-12-01 01:00:00', 3, 'UTC') + toIntervalHour(number) AS started FROM numbers(%d))`, visits),
		fmt.Sprintf(`INSERT INTO events.dispatch_events (event_id, type, project, issue_key, artifact_id, actor_kind, actor_id, issued_at, payload, subject, project_key, owner, parties, written_at)
SELECT 9600000 + number, 'result.recorded', 'HVY', 'HVY-1', '', 'session', concat('ses_', toString(visit)),
    toDateTime64('2026-12-01 01:01:00', 3, 'UTC') + toIntervalHour(visit) + toIntervalSecond(place * 10),
    concat('{"result_id":"', toString(generateUUIDv4(number)), '","issue":"HVY-1","check_block_id":"check-', toString(place),
        '","check_version":1,"when":"before_merge","verdict":"pass","role":"tester","commit_sha":"', lower(hex(SHA1(toString(intDiv(visit, 3))))),
        '","request_id":"step/', toString(visit), '","attempt_id":"step/', toString(visit), '/HVY-1/check-', toString(place), '/1","ran":true}'),
    '', 'HVY', '', [], now64(3)
FROM (SELECT number, number %% %[1]d AS visit, intDiv(number, %[1]d) AS place FROM numbers(%[2]d))`, visits, results),
	}
}

func nextCheckStates(t *testing.T, store *telemetrytest.Store, view, column string) {
	t.Helper()
	query := strings.ReplaceAll("SELECT arraySort(groupUniqArray(next.state)), countIf(next.id LIKE 'step/%') > 0, countIf(next.id LIKE 'result-%') > 0 "+
		"FROM events."+view+" WHERE project = 'NXT'", "next.", column+".")
	if got, want := store.Query(t, telemetrytest.Admin, query), "['ambiguous','linked','no_head','none','open']\t1\t1"; got != want {
		t.Errorf("%s of events.%s of NXT (its states, links by attempt, links by result): got %q, want %q", column, view, got, want)
	}
}

func checkStepsStore(t *testing.T, allRunsPublic bool) *telemetrytest.Store {
	t.Helper()
	store := migratedStoreNoReader(t)
	holdTimelineRefreshes(t, store)
	if err := telemetry.StoreSnapshot(t.Context(), store.Client(telemetrytest.Schema), []telemetry.Visibility{
		{Project: "NXT", EventID: 1, Visibility: model.ProjectPublic}, {Project: "HID", EventID: 1, Visibility: model.ProjectPrivate}}); err != nil {
		t.Fatal(err)
	}
	for _, statement := range checkStepsFill(allRunsPublic) {
		if err := store.Client(telemetrytest.Admin).Exec(t.Context(), statement); err != nil {
			t.Fatalf("fill NXT: %v", err)
		}
	}
	return store
}

func checkStepsFill(allRunsPublic bool) []string {
	runSession := "if(s = 3, '', concat('ses_', toString(s)))"
	if allRunsPublic {
		runSession = "concat('ses_', toString(s))"
	}
	return []string{
		issuesCreated("NXT", 9400000, strings.Fields("NXT-1 NXT-2 NXT-3 NXT-4 NXT-5 NXT-6 NXT-7 NXT-8")),
		strings.ReplaceAll(`INSERT INTO events.dispatch_records (event_id, type, project, issue_key, actor_kind, actor_id, issued_at, payload, written_at, project_key, run_session, run_project)
SELECT 9400100 + number, 'step.recorded', 'NXT', key, 'session', 'legion-daemon:NXT', started,
    concat('{"id":"', key, '-', toString(s), '","kind":"step","role":"', ['tester', 'reviewer', 'implementer'][s % 3 + 1],
        '","session":"', RUN_SESSION, '","attempt":1,"started_at":"', formatDateTime(started, '%FT%TZ'), '"',
        if(s = 7, '', concat(',"result":"passed","ended_at":"', formatDateTime(started + toIntervalMinute(if(s % 4 = 0, 210, 30)), '%FT%TZ'), '"')), '}'),
    now64(3), 'NXT', RUN_SESSION, 'NXT'
FROM (SELECT number, number % 8 AS s, concat('NXT-', toString(intDiv(number, 8) + 1)) AS key,
    toDateTime64('2026-12-01 01:00:00', 3, 'UTC') + toIntervalHour(s) AS started FROM numbers(64))`, "RUN_SESSION", runSession),
		`INSERT INTO events.dispatch_events (event_id, type, project, issue_key, artifact_id, actor_kind, actor_id, issued_at, payload, subject, project_key, owner, parties, written_at, actor_projects)
SELECT 9400200 + number, 'result.recorded', check_project, concat(check_project, '-1'), '', if(recorder = 7, 'user', 'session'),
    multiIf(recorder = 7, 'ann@example.com', recorder = 6, 'ses_other', concat('ses_', toString(if(recorder = 4, intDiv(s, 4) * 4, s)))),
    toDateTime64('2026-12-01 01:00:00', 3, 'UTC') + toIntervalMinute(slot * 10),
    concat('{"result_id":"result-', toString(number), '","issue":"NXT-', toString(intDiv(number, 48) + 1), '","check_block_id":"', if(h % 2 = 0, 'unit', 'live'),
        '","check_version":1,"when":"before_merge","verdict":"pass","role":"', if(recorder >= 5, '', ['tester', 'reviewer', 'implementer'][s % 3 + 1]),
        '","commit_sha":"', ['h1', 'h2', 'h1', ''][intDiv(h, 2) % 4 + 1], '"',
        if(intDiv(h, 8) % 2 = 0, '', concat(',"request_id":"step/', toString(s), '","attempt_id":"step/', toString(s), '/', toString(number), '","ran":true')), '}'),
    '', check_project, '', [], now64(3), ['NXT']
FROM (SELECT number, cityHash64(number) AS h, toInt32(intDiv(h, 16) % 51) - 3 AS slot, intDiv(greatest(slot, 0), 6) AS s, intDiv(h, 816) % 8 AS recorder,
    if(intDiv(h, 6528) % 4 = 0, 'HID', 'NXT') AS check_project FROM numbers(8 * 48))`,
	}
}
