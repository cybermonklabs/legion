package telemetry_test

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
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
		const (
			treeFactRowsGranule  = 256
			treeFactRowsPerIssue = 2
			newestSnapshotLookup = 64
		)
		for _, bar := range []struct {
			login  telemetry.Login
			query  string
			issues int
		}{
			{telemetrytest.DispatchReader, rootsQuery("issue_roots", "P1-1000", at), 1},
			{telemetrytest.DispatchReader, rootsQuery("issue_roots", issues, at), 1251},
			{telemetrytest.Reader, rootsQuery("issue_roots_public", "P1-1000", at), 1},
			{telemetrytest.Reader, rootsQuery("issue_roots_public", issues, at), 1251},
			{telemetrytest.DispatchReader, "SELECT * FROM events.first_starts WHERE project = 'P1' AND issue_key = 'P1-1000'", 1},
			{telemetrytest.DispatchReader, "SELECT * FROM events.first_starts WHERE project = 'P1'", 1250},
			{telemetrytest.Reader, "SELECT * FROM events.first_starts_public WHERE project = 'P1' AND issue_key = 'P1-1000'", 1},
			{telemetrytest.Reader, "SELECT * FROM events.first_starts_public WHERE project = 'P1'", 1250},
		} {
			if got := store.Query(t, bar.login, "SELECT count() FROM ("+bar.query+")"); got != strconv.Itoa(bar.issues) {
				t.Errorf("%s as %s: %s rows, want %d", bar.query, bar.login.User, got, bar.issues)
				continue
			}
			read := timedRead(t, store, bar.login, bar.query)
			bound := bar.issues*treeFactRowsPerIssue + 2*treeFactRowsGranule + newestSnapshotLookup
			t.Logf("%s as %s: median %d ms, %d rows (at most %d) and %d bytes read", bar.query, bar.login.User, read.median, read.rows, bound, read.bytes)
			if read.rows > bound {
				t.Errorf("%s as %s read %d rows, want at most %d", bar.query, bar.login.User, read.rows, bound)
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

	if err := store.Client(telemetrytest.Schema).Exec(t.Context(), line513View); err != nil {
		t.Fatalf("L513 view: %v", err)
	}
	stopLoops := line513Loops(t)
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
	const (
		timelineRowsGranule = 256
		timelineRowsBound   = 4 * timelineRowsGranule
		timelineRowBytes    = 256
	)
	prunedTL1 := map[string]read{}
	for _, issue := range []string{"TL-1", "TL-2", "TL-9000"} {
		for _, view := range views {
			if issue != "TL-1" && view != "issue_timeline" {
				checkIssueRead(view, issue)
				continue
			}
			pruned := readIssue(view, issue)
			if view == "issue_timeline" {
				if pruned.rows > timelineRowsBound || pruned.bytes > timelineRowsBound*timelineRowBytes {
					t.Errorf("events.issue_timeline of %s read %d rows and %d bytes, want at most %d and %d", issue, pruned.rows, pruned.bytes, timelineRowsBound, timelineRowsBound*timelineRowBytes)
				}
				if pruned.median >= 1000 {
					t.Errorf("events.issue_timeline of %s: median %d ms, want under 1,000 ms", issue, pruned.median)
				}
			}
			if issue == "TL-1" {
				prunedTL1[view] = pruned
			}
		}
	}
	stopLoops()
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

const line513Side = "head"

func line513Loops(t *testing.T) func() {
	t.Helper()
	count, err := strconv.Atoi(os.Getenv("L513_LOOPS"))
	if err != nil {
		t.Fatalf("L513_LOOPS: %v", err)
	}
	var busy []*exec.Cmd
	for range count {
		loop := exec.Command("sh", "-c", "while :; do :; done")
		if err := loop.Start(); err != nil {
			t.Fatalf("L513 busy loop: %v", err)
		}
		busy = append(busy, loop)
	}
	t.Logf("L513 side=%s loops=%d", line513Side, len(busy))
	stop := sync.OnceFunc(func() {
		for _, loop := range busy {
			_ = loop.Process.Kill()
			_ = loop.Wait()
		}
	})
	t.Cleanup(stop)
	return stop
}

const line513View = `CREATE OR REPLACE VIEW events.issue_intervals
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
WITH
    now64(3, 'UTC') AS as_of,
    toDateTime64('2200-01-01 00:00:00', 3, 'UTC') AS no_end,
    'Tuple(from_at DateTime64(3, \'UTC\'), to_at DateTime64(3, \'UTC\'), rank UInt8, kind String, segment String, person String, ref String, detail String)' AS claim_row,
    'Tuple(from_at DateTime64(3, \'UTC\'), to_at DateTime64(3, \'UTC\'))' AS span_row,
    'Tuple(role String, state String, started_at DateTime64(3, \'UTC\'), ended_at Nullable(DateTime64(3, \'UTC\')))' AS state_row,
    'Tuple(started_at DateTime64(3, \'UTC\'), ended_at Nullable(DateTime64(3, \'UTC\')), value String, role String)' AS phase_row,
    'Tuple(started_at DateTime64(3, \'UTC\'), ended_at Nullable(DateTime64(3, \'UTC\')), step String)' AS gate_row,
    'Tuple(kind String, segment String, state String, person String, detail String, ref String)' AS label_row
SELECT project, issue_key, issue_type, toUInt32(k) AS position,
    piece_from AS from_at, piece_to AS to_at,
    dateDiff('millisecond', piece_from, piece_to) / 60000 AS minutes,
    piece_label.kind AS kind, piece_label.segment AS segment, piece_label.state AS state, piece_label.person AS person,
    piece_label.detail AS detail, piece_label.ref AS ref, NOT done AND k = pieces AS open
FROM (
        SELECT project, issue_key, issue_type, done, labels, pieces_from,
            if(empty(pieces_from), pieces_from, arrayPushBack(arrayPopFront(pieces_from), cuts[-1])) AS pieces_to,
            length(labels) AS pieces
        FROM (
        SELECT project, issue_key, issue_type, done, cuts,
            arrayFilter((cut, first) -> first, arrayPopBack(cuts), firsts) AS pieces_from,
            arrayFilter((label, first) -> first, raw_labels, firsts) AS labels
        FROM (
        SELECT project, issue_key, issue_type, done, cuts, raw_labels,
            -- A piece starts where its label differs from the piece's before it; it runs to the
            -- next piece's start, the last to the last cut.
            arrayMap((label, previous, j) -> j = 1 OR label != previous, raw_labels, arrayShiftRight(raw_labels, 1), arrayEnumerate(raw_labels)) AS firsts
        FROM (
        SELECT project, issue_key, issue_type, done, cuts,
            arrayMap(x -> x.2, arraySort(x -> x.1, arrayFilter(x -> x.1 > 0,
                arrayMap((e, held) -> (e.6, if(held.3 = 0 AND held.1 = e.1 AND held.5 > e.2, held.4, '')),
                    sweep, arrayFill(e -> e.3 = 0, sweep))))) AS stage_states,
            arrayMap((l, stage_state) -> CAST((l.kind, l.segment, if(l.kind = 'stage', stage_state, ''), l.person, l.detail, l.ref), label_row),
                moment_labels, stage_states) AS raw_labels
        FROM (
        SELECT project, issue_key, issue_type, done, cuts, moment_labels,
            -- The role's claim state at each moment a stage visit covers, '' where none: the claim
            -- states and the moments sorted together by role and time (a state before a moment of
            -- its instant), each moment taking the last state before it, which holds the moment if
            -- it is of the moment's role and has not ended. A role's claim states do not overlap
            -- (events.issue_state_spans), so that is the one state that can hold it.
            arraySort(e -> (e.1, e.2, e.3), arrayConcat(
                arrayMap(s -> (s.role, s.started_at, 0, s.state, ifNull(s.ended_at, as_of), 0), claim_states),
                arrayMap((l, m, j) -> (if(l.kind = 'stage', l.segment, ''), m, 1, '', m, j),
                    moment_labels, mids, arrayEnumerate(mids)))) AS sweep
        FROM (
        SELECT project, issue_key, issue_type, done, claim_states, cuts, mids,
            arrayMap(x -> x.2, arrayFilter(x -> x.1 = 1,
                arrayMap((e, held) -> (e.2, held.3), by_time, arrayFill(e -> e.2 = 0, by_time)))) AS moment_labels
        FROM (
        SELECT project, issue_key, issue_type, done, claim_states, cuts, mids,
            arrayMap(x -> x.2, arraySort(x -> x.1, arrayFilter(x -> x.1 > 0,
                arrayMap((e, held) -> (e.3, if(e.1 = 0, e.4, held.4)), by_claim, arrayFill(e -> e.2 = 0, by_claim))))) AS bound_labels,
            arraySort(e -> (e.1, e.2), arrayConcat(arrayMap((b, l) -> (b, 0, l), bounds, bound_labels),
                arrayMap(m -> (m, 1, CAST(('', '', '', '', '', ''), label_row)), mids))) AS by_time
        FROM (
        SELECT project, issue_key, issue_type, done, claim_states, cuts, mids, bounds,
            arrayMap(b -> arrayFirstIndex((f, t) -> f <= b AND t > b, ranked_from, ranked_to), bounds) AS bound_claims,
            arraySort(e -> (e.1, e.2), arrayConcat(
                arrayMap((c, p) -> (p, 0, 0, CAST((c.kind, c.segment, '', c.person, c.detail, c.ref), label_row)), ranked, arrayEnumerate(ranked)),
                arrayMap((p, b, n) -> (p, 1, n, CAST(('wait',
                        multiIf(empty(visit_spans), 'no stage',
                            NOT arrayExists(v -> v.to_at <= b, visit_spans), 'before first stage',
                            NOT arrayExists(v -> v.from_at > b, visit_spans), if(done, 'to done', 'after last stage'),
                            arrayExists(t -> t > arrayMax(arrayMap(v -> v.to_at, arrayFilter(v -> v.to_at <= b, visit_spans)))
                                AND t <= arrayMin(arrayMap(v -> v.from_at, arrayFilter(v -> v.from_at > b, visit_spans))), merges), 'merge',
                            'handover'),
                        '', '', '', ''), label_row)),
                    bound_claims, bounds, arrayEnumerate(bounds)))) AS by_claim
        FROM (
        SELECT project, issue_key, issue_type, done, visit_spans, merges, claim_states, cuts, ranked,
            -- The middle of each piece between two neighbouring cuts.
            arrayMap((a, b) -> fromUnixTimestamp64Milli(intDiv(toUnixTimestamp64Milli(a) + toUnixTimestamp64Milli(b), 2), 'UTC'),
                arrayPopBack(cuts), arrayPopFront(cuts)) AS mids,
            arrayMap(c -> c.from_at, ranked) AS ranked_from,
            arrayMap(c -> c.to_at, ranked) AS ranked_to,
            arraySort(arrayDistinct(arrayConcat([cuts[1]], arrayMap(c -> c.from_at, claims), arrayMap(c -> c.to_at, claims),
                arrayMap(v -> v.from_at, visit_spans), arrayMap(v -> v.to_at, visit_spans)))) AS bounds
        FROM (
        SELECT project, issue_key, issue_type, done, claims, visit_spans, merges, claim_states,
            arraySort(arrayDistinct(arrayConcat([t0, t1], arrayFilter(t -> t > t0 AND t < t1, arrayConcat(
                arrayMap(c -> c.from_at, claims), arrayMap(c -> c.to_at, claims),
                arrayMap(c -> c.started_at, claim_states), arrayMap(c -> ifNull(c.ended_at, t1), claim_states)))))) AS cuts,
            -- The claims that cover each moment, the first in the order above first; of claims of
            -- one rank that start at once (two asks opened in one instant), the least ref, person,
            -- segment and detail first, so every read of the issue names the same one.
            arraySort(c -> (c.rank, c.from_at, c.ref, c.person, c.segment, c.detail), claims) AS ranked
        FROM (
            SELECT project, issue_key,
                anyIf(issue_type, part = 'life') AS issue_type,
                anyIf(filed_at, part = 'life') AS t0,
                anyIf(done_at, part = 'life') AS done_at,
                ifNull(done_at, as_of) AS t1,
                done_at IS NOT NULL AS done,
                groupArrayArray(part_claims) AS claims,
                groupArrayArray(part_spans) AS visit_spans,
                groupArrayArray(part_merges) AS merges,
                groupArrayArray(part_states) AS claim_states
            FROM (
                -- The issue's life: its statuses before work is ready or after done, and its blocks.
                SELECT project, issue_key, 'life' AS part, issue_type, filed_at, if(status = 'done', ifNull(done_at, status_at[-1]), NULL) AS done_at,
                    arrayConcat(
                        arrayMap(j -> CAST((status_at[j], if(j < length(status_at), status_at[j + 1], no_end),
                                5, 'wait', if(status_to[j] = 'done', 'done', 'not ready'), '', 'status', status_to[j]), claim_row),
                            arrayFilter(j -> status_to[j] IN ('triage', 'icebox', 'backlog', 'done'), arrayEnumerate(status_at))),
                        arrayMap(j -> CAST((blocked_at[j], if(j < length(blocked_at), blocked_at[j + 1], no_end),
                                6, 'wait', 'blocked by another issue', '', 'blocked_by', arrayStringConcat(blocked_by[j], ' ')), claim_row),
                            arrayFilter(j -> notEmpty(blocked_by[j]), arrayEnumerate(blocked_at))),
                        arrayMap(h -> CAST((h.1, h.2, 0, 'unknown', 'unknown', '', concat('unknown/', h.3), h.3), claim_row), holes)) AS part_claims,
                    CAST([], concat('Array(', span_row, ')')) AS part_spans,
                    CAST([] AS Array(DateTime64(3, 'UTC'))) AS part_merges,
                    CAST([], concat('Array(', state_row, ')')) AS part_states
                FROM events.issue_lives
                LEFT JOIN (
                    SELECT project, groupArray((from_at, until_at, cause)) AS holes
                    FROM events.state_unknown_intervals FINAL
                    WHERE until_at > from_at
                    GROUP BY project
                ) AS u USING (project)
                UNION ALL
                -- The issue's stage visits that have a start, but its check runs.
                SELECT project, issue_key, 'visits', '', toDateTime64(0, 3, 'UTC'), CAST(NULL AS Nullable(DateTime64(3, 'UTC'))),
                    groupArrayIf(CAST((assumeNotNull(started_at), ifNull(ended_at, no_end), 1, 'stage', stage, '', vid, toString(visit)), claim_row),
                        started_at IS NOT NULL),
                    groupArrayIf(CAST((ifNull(started_at, assumeNotNull(ended_at)), ifNull(ended_at, no_end)), span_row),
                        started_at IS NOT NULL OR ended_at IS NOT NULL),
                    [], []
                FROM events.stage_visits
                WHERE NOT startsWith(vid, 'check/')
                GROUP BY project, issue_key
                UNION ALL
                -- The daemon's state: the phases no role works, closed design gates, and a worked phase's
                -- wait for a new session (a slot held) or for a slot, and each role's claim states.
                SELECT project, issue_key, 'state', '', toDateTime64(0, 3, 'UTC'), CAST(NULL AS Nullable(DateTime64(3, 'UTC'))),
                    arrayConcat(
                        arrayMap(p -> CAST((p.started_at, ifNull(p.ended_at, no_end), 3, 'wait',
                                if(p.value = 'awaiting_person', 'on a person', p.value), '', concat('phase/', p.value), ''), claim_row),
                            arrayFilter(p -> p.value IN ('awaiting_person', 'awaiting_children', 'held', 'verifying'), phases)),
                        arrayMap(g -> CAST((g.started_at, ifNull(g.ended_at, no_end), 4, 'wait', 'design gate', '', if(g.step = '', 'gate', concat('gate/', g.step)), g.step), claim_row),
                            gates),
                        arrayFlatten(arrayMap(p -> arrayMap(s -> CAST((greatest(p.started_at, s.started_at), least(ifNull(p.ended_at, no_end), ifNull(s.ended_at, no_end)),
                                    7, 'wait', 'new session', '', concat('phase/', p.value), p.role), claim_row),
                                arrayFilter(s -> s.started_at < ifNull(p.ended_at, no_end) AND ifNull(s.ended_at, no_end) > p.started_at, slots)),
                            arrayFilter(p -> p.role != '', phases))),
                        arrayMap(p -> CAST((p.started_at, ifNull(p.ended_at, no_end), 8, 'wait',
                                if(empty(slots), 'waiting to start', 'slot'), '', concat('phase/', p.value), p.role), claim_row),
                            arrayFilter(p -> p.role != '', phases))),
                    [], [], claim_states
                FROM (
                    SELECT project, issue_key,
                        groupArrayIf(CAST((started_at, ended_at, value, role), phase_row), field = 'phase') AS phases,
                        groupArrayIf(CAST((started_at, ended_at), concat('Tuple(started_at DateTime64(3, \'UTC\'), ended_at Nullable(DateTime64(3, \'UTC\')))')),
                            field = 'slot') AS slots,
                        groupArrayIf(CAST((started_at, ended_at, step), gate_row), field = 'designGate' AND value = 'closed') AS gates,
                        groupArrayIf(CAST((role, value, started_at, ended_at), state_row), field = 'claim') AS claim_states
                    FROM events.issue_state_spans
                    GROUP BY project, issue_key
                )
                UNION ALL
                -- The issue's open asks, each on its person.
                SELECT project, issue_key, 'asks', '', toDateTime64(0, 3, 'UTC'), CAST(NULL AS Nullable(DateTime64(3, 'UTC'))),
                    groupArray(CAST((from_at, ifNull(to_at, no_end), 2, 'wait', 'on a person', person, concat('ask/', ask_id), ask_kind), claim_row)),
                    [], [], []
                FROM events.person_waits
                GROUP BY project, issue_key
                UNION ALL
                -- The issue's credited pull requests: their merges, stays in the queue and waits for the code owner.
                SELECT project, issue_key, 'pulls', '', toDateTime64(0, 3, 'UTC'), CAST(NULL AS Nullable(DateTime64(3, 'UTC'))),
                    arrayConcat(
                        arrayFlatten(groupArray(arrayMap(s -> CAST((s.1, ifNull(s.2, no_end), 9, 'wait', 'merge queue', '',
                                concat('pr/', repo, '#', toString(number)), ''), claim_row),
                            queue_stays))),
                        groupArrayIf(CAST((assumeNotNull(reviewed_at), ifNull(approved_at, no_end), 10, 'wait',
                                'code owner approval', '', concat('pr/', repo, '#', toString(number)), ''), claim_row),
                            reviewed_at IS NOT NULL AND (approved_at IS NOT NULL OR awaiting_approval_since IS NOT NULL))),
                    [], groupArrayIf(assumeNotNull(merged_at), merged_at IS NOT NULL), []
                FROM events.issue_pull_requests
                GROUP BY project, issue_key
            )
            GROUP BY project, issue_key
            HAVING countIf(part = 'life') > 0
        )
        )
        )
        )
        )
        )
        )
        )
        )
        )
)
ARRAY JOIN labels AS piece_label, pieces_from AS piece_from, pieces_to AS piece_to, arrayEnumerate(labels) AS k`
