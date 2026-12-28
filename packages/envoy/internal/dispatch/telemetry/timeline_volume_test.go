package telemetry_test

import (
	"cmp"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest/timelinefixture"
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

// TestTheTimelineReadsOneIssueInUnderASecond's store is filled in a build action
// (//bazel/clickhouse:state_volume_timeline, cmd/timelinevolumestate), which runs the case's real
// fill and writes its receipt. Each part restores that store behind its gate
// (restoreTimelineVolume) and runs live checks: the first the tree's reads, the refreshes and TL's
// stored rows; each of the two reads parts replays the first's writes that the reads depend on,
// then runs half of the reads.
func TestTheTimelineReadsOneIssueInUnderASecondRefreshes(t *testing.T) {
	store, receipt := restoreTimelineVolume(t)
	t.Run("IssueRoots", func(t *testing.T) {
		const at = "2026-12-19 09:00:00"
		const issues = "P1-%"
		// On a store that holds its views, this first refresh starts tree_fact_rows_refresh.
		needViews(t, store, treeFactsRefresh)
		refreshView(t, store, treeFactsRefresh)
		if got := timelineRows(t, store, rootsQuery("issue_roots", "P1-9900", at)); got != "P1\tP1-9900\tCH-9901\tCH-9932\t32" {
			t.Errorf("the 32-link tree on the volume store: got %q", got)
		}
		query := rootsQuery("issue_roots", issues, at)
		rows := timelineRows(t, store, "SELECT count() FROM ("+query+")")
		if rows != "1251" {
			t.Fatalf("issue_roots(%s) returned %s rows, want 1251", issues, rows)
		}
		volumeProjectCreated(t, store)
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
	// The fill's refreshes ran in the build: read the live refreshes from a fresh mark.
	refreshReads(t, store)
	fill := receipt.ReadRows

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
	f.Event = 95000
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
	if stored, live := storedAndLiveAfter(t, store, func() { refreshTimeline(t, store) }); stored != live {
		t.Errorf("TL's stored visits and segments differ from the live views' after the refresh:\nstored %s\n  live %s", stored, live)
	}
}

// The two reads parts each restore the filled store and replay the refreshes part's writes that
// the reads read (readTimelineVolume), then run half of the reads: the issue views part the
// issue_timeline reads, TL-1's and TL-2's reads of the other views and the key controls; the
// windows and pulls part TL-9000's reads of those views (no check compares them with another read;
// they run there to even the parts' times), the 30-day figures and the pull-request reads.
func TestTheTimelineReadsOneIssueInUnderASecondReadsIssueViews(t *testing.T) {
	store, clock := readTimelineVolume(t)
	readStarted := time.Now()
	const (
		timelineRowsGranule = 256
		timelineRowsBound   = 4 * timelineRowsGranule
		timelineRowBytes    = 256
	)
	readsBegan := store.Query(t, telemetrytest.Admin, "SELECT toString(now64(6, 'UTC'))")
	prunedTL1 := map[string]read{}
	// The issue_timeline reads have a time bound: run them alone, before the other reads.
	for _, issue := range []string{"TL-1", "TL-2", "TL-9000"} {
		pruned := readTimelineIssue(t, store, "issue_timeline", issue)
		if pruned.rows > timelineRowsBound || pruned.bytes > timelineRowsBound*timelineRowBytes {
			t.Errorf("events.issue_timeline of %s read %d rows and %d bytes, want at most %d and %d", issue, pruned.rows, pruned.bytes, timelineRowsBound, timelineRowsBound*timelineRowBytes)
		}
		if pruned.median >= 1000 {
			t.Errorf("events.issue_timeline of %s: median %d ms, want under 1,000 ms", issue, pruned.median)
		}
		if issue == "TL-1" {
			prunedTL1["issue_timeline"] = pruned
		}
	}
	clock.done("the issue_timeline reads (3 issues, each 3 times, alone)")
	// The other reads bound rows and bytes, not time: run them at once, and check them in order.
	tl1Reads := map[string]func() read{}
	var otherIssueReads []func() read
	for _, issue := range []string{"TL-1", "TL-2"} {
		for _, view := range timelineIssueViews[1:] {
			if issue != "TL-1" {
				otherIssueReads = append(otherIssueReads, startRead(t, store, telemetrytest.DispatchReader, timelineIssueQuery(view, issue), false))
				continue
			}
			tl1Reads[view] = startRead(t, store, telemetrytest.DispatchReader, timelineIssueQuery(view, issue), true)
		}
	}
	wholeReads := map[string]func() read{}
	for _, view := range timelineIssueViews {
		wholeReads[view] = startRead(t, store, telemetrytest.Admin, "SELECT * FROM events."+view+" WHERE concat(project, '/', issue_key) = 'TL/TL-1'", true)
	}
	var rowBoundSlots, keySlots time.Duration
	for _, wait := range otherIssueReads {
		rowBoundSlots += wait().took
	}
	for _, view := range timelineIssueViews[1:] {
		pruned := tl1Reads[view]()
		rowBoundSlots += pruned.took
		t.Logf("events.%s of TL-1: median %d ms, %d rows and %d bytes read", view, pruned.median, pruned.rows, pruned.bytes)
		prunedTL1[view] = pruned
	}
	clock.done(fmt.Sprintf("TL-1's and TL-2's row-bound view reads (%d, %s in their read slots)", len(otherIssueReads)+len(tl1Reads), rowBoundSlots))
	for _, view := range timelineIssueViews {
		pruned := prunedTL1[view]
		whole := wholeReads[view]()
		keySlots += whole.took
		t.Logf("control: events.%s of TL-1 by an expression the key cannot use: median %d ms, %d rows read", view, whole.median, whole.rows)
		if pruned.rows*10 >= whole.rows {
			t.Errorf("control: events.%s's read the key cannot prune read %d rows, the pruned read %d: want over 10 times as many", view, whole.rows, pruned.rows)
		}
	}
	clock.done(fmt.Sprintf("the key controls after the row-bound reads (%d, %s in their read slots)", len(wholeReads), keySlots))
	logSlowestReaderRead(t, store, readsBegan)
	clock.done("reading the slowest reader read")
	t.Logf("checking reads and scan controls took %s", time.Since(readStarted))
}

func TestTheTimelineReadsOneIssueInUnderASecondReadsWindowsAndPulls(t *testing.T) {
	store, clock := readTimelineVolume(t)
	admin := store.Client(telemetrytest.Admin)
	readStarted := time.Now()
	readsBegan := store.Query(t, telemetrytest.Admin, "SELECT toString(now64(6, 'UTC'))")
	// TL-9000's row-bound view reads, at once as in the issue views part, before the timed reads.
	var tl9000Reads []func() read
	for _, view := range timelineIssueViews[1:] {
		tl9000Reads = append(tl9000Reads, startRead(t, store, telemetrytest.DispatchReader, timelineIssueQuery(view, "TL-9000"), false))
	}
	var rowBoundSlots time.Duration
	for _, wait := range tl9000Reads {
		rowBoundSlots += wait().took
	}
	clock.done(fmt.Sprintf("TL-9000's row-bound view reads (%d, %s in their read slots)", len(tl9000Reads), rowBoundSlots))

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
	clock.done("the 30-day figures and their live control")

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
	waitForVolumeMerges(t, store, "the raw delivery controls' merges to end")
	clock.done("the raw delivery controls' rows and their merges")
	pruned := readTimelineIssue(t, store, "issue_pull_requests", "TL-1")
	checkTimelineIssueRead(t, store, "issue_pull_requests", "TL-2")
	checkTimelineIssueRead(t, store, "issue_pull_requests", "TL-9000")
	raw := timedRead(t, store, telemetrytest.Admin, "SELECT d.* FROM events.github_deliveries AS d "+
		"INNER JOIN events.pull_request_credits AS c ON c.repo = d.repository AND c.number = d.number WHERE c.project = 'TL' AND c.issue_key = 'TL-1'")
	t.Logf("control: TL-1's pull requests from events.github_deliveries read %d bytes", raw.bytes)
	if pruned.bytes*10 >= raw.bytes {
		t.Errorf("events.issue_pull_requests of TL-1 read %d bytes, the join over the raw deliveries %d: want under a tenth", pruned.bytes, raw.bytes)
	}
	clock.done("the issue_pull_requests reads and their raw delivery control")
	logSlowestReaderRead(t, store, readsBegan)
	clock.done("reading the slowest reader read")
	t.Logf("checking reads and scan controls took %s", time.Since(readStarted))
}

// readTimelineVolume restores the filled volume store behind its gate (restoreTimelineVolume),
// replays the writes of the refreshes part that the reads read, checks TL's stored rows against
// the live views, and adds the read controls' extra rows. It answers the store and the clock of
// the part's phases.
func readTimelineVolume(t *testing.T) (*telemetrytest.Store, *phases) {
	t.Helper()
	store, _ := restoreTimelineVolume(t)
	clock := startPhases(t)
	// Replay the writes of the refreshes part that the reads read: IssueRoots' project.created, and
	// the new event of TL-1 and the new visit of TL-2, each with its refresh. That part's other
	// refreshes (the quiet one, the whole-input control and the tree's) store no row these reads read.
	volumeProjectCreated(t, store)
	clock.done("replaying IssueRoots' project.created")
	f := newTimelineFixture(t)
	f.Event = 95000
	f.comment("TL-1", "2026-12-10T14:25:00Z", farm, "A note.")
	f.send(store)
	refreshTimeline(t, store)
	clock.done("replaying TL-1's new event and its refresh")
	f.comment("TL-2", "2026-12-11T09:20:00Z", farm, "Stage started: writer tl-2-writer\nSession: ses_w2\nModel: model-a")
	f.send(store)
	refreshTimeline(t, store)
	clock.done("replaying TL-2's new visit and its refresh")
	if stored, live := storedAndLive(t, store); stored != live {
		t.Errorf("TL's stored visits and segments differ from the live views' after the replayed writes:\nstored %s\n  live %s", stored, live)
	}
	clock.done("checking TL's stored rows against the live views after the replay")

	// Add unrelated scan input only after checking the real refreshes and TL's stored rows.
	fillTimelineVolume(t, store.Client(telemetrytest.Admin), timelineReadNoise...)
	clock.done("inserting the read controls' extra rows")
	waitForVolumeMerges(t, store, "the read controls' merges to end")
	clock.mark()
	return store, clock
}

// timelineIssueViews are the views a reader reads one issue of: issue_timeline first.
var timelineIssueViews = []string{"issue_timeline", "issue_lives", "issue_state_spans", "person_waits", "stage_visits", "issue_intervals", "issue_events"}

func timelineIssueQuery(view, issue string) string {
	return "SELECT * FROM events." + view + " WHERE project = 'TL' AND issue_key = '" + issue + "'"
}

// checkTimelineIssueRead reads view of issue once as Dispatch's reader, with no answer.
func checkTimelineIssueRead(t *testing.T, store *telemetrytest.Store, view, issue string) {
	t.Helper()
	if _, err := store.Client(telemetrytest.DispatchReader).Query(t.Context(), timelineIssueQuery(view, issue)+" FORMAT Null"); err != nil {
		t.Fatalf("read events.%s of %s: %v", view, issue, err)
	}
}

// readTimelineIssue times the read of view of issue as Dispatch's reader (timedRead), and logs it.
func readTimelineIssue(t *testing.T, store *telemetrytest.Store, view, issue string) read {
	t.Helper()
	result := timedRead(t, store, telemetrytest.DispatchReader, timelineIssueQuery(view, issue))
	t.Logf("events.%s of %s: median %d ms, %d rows and %d bytes read", view, issue, result.median, result.rows, result.bytes)
	return result
}

// restoreTimelineVolume restores the filled volume store (TELEMETRY_TIMELINE_VOLUME_STATE_RUNFILE)
// in place of the server's store, runs its gate (timelinefixture.CheckRestoredVolume) before
// anything else, and then readies the store as the fill's own setup did (seedTimelineVolume): the
// migrations, the reader and its logins, and the held refresh schedules. It answers the store and
// the fill's receipt.
func restoreTimelineVolume(t *testing.T) (*telemetrytest.Store, timelinefixture.Receipt) {
	t.Helper()
	setupStarted := time.Now()
	dir := os.Getenv("TELEMETRY_TIMELINE_VOLUME_STATE_RUNFILE")
	if dir == "" {
		t.Fatal("TELEMETRY_TIMELINE_VOLUME_STATE_RUNFILE names no filled volume store; the case's service is //bazel/clickhouse:server_volume_timeline_filled")
	}
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(cmp.Or(os.Getenv("RUNFILES_DIR"), os.Getenv("TEST_SRCDIR")), filepath.FromSlash(dir))
	}
	options := telemetrytest.EnvOptions()
	options.Restore = dir
	began, err := telemetry.NewClient(options.ClickHouseURL, telemetrytest.Admin).Query(t.Context(), "SELECT toString(now64(6, 'UTC')) FORMAT TabSeparated")
	if err != nil {
		t.Fatalf("read the server's clock before the restore: %v", err)
	}
	store := telemetrytest.Start(t, options)
	receipt := timelinefixture.CheckRestoredVolume(t, store, dir, strings.TrimSpace(began))
	store.Migrate(t)
	store.GrantReaders(t)
	t.Logf("restoring the filled volume store and setting up the reader took %s", time.Since(setupStarted))
	holdTimelineRefreshes(t, store)
	needViews(t, store, timelineRefresh)
	waitForVolumeMerges(t, store, "the restored store's merges to end")
	return store, receipt
}

// volumeProjectCreated is IssueRoots' project.created of P1, public; the reads part replays it.
func volumeProjectCreated(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	dispatchRow(t, store, liveEvents, 9899999, "project.created", "P1", "", "2026-12-15 09:00:00", `{"visibility":"public"}`)
}

func waitForVolumeMerges(t *testing.T, store *telemetrytest.Store, what string) {
	t.Helper()
	started := time.Now()
	testwait.Until(t, what, func() (int, bool) {
		merges := count(t, store, "SELECT count() FROM system.merges")
		return merges, merges == 0
	})
	t.Logf("waiting for %s took %s", what, time.Since(started))
}

// logSlowestReaderRead logs the slowest read by the reader logins (legion_dispatch and
// legion_read) since began, a time of the server's clock: the margin under the reader's limit.
func logSlowestReaderRead(t *testing.T, store *telemetrytest.Store, began string) {
	t.Helper()
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "SYSTEM FLUSH LOGS"); err != nil {
		t.Fatal(err)
	}
	slowest := store.Query(t, telemetrytest.Admin, "SELECT query_duration_ms, substring(query, 1, 110) FROM system.query_log "+
		"WHERE type IN ('QueryFinish', 'ExceptionWhileProcessing') AND query_kind = 'Select' "+
		"AND user IN ('"+telemetrytest.DispatchReader.User+"', '"+telemetrytest.Reader.User+"') "+
		"AND event_time_microseconds >= toDateTime64('"+began+"', 6, 'UTC') ORDER BY query_duration_ms DESC LIMIT 1")
	duration, query, found := strings.Cut(slowest, "\t")
	if !found {
		t.Logf("the slowest reader read took UNKNOWN ms (the reader's limit is 5,000 ms): the query log answered %q", slowest)
		return
	}
	t.Logf("the slowest reader read took %s ms (the reader's limit is 5,000 ms): %s", duration, query)
}

// The volume fill is timelinefixture's, which the volume state's build tool also runs.
var (
	seedTimelineVolume         = timelinefixture.SeedTimelineVolume
	firstTimelineVolumeRefresh = timelinefixture.FirstTimelineVolumeRefresh
	logMemoryAtFailure         = timelinefixture.LogMemoryAtFailure
	refreshReads               = timelinefixture.RefreshReads
	refreshPeak                = timelinefixture.RefreshPeak
	fillTimelineVolume         = timelinefixture.FillTimelineVolume
)

const (
	refreshPeakBound      = timelinefixture.RefreshPeakBound
	volumeRootIssues      = timelinefixture.VolumeRootIssues
	volumeZNCommentIssues = timelinefixture.VolumeZNCommentIssues
	volumeTLCommentIssues = timelinefixture.VolumeTLCommentIssues
)

type read struct {
	median, rows, bytes int
	took                time.Duration // the read's time in its slot, when startRead ran it
}

// phases logs how long each phase of a case took, each from the end of the phase before.
type phases struct {
	t    *testing.T
	last time.Time
}

func startPhases(t *testing.T) *phases {
	return &phases{t: t, last: time.Now()}
}

// done logs how long what took since the last phase ended.
func (p *phases) done(what string) {
	p.t.Helper()
	now := time.Now()
	p.t.Logf("%s took %s", what, now.Sub(p.last))
	p.last = now
}

// mark starts the next phase now, for a phase that logged its own time.
func (p *phases) mark() {
	p.last = time.Now()
}

func timedRead(t *testing.T, store *telemetrytest.Store, login telemetry.Login, query string) read {
	t.Helper()
	result, err := timedReadErr(t.Context(), store, login, query)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

// timedReadErr runs query three times as login, and reads from the query log the median of the
// three durations and the most rows and bytes one of them read. It gives a failure as its error,
// so a read on another goroutine can run it.
func timedReadErr(ctx context.Context, store *telemetrytest.Store, login telemetry.Login, query string) (read, error) {
	comment := "timeline-" + uuid.NewString()
	settings := " FORMAT Null SETTINGS log_comment = '" + comment + "'"
	if login != telemetrytest.DispatchReader && login != telemetrytest.Reader {
		settings += ", query_plan_join_swap_table = 0"
	}
	for range 3 {
		if _, err := store.Client(login).Query(ctx, query+settings); err != nil {
			return read{}, fmt.Errorf("%s as %s: %v", query, login.User, err)
		}
	}
	admin := store.Client(telemetrytest.Admin)
	logQuery := "SELECT arraySort(groupArray(query_duration_ms))[2], max(read_rows), max(read_bytes), count() " +
		"FROM system.query_log WHERE log_comment = '" + comment + "' AND type = 'QueryFinish'"
	// The server can answer a read before it logs the read's end, so a flush right after the
	// third answer can miss that read: flush and read the log until it holds three or more.
	var answer string
	var err error
	if waited := testwait.InHelper("timedReadErr", "three finished reads of "+query+" in system.query_log", func() bool {
		if err = admin.Exec(ctx, "SYSTEM FLUSH LOGS"); err != nil {
			return true
		}
		if answer, err = admin.Query(ctx, logQuery+" FORMAT TabSeparated"); err != nil {
			err = fmt.Errorf("%s as %s: %v", logQuery, telemetrytest.Admin.User, err)
			return true
		}
		answer = strings.TrimSuffix(answer, "\n")
		finished, _ := strconv.Atoi(answer[strings.LastIndexByte(answer, '\t')+1:])
		return finished >= 3
	}); waited != nil {
		return read{}, waited
	}
	if err != nil {
		return read{}, err
	}
	fields := strings.Split(answer, "\t")
	if len(fields) != 4 || fields[3] != "3" {
		return read{}, fmt.Errorf("system.query_log of %q answered %q, want three finished reads", query, answer)
	}
	var figures [3]int
	for i := range figures {
		value, err := strconv.Atoi(fields[i])
		if err != nil {
			return read{}, err
		}
		figures[i] = value
	}
	return read{median: figures[0], rows: figures[1], bytes: figures[2]}, nil
}

// concurrentReads bounds the reads startRead runs at once, so that no read waits behind every
// other on a slow runner past the reader's own time limit.
var concurrentReads = make(chan struct{}, 2)

// startRead runs query as login on its own goroutine, at most cap(concurrentReads) at once: timed
// by timedReadErr, else once with no answer. It gives a function that waits for the read and fails
// the test if the read failed.
func startRead(t *testing.T, store *telemetrytest.Store, login telemetry.Login, query string, timed bool) func() read {
	t.Helper()
	done := make(chan struct{})
	var result read
	var err error
	go func() {
		defer close(done)
		concurrentReads <- struct{}{}
		defer func() { <-concurrentReads }()
		began := time.Now()
		defer func() { result.took = time.Since(began) }()
		if timed {
			result, err = timedReadErr(t.Context(), store, login, query)
			return
		}
		if _, err = store.Client(login).Query(t.Context(), query+" FORMAT Null"); err != nil {
			err = fmt.Errorf("read %s as %s: %v", query, login.User, err)
		}
	}()
	return func() read {
		t.Helper()
		<-done
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
}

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
