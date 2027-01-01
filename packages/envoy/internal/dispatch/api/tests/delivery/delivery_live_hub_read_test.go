//go:build testhooks

package delivery_test

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type notePause struct {
	mu    sync.Mutex
	armed *pausePoint
}

type pausePoint struct {
	match   func(core.DeliveryHubNoteForTest) bool
	each    bool
	reached chan struct{}
	reach   sync.Once
	note    core.DeliveryHubNoteForTest
	resume  chan struct{}
	once    sync.Once
}

func pauseNotes(hub *core.DeliveryHubForTest) *notePause {
	pause := &notePause{}
	observe, lifetime := (*core.DeliveryHubObserveForTest(hub)), core.DeliveryHubLifetimeForTest(hub)
	(*core.DeliveryHubObserveForTest(hub)) = func(note core.DeliveryHubNoteForTest) {
		observe(note)
		pause.mu.Lock()
		point := pause.armed
		if point == nil || !point.match(note) {
			pause.mu.Unlock()
			return
		}
		if !point.each {
			pause.armed = nil
		}
		point.reach.Do(func() {
			point.note = note
			close(point.reached)
		})
		pause.mu.Unlock()
		select {
		case <-point.resume:
		case <-lifetime.Done():
		}
	}
	return pause
}

func (p *notePause) At(match func(core.DeliveryHubNoteForTest) bool) *pausePoint {
	return p.arm(&pausePoint{match: match})
}

func (p *notePause) AtEach(match func(core.DeliveryHubNoteForTest) bool) *pausePoint {
	return p.arm(&pausePoint{match: match, each: true})
}

func (p *notePause) arm(point *pausePoint) *pausePoint {
	point.reached, point.resume = make(chan struct{}), make(chan struct{})
	p.mu.Lock()
	p.armed = point
	p.mu.Unlock()
	return point
}

func (p *pausePoint) Wait(t *testing.T, what string) core.DeliveryHubNoteForTest {
	t.Helper()
	testwait.Receive(t, "the hub's note "+what, p.reached)
	return p.note
}

func (p *pausePoint) proceed() { p.once.Do(func() { close(p.resume) }) }

func TestAMarkMadeBeforeAReadTakesItsPositionIsThatReadsToAnswer(t *testing.T) {
	t.Parallel()
	holds := []struct {
		name  string
		match func(core.DeliveryHubNoteForTest) bool
	}{
		{"before its position", testserver.RecomputeBegin(core.DeliveryCauseChangeForTest)},
		{"past its position", testserver.NoteIs("recompute position")},
	}
	for _, hold := range holds {
		t.Run(hold.name, func(t *testing.T) {
			var pause *notePause
			rig := testserver.NewStillHubRig(t, func(hub *core.DeliveryHubForTest) { pause = pauseNotes(hub) })
			apitest.SeedHubSettings(t, rig.Database)
			conn := testserver.NewFakeLiveConn()
			rig.Hub.Subscribe(conn, testserver.SubscribeFrame("t", testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, "")))
			held := conn.Snapshot(t, "t").Body
			rig.SettlePastQuiet(t)

			start := rig.Mark()
			point := pause.At(hold.match)
			apitest.UpsertPR(t, rig.Database, apitest.HubPR(1, rig.Clock.Now().Add(-2*time.Hour)))
			rig.PassQuiet(t)
			note := point.Wait(t, hold.name)
			apitest.UpsertPR(t, rig.Database, apitest.HubPR(2, rig.Clock.Now().Add(-time.Hour)))
			second := latestChange(t, rig.Database)
			core.DeliveryHubCatchUpNowForTest(rig.Hub)
			if changeSeq, _ := rig.Cursors(); changeSeq != second {
				t.Fatalf("the hub's change cursor while the read is held = %d, want the second merge's %d", changeSeq, second)
			}
			if core.DeliveryHubNoteWhatForTest(&note) == "recompute position" && core.DeliveryHubNoteThroughForTest(&note) >= second {
				t.Fatalf("the read's position %d already holds the second merge (%d): the window was not forced", core.DeliveryHubNoteThroughForTest(&note), second)
			}
			point.proceed()

			delta := conn.Delta(t, "t")
			if got := slices.Sorted(slices.Values(testserver.LiveUpsertIDs(t, delta, "prs"))); !slices.Equal(got, []string{"acme/widgets#1", "acme/widgets#2"}) {
				t.Fatalf("the recompute's delta upserts %v, want both merges", got)
			}
			testserver.RequireLandsOnRead(t, rig.Handler, rig.Database, core.DeliveryLiveTimelineForTest, held, delta, "")
			rig.SettlePastQuiet(t)
			holdsSecond := func(note core.DeliveryHubNoteForTest) bool {
				return core.DeliveryHubNoteWhatForTest(&note) == "recompute position" && core.DeliveryHubNoteThroughForTest(&note) >= second
			}
			if n := rig.Count(start, holdsSecond); core.DeliveryHubNoteWhatForTest(&note) == "recompute begin" && n != 1 {
				t.Fatalf("reads whose position holds the second merge = %d, want the held read's 1", n)
			}
			if n := rig.RecomputesSince(start); n != 1 {
				t.Fatalf("recomputes for two merges the one read holds = %d, want 1", n)
			}
		})
	}
}

func TestAChangeAfterAReadsPositionRecomputesTheViewAgain(t *testing.T) {
	t.Parallel()
	var pause *notePause
	rig := testserver.NewStillHubRig(t, func(hub *core.DeliveryHubForTest) { pause = pauseNotes(hub) })
	apitest.SeedHubSettings(t, rig.Database)
	conn := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("t", testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, "")))
	held := conn.Snapshot(t, "t").Body
	rig.SettlePastQuiet(t)

	start := rig.Mark()
	point := pause.At(testserver.NoteIs("recompute read"))
	apitest.UpsertPR(t, rig.Database, apitest.HubPR(1, rig.Clock.Now().Add(-2*time.Hour)))
	rig.PassQuiet(t)
	note := point.Wait(t, "recompute read")
	apitest.UpsertPR(t, rig.Database, apitest.HubPR(2, rig.Clock.Now().Add(-time.Hour)))
	second := latestChange(t, rig.Database)
	if core.DeliveryHubNoteThroughForTest(&note) >= second {
		t.Fatalf("the read's position %d holds the second merge (%d)", core.DeliveryHubNoteThroughForTest(&note), second)
	}
	core.DeliveryHubCatchUpNowForTest(rig.Hub)
	point.proceed()

	first := conn.Delta(t, "t")
	if got := testserver.LiveUpsertIDs(t, first, "prs"); !slices.Equal(got, []string{"acme/widgets#1"}) {
		t.Fatalf("the first recompute's delta upserts %v, want only the merge its read held", got)
	}
	held = testserver.ApplyLiveDelta(t, core.DeliveryLiveTimelineForTest, held, first)
	rig.PassQuiet(t)
	again := conn.Delta(t, "t")
	if got := testserver.LiveUpsertIDs(t, again, "prs"); !slices.Equal(got, []string{"acme/widgets#2"}) {
		t.Fatalf("the second recompute's delta upserts %v, want the merge after the read", got)
	}
	testserver.RequireLandsOnRead(t, rig.Handler, rig.Database, core.DeliveryLiveTimelineForTest, held, again, "")
	rig.SettlePastQuiet(t)
	if n := rig.RecomputesSince(start); n != 2 {
		t.Fatalf("recomputes for a merge and one after its read = %d, want 2", n)
	}
}

// TestAnOlderReadPutsBackNoOldUnfetchableCount holds a view's read that counted no unfetchable pull
// request, and lets another view's later read, which counted one, end first.
func TestAnOlderReadPutsBackNoOldUnfetchableCount(t *testing.T) {
	t.Parallel()
	var pause *notePause
	rig := testserver.NewStillHubRig(t, func(hub *core.DeliveryHubForTest) { pause = pauseNotes(hub) })
	apitest.SeedHubSettings(t, rig.Database)
	apitest.UpsertPR(t, rig.Database, apitest.HubPR(1, rig.Clock.Now().Add(-3*time.Hour)))
	conn := testserver.NewFakeLiveConn()
	timeline, pipeline := testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, ""), testserver.LivePipelineView(nil)
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("t", timeline))
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("p", pipeline))
	conn.FirstSnapshots(t, "t", "p")
	rig.SettlePastQuiet(t)
	ofView := func(view core.DeliveryLiveView, what string) func(core.DeliveryHubNoteForTest) bool {
		t.Helper()
		spec, refusal := core.ParseDeliveryLiveViewForTest(view)
		if refusal != nil {
			t.Fatalf("read the %s view: %+v", view.Kind, refusal)
		}
		return func(note core.DeliveryHubNoteForTest) bool {
			return core.DeliveryHubNoteWhatForTest(&note) == what && core.DeliveryHubNoteViewForTest(&note) == core.DeliveryLiveSpecKeyForTest(&spec)
		}
	}

	start := rig.Mark()
	older := pause.At(ofView(timeline, "recompute read"))
	testcleanup.Add(t, older.proceed)
	apitest.UpsertPR(t, rig.Database, apitest.HubPR(2, rig.Clock.Now().Add(-2*time.Hour)))
	rig.PassQuiet(t)
	older.Wait(t, "of the timeline's read, which has counted")
	rig.WaitFor(t, start, "the end of the pipeline's read beside it", ofView(pipeline, "recompute end"))

	if err := delivery.MarkPullRequestUnfetchable(t.Context(), rig.Database.Pool, "acme/widgets", 1, "the pull request is gone"); err != nil {
		t.Fatalf("mark the pull request unfetchable: %v", err)
	}
	core.DeliveryHubCatchUpNowForTest(rig.Hub)
	rig.WaitChangeCursor(t, latestChange(t, rig.Database))
	rig.Clock.Advance(core.ViewQuietForTest)
	rig.WaitFreshnessHeard(t, "the later read to count the unfetchable pull request", func(heard core.DeliveryFreshnessHeardForTest) bool {
		return core.DeliveryFreshnessHeardUnfetchableForTest(&heard) == 1
	})
	older.proceed()
	rig.SettlePastQuiet(t)

	var counts []int
	for len(conn.Frames) > 0 {
		if fresh, ok := (<-conn.Frames).Frame.(core.DeliveryLiveFreshness); ok {
			counts = append(counts, fresh.Freshness.UnfetchableCount)
		}
	}
	if !slices.Equal(counts, []int{1}) {
		t.Fatalf("the freshness frames carry the unfetchable counts %v, want 1 once: the held read's older count must not follow it", counts)
	}
}

// TestACountOfUnfetchablePullRequestsWaitsForNoOther holds one view's count at its statement. The
// count of another view ends meanwhile, and answers as the later of the two: a change that a count
// misses commits after that count began, and the change log then brings one with a higher number.
func TestACountOfUnfetchablePullRequestsWaitsForNoOther(t *testing.T) {
	t.Parallel()
	database, gate := storetest.Open(t), storetest.NewStatementGate()
	slow := storetest.TracedStore(t, database, gate)
	reached, resume := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(resume) })
	testcleanup.Add(t, release)
	countsUnfetchable := func(data pgx.TraceQueryStartData) bool {
		return strings.Contains(data.SQL, "unfetchable_at is not null")
	}
	gate.Arm(countsUnfetchable, func(context.Context, *pgx.Conn) {
		close(reached)
		<-resume
	})
	type ended struct {
		read int64
		err  error
	}
	var counter core.UnfetchableCounterForTest
	count := func(through *store.Store) <-chan ended {
		end := make(chan ended, 1)
		go func() {
			read, err := core.UnfetchableCounterReadForTest(&counter, t.Context(), through.Pool)
			end <- ended{read, err}
		}()
		return end
	}

	held := count(slow)
	testwait.Receive(t, "the first count to stand at its statement", reached)
	later := testwait.Receive(t, "the second count to end while the first stands", count(database))
	release()
	first := testwait.Receive(t, "the first count to end", held)
	if first.err != nil || later.err != nil {
		t.Fatalf("the counts end with %v and %v, want no error", first.err, later.err)
	}
	if first.read >= later.read {
		t.Errorf("the count that began first is read %d, and the one after it %d, want the lower number for the first", first.read, later.read)
	}
}

func TestAChangeLogResetDuringAReadKeepsTheViewDirty(t *testing.T) {
	t.Parallel()
	var pause *notePause
	rig := testserver.NewStillHubRig(t, func(hub *core.DeliveryHubForTest) { pause = pauseNotes(hub) })
	apitest.SeedHubSettings(t, rig.Database)
	conn := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("t", testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, "")))
	held := conn.Snapshot(t, "t").Body
	rig.SettlePastQuiet(t)

	start := rig.Mark()
	position := pause.At(testserver.NoteIs("recompute position"))
	apitest.UpsertPR(t, rig.Database, apitest.HubPR(1, rig.Clock.Now().Add(-2*time.Hour)))
	rig.PassQuiet(t)
	note := position.Wait(t, "recompute position")
	truncateChanges(t, rig.Database)
	core.DeliveryHubCatchUpNowForTest(rig.Hub)
	if changeSeq, _ := rig.Cursors(); changeSeq != 0 {
		t.Fatalf("the hub's change cursor after the reset = %d, want 0", changeSeq)
	}
	read := pause.At(testserver.NoteIs("recompute read"))
	position.proceed()
	read.Wait(t, "recompute read")
	apitest.UpsertPR(t, rig.Database, apitest.HubPR(2, rig.Clock.Now().Add(-time.Hour)))
	core.DeliveryHubCatchUpNowForTest(rig.Hub)
	if changeSeq, _ := rig.Cursors(); changeSeq != 1 || changeSeq > core.DeliveryHubNoteThroughForTest(&note) {
		t.Fatalf("the hub's change cursor after the merge = %d, want 1, at or below the read's position %d", changeSeq, core.DeliveryHubNoteThroughForTest(&note))
	}
	read.proceed()

	first := conn.Delta(t, "t")
	if got := testserver.LiveUpsertIDs(t, first, "prs"); !slices.Equal(got, []string{"acme/widgets#1"}) {
		t.Fatalf("the first recompute's delta upserts %v, want only the merge its read held", got)
	}
	held = testserver.ApplyLiveDelta(t, core.DeliveryLiveTimelineForTest, held, first)
	rig.PassQuiet(t)
	again := conn.Delta(t, "t")
	if got := testserver.LiveUpsertIDs(t, again, "prs"); !slices.Equal(got, []string{"acme/widgets#2"}) {
		t.Fatalf("the recompute after the reset's delta upserts %v, want the merge after the read", got)
	}
	testserver.RequireLandsOnRead(t, rig.Handler, rig.Database, core.DeliveryLiveTimelineForTest, held, again, "")
	rig.SettlePastQuiet(t)
	if n := rig.RecomputesSince(start); n != 2 {
		t.Fatalf("recomputes across a reset during a read = %d, want 2", n)
	}
}

func TestAnIssueTitleChangeDuringTheReadThatFirstNamesItRecomputesAgain(t *testing.T) {
	t.Parallel()
	var pause *notePause
	rig := testserver.NewStillHubRig(t, func(hub *core.DeliveryHubForTest) { pause = pauseNotes(hub) })
	apitest.SeedHubSettings(t, rig.Database)
	issue := testserver.CreateHubIssue(t, rig.Handler, map[string]any{"title": "Ship widgets"})
	conn := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("t", testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, "")))
	held := conn.Snapshot(t, "t").Body
	rig.SettlePastQuiet(t)

	start := rig.Mark()
	point := pause.At(testserver.NoteIs("recompute read"))
	apitest.UpsertPR(t, rig.Database, prNaming(1, rig.Clock.Now().Add(-2*time.Hour), issue))
	rig.PassQuiet(t)
	point.Wait(t, "recompute read")
	patchHubIssue(t, rig.Handler, issue, map[string]any{"title": "Ship the widgets"})
	rig.WaitForEventCursor(t, apitest.EventHead(t, rig.Database), "the retitle while the read is held")
	point.proceed()

	first := conn.Delta(t, "t")
	if got := liveMapValues(t, first, "issue_titles"); got[issue] != "Ship widgets" {
		t.Fatalf("the first recompute's issue_titles = %v, want %s under the title its read saw", got, issue)
	}
	held = testserver.ApplyLiveDelta(t, core.DeliveryLiveTimelineForTest, held, first)
	rig.PassQuiet(t)
	again := conn.Delta(t, "t")
	if got := liveMapValues(t, again, "issue_titles"); got[issue] != "Ship the widgets" {
		t.Fatalf("the second recompute's issue_titles = %v, want %s retitled", got, issue)
	}
	testserver.RequireLandsOnRead(t, rig.Handler, rig.Database, core.DeliveryLiveTimelineForTest, held, again, "")
	rig.SettlePastQuiet(t)
	if n := rig.RecomputesSince(start); n != 2 {
		t.Fatalf("recomputes for a merge and a retitle during its read = %d, want 2", n)
	}
}

func TestASessionTitleChangeDuringTheReadThatFirstNamesItRecomputesAgain(t *testing.T) {
	t.Parallel()
	var pause *notePause
	rig := testserver.NewStillHubRig(t, func(hub *core.DeliveryHubForTest) { pause = pauseNotes(hub) })
	apitest.SeedHubSettings(t, rig.Database)
	testserver.CreateHubIssue(t, rig.Handler, map[string]any{"title": "Hold the project"})
	conn := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("t", testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, "")))
	held := conn.Snapshot(t, "t").Body
	rig.SettlePastQuiet(t)

	const session = "ses_hub_reader"
	start := rig.Mark()
	point := pause.At(testserver.NoteIs("recompute read"))
	pr := apitest.HubPR(1, rig.Clock.Now().Add(-2*time.Hour))
	pr.Sessions = []string{session}
	apitest.UpsertPR(t, rig.Database, pr)
	rig.PassQuiet(t)
	point.Wait(t, "recompute read")
	testserver.AppendHubEvent(t, rig, core.OwnerEventForTest(issuekit.ProjectOwnerForTest("HUB"), "user_state.updated",
		model.Actor{Kind: "session", ID: session, Origin: &model.ActorOrigin{SessionTitle: "Hub reader"}}, model.UserStateEventPayload{}))
	rig.WaitForEventCursor(t, apitest.EventHead(t, rig.Database), "the session's titled event while the read is held")
	point.proceed()

	first := conn.Delta(t, "t")
	if got := liveMapValues(t, first, "session_titles"); got[session] != session {
		t.Fatalf("the first recompute's session_titles = %v, want %s shown by its id", got, session)
	}
	held = testserver.ApplyLiveDelta(t, core.DeliveryLiveTimelineForTest, held, first)
	rig.PassQuiet(t)
	again := conn.Delta(t, "t")
	if got := liveMapValues(t, again, "session_titles"); got[session] != "Hub reader" {
		t.Fatalf("the second recompute's session_titles = %v, want %s titled", got, session)
	}
	testserver.RequireLandsOnRead(t, rig.Handler, rig.Database, core.DeliveryLiveTimelineForTest, held, again, "")
	rig.SettlePastQuiet(t)
	if n := rig.RecomputesSince(start); n != 2 {
		t.Fatalf("recomputes for a merge and a session title during its read = %d, want 2", n)
	}
}
