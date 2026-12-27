package telemetry_test

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTimelineRefreshKeepsFullBatchMemoryBounded(t *testing.T) {
	store := seedTimelineVolume(t)
	light, err := readUnder(t, store, telemetrytest.Schema, refreshSelect(t), refreshPeakBound)
	if err != nil {
		t.Fatalf("the refresh's SELECT of the first batch before the load fixture: %v", err)
	}
	fillTimelineVolume(t, store.Client(telemetrytest.Admin), timelineRefreshLoad...)
	defer logMemoryAtFailure(t, store)
	firstPeak := firstTimelineVolumeRefresh(t, store)
	if firstPeak > refreshPeakBound {
		t.Errorf("the first refresh used %d bytes at its peak, want at most %d", firstPeak, refreshPeakBound)
	}
	if firstPeak*2 < light*3 {
		t.Errorf("control: the full batch used %d bytes at its peak and the refresh's SELECT of it before the load fixture %d, want half as much again: the fixture no longer loads the refresh", firstPeak, light)
	}
}

func TestTheTimelineReadsOneIssueInUnderASecond(t *testing.T) {
	store := seedTimelineVolume(t)
	admin := store.Client(telemetrytest.Admin)

	waitForMerges := func(what string) {
		started := time.Now()
		testwait.Until(t, what, func() (int, bool) {
			merges := count(t, store, "SELECT count() FROM system.merges")
			return merges, merges == 0
		})
		t.Logf("waiting for %s took %s", what, time.Since(started))
	}
	waitForMerges("the fill's merges to end")
	t.Run("IssueRoots", func(t *testing.T) {
		const at = "2026-12-19 09:00:00"
		const issues = "P1-%"
		refreshTreeFacts(t, store)
		if got := timelineRows(t, store, rootsQuery("issue_roots", "P1-9900", at)); got != "P1\tP1-9900\tCH-9901\tCH-9932\t32" {
			t.Errorf("the 32-link tree on the volume store: got %q", got)
		}
		query := rootsQuery("issue_roots", issues, at)
		rows := timelineRows(t, store, "SELECT count() FROM ("+query+")")
		if rows != "1251" {
			t.Fatalf("issue_roots(%s) returned %s rows, want 1251", issues, rows)
		}
		dispatchRow(t, store, liveEvents, 9899999, "project.created", "P1", "", "2026-12-15 09:00:00", `{"visibility":"public"}`)
		for _, bar := range []struct {
			login       telemetry.Login
			query       string
			rows        string
			boundMillis int
		}{
			{telemetrytest.DispatchReader, rootsQuery("issue_roots", "P1-1000", at), "1", 100},
			{telemetrytest.DispatchReader, rootsQuery("issue_roots", issues, at), "1251", 1000},
			{telemetrytest.Reader, rootsQuery("issue_roots_public", "P1-1000", at), "1", 100},
			{telemetrytest.Reader, rootsQuery("issue_roots_public", issues, at), "1251", 1000},
			{telemetrytest.DispatchReader, "SELECT * FROM events.first_starts WHERE project = 'P1' AND issue_key = 'P1-1000'", "1", 100},
			{telemetrytest.DispatchReader, "SELECT * FROM events.first_starts WHERE project = 'P1'", "1250", 1000},
			{telemetrytest.Reader, "SELECT * FROM events.first_starts_public WHERE project = 'P1' AND issue_key = 'P1-1000'", "1", 100},
			{telemetrytest.Reader, "SELECT * FROM events.first_starts_public WHERE project = 'P1'", "1250", 1000},
		} {
			if got := store.Query(t, bar.login, "SELECT count() FROM ("+bar.query+")"); got != bar.rows {
				t.Errorf("%s as %s: %s rows, want %s", bar.query, bar.login.User, got, bar.rows)
				continue
			}
			read := timedRead(t, store, bar.login, bar.query)
			t.Logf("%s as %s: median %d ms, %d rows and %d bytes read", bar.query, bar.login.User, read.median, read.rows, read.bytes)
			if read.median >= bar.boundMillis {
				t.Errorf("%s as %s: median %d ms, want under %d ms", bar.query, bar.login.User, read.median, bar.boundMillis)
			}
		}
	})
	fill := measureTimelineVolumeRefreshes(t, store)

	quietBound := func() int {
		t.Helper()
		return count(t, store, "SELECT count() FROM events.timeline_changes WHERE (changed_at, toString(project), issue_key) >= "+
			"(SELECT max(through) FROM events.issue_timeline_rows)")/10 + 1000
	}
	bound := quietBound()
	refreshTimeline(t, store)
	quiet := refreshReads(t, store)
	t.Logf("a refresh with no new event read %d rows, bound %d", quiet, bound)
	if quiet > bound {
		t.Errorf("a refresh with no new event read %d rows, want at most %d", quiet, bound)
	}
	restore := changedView(t, store, "person_waits", "FROM events.project_default_assignees\n",
		"FROM (SELECT project, event_id, issued_at, JSONExtractString(payload, 'assignee') AS assignee, 1 AS source_rank, 0 AS is_deleted FROM events.dispatch_events "+
			"WHERE issue_key = '' AND type = 'settings.project_default_assignee.updated')\n")
	bound = quietBound()
	refreshTimeline(t, store)
	whole := refreshReads(t, store)
	t.Logf("control: a refresh with no new event over a whole input read %d rows", whole)
	if whole <= bound {
		t.Errorf("control: a refresh over the whole of events.dispatch_events' project events read %d rows, want over %d", whole, bound)
	}
	restore()

	f := newTimelineFixture(t)
	f.event = 95000
	f.comment("TL-1", "2026-12-10T14:25:00Z", farm, "A note.")
	f.send(store)
	refreshTimeline(t, store)
	one := refreshReads(t, store)
	t.Logf("a refresh after one new event of TL-1 read %d rows", one)
	if one*100 >= fill {
		t.Errorf("a refresh after one new event read %d rows, the fill %d: want under a hundredth", one, fill)
	}

	if stored, live := storedAndLive(t, store); stored != live {
		t.Errorf("TL's stored visits and segments differ from the live views':\nstored %s\n  live %s", stored, live)
	}
	f.comment("TL-2", "2026-12-11T09:20:00Z", farm, "Stage started: writer tl-2-writer\nSession: ses_w2\nModel: model-a")
	f.send(store)
	if stored, live := storedAndLive(t, store); stored == live {
		t.Errorf("control: TL's stored visits and segments equal the live views' after a new visit of TL-2 no refresh stored")
	}
	refreshTimeline(t, store)
	if stored, live := storedAndLive(t, store); stored != live {
		t.Errorf("TL's stored visits and segments differ from the live views' after the refresh:\nstored %s\n  live %s", stored, live)
	}

	// Add unrelated scan input only after checking the real refreshes and TL's stored rows.
	noiseStarted := time.Now()
	fillTimelineVolume(t, admin, timelineReadNoise...)
	t.Logf("inserting the read controls' extra rows took %s", time.Since(noiseStarted))
	waitForMerges("the read controls' merges to end")
	readStarted := time.Now()

	views := []string{"issue_timeline", "issue_lives", "issue_state_spans", "person_waits", "stage_visits", "issue_intervals", "issue_events"}
	issueQuery := func(view, issue string) string {
		return "SELECT * FROM events." + view + " WHERE project = 'TL' AND issue_key = '" + issue + "'"
	}
	checkIssueRead := func(view, issue string) {
		t.Helper()
		if _, err := store.Client(telemetrytest.DispatchReader).Query(t.Context(), issueQuery(view, issue)+" FORMAT Null"); err != nil {
			t.Fatalf("read events.%s of %s: %v", view, issue, err)
		}
	}
	readIssue := func(view, issue string) read {
		result := timedRead(t, store, telemetrytest.DispatchReader, issueQuery(view, issue))
		t.Logf("events.%s of %s: median %d ms, %d rows and %d bytes read", view, issue, result.median, result.rows, result.bytes)
		return result
	}
	prunedTL1 := map[string]read{}
	for _, issue := range []string{"TL-1", "TL-2", "TL-9000"} {
		for _, view := range views {
			// Only TL-1's ratios and the stored timeline latency use measurements.
			if issue != "TL-1" && view != "issue_timeline" {
				checkIssueRead(view, issue)
				continue
			}
			pruned := readIssue(view, issue)
			if view == "issue_timeline" && pruned.median >= 1000 {
				t.Errorf("events.issue_timeline of %s: median %d ms, want under 1,000 ms", issue, pruned.median)
			}
			if issue == "TL-1" {
				prunedTL1[view] = pruned
			}
		}
	}
	for _, view := range views {
		pruned := prunedTL1[view]
		whole := timedRead(t, store, telemetrytest.Admin, "SELECT * FROM events."+view+" WHERE concat(project, '/', issue_key) = 'TL/TL-1'")
		t.Logf("control: events.%s of TL-1 by an expression the key cannot use: median %d ms, %d rows read", view, whole.median, whole.rows)
		if pruned.rows*10 >= whole.rows {
			t.Errorf("control: events.%s's read the key cannot prune read %d rows, the pruned read %d: want over 10 times as many", view, whole.rows, pruned.rows)
		}
	}

	const window = "issues = 'TL-%', since = '2026-11-20 00:00:00', until = '2026-12-20 00:00:00'"
	readWindow := func(view string) read {
		read := timedRead(t, store, telemetrytest.DispatchReader, "SELECT * FROM events."+view+"("+window+")")
		t.Logf("events.%s over TL's 30 days: median %d ms, %d bytes read", view, read.median, read.bytes)
		if read.median >= 10_000 {
			t.Errorf("events.%s over TL's 30 days: median %d ms, want under 10,000 ms", view, read.median)
		}
		return read
	}
	line537Timeline(t, store)
	readWindow("issues_finished")
	stored := readWindow("stage_stats")
	readWindow("issue_type_summaries")
	live := timedRead(t, store, telemetrytest.Admin, "SELECT kind, segment, sum(minutes) FROM events.issue_intervals WHERE project = 'TL' GROUP BY kind, segment")
	t.Logf("control: TL's time by segment from the live view read %d bytes, events.stage_stats %d", live.bytes, stored.bytes)
	if stored.bytes*10 >= live.bytes {
		t.Errorf("events.stage_stats over TL read %d bytes, the live view's %d: want under a tenth", stored.bytes, live.bytes)
	}

	// Only this control compares a compact pull-request read with the raw
	// deliveries. Seed its unrelated deliveries after the other comparisons:
	// issue_events joins the delivery store even when it reads one issue.
	// A wide part allocates a compression buffer per column. Bound those
	// buffers for the raw fixture writes without changing what gets read.
	if err := admin.Exec(t.Context(), "ALTER TABLE events.github_deliveries MODIFY SETTING max_compress_block_size = 65536"); err != nil {
		t.Fatalf("bound the delivery fixture's write buffers: %v", err)
	}
	const deliveryBlock = 32768
	for offset := 0; offset < 262144; offset += deliveryBlock {
		fillTimelineVolume(t, admin, fmt.Sprintf(timelineRawDeliveryNoise, offset, deliveryBlock))
	}
	waitForMerges("the raw delivery controls' merges to end")
	pruned := readIssue("issue_pull_requests", "TL-1")
	checkIssueRead("issue_pull_requests", "TL-2")
	checkIssueRead("issue_pull_requests", "TL-9000")
	raw := timedRead(t, store, telemetrytest.Admin, "SELECT d.* FROM events.github_deliveries AS d "+
		"INNER JOIN events.pull_request_credits AS c ON c.repo = d.repository AND c.number = d.number WHERE c.project = 'TL' AND c.issue_key = 'TL-1'")
	t.Logf("control: TL-1's pull requests from events.github_deliveries read %d bytes", raw.bytes)
	if pruned.bytes*10 >= raw.bytes {
		t.Errorf("events.issue_pull_requests of TL-1 read %d bytes, the join over the raw deliveries %d: want under a tenth", pruned.bytes, raw.bytes)
	}
	t.Logf("checking reads and scan controls took %s", time.Since(readStarted))
}

func seedTimelineVolume(t *testing.T) *telemetrytest.Store {
	t.Helper()
	setupStarted := time.Now()
	store := migratedStoreWith(t, telemetrytest.EnvOptions())
	t.Logf("setting up the migrated store and reader took %s", time.Since(setupStarted))
	holdTimelineRefreshes(t, store)
	timelineIssues(t).send(store)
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

func measureTimelineVolumeRefreshes(t *testing.T, store *telemetrytest.Store) (readRows int) {
	t.Helper()
	defer logMemoryAtFailure(t, store)
	firstTimelineVolumeRefresh(t, store)
	refreshStarted := time.Now()
	refreshes := 1 + refreshUntilStored(t, store)
	refreshElapsed := time.Since(refreshStarted)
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
	t.Logf("the stored rows filled in %d refreshes, the %d after the first in %s; they read %d rows and a refresh's peak memory was %d bytes", refreshes, refreshes-1, refreshElapsed, fill, peak)
	if peak > refreshPeakBound {
		t.Errorf("a refresh of the fill used %d bytes at its peak, want at most %d", peak, refreshPeakBound)
	}
	return fill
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

type read struct{ median, rows, bytes int }

func timedRead(t *testing.T, store *telemetrytest.Store, login telemetry.Login, query string) read {
	t.Helper()
	comment := "timeline-" + uuid.NewString()
	settings := " FORMAT Null SETTINGS log_comment = '" + comment + "'"
	if login != telemetrytest.DispatchReader && login != telemetrytest.Reader {
		settings += ", query_plan_join_swap_table = 0"
	}
	for range 3 {
		if _, err := store.Client(login).Query(t.Context(), query+settings); err != nil {
			t.Fatalf("%s as %s: %v", query, login.User, err)
		}
	}
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "SYSTEM FLUSH LOGS"); err != nil {
		t.Fatal(err)
	}
	answer := store.Query(t, telemetrytest.Admin, "SELECT arraySort(groupArray(query_duration_ms))[2], max(read_rows), max(read_bytes), count() "+
		"FROM system.query_log WHERE log_comment = '"+comment+"' AND type = 'QueryFinish'")
	fields := strings.Split(answer, "\t")
	if len(fields) != 4 || fields[3] != "3" {
		t.Fatalf("system.query_log of %q answered %q, want three finished reads", query, answer)
	}
	var figures [3]int
	for i := range figures {
		value, err := strconv.Atoi(fields[i])
		if err != nil {
			t.Fatal(err)
		}
		figures[i] = value
	}
	return read{median: figures[0], rows: figures[1], bytes: figures[2]}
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

// Give the bulk issues varied Dispatch histories. The named controls keep
// their fixed histories, including the 4,000 Dispatch events on TL-9000.
var volumeLoadKeys = fmt.Sprintf(`(
    SELECT number AS issue_no, multiIf(number < %[1]d, 'P1', number < %[2]d, 'ZN', 'TL') AS p,
        concat(p, '-', toString(1000 + multiIf(p = 'P1', 2 * number, p = 'ZN', number - %[1]d, number - %[2]d))) AS k
    FROM numbers(%[3]d)
)`, volumeRootIssues, volumeRootIssues+volumeZNCommentIssues, volumeRootIssues+volumeZNCommentIssues+volumeTLCommentIssues)

// Every changed issue also carries claim changes, worker events, and PR credit.
const volumeChangedKeys = `(
    SELECT p, k, row_number() OVER (ORDER BY p, k) - 1 AS issue_no
    FROM (SELECT DISTINCT toString(project) AS p, issue_key AS k FROM events.timeline_changes)
)`

var timelineRefreshLoad = []string{
	`INSERT INTO events.dispatch_events (event_id, type, project, issue_key, artifact_id, actor_kind, actor_id, issued_at, payload, subject, project_key, owner, parties, written_at)
SELECT 8000000 + n, ['comment.created', 'issue.updated', 'handoff.recorded', 'ask.opened',
        'result.recorded', 'artifact.version', 'comment.created', 'message.created'][number % 8 + 1],
    p, k, '', 'session', concat('ses_volume_', toString(n % 997)),
    toDateTime64('2026-10-25 00:00:00', 3, 'UTC') + toIntervalMillisecond(number * 700),
    multiIf(number % 8 = 1, '{"status":"in_progress","labels":["type:proof"],"blocked_by":[],"assignee":"","title":"t","created_at":"2026-10-25T00:00:00Z"}',
        number % 8 = 2, concat('{"handoff_id":"h', toString(n), '","phase":"implement","version":1}'),
        number % 8 = 3, concat('{"id":"a', toString(n), '","kind":"question","state":"open","asked_of":""}'),
        concat('{"id":"', toString(n), '","body":"Note ', toString(n), ' ', repeat('of the proof work ', 33), '"}')),
    '', p, '', [], now64(3)
FROM (SELECT p, k, number, issue_no * 60 + number AS n FROM ` + volumeLoadKeys + ` AS issues CROSS JOIN numbers(60) AS offsets)`,
	`INSERT INTO events.dispatch_events (event_id, type, project, issue_key, artifact_id, actor_kind, actor_id, issued_at, payload, subject, project_key, owner, parties, written_at)
SELECT 8700000 + issue_no, 'issue.pull_request_attribution_changed', p, k, '', 'session', 'legion-daemon',
    toDateTime64('2026-10-25 00:00:00', 3, 'UTC'),
    concat('{"repo":"theorem-labs/machcsl-riscv-proofs-', toString(issue_no % 50), '","number":',
        toString(1 + intDiv(issue_no, 50)), ',"to":"', k, '"}'), '', p, '', [], now64(3)
FROM ` + volumeChangedKeys + ` WHERE k != 'TL-9000'`,
	`INSERT INTO events.legion_state_events (deployment, project, state_id, run, seq, first_seq, last_seq, at, more, kind, issue_key, event, project_key, written_at)
SELECT 'volume-load', p, 'volume-load', 'volume-run', n, n, n,
    toDateTime64('2026-10-25 00:00:00', 3, 'UTC') + toIntervalSecond(number * 2), 0, 'change', k,
    concat('{"seq":', toString(n), ',"kind":"change","changes":[{"field":"claim","role":"implementer","old":"idle","new":"working"}]}'), p, now64(3)
FROM (SELECT p, k, number, issue_no * 20 + number AS n FROM ` + volumeChangedKeys + ` AS issues CROSS JOIN numbers(20) AS offsets)`,
	`INSERT INTO events.legion_worker_events (deployment, project, run, outbox_key, event_index, kind, issue_key, role, session, at, event, project_key, written_at)
SELECT 'volume-load', p, 'volume-run', toString(issue_no * 10 + number), 0,
    ['launch', 'prompt', 'prompt_result', 'end'][number % 4 + 1], k,
    'implementer', concat('ses_volume_', toString(issue_no % 997)),
    toDateTime64('2026-10-25 00:00:00', 3, 'UTC') + toIntervalSecond(number * 4),
    '{"delivery":"d","send":"s","outcome":"sent","model":"m","start":"fresh"}', p, now64(3)
FROM ` + volumeChangedKeys + ` AS issues CROSS JOIN numbers(10) AS offsets`,
}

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
    multiIf(number = 1, '{"repo":"theorem-labs/machcsl-riscv-proofs-0","number":400,"to":"TL-9000"}',
        number % 10 = 6, '{"status":"in_progress","labels":["type:proof"],"blocked_by":[],"assignee":"ann@example.com","title":"t","created_at":"2026-11-20T00:00:00Z"}',
        number % 10 = 7, concat('{"handoff_id":"h', toString(number), '","phase":"implement","version":1}'),
        number % 10 = 8, concat('{"id":"a', toString(number % 50), '","kind":"question","state":"', if(number % 20 = 8, 'open', 'answered'), '","asked_of":""}'),
        number % 40 = 0, concat('{"id":"', toString(number), '","body":"Stage started: implementer tl-9000-implementer-', toString(number), '\\nSession: ses_9000_', toString(number % 40), '\\nModel: m"}'),
        number % 40 = 20, concat('{"id":"', toString(number), '","body":"Stage ended: tl-9000-implementer-', toString(number - 20), ', exit 0"}'),
        concat('{"id":"', toString(number), '","body":"Note ', toString(number), ' ', repeat('of the proof work ', 33), '"}')),
    '', 'TL', '', [], now64(3)
FROM numbers(` + strconv.Itoa(volumeLongIssueEvents) + `)`,
}

var timelineReadNoise = []string{
	fmt.Sprintf(`INSERT INTO events.legion_state_events (deployment, project, state_id, run, seq, first_seq, last_seq, at, more, kind, issue_key, event, project_key, written_at)
SELECT 'fill', 'ZN', 'fill-store', 'fill-run', number, number, number, toDateTime64('2026-11-01 00:00:00', 3, 'UTC') + toIntervalMillisecond(number * 2000), 0, 'change',
    concat('ZN-', toString(1000 + number %% %d)),
    concat('{"seq":', toString(number), ',"kind":"change","changes":[{"field":"claim","role":"implementer","old":"idle","new":"working"}]}'), 'ZN', now64(3)
FROM numbers(196608)`, volumeZNCommentIssues),
	`INSERT INTO events.issue_timeline_rows (project, issue_key, computed_at)
SELECT 'ZZ', concat('ZZ-', toString(number + 1)), now64(3, 'UTC') FROM numbers(8192)`,
}

const timelineRawDeliveryNoise = `INSERT INTO events.github_deliveries (fact_key, delivery_id, event_id, repository, kind, action, number, received_at, payload, subject, project_key, written_at)
SELECT concat('github.', toString(number)), toString(number), '', concat('theorem-labs/machcsl-riscv-proofs-', toString(number %% 50)),
    if(number %% 3 = 0, 'review', 'pr'), if(number %% 3 = 0, 'submitted', ['opened', 'synchronize', 'labeled', 'enqueued', 'dequeued', 'closed'][number %% 6 + 1]),
    1 + intDiv(number, 50) %% 400, toDateTime64('2026-11-01 00:00:00', 3, 'UTC') + toIntervalSecond(number),
    concat('{"state":"commented","updated_at":"2026-11-02T00:00:00Z","submitted_at":"2026-11-02T00:00:00Z","merged":"false","body":"', repeat('review text ', 50), '"}'),
    '', '', now64(3)
FROM numbers(%d, %d)`

func line537Timeline(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	defer line537Log(t, store)
	const swap = ", query_plan_join_swap_table = 0"
	for _, view := range []string{"issue_timeline", "issue_lives", "issue_state_spans", "issue_pull_requests", "person_waits", "stage_visits", "issue_intervals", "issue_events",
		"issue_timeline_public", "issue_events_public", "stage_visits_public", "issue_intervals_public"} {
		times := 5
		if view == "stage_visits" || view == "issue_intervals" {
			times = 9
		}
		for _, issue := range []string{"TL-1", "TL-9000"} {
			line537Pair(t, store, view+"-"+issue, "SELECT * FROM events."+view+" WHERE project = 'TL' AND issue_key = '"+issue+"'", swap, times)
		}
	}
	for _, view := range []string{"issues_finished", "stage_stats", "issue_type_summaries", "stage_visits", "issue_intervals"} {
		line537Pair(t, store, view+"-project", "SELECT * FROM events."+view+" WHERE project = 'TL'", swap, 2)
	}
	keys := make([]string, 0, 250)
	for n := 1; n <= 250; n++ {
		keys = append(keys, fmt.Sprintf("('TL', 'TL-%d')", n))
	}
	for _, view := range []string{"stage_visits", "issue_intervals"} {
		line537Pair(t, store, view+"-batch", "SELECT * FROM events."+view+" WHERE (project, issue_key) IN ("+strings.Join(keys, ", ")+")", swap, 3)
	}
	for _, view := range []string{"stage_visits", "issue_intervals"} {
		line537Profile(t, store, view, "SELECT * FROM events."+view+" WHERE project = 'TL' AND issue_key = 'TL-1'")
	}
}

var line537Sides = []struct{ name, settings string }{{"on", ""}, {"off", ", optimize_and_compare_chain = 0"}}

func line537Pair(t *testing.T, store *telemetrytest.Store, name, query, settings string, times int) {
	t.Helper()
	var answers []string
	for _, side := range append(line537Sides, line537Sides[0]) {
		got, err := store.Client(telemetrytest.Admin).Query(t.Context(), "SELECT count(), groupBitXor(cityHash64(formatRow('JSONEachRow', *))) FROM ("+query+") SETTINGS max_threads = 2"+settings+side.settings)
		if err != nil {
			got = err.Error()
		}
		answers = append(answers, strings.TrimSpace(got))
	}
	t.Logf("L537 answer %s: on %q, off the same %t, on again the same %t", name, answers[0], answers[1] == answers[0], answers[2] == answers[0])
	for range times {
		for _, side := range line537Sides {
			line537Reads(t, store, name+"-"+side.name, query, settings+side.settings, 1)
		}
	}
}

func line537Reads(t *testing.T, store *telemetrytest.Store, comment, query, settings string, times int) {
	t.Helper()
	for range times {
		if _, err := store.Client(telemetrytest.Admin).Query(t.Context(), query+" FORMAT Null SETTINGS max_threads = 2, log_comment = 'l537-"+comment+"'"+settings); err != nil {
			t.Logf("L537 refused %s: %v", comment, err)
			return
		}
	}
}

func line537Plan(t *testing.T, store *telemetrytest.Store, comment, query string) {
	t.Helper()
	var took []time.Duration
	for range 5 {
		began := time.Now()
		if _, err := store.Client(telemetrytest.Admin).Query(t.Context(), "EXPLAIN PIPELINE "+query); err != nil {
			t.Logf("L537 plan of %s: %v", comment, err)
			return
		}
		took = append(took, time.Since(began))
	}
	slices.Sort(took)
	t.Logf("L537 plan %s: %d ms", comment, took[2].Milliseconds())
}

func line537Profile(t *testing.T, store *telemetrytest.Store, comment, query string) {
	t.Helper()
	line537Reads(t, store, "profile-"+comment, query, line537Sides[1].settings, 12)
	admin := store.Client(telemetrytest.Admin)
	if err := admin.Exec(t.Context(), "SYSTEM FLUSH LOGS"); err != nil {
		t.Logf("L537 flush: %v", err)
		return
	}
	of := "FROM system.trace_log WHERE trace_type = 'CPU' AND query_id IN (SELECT query_id FROM system.query_log WHERE type = 'QueryFinish' AND log_comment = 'l537-profile-" + comment + "')"
	for _, kind := range []struct{ name, frames, limit string }{
		{"within", "arrayJoin(arrayDistinct(arrayMap(x -> demangle(addressToSymbol(x)), trace)))", "170"},
		{"self", "demangle(addressToSymbol(trace[1]))", "30"},
	} {
		answer, err := admin.Query(t.Context(), "SELECT round(100 * count() / (SELECT count() "+of+"), 1) AS share, count(), substring(f, 1, 170) FROM (SELECT "+kind.frames+" AS f "+of+") "+
			"GROUP BY f ORDER BY 2 DESC LIMIT "+kind.limit+" SETTINGS allow_introspection_functions = 1")
		if err != nil {
			t.Logf("L537 profile %s: %v", comment, err)
			return
		}
		for line := range strings.Lines(answer) {
			t.Logf("L537 %s %s %s", kind.name, comment, strings.TrimSpace(line))
		}
	}
}

func line537Log(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	admin := store.Client(telemetrytest.Admin)
	if err := admin.Exec(t.Context(), "SYSTEM FLUSH LOGS"); err != nil {
		t.Logf("L537 flush: %v", err)
	}
	answer, err := admin.Query(t.Context(), "SELECT log_comment, count(), min(query_duration_ms), quantileExact(0.5)(query_duration_ms), max(query_duration_ms), "+
		"intDiv(quantileExact(0.5)(ProfileEvents['OSCPUVirtualTimeMicroseconds']), 1000), max(read_rows), max(read_bytes), max(memory_usage) "+
		"FROM system.query_log WHERE log_comment LIKE 'l537-%' AND type = 'QueryFinish' GROUP BY log_comment ORDER BY min(event_time_microseconds)")
	if err != nil {
		t.Logf("L537 log: %v", err)
	}
	for line := range strings.Lines(answer) {
		t.Logf("L537 read %q", strings.TrimSpace(line))
	}
}
