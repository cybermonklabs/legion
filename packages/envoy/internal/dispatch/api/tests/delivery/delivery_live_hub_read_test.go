//go:build testhooks

package delivery_test

import (
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

type notePause struct {
	mu    sync.Mutex
	armed *pausePoint
}

type pausePoint struct {
	match   func(core.DeliveryHubNoteForTest) bool
	reached chan struct{}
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
		pause.armed = nil
		point.note = note
		pause.mu.Unlock()
		close(point.reached)
		select {
		case <-point.resume:
		case <-lifetime.Done():
		}
	}
	return pause
}

func (p *notePause) At(match func(core.DeliveryHubNoteForTest) bool) *pausePoint {
	point := &pausePoint{match: match, reached: make(chan struct{}), resume: make(chan struct{})}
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
	testserver.AppendHubEvent(t, rig, core.OwnerEventForTest(core.ProjectOwnerForTest("HUB"), "user_state.updated",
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
