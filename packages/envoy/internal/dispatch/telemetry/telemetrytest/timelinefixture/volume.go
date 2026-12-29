package timelinefixture

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func seedTimelineVolume(t *testing.T) *telemetrytest.Store {
	t.Helper()
	setupStarted := time.Now()
	store := migratedStoreWith(t, telemetrytest.EnvOptions())
	t.Logf("setting up the migrated store and reader took %s", time.Since(setupStarted))
	holdTimelineRefreshes(t, store)
	needViews(t, store, timelineRefresh)
	TimelineIssues(t).Send(store)
	admin := store.Client(telemetrytest.Admin)
	if err := admin.Exec(t.Context(), `INSERT INTO events.issue_facts (event_id, type, project, issue_key, issued_at, payload)
SELECT 9900000 + number, 'issue.created', if(number = 0, 'P1', 'CH') AS p,
    concat(p, '-', toString(9900 + number)), toDateTime64('2026-12-15 09:00:00', 3, 'UTC'),
    concat('{"labels":[],"parent":"', if(number = 32, '', concat('CH-', toString(9901 + number))), '"}')
FROM numbers(33)`); err != nil {
		t.Fatal(err)
	}
	fillStarted := time.Now()
	fillTimelineVolume(t, admin, timelineVolume...)
	fillTimelineVolume(t, admin, timelineProjectNoise)
	t.Logf("inserting the volume fixture took %s", time.Since(fillStarted))
	if got := count(t, store, "SELECT count() FROM events.dispatch_events"); got < volumeDispatchRows {
		t.Fatalf("events.dispatch_events holds %d rows, want at least %d", got, volumeDispatchRows)
	}
	if got := count(t, store, "SELECT count() FROM events.dispatch_events WHERE project = 'TL' AND issue_key = 'TL-9000'"); got != volumeLongIssueEvents {
		t.Fatalf("TL-9000 holds %d Dispatch events, want %d", got, volumeLongIssueEvents)
	}
	return store
}

const refreshPeakBound = 687_194_767

const volumeStoredRows = "SELECT count() FROM events.issue_timeline_rows FINAL"

func firstTimelineVolumeRefresh(t *testing.T, store *telemetrytest.Store) (peak int) {
	t.Helper()
	if got := count(t, store, "SELECT uniqExact(project, issue_key) FROM events.timeline_changes"); got != volumeChangedIssues {
		t.Fatalf("the fill changed %d distinct issues, want %d", got, volumeChangedIssues)
	}
	if got := count(t, store, volumeStoredRows); got != 0 {
		t.Fatalf("the store holds %d timeline rows before the first refresh, want none", got)
	}
	testwait.Until(t, "the newest change past the refresh's 10-second margin", func() (string, bool) {
		got := store.Query(t, telemetrytest.Admin, "SELECT now64(3, 'UTC') > max(changed_at) + INTERVAL 10 SECOND FROM events.timeline_changes")
		return got, got == "1"
	})
	t.Logf("the server's memory before the fill's refreshes: %s", storeMemory(t, store))
	refreshReads(t, store)
	refreshTimeline(t, store)
	stored := count(t, store, volumeStoredRows)
	if stale := staleIssues(t, store); stored == 0 || stale == 0 || stored+stale != volumeChangedIssues {
		t.Fatalf("the first refresh stored %d distinct issues and left %d stale, want a batch stored and the rest of the %d stale", stored, stale, volumeChangedIssues)
	}
	peak = refreshPeak(t, store)
	t.Logf("the first refresh's batch of %d issues peaked at %d bytes", stored, peak)
	return peak
}

// VolumeFill is what the fill's refreshes measured (checkTimelineVolumeFill): the rows they read,
// a refresh's peak memory in bytes, and the number of refreshes.
type VolumeFill struct{ ReadRows, Peak, Refreshes int }

// checkTimelineVolumeFill checks the store after the fill's refreshes (the first, by
// firstTimelineVolumeRefresh, and the rest until no issue was stale, which took elapsed): every
// changed issue stored, the query log's count of the refreshes, and their peak memory.
func checkTimelineVolumeFill(t *testing.T, store *telemetrytest.Store, refreshes int, elapsed time.Duration) VolumeFill {
	t.Helper()
	if got := count(t, store, volumeStoredRows); got != volumeChangedIssues {
		t.Fatalf("%d refreshes stored %d distinct issues, want all %d", refreshes, got, volumeChangedIssues)
	}
	if got := count(t, store, "SELECT uniqExact(project, issue_key) FROM events.timeline_changes "+
		"WHERE (project, issue_key) NOT IN (SELECT project, issue_key FROM events.issue_timeline_rows FINAL)"); got != 0 {
		t.Fatalf("%d refreshes left %d changed issues without a stored row", refreshes, got)
	}
	peak := refreshPeak(t, store)
	if got := count(t, store, "SELECT count() FROM system.query_log WHERE type = 'QueryFinish' "+refreshLogSinceMark); got != refreshes || peak <= 0 {
		t.Fatalf("the query log holds %d refresh inserts with a peak of %d bytes, want %d and a measured peak", got, peak, refreshes)
	}
	fill := refreshReads(t, store)
	t.Logf("the stored rows filled in %d refreshes, the %d after the first in %s; they read %d rows and a refresh's peak memory was %d bytes", refreshes, refreshes-1, elapsed, fill, peak)
	if peak > refreshPeakBound {
		t.Errorf("a refresh of the fill used %d bytes at its peak, want at most %d", peak, refreshPeakBound)
	}
	return VolumeFill{ReadRows: fill, Peak: peak, Refreshes: refreshes}
}

func logMemoryAtFailure(t *testing.T, store *telemetrytest.Store) {
	if t.Failed() {
		t.Logf("the server's memory at the failure: %s; the refreshes' peak since the last read: %d bytes", storeMemory(t, store), refreshPeak(t, store))
	}
}

const volumeFixtureLogComment = "timeline-volume-fixture"

const refreshLogSinceMark = "AND query_kind = 'Insert' AND query LIKE 'INSERT INTO events.issue_timeline_rows%' " +
	"AND log_comment != '" + volumeFixtureLogComment + "' " +
	"AND event_time_microseconds > (SELECT ifNull(max(event_time_microseconds), toDateTime64(0, 6)) " +
	"FROM system.query_log WHERE query LIKE 'SELECT ''refresh mark''%' AND type = 'QueryFinish')"

func refreshReads(t *testing.T, store *telemetrytest.Store) int {
	t.Helper()
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "SYSTEM FLUSH LOGS"); err != nil {
		t.Fatal(err)
	}
	rows := count(t, store, "SELECT sum(read_rows) FROM system.query_log WHERE type = 'QueryFinish' "+refreshLogSinceMark)
	store.Query(t, telemetrytest.Admin, "SELECT 'refresh mark'")
	return rows
}

func refreshPeak(t *testing.T, store *telemetrytest.Store) int {
	t.Helper()
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "SYSTEM FLUSH LOGS"); err != nil {
		t.Fatal(err)
	}
	return count(t, store, "SELECT max(memory_usage) FROM system.query_log WHERE type IN ('QueryFinish', 'ExceptionWhileProcessing') "+refreshLogSinceMark)
}

func storeMemory(t *testing.T, store *telemetrytest.Store) string {
	t.Helper()
	return store.Query(t, telemetrytest.Admin, "SELECT arrayStringConcat(arrayConcat("+
		"(SELECT groupArray(concat(metric, ' ', formatReadableSize(value))) FROM system.metrics WHERE metric IN ('MemoryTracking', 'MergesMutationsMemoryTracking')), "+
		"(SELECT groupArray(concat(metric, ' ', formatReadableSize(value))) FROM (SELECT metric, value FROM system.asynchronous_metrics "+
		"WHERE (metric = 'MemoryResident' OR metric LIKE '%CacheBytes' OR metric LIKE 'jemalloc.%allocated' OR metric = 'jemalloc.resident') AND value > 0 ORDER BY value DESC)), "+
		"[concat('primary keys ', formatReadableSize((SELECT sum(primary_key_bytes_in_memory_allocated) FROM system.parts WHERE active)))]), '; ')")
}

func fillTimelineVolume(t *testing.T, admin *telemetry.Client, statements ...string) {
	t.Helper()
	const settings = "\nSETTINGS max_block_size = 16384, max_insert_block_size = 16384, min_insert_block_size_rows = 16384, max_threads = 1, " +
		"log_comment = '" + volumeFixtureLogComment + "'"
	for i, statement := range statements {
		if err := admin.Exec(t.Context(), statement+settings); err != nil {
			firstLine, _, _ := strings.Cut(statement, "\n")
			t.Fatalf("fill the store: statement %d of %d (%s): %v", i+1, len(statements), firstLine, err)
		}
	}
}

const (
	volumeRootIssues       = 1250
	volumeZNCommentIssues  = 583
	volumeTLCommentIssues  = 128
	volumeCommentsPerIssue = 128
	volumeLongIssueEvents  = 4000
	volumeP1ZNComments     = (volumeRootIssues + volumeZNCommentIssues) * volumeCommentsPerIssue
	volumeTLComments       = volumeTLCommentIssues * volumeCommentsPerIssue
	volumeChangedIssues    = 2001
	// Issue-less Dispatch rows make the whole-input control read past its
	// bound without adding work to the refresh's 2,001 changed issues.
	volumeProjectEvents = 16_384
	volumeDispatchRows  = volumeRootIssues + volumeP1ZNComments + volumeTLComments + volumeLongIssueEvents + volumeProjectEvents
)

var timelineProjectNoise = fmt.Sprintf(`INSERT INTO events.dispatch_events (event_id, type, project, issue_key, artifact_id, actor_kind, actor_id, issued_at, payload, subject, project_key, owner, parties, written_at)
SELECT 1000000 + number, 'project.updated', 'BULK', '', '', 'session', 'legion-daemon',
    toDateTime64('2026-11-01 00:00:00', 3, 'UTC'), '{"key":"BULK","name":"Volume controls"}', '', 'BULK', '', [], now64(3)
FROM numbers(%d)`, volumeProjectEvents)

var timelineVolume = []string{
	fmt.Sprintf(`INSERT INTO events.dispatch_events (event_id, type, project, issue_key, artifact_id, actor_kind, actor_id, issued_at, payload, subject, project_key, owner, parties, written_at)
SELECT 4000000 + number, 'issue.created', 'P1', concat('P1-', toString(1000 + 2 * number)), '', 'user', 'farm@example.com',
    toDateTime64('2026-11-01 00:00:00', 3, 'UTC'),
    '{"status":"in_progress","labels":["type:proof"],"blocked_by":[],"assignee":"","title":"t","created_at":"2026-11-01T00:00:00Z"}',
    '', 'P1', '', [], now64(3)
FROM numbers(%d)`, volumeRootIssues),
	fmt.Sprintf(`INSERT INTO events.dispatch_events (event_id, type, project, issue_key, artifact_id, actor_kind, actor_id, issued_at, payload, subject, project_key, owner, parties, written_at)
SELECT 5000000 + number, 'comment.created', if(i < %[1]d, 'P1', 'ZN') AS p,
    concat(p, '-', toString(if(i < %[1]d, 1000 + 2 * i, 1000 + i - %[1]d))), '', 'user', 'farm@example.com',
    toDateTime64('2026-11-01 00:01:00', 3, 'UTC') + toIntervalMillisecond(number),
    concat('{"id":"', toString(number), '","body":"A note."}'), '', p, '', [], now64(3)
FROM (SELECT number, intDiv(number, %[2]d) AS i FROM numbers(%[3]d))`, volumeRootIssues, volumeCommentsPerIssue, volumeP1ZNComments),
	// The live TL project query reads these note bodies, but they add no stage visits.
	fmt.Sprintf(`INSERT INTO events.dispatch_events (event_id, type, project, issue_key, artifact_id, actor_kind, actor_id, issued_at, payload, subject, project_key, owner, parties, written_at)
SELECT 7000000 + number, 'comment.created', 'TL', concat('TL-', toString(1000 + intDiv(number, %d))), '', 'user', 'farm@example.com',
    toDateTime64('2026-11-20 00:00:00', 3, 'UTC') + toIntervalMillisecond(number),
    concat('{"id":"', toString(number), '","body":"Note ', toString(number), ' ', repeat('of the proof work ', 33), '"}'),
    '', 'TL', '', [], now64(3)
FROM numbers(%d)`, volumeCommentsPerIssue, volumeTLComments),
	`INSERT INTO events.dispatch_events (event_id, type, project, issue_key, artifact_id, actor_kind, actor_id, issued_at, payload, subject, project_key, owner, parties, written_at)
SELECT 6000000 + number,
    multiIf(number = 1, 'issue.pull_request_attribution_changed',
        number % 10 < 6, 'comment.created', number % 10 = 6, 'issue.updated', number % 10 = 7, 'handoff.recorded', number % 10 = 8, 'ask.opened', 'result.recorded'),
    'TL', 'TL-9000', '', 'session', concat('ses_9000_', toString(number % 40)),
    toDateTime64('2026-11-20 00:00:00', 3, 'UTC') + toIntervalSecond(number * 600),
    multiIf(number = 1, '{"repo":"example/proofs-0","number":400,"to":"TL-9000"}',
        number % 10 = 6, '{"status":"in_progress","labels":["type:proof"],"blocked_by":[],"assignee":"ann@example.com","title":"t","created_at":"2026-11-20T00:00:00Z"}',
        number % 10 = 7, concat('{"handoff_id":"h', toString(number), '","phase":"implement","version":1}'),
        number % 10 = 8, concat('{"id":"a', toString(number % 50), '","kind":"question","state":"', if(number % 20 = 8, 'open', 'answered'), '","asked_of":""}'),
        number % 40 = 0, concat('{"id":"', toString(number), '","body":"Stage started: implementer tl-9000-implementer-', toString(number), '\\nSession: ses_9000_', toString(number % 40), '\\nModel: m"}'),
        number % 40 = 20, concat('{"id":"', toString(number), '","body":"Stage ended: tl-9000-implementer-', toString(number - 20), ', exit 0"}'),
        concat('{"id":"', toString(number), '","body":"Note ', toString(number), ' ', repeat('of the proof work ', 33), '"}')),
    '', 'TL', '', [], now64(3)
FROM numbers(` + strconv.Itoa(volumeLongIssueEvents) + `)`,
}
