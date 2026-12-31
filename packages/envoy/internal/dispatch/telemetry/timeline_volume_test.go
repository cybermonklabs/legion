package telemetry_test

import (
	"context"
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

// TestTheTimelineReadsOneIssueInUnderASecond runs in parts (readsOneIssueParts), in their order, on
// one store: each part goes on from the store the part before it left (readsOneIssueAt), so each of
// the case's writes, refreshes and checks runs once, as in one case.
func TestTheTimelineReadsOneIssueInUnderASecondSeeds(t *testing.T) { runReadsOneIssue(t) }

func TestTheTimelineReadsOneIssueInUnderASecondStoresTheFirstBatches(t *testing.T) {
	runReadsOneIssue(t)
}

func TestTheTimelineReadsOneIssueInUnderASecondStoresEveryIssue(t *testing.T) { runReadsOneIssue(t) }

func TestTheTimelineReadsOneIssueInUnderASecondRefreshes(t *testing.T) { runReadsOneIssue(t) }

func TestTheTimelineReadsOneIssueInUnderASecondRefreshesFollowTheViews(t *testing.T) {
	runReadsOneIssue(t)
}

func TestTheTimelineReadsOneIssueInUnderASecondReadsIssueViews(t *testing.T) { runReadsOneIssue(t) }

func TestTheTimelineReadsOneIssueInUnderASecondReadsWindowsAndPulls(t *testing.T) {
	runReadsOneIssue(t)
}

// readsOneIssue is a part of TestTheTimelineReadsOneIssueInUnderASecond: its store, and what the
// fill's refreshes have measured so far.
type readsOneIssue struct {
	t     *testing.T
	store *telemetrytest.Store
	// refreshes counts the fill's refreshes, and refreshed is how long those after the first took.
	refreshes int
	refreshed time.Duration
	// fill is the rows the fill's refreshes read.
	fill int
	// f is the fixture refreshesAfterTheFill sent TL-1's event with. refreshesFollowTheViews sends
	// TL-2's visit with it, so that send carries TL-1's event again, as one case did.
	f *timelineFixture
}

// readsOneIssueParts are the case's parts, in their order, by test name.
var readsOneIssueParts = []struct {
	name string
	run  func(*readsOneIssue)
}{
	{"TestTheTimelineReadsOneIssueInUnderASecondSeeds", (*readsOneIssue).seeds},
	{"TestTheTimelineReadsOneIssueInUnderASecondStoresTheFirstBatches", (*readsOneIssue).storesTheFirstBatches},
	{"TestTheTimelineReadsOneIssueInUnderASecondStoresEveryIssue", (*readsOneIssue).storesEveryIssue},
	{"TestTheTimelineReadsOneIssueInUnderASecondRefreshes", (*readsOneIssue).refreshesAfterTheFill},
	{"TestTheTimelineReadsOneIssueInUnderASecondRefreshesFollowTheViews", (*readsOneIssue).refreshesFollowTheViews},
	{"TestTheTimelineReadsOneIssueInUnderASecondReadsIssueViews", (*readsOneIssue).readsIssueViews},
	{"TestTheTimelineReadsOneIssueInUnderASecondReadsWindowsAndPulls", (*readsOneIssue).readsWindowsAndPulls},
}

// readsOneIssueLeft is the part of TestTheTimelineReadsOneIssueInUnderASecond that ran last in
// this test binary and passed, the index of the part after it, and how many stores the binary had
// started then: that part goes on from its store, unless another test has started a store since,
// which resets the same servers and takes that store away.
var readsOneIssueLeft struct {
	v      *readsOneIssue
	next   int
	stores uint64
}

// runReadsOneIssue runs the part of readsOneIssueParts the test names, and leaves its store to the
// next part if it passed.
func runReadsOneIssue(t *testing.T) {
	t.Helper()
	at := slices.IndexFunc(readsOneIssueParts, func(part struct {
		name string
		run  func(*readsOneIssue)
	}) bool {
		return part.name == t.Name()
	})
	if at < 0 {
		t.Fatalf("readsOneIssueParts holds no part %s", t.Name())
	}
	v := readsOneIssueAt(t, at)
	readsOneIssueParts[at].run(v)
	if !t.Failed() {
		readsOneIssueLeft.v, readsOneIssueLeft.next = v, at+1
		readsOneIssueLeft.stores = telemetrytest.StoresStarted()
	}
}

// readsOneIssueAt gives the part at index at of readsOneIssueParts. Where the part before it
// passed in this test binary and no test has started a store since, the part goes on from the
// store that part left. Otherwise, as when a part runs alone or another case took the servers, it
// first runs the parts before it, with their checks.
func readsOneIssueAt(t *testing.T, at int) *readsOneIssue {
	t.Helper()
	left := readsOneIssueLeft
	readsOneIssueLeft.v = nil
	if left.v != nil && left.next == at && left.stores == telemetrytest.StoresStarted() {
		began := time.Now()
		left.v.t = t
		left.v.store.Continue(t)
		t.Logf("went on from the store the part before it left in %s", time.Since(began))
		return left.v
	}
	v := &readsOneIssue{t: t}
	if at > 0 {
		t.Logf("no part before it passed in this test binary, so it runs parts 0 to %d first", at-1)
	}
	for _, part := range readsOneIssueParts[:at] {
		part.run(v)
	}
	return v
}

// seeds fills the volume store and checks the tree's reads on it.
func (v *readsOneIssue) seeds() {
	t := v.t
	store := seedTimelineVolume(t)
	v.store = store
	// The parts after this one go on with this reader, which saves each of them its start.
	store.KeepReader(t)
	waitForVolumeMerges(t, store, "the fill's merges to end")
	t.Run("IssueRoots", func(t *testing.T) {
		const at = "2026-12-19 09:00:00"
		const issues = "P1-%"
		// On a store that holds its views, this first refresh starts tree_fact_rows_refresh.
		needViews(t, store, treeFactsRefresh)
		refreshView(t, store, treeFactsRefresh)
		if got := store.Query(t, telemetrytest.DispatchReader, rootsQuery("issue_roots", "P1-9900", at)); got != "P1\tP1-9900\tCH-9901\tCH-9932\t32" {
			t.Errorf("the 32-link tree on the volume store: got %q", got)
		}
		query := rootsQuery("issue_roots", issues, at)
		rows := store.Query(t, telemetrytest.DispatchReader, "SELECT count() FROM ("+query+")")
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
}

// The fill's refreshes run in two parts. With the volume's 2,001 changed issues and a batch of 250,
// the first part runs the first refresh and three more, and the second the rest; each stops when
// no issue is stale.
const firstFillRefreshes = 4

// storesTheFirstBatches runs the fill's first refresh (firstTimelineVolumeRefresh) and the next
// refreshes up to firstFillRefreshes.
func (v *readsOneIssue) storesTheFirstBatches() {
	t, store := v.t, v.store
	defer logMemoryAtFailure(t, store)
	firstTimelineVolumeRefresh(t, store)
	started := time.Now()
	v.refreshes = 1 + refreshWhileStale(t, store, firstFillRefreshes-1)
	v.refreshed = time.Since(started)
}

// storesEveryIssue runs the rest of the fill's refreshes, up to 50 after the first, and checks what
// the fill stored and measured (checkTimelineVolumeFill).
func (v *readsOneIssue) storesEveryIssue() {
	t, store := v.t, v.store
	defer logMemoryAtFailure(t, store)
	started := time.Now()
	v.refreshes += refreshWhileStale(t, store, 50-(v.refreshes-1))
	v.refreshed += time.Since(started)
	if stale := staleIssues(t, store); stale != 0 {
		t.Fatalf("%d issues still stale after 50 refreshes", stale)
	}
	v.fill = checkTimelineVolumeFill(t, store, v.refreshes, v.refreshed)
}

// refreshWhileStale refreshes the timeline while an issue is stale, at most limit times, and
// answers how many times it refreshed.
func refreshWhileStale(t *testing.T, store *telemetrytest.Store, limit int) int {
	t.Helper()
	refreshes := 0
	stale := staleIssues(t, store)
	for ; refreshes < limit && stale > 0; refreshes++ {
		refreshTimeline(t, store)
		remaining := staleIssues(t, store)
		if remaining >= stale {
			t.Fatalf("a fill refresh left %d issues stale after starting with %d, want it to store more issues", remaining, stale)
		}
		stale = remaining
	}
	return refreshes
}

// refreshesAfterTheFill checks what a refresh reads after the fill with no new event, and over a
// whole input as its control.
func (v *readsOneIssue) refreshesAfterTheFill() {
	t, store, fill := v.t, v.store, v.fill
	quietBound := func() int {
		t.Helper()
		return count(t, store, "SELECT count() FROM events.timeline_changes WHERE (changed_at, toString(project), issue_key) >= "+
			"(SELECT max(through) FROM events.issue_timeline_rows)")/10 + 1000
	}
	bound := quietBound()
	refreshTimeline(t, store)
	quiet, written := refreshReadCounts(t, store, 1)
	t.Logf("a refresh with no new event read %d rows, bound %d, and wrote %d rows", quiet, bound, written)
	if quiet > bound {
		t.Errorf("a refresh with no new event read %d rows, want at most %d", quiet, bound)
	}
	if written != 0 {
		t.Errorf("a refresh with no new event rewrote %d timeline rows, want none", written)
	}
	restore := changedView(t, store, "person_waits", "FROM events.project_default_assignees\n",
		"FROM (SELECT project, event_id, issued_at, JSONExtractString(payload, 'assignee') AS assignee, 1 AS source_rank, 0 AS is_deleted FROM events.dispatch_events "+
			"WHERE issue_key = '' AND type = 'settings.project_default_assignee.updated')\n")
	bound = quietBound()
	refreshTimeline(t, store)
	whole, _ := refreshReadCounts(t, store, 1)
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
	one, written := refreshReadCounts(t, store, 1)
	t.Logf("a refresh after one new event of TL-1 read %d rows", one)
	if one*100 >= fill {
		t.Errorf("a refresh after one new event read %d rows, the fill %d: want under a hundredth", one, fill)
	}
	if written != 1 {
		t.Errorf("a refresh after one new event of TL-1 wrote %d timeline rows, want one", written)
	}
	// PLANT (point 1): the refresh of TL-1's one new event stored a wrong row for TL-1, one visit
	// more, which a second refresh of TL-1 (checkTimelineRefreshMark's) repairs. Same computed_at,
	// so FINAL takes this row, the last inserted; the refresh mark after it keeps the insert out of
	// the refresh log counts.
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "INSERT INTO events.issue_timeline_rows "+
		"SELECT * REPLACE (arrayPushBack(visits, visits[1]) AS visits) FROM events.issue_timeline_rows FINAL WHERE project = 'TL' AND issue_key = 'TL-1'"); err != nil {
		t.Fatalf("plant: store a wrong row for TL-1: %v", err)
	}
	markRefreshReads(t, store)
	// refreshesFollowTheViews sends TL-2's visit with this same fixture, which keeps TL-1's event:
	// its send gives the refresh an event it has already stored beside the new one, as the one
	// case did.
	v.f = f
	checkTimelineRefreshMark(t, store)
}

func checkTimelineRefreshMark(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	const mark = "(SELECT tupleElement(max(through), 1) FROM events.issue_timeline_rows)"
	const eligible = `WITH ` + mark + ` AS mark
SELECT count() FROM events.issue_timeline_rows FINAL WHERE project = 'TL' AND
    ((issue_key = 'TL-2' AND computed_at - INTERVAL 10 SECOND < mark - INTERVAL 1 MILLISECOND) OR
     (issue_key = 'TL-1' AND computed_at - INTERVAL 10 SECOND < mark + INTERVAL 1 MILLISECOND))`
	if got := store.Query(t, telemetrytest.Admin, eligible); got != "2" {
		t.Fatalf("the cursor fixture has %s issues eligible by computation time, want TL-1 and TL-2", got)
	}
	lastComputed := func(issue string) string {
		return store.Query(t, telemetrytest.Admin, "SELECT computed_at FROM events.issue_timeline_rows FINAL "+
			"WHERE project = 'TL' AND issue_key = '"+issue+"'")
	}
	behind, ahead := lastComputed("TL-2"), lastComputed("TL-1")
	const changes = `INSERT INTO events.timeline_changes (changed_at, project, issue_key)
WITH ` + mark + ` AS mark
SELECT change.1, 'TL', change.2
FROM (SELECT arrayJoin([(mark - INTERVAL 1 MILLISECOND, 'TL-2'),
                       (mark + INTERVAL 1 MILLISECOND, 'TL-1')]) AS change)`
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), changes); err != nil {
		t.Fatal(err)
	}
	refreshTimeline(t, store)
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(),
		"INSERT INTO events.issue_timeline_rows (project, issue_key) SELECT 'TL', 'TL-1' WHERE false"); err != nil {
		t.Fatal(err)
	}
	_, written := readTimelineRefreshLog(t, store, 1, 2)
	if got := lastComputed("TL-2"); got != behind {
		t.Errorf("a change behind the global timeline mark rewrote TL-2: computation time went from %s to %s", behind, got)
	}
	if got := lastComputed("TL-1"); got == ahead {
		t.Errorf("a change ahead of the global timeline mark left TL-1 computed at %s", ahead)
	}
	if written != 1 {
		t.Errorf("the refresh of changes bracketing the global mark wrote %d rows, want only TL-1", written)
	}
}

// refreshesFollowTheViews checks TL's stored rows against the live views after the fill, and that
// a new visit no refresh stored makes them differ.
func (v *readsOneIssue) refreshesFollowTheViews() {
	t, store := v.t, v.store
	// The fixture of the part before it, which still holds TL-1's event: send publishes every
	// event the fixture has made, so this send gives the refresh TL-1's event again beside TL-2's
	// new one. A fresh fixture here would send TL-2's event alone and lose that shape.
	f := v.f
	f.t = t
	if stored, live := storedAndLive(t, store); stored != live {
		t.Errorf("TL's stored visits and segments differ from the live views':\nstored %s\n  live %s", stored, live)
	}
	f.comment("TL-2", "2026-12-11T09:20:00Z", farm, "Stage started: writer tl-2-writer\nSession: ses_w2\nModel: model-a")
	if len(f.publish) != 2 {
		t.Errorf("the send publishes %d events, want TL-1's event again and TL-2's new one", len(f.publish))
	}
	f.send(store)
	if stored, live := storedAndLive(t, store); stored == live {
		t.Errorf("control: TL's stored visits and segments equal the live views' after a new visit of TL-2 no refresh stored")
	}
	if stored, live := storedAndLiveAfter(t, store, func() { refreshTimeline(t, store) }); stored != live {
		t.Errorf("TL's stored visits and segments differ from the live views' after the refresh:\nstored %s\n  live %s", stored, live)
	}
}

// readsIssueViews adds the read controls' extra rows, then runs the issue_timeline reads, TL-1's
// reads of the other views and the key controls.
func (v *readsOneIssue) readsIssueViews() {
	t, store := v.t, v.store
	clock := startPhases(t)
	// Add unrelated scan input only after checking the real refreshes and TL's stored rows.
	fillTimelineVolume(t, store.Client(telemetrytest.Admin), timelineReadNoise...)
	clock.done("inserting the read controls' extra rows")
	waitForVolumeMerges(t, store, "the read controls' merges to end")
	clock.mark()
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
	for _, view := range timelineIssueViews[1:] {
		tl1Reads[view] = startRead(t, store, telemetrytest.DispatchReader, timelineIssueQuery(view, "TL-1"), true)
	}
	wholeReads := map[string]func() read{}
	for _, view := range timelineIssueViews {
		wholeReads[view] = startRead(t, store, telemetrytest.Admin, "SELECT * FROM events."+view+" WHERE concat(project, '/', issue_key) = 'TL/TL-1'", true)
	}
	var rowBoundSlots, keySlots time.Duration
	for _, view := range timelineIssueViews[1:] {
		pruned := tl1Reads[view]()
		rowBoundSlots += pruned.took
		t.Logf("events.%s of TL-1: median %d ms, %d rows and %d bytes read", view, pruned.median, pruned.rows, pruned.bytes)
		prunedTL1[view] = pruned
	}
	clock.done(fmt.Sprintf("TL-1's row-bound view reads (%d, %s in their read slots)", len(tl1Reads), rowBoundSlots))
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

// readsWindowsAndPulls runs TL-2's and TL-9000's reads of the issue views (no check compares them
// with another read; they run here to even the parts' times), the 30-day figures and the
// pull-request reads.
func (v *readsOneIssue) readsWindowsAndPulls() {
	t, store := v.t, v.store
	clock := startPhases(t)
	admin := store.Client(telemetrytest.Admin)
	readStarted := time.Now()
	readsBegan := store.Query(t, telemetrytest.Admin, "SELECT toString(now64(6, 'UTC'))")
	// TL-2's and TL-9000's row-bound view reads, at once as in the issue views part, before the
	// timed reads.
	var otherIssueReads []func() read
	for _, issue := range []string{"TL-2", "TL-9000"} {
		for _, view := range timelineIssueViews[1:] {
			otherIssueReads = append(otherIssueReads, startRead(t, store, telemetrytest.DispatchReader, timelineIssueQuery(view, issue), false))
		}
	}
	var rowBoundSlots time.Duration
	for _, wait := range otherIssueReads {
		rowBoundSlots += wait().took
	}
	clock.done(fmt.Sprintf("TL-2's and TL-9000's row-bound view reads (%d, %s in their read slots)", len(otherIssueReads), rowBoundSlots))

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

func seedTimelineVolume(t *testing.T) *telemetrytest.Store {
	t.Helper()
	setupStarted := time.Now()
	store := migratedStoreWith(t, telemetrytest.EnvOptions())
	t.Logf("setting up the migrated store and reader took %s", time.Since(setupStarted))
	holdTimelineRefreshes(t, store)
	needViews(t, store, timelineRefresh)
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
	markRefreshReads(t, store)
	refreshTimeline(t, store)
	stored := count(t, store, volumeStoredRows)
	const batch = 250
	if stale := staleIssues(t, store); stored != batch || stale != volumeChangedIssues-batch {
		t.Fatalf("the first refresh stored %d distinct issues and left %d stale, want exactly %d stored and %d stale", stored, stale, batch, volumeChangedIssues-batch)
	}
	peak = refreshPeak(t, store)
	t.Logf("the first refresh's batch of %d issues peaked at %d bytes", stored, peak)
	return peak
}

// checkTimelineVolumeFill checks the store after the fill's refreshes (the first, by
// firstTimelineVolumeRefresh, and the rest until no issue was stale, which took elapsed): every
// changed issue stored, the query log's count of the refreshes, and their peak memory.
func checkTimelineVolumeFill(t *testing.T, store *telemetrytest.Store, refreshes int, elapsed time.Duration) (readRows int) {
	t.Helper()
	if got := count(t, store, volumeStoredRows); got != volumeChangedIssues {
		t.Fatalf("%d refreshes stored %d distinct issues, want all %d", refreshes, got, volumeChangedIssues)
	}
	if got := count(t, store, "SELECT uniqExact(project, issue_key) FROM events.timeline_changes "+
		"WHERE (project, issue_key) NOT IN (SELECT project, issue_key FROM events.issue_timeline_rows FINAL)"); got != 0 {
		t.Fatalf("%d refreshes left %d changed issues without a stored row", refreshes, got)
	}
	peak := refreshPeak(t, store)
	if peak <= 0 {
		t.Fatalf("the query log shows a measured peak of %d bytes for the fill, want a positive peak", peak)
	}
	fill, _ := refreshReadCounts(t, store, refreshes)
	t.Logf("the stored rows filled in %d refreshes, the %d after the first in %s; they read %d rows and a refresh's peak memory was %d bytes", refreshes, refreshes-1, elapsed, fill, peak)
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

func refreshReadCounts(t *testing.T, store *telemetrytest.Store, expected int) (readRows, writtenRows int) {
	t.Helper()
	return readTimelineRefreshLog(t, store, expected, expected)
}

func readTimelineRefreshLog(t *testing.T, store *telemetrytest.Store, expectedRefreshes, expectedInserts int) (readRows, writtenRows int) {
	t.Helper()
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "SYSTEM FLUSH LOGS"); err != nil {
		t.Fatal(err)
	}
	result := store.Query(t, telemetrytest.Admin, "SELECT count(), "+
		"countIf(client_name = 'refreshable materialized view' AND query LIKE 'INSERT INTO events.issue_timeline_rows (%'), "+
		"sum(read_rows), sum(written_rows) FROM system.query_log WHERE type = 'QueryFinish' "+refreshLogSinceMark)
	fields := strings.Split(result, "\t")
	if len(fields) != 4 || fields[1] != strconv.Itoa(expectedRefreshes) {
		t.Fatalf("UNKNOWN: the query log returned %q (inserts, refresh inserts, read rows, written rows), want %d completed timeline refresh inserts", result, expectedRefreshes)
	}
	if fields[0] != strconv.Itoa(expectedInserts) {
		t.Fatalf("the query log holds %s timeline inserts, want %d (%d completed refresh inserts)", fields[0], expectedInserts, expectedRefreshes)
	}
	readRows, readErr := strconv.Atoi(fields[2])
	writtenRows, writeErr := strconv.Atoi(fields[3])
	if readErr != nil || writeErr != nil {
		t.Fatalf("UNKNOWN: cannot read the timeline refresh row counts from %q", result)
	}
	markRefreshReads(t, store)
	return readRows, writtenRows
}

func markRefreshReads(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	store.Query(t, telemetrytest.Admin, "SELECT 'refresh mark'")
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
    concat('{"repo":"example/proofs-', toString(issue_no % 50), '","number":',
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
	`INSERT INTO events.legion_state_events (deployment, project, state_id, run, seq, first_seq, last_seq, at, more, kind, issue_key, event, project_key, written_at)
WITH ['architect', 'planner', 'implementer', 'tester'] AS roles,
    ['admitted', 'planning', 'implementing', 'testing', 'reviewing', 'implementing', 'testing', 'reviewing', 'merging', 'retro'] AS phases,
    ['idle', 'working'] AS states
SELECT 'volume-claims', p, 'volume-claims', 'volume-claims-run', n, n, n,
    toDateTime64('2026-12-01 00:00:00', 3, 'UTC') + toIntervalSecond(i * 20), 0, 'change', k,
    concat('{"seq":', toString(n), ',"kind":"change","changes":[', multiIf(i = 0, '{"field":"slot","old":null,"new":0}',
        i % 1001 = 1 AND i < 10011, concat('{"field":"phase","old":', if(i = 1, 'null', concat('"', phases[intDiv(i, 1001)], '"')),
            ',"new":"', phases[intDiv(i, 1001) + 1], '"}'),
        concat('{"field":"claim","role":"', roles[c % 4 + 1], '","old":',
            multiIf(c < 4, if(c = 2, '"working"', 'null'), (c - 3) % 97 = 0, 'null',
                concat('"', states[intDiv(c - 4, 4) % 2 + 1], '"')),
            ',"new":', if((c + 1) % 97 = 0, 'null', concat('"', states[intDiv(c, 4) % 2 + 1], '"')), '}')), ']}'),
    p, now64(3)
FROM (
    SELECT p, k, i * 20 + issue_no AS n, i,
        greatest(toInt64(i) - 2 - intDiv(greatest(toInt64(i) - 2, 0), 1001), 0) AS c
    FROM (SELECT * FROM ` + volumeLoadKeys + ` WHERE issue_no < 20) AS issues
    CROSS JOIN (SELECT number AS i FROM numbers(10012)) AS offsets
)`,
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
SELECT concat('github.', toString(number)), toString(number), '', concat('example/proofs-', toString(number %% 50)),
    if(number %% 3 = 0, 'review', 'pr'), if(number %% 3 = 0, 'submitted', ['opened', 'synchronize', 'labeled', 'enqueued', 'dequeued', 'closed'][number %% 6 + 1]),
    1 + intDiv(number, 50) %% 400, toDateTime64('2026-11-01 00:00:00', 3, 'UTC') + toIntervalSecond(number),
    concat('{"state":"commented","updated_at":"2026-11-02T00:00:00Z","submitted_at":"2026-11-02T00:00:00Z","merged":"false","body":"', repeat('review text ', 50), '"}'),
    '', '', now64(3)
FROM numbers(%d, %d)`
