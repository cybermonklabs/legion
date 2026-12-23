package telemetry_test

import (
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The timeline at volume, as legion_dispatch_reader reads it (2 threads and Dispatch's limits: 5 s
// and 200 MB a query), on the store timelineVolume fills beside the fixture: 3,000,000 Dispatch
// events of 50,000 issues in 20 projects (four times Dispatch's whole log, whose events numbered
// 739,267 on 2026-12-01, asof's recorded payloads), TL-9000, an issue of 4,000 events in INFRA-979's
// mix (INFRA-979 held about 3,900 on 2026-12-20), 1,000,000 GitHub deliveries of 20,000 pull
// requests under repository names as long as production's, 1,000,000 daemon state events and
// 500,000 worker events.
//
//   - Refresh: the stored rows fill in batches of 2,000 issues. Once they are full, a refresh with
//     no new event reads at most a tenth of the change log's rows from its mark on plus 1,000 rows
//     (measured: 18 rows); the control is person_waits made again to read the project defaults from
//     events.dispatch_events, a whole input, which the refresh then reads past the bound (265,765
//     rows measured). A refresh after one new event of TL-1 reads under a hundredth of the rows the
//     fill read (the fill read about 10.7 million rows a refresh of 2,000 issues on a 2-CPU store;
//     the control is the fill itself, a refresh of every issue). Stored rows equal the live views
//     for every issue of TL, and the comparison sees TL-2 differ after a new event of it that no
//     refresh has stored (its control).
//   - One issue: one issue's timeline from its stored row (events.issue_timeline) of TL-1, TL-2 and
//     TL-9000 answers in under 1,000 ms median of three reads (INFRA-979 R6's bound). Each live
//     per-issue view answers within the reader's limits (the read fails otherwise). Each view's
//     pruned read of TL-1 reads under a tenth of the rows of the same read by an expression the sort
//     key cannot use (each view's own control): a pruned read reads at least a granule of each part
//     of each table it reads, 8,192 rows of events.legion_state_events, so its rows move with how
//     many parts the store holds at the read (issue_state_spans read 24,576 and 57,632 rows of 1
//     million in two runs). But issue_pull_requests, which joins the project's credits: its read is
//     under a tenth of the bytes of the same join over events.github_deliveries, which a view of the
//     raw deliveries would read. The live views' medians are logged, and R6 does not bound them:
//     issue_intervals takes about a second of 2 CPUs.
//   - A project: each window view over TL's 30 days answers within the reader's limits, under 10 s
//     (INFRA-979 R6's bound for a project's measures), and reads under a tenth of the bytes of the
//     same figures from the live views (the control: the read the stored rows replace).
//   - Trees and first starts: once a refresh stores them, a 32-link tree reads right, and each reader
//     login reads one issue's tree and first start in under 100 ms and one project's (P1, 1,251
//     issues, made public for legion_reader) in under 1 s, the median of three reads (the store's
//     bar, INFRA-979).
func TestTheTimelineReadsOneIssueInUnderASecond(t *testing.T) {
	options := telemetrytest.EnvOptions()
	options.ClickHouseMemory = volumeClickHouseMemory
	store := fixtureStoreWith(t, options)
	admin := store.Client(telemetrytest.Admin)
	for _, statement := range timelineVolume {
		if err := admin.Exec(t.Context(), statement); err != nil {
			t.Fatalf("fill the store: %v", err)
		}
	}
	if got := count(t, store, "SELECT count() FROM events.dispatch_events"); got < 3_000_000 {
		t.Fatalf("events.dispatch_events holds %d rows, want at least 3,000,000", got)
	}

	// The fill: a refresh per 2,000 stale issues, once the fill's merges have ended. The store runs
	// on 2 GiB (volumeClickHouseMemory). Each refresh's own peak must stay under 40% of the server's
	// cap, so a regression fails with its number rather than as the server's out-of-memory error;
	// the server's memory before the fill, and after a failure, is logged.
	testwait.Until(t, "the fill's merges to end", func() (int, bool) {
		merges := count(t, store, "SELECT count() FROM system.merges")
		return merges, merges == 0
	})
	t.Run("IssueRoots", func(t *testing.T) {
		const at = "2026-12-19 09:00:00"
		const issues = "P1-%"
		if err := admin.Exec(t.Context(), `INSERT INTO events.issue_facts (event_id, type, project, issue_key, issued_at, payload)
SELECT 9900000 + number, 'issue.created', if(number = 0, 'P1', 'CH') AS p,
    concat(p, '-', toString(9900 + number)), toDateTime64('2026-12-15 09:00:00', 3, 'UTC'),
    concat('{"labels":[],"parent":"', if(number = 32, '', concat('CH-', toString(9901 + number))), '"}')
FROM numbers(33)`); err != nil {
			t.Fatal(err)
		}
		refreshTreeFacts(t, store)
		if got := timelineRows(t, store, rootsQuery("issue_roots", "P1-9900", at)); got != "P1\tP1-9900\tCH-9901\tCH-9932\t32" {
			t.Errorf("the 32-link tree on the volume store: got %q", got)
		}
		query := rootsQuery("issue_roots", issues, at)
		rows := timelineRows(t, store, "SELECT count() FROM ("+query+")")
		// Only the even-numbered issues of P1 get whole events in timelineVolume.
		if rows != "1251" {
			t.Fatalf("issue_roots(%s) returned %s rows, want 1251", issues, rows)
		}
		// The store's bar (INFRA-979): one issue in under 100 ms and one project in under 1 s, as each
		// reader login reads them, the median of three reads, for the trees and the first starts. P1
		// is made public so legion_reader's views read its 1,251 issues. Each read's rows are counted
		// first, as its login reads them, so a read that answers nothing cannot pass the bound: P1-1000
		// has a tree and a first start, and of P1's 1,251 trees, the 1,250 even-numbered issues have
		// a whole issue.updated of status in_progress, and P1-9900, the chain's issue, none.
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
	t.Logf("the server's memory before the fill's refreshes: %s", storeMemory(t, store))
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the server's memory at the failure: %s; the refreshes' peak since the last read: %d bytes", storeMemory(t, store), refreshPeak(t, store))
		}
	})
	refreshReads(t, store)
	refreshes := refreshUntilStored(t, store)
	peak := refreshPeak(t, store)
	fill := refreshReads(t, store)
	t.Logf("the stored rows filled in %d refreshes, which read %d rows; a refresh's peak memory was %d bytes", refreshes, fill, peak)
	if refreshes < 2 {
		t.Errorf("the stored rows of %d changed issues filled in %d refresh, want a refresh per 2,000",
			count(t, store, "SELECT uniqExact(project, issue_key) FROM events.timeline_changes"), refreshes)
	}
	const refreshPeakBound = volumeClickHouseMemory * 4 / 5 * 2 / 5 // 40% of the server's cap, 80% of its container
	if peak > refreshPeakBound {
		t.Errorf("a refresh of the fill used %d bytes at its peak, want at most %d (40%% of the server's cap)", peak, refreshPeakBound)
	}

	// A refresh with no new event, once the stored rows are settled (settleTimeline): the issues the
	// fill's last changes reached within the margin of their stored rows are computed again first,
	// as the next scheduled refresh would.
	quietBound := func() int {
		t.Helper()
		return count(t, store, "SELECT count() FROM events.timeline_changes WHERE (changed_at, toString(project), issue_key) >= "+
			"(SELECT max(through) FROM events.issue_timeline_rows)")/10 + 1000
	}
	settleTimeline(t, store)
	refreshReads(t, store)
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

	views := []string{"issue_timeline", "issue_lives", "issue_state_spans", "issue_pull_requests", "person_waits", "stage_visits", "issue_intervals", "issue_events"}
	prunedTL1 := map[string]read{}
	for _, issue := range []string{"TL-1", "TL-2", "TL-9000"} {
		for _, view := range views {
			pruned := timedRead(t, store, telemetrytest.DispatchReader, "SELECT * FROM events."+view+" WHERE project = 'TL' AND issue_key = '"+issue+"'")
			t.Logf("events.%s of %s: median %d ms, %d rows and %d bytes read", view, issue, pruned.median, pruned.rows, pruned.bytes)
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
		if view == "issue_pull_requests" {
			raw := timedRead(t, store, telemetrytest.Admin, "SELECT d.* FROM events.github_deliveries AS d "+
				"INNER JOIN events.pull_request_credits AS c ON c.repo = d.repository AND c.number = d.number WHERE c.project = 'TL' AND c.issue_key = 'TL-1'")
			t.Logf("control: TL-1's pull requests from events.github_deliveries read %d bytes", raw.bytes)
			if pruned.bytes*10 >= raw.bytes {
				t.Errorf("events.issue_pull_requests of TL-1 read %d bytes, the join over the raw deliveries %d: want under a tenth", pruned.bytes, raw.bytes)
			}
			continue
		}
		whole := timedRead(t, store, telemetrytest.Admin, "SELECT * FROM events."+view+" WHERE concat(project, '/', issue_key) = 'TL/TL-1'")
		t.Logf("control: events.%s of TL-1 by an expression the key cannot use: median %d ms, %d rows read", view, whole.median, whole.rows)
		if pruned.rows*10 >= whole.rows {
			t.Errorf("control: events.%s's read the key cannot prune read %d rows, the pruned read %d: want over 10 times as many", view, whole.rows, pruned.rows)
		}
	}

	const window = "issues = 'TL-%', since = '2026-11-20 00:00:00', until = '2026-12-20 00:00:00'"
	for _, view := range []string{"issues_finished", "stage_stats", "issue_type_summaries"} {
		read := timedRead(t, store, telemetrytest.DispatchReader, "SELECT * FROM events."+view+"("+window+")")
		t.Logf("events.%s over TL's 30 days: median %d ms, %d bytes read", view, read.median, read.bytes)
		if read.median >= 10_000 {
			t.Errorf("events.%s over TL's 30 days: median %d ms, want under 10,000 ms", view, read.median)
		}
	}
	stored := timedRead(t, store, telemetrytest.DispatchReader, "SELECT * FROM events.stage_stats("+window+")")
	live := timedRead(t, store, telemetrytest.Admin, "SELECT kind, segment, sum(minutes) FROM events.issue_intervals WHERE project = 'TL' GROUP BY kind, segment")
	t.Logf("control: TL's time by segment from the live view read %d bytes, events.stage_stats %d", live.bytes, stored.bytes)
	if stored.bytes*10 >= live.bytes {
		t.Errorf("events.stage_stats over TL read %d bytes, the live view's %d: want under a tenth", stored.bytes, live.bytes)
	}
}

// refreshReads is the rows the refreshes of events.issue_timeline_rows read since the last call,
// from system.query_log, where each refresh is an insert into the table.
func refreshReads(t *testing.T, store *telemetrytest.Store) int {
	t.Helper()
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "SYSTEM FLUSH LOGS"); err != nil {
		t.Fatal(err)
	}
	rows := count(t, store, "SELECT sum(read_rows) FROM system.query_log WHERE type = 'QueryFinish' AND query_kind = 'Insert' "+
		"AND query LIKE 'INSERT INTO events.issue_timeline_rows%' AND event_time_microseconds > (SELECT ifNull(max(event_time_microseconds), toDateTime64(0, 6)) "+
		"FROM system.query_log WHERE query LIKE 'SELECT ''refresh mark''%' AND type = 'QueryFinish')")
	store.Query(t, telemetrytest.Admin, "SELECT 'refresh mark'")
	return rows
}

// refreshPeak is the greatest peak memory of a refresh of events.issue_timeline_rows since the last
// refreshReads, finished or failed, from system.query_log.
func refreshPeak(t *testing.T, store *telemetrytest.Store) int {
	t.Helper()
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "SYSTEM FLUSH LOGS"); err != nil {
		t.Fatal(err)
	}
	return count(t, store, "SELECT max(memory_usage) FROM system.query_log WHERE type IN ('QueryFinish', 'ExceptionWhileProcessing') AND query_kind = 'Insert' "+
		"AND query LIKE 'INSERT INTO events.issue_timeline_rows%' AND event_time_microseconds > (SELECT ifNull(max(event_time_microseconds), toDateTime64(0, 6)) "+
		"FROM system.query_log WHERE query LIKE 'SELECT ''refresh mark''%' AND type = 'QueryFinish')")
}

// storeMemory is one line of what holds the test server's memory: the memory it tracks, that of
// merges, its resident memory, its caches that hold any (system.asynchronous_metrics), and the
// primary keys of the active parts.
func storeMemory(t *testing.T, store *telemetrytest.Store) string {
	t.Helper()
	return store.Query(t, telemetrytest.Admin, "SELECT arrayStringConcat(arrayConcat("+
		"(SELECT groupArray(concat(metric, ' ', formatReadableSize(value))) FROM system.metrics WHERE metric IN ('MemoryTracking', 'MergesMutationsMemoryTracking')), "+
		"(SELECT groupArray(concat(metric, ' ', formatReadableSize(value))) FROM (SELECT metric, value FROM system.asynchronous_metrics "+
		"WHERE (metric = 'MemoryResident' OR metric LIKE '%CacheBytes' OR metric LIKE 'jemalloc.%allocated' OR metric = 'jemalloc.resident') AND value > 0 ORDER BY value DESC)), "+
		"[concat('primary keys ', formatReadableSize((SELECT sum(primary_key_bytes_in_memory_allocated) FROM system.parts WHERE active)))]), '; ')")
}

// read is one query's figures from system.query_log: the median of three runs' query_duration_ms,
// and the rows and bytes the slowest run read.
type read struct{ median, rows, bytes int }

// timedRead runs query three times as login and answers its read figures. A reader login reads
// with the join setting its role carries (query_plan_join_swap_table = 0, from the timeline
// migration) and sets nothing, as Dispatch's reads do, under legion_dispatch_reader's limits;
// another login sets it on the query, as REFERENCE.md asks.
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

// volumeClickHouseMemory is the volume test's ClickHouse container, 2 GiB, its server capped at 80%
// of it (telemetrytest.Options.ClickHouseMemory), where every other test of the store runs 1 GiB.
// ClickHouse 26.8 holds its server to the cap by the container's memory as the cgroup counts it
// (memory_worker_use_cgroup), not by what its queries hold: after the fill, with merges done and
// no query running, the server counted 540 to 760 MiB on a dev box and 640 MiB on CI's arm64 leg
// (run 50685840178) while its queries and caches held 205 to 230 MiB; the rest is the allocator's
// own (jemalloc's metadata alone was 193 MiB on the dev box), and neither dropping the caches nor
// SYSTEM JEMALLOC PURGE gave any of it back. A refresh of 2,000 issues itself used 145 to 320 MiB,
// and on 1 GiB it met the 819 MiB cap whatever the batch: on the arm64 leg of run 50680869427 the
// server counted 762 MiB when a refresh asked for 59 MiB more, and on the dev box, with batches of
// 1,000 (148 to 202 MiB each), the fiftieth refresh failed at 817 MiB. On 2 GiB all 26 refreshes
// of the fill passed.
const volumeClickHouseMemory = 2 << 30

// timelineVolume fills the store beside the fixture: Dispatch events of 2,500 issues in each of 20
// projects, TL among them (TL-1000 to TL-3499), in the mix of an issue's events (comments with
// bodies of about 600 bytes, issue updates, hand-offs, asks, results, documents, messages); TL-9000,
// an issue of 4,000 events in INFRA-979's mix (three in five comments, with stage comments, issue
// updates, hand-offs and asks); GitHub deliveries of 20,000 pull requests in 50 repositories named
// as long as production's (theorem-labs/machcsl-riscv-proofs-<n>), each credited to one of those
// issues; state events and worker events of the same issues. Each insert writes 500,000 rows or
// fewer.
var timelineVolume = func() []string {
	var statements []string
	for part := range 6 {
		statements = append(statements, fmt.Sprintf(`INSERT INTO events.dispatch_events (event_id, type, project, issue_key, artifact_id, actor_kind, actor_id, issued_at, payload, subject, project_key, owner, parties, written_at)
SELECT 1000000 + number,
    ['comment.created', 'issue.updated', 'handoff.recorded', 'ask.opened', 'result.recorded', 'artifact.version', 'comment.created', 'message.created'][number %% 8 + 1],
    if(number %% 20 = 0, 'TL', concat('P', toString(number %% 20))) AS p,
    concat(p, '-', toString(1000 + intDiv(number, 20) %% 2500)),
    '', 'session', concat('ses_', toString(number %% 997)),
    toDateTime64('2026-11-01 00:00:00', 3, 'UTC') + toIntervalMillisecond(number * 700),
    multiIf(number %% 8 = 1, '{"status":"in_progress","labels":["type:proof"],"blocked_by":[],"assignee":"","title":"t","created_at":"2026-11-01T00:00:00Z"}',
        number %% 8 = 2, '{"handoff_id":"h","phase":"implement","version":1}',
        number %% 8 = 3, '{"id":"a","kind":"question","state":"open","asked_of":""}',
        concat('{"id":"', toString(number), '","body":"Note ', toString(number), ' ', repeat('of the proof work ', 33), '"}')),
    '', p, '', [], now64(3)
FROM numbers(%d, 500000)`, part*500000))
	}
	for part := range 2 {
		statements = append(statements, fmt.Sprintf(`INSERT INTO events.github_deliveries (fact_key, delivery_id, event_id, repository, kind, action, number, received_at, payload, subject, project_key, written_at)
SELECT concat('github.', toString(number)), toString(number), '', concat('theorem-labs/machcsl-riscv-proofs-', toString(number %% 50)),
    if(number %% 3 = 0, 'review', 'pr'), if(number %% 3 = 0, 'submitted', ['opened', 'synchronize', 'labeled', 'enqueued', 'dequeued', 'closed'][number %% 6 + 1]),
    1 + intDiv(number, 50) %% 400, toDateTime64('2026-11-01 00:00:00', 3, 'UTC') + toIntervalSecond(number),
    concat('{"state":"commented","updated_at":"2026-11-02T00:00:00Z","submitted_at":"2026-11-02T00:00:00Z","merged":"false","body":"', repeat('review text ', 50), '"}'),
    '', '', now64(3)
FROM numbers(%d, 500000)`, part*500000))
	}
	statements = append(statements, `INSERT INTO events.dispatch_events (event_id, type, project, issue_key, artifact_id, actor_kind, actor_id, issued_at, payload, subject, project_key, owner, parties, written_at)
SELECT 5000000 + number, 'issue.pull_request_attribution_changed', p, concat(p, '-', toString(1000 + number % 2500)), '', 'session', 'legion-daemon',
    toDateTime64('2026-11-01 00:00:00', 3, 'UTC') + toIntervalSecond(number),
    concat('{"repo":"theorem-labs/machcsl-riscv-proofs-', toString(number % 50), '","number":', toString(1 + intDiv(number, 50) % 400), ',"to":"', concat(p, '-', toString(1000 + number % 2500)), '"}'),
    '', p, '', [], now64(3)
FROM (SELECT number, if(number % 20 = 0, 'TL', concat('P', toString(number % 20))) AS p FROM numbers(20000))`)
	statements = append(statements, `INSERT INTO events.dispatch_events (event_id, type, project, issue_key, artifact_id, actor_kind, actor_id, issued_at, payload, subject, project_key, owner, parties, written_at)
SELECT 6000000 + number,
    multiIf(number % 10 < 6, 'comment.created', number % 10 = 6, 'issue.updated', number % 10 = 7, 'handoff.recorded', number % 10 = 8, 'ask.opened', 'result.recorded'),
    'TL', 'TL-9000', '', 'session', concat('ses_9000_', toString(number % 40)),
    toDateTime64('2026-11-20 00:00:00', 3, 'UTC') + toIntervalSecond(number * 600),
    multiIf(number % 10 = 6, '{"status":"in_progress","labels":["type:proof"],"blocked_by":[],"assignee":"ann@example.com","title":"t","created_at":"2026-11-20T00:00:00Z"}',
        number % 10 = 7, concat('{"handoff_id":"h', toString(number), '","phase":"implement","version":1}'),
        number % 10 = 8, concat('{"id":"a', toString(number % 50), '","kind":"question","state":"', if(number % 20 = 8, 'open', 'answered'), '","asked_of":""}'),
        number % 40 = 0, concat('{"id":"', toString(number), '","body":"Stage started: implementer tl-9000-implementer-', toString(number), '\\nSession: ses_9000_', toString(number % 40), '\\nModel: m"}'),
        number % 40 = 20, concat('{"id":"', toString(number), '","body":"Stage ended: tl-9000-implementer-', toString(number - 20), ', exit 0"}'),
        concat('{"id":"', toString(number), '","body":"Note ', toString(number), ' ', repeat('of the proof work ', 33), '"}')),
    '', 'TL', '', [], now64(3)
FROM numbers(4000)`)
	for part := range 2 {
		statements = append(statements, fmt.Sprintf(`INSERT INTO events.legion_state_events (deployment, project, state_id, run, seq, first_seq, last_seq, at, more, kind, issue_key, event, project_key, written_at)
SELECT 'fill', p, 'fill-store', 'fill-run', number, number, number, toDateTime64('2026-11-01 00:00:00', 3, 'UTC') + toIntervalMillisecond(number * 2000), 0, 'change',
    concat(p, '-', toString(1000 + intDiv(number, 20) %% 2500)),
    concat('{"seq":', toString(number), ',"kind":"change","changes":[{"field":"claim","role":"implementer","old":"idle","new":"working"}]}'), p, now64(3)
FROM (SELECT number, if(number %% 20 = 0, 'TL', concat('P', toString(number %% 20))) AS p FROM numbers(%d, 500000))`, part*500000))
	}
	statements = append(statements, `INSERT INTO events.legion_worker_events (deployment, project, run, outbox_key, event_index, kind, issue_key, role, session, at, event, project_key, written_at)
SELECT 'fill', p, 'fill-run', toString(number), 0, ['launch', 'prompt', 'prompt_result', 'end'][number % 4 + 1], concat(p, '-', toString(1000 + intDiv(number, 20) % 2500)),
    'implementer', concat('ses_', toString(number % 997)), toDateTime64('2026-11-01 00:00:00', 3, 'UTC') + toIntervalMillisecond(number * 4000),
    '{"delivery":"d","send":"s","outcome":"sent","model":"m","start":"fresh"}', p, now64(3)
FROM (SELECT number, if(number % 20 = 0, 'TL', concat('P', toString(number % 20))) AS p FROM numbers(500000))`)
	// Blocks of 16,384 rows keep each insert, and the materialized views each block passes through
	// with its payload (the narrow tables' and the pull requests' sets), inside the test server's
	// 819 MiB: blocks of 65,536 GitHub deliveries took it past that.
	for i := range statements {
		statements[i] += "\nSETTINGS max_block_size = 16384, max_insert_block_size = 16384, min_insert_block_size_rows = 16384, max_threads = 1"
	}
	return statements
}()
