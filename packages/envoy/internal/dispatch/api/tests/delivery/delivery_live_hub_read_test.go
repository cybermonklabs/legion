//go:build testhooks

package delivery_test

import (
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/legion"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type notePause struct {
	mu    sync.Mutex
	armed *pausePoint
}

type pausePoint struct {
	match   func(core.DeliveryHubNoteForTest) bool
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
		pause.armed = nil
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
			apitest.SeedLegionBoards(t, rig.Handler, rig.Database, rig.Clock.Now(), "HUB")
			conn, snapshot := openBoard(t, rig)
			held := snapshot.Body
			rig.SettlePastQuiet(t)

			start := rig.Mark()
			point := pause.At(hold.match)
			apitest.LogRetitle(t, rig.Database, "The first change", "HUB-4")
			rig.PassQuiet(t)
			note := point.Wait(t, hold.name)
			apitest.LogRetitle(t, rig.Database, "The second change", "HUB-5")
			second := latestChange(t, rig.Database)
			core.DeliveryHubCatchUpNowForTest(rig.Hub)
			if changeSeq, _ := rig.Cursors(); changeSeq != second {
				t.Fatalf("the hub's change cursor while the read is held = %d, want the second change's %d", changeSeq, second)
			}
			if core.DeliveryHubNoteWhatForTest(&note) == "recompute position" && core.DeliveryHubNoteThroughForTest(&note) >= second {
				t.Fatalf("the read's position %d already holds the second change (%d): the window was not forced", core.DeliveryHubNoteThroughForTest(&note), second)
			}
			point.proceed()

			delta := conn.Delta(t, "b")
			testserver.RequireBoardTitles(t, "the recompute's delta", delta.Set["columns"], map[string]string{"HUB-4": "The first change", "HUB-5": "The second change"})
			landsOnBoard(t, rig, held, delta)
			rig.SettlePastQuiet(t)
			holdsSecond := func(note core.DeliveryHubNoteForTest) bool {
				return core.DeliveryHubNoteWhatForTest(&note) == "recompute position" && core.DeliveryHubNoteThroughForTest(&note) >= second
			}
			if n := rig.Count(start, holdsSecond); core.DeliveryHubNoteWhatForTest(&note) == "recompute begin" && n != 1 {
				t.Fatalf("reads whose position holds the second change = %d, want the held read's 1", n)
			}
			if n := rig.RecomputesSince(start); n != 1 {
				t.Fatalf("recomputes for two changes the one read holds = %d, want 1", n)
			}
		})
	}
}

func TestAChangeAfterAReadsPositionRecomputesTheViewAgain(t *testing.T) {
	t.Parallel()
	var pause *notePause
	rig := testserver.NewStillHubRig(t, func(hub *core.DeliveryHubForTest) { pause = pauseNotes(hub) })
	apitest.SeedLegionBoards(t, rig.Handler, rig.Database, rig.Clock.Now(), "HUB")
	conn, snapshot := openBoard(t, rig)
	held := snapshot.Body
	rig.SettlePastQuiet(t)

	start := rig.Mark()
	point := pause.At(testserver.NoteIs("recompute read"))
	apitest.LogRetitle(t, rig.Database, "The first change", "HUB-4")
	rig.PassQuiet(t)
	note := point.Wait(t, "recompute read")
	apitest.LogRetitle(t, rig.Database, "The second change", "HUB-5")
	second := latestChange(t, rig.Database)
	if core.DeliveryHubNoteThroughForTest(&note) >= second {
		t.Fatalf("the read's position %d holds the second change (%d)", core.DeliveryHubNoteThroughForTest(&note), second)
	}
	core.DeliveryHubCatchUpNowForTest(rig.Hub)
	point.proceed()

	first := conn.Delta(t, "b")
	testserver.RequireBoardTitles(t, "the first recompute's delta", first.Set["columns"], map[string]string{"HUB-4": "The first change", "HUB-5": "The person's root"})
	held = testserver.ApplyLiveDelta(t, core.LegionBoardViewForTest, held, first)
	rig.PassQuiet(t)
	again := conn.Delta(t, "b")
	testserver.RequireBoardTitles(t, "the second recompute's delta", again.Set["columns"], map[string]string{"HUB-4": "The first change", "HUB-5": "The second change"})
	landsOnBoard(t, rig, held, again)
	rig.SettlePastQuiet(t)
	if n := rig.RecomputesSince(start); n != 2 {
		t.Fatalf("recomputes for a change and one after its read = %d, want 2", n)
	}
}

func TestAChangeLogResetDuringAReadKeepsTheViewDirty(t *testing.T) {
	t.Parallel()
	var pause *notePause
	rig := testserver.NewStillHubRig(t, func(hub *core.DeliveryHubForTest) { pause = pauseNotes(hub) })
	apitest.SeedLegionBoards(t, rig.Handler, rig.Database, rig.Clock.Now(), "HUB")
	conn, snapshot := openBoard(t, rig)
	held := snapshot.Body
	rig.SettlePastQuiet(t)

	start := rig.Mark()
	position := pause.At(testserver.NoteIs("recompute position"))
	apitest.LogRetitle(t, rig.Database, "The first change", "HUB-4")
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
	apitest.LogRetitle(t, rig.Database, "The second change", "HUB-5")
	core.DeliveryHubCatchUpNowForTest(rig.Hub)
	if changeSeq, _ := rig.Cursors(); changeSeq != 1 || changeSeq > core.DeliveryHubNoteThroughForTest(&note) {
		t.Fatalf("the hub's change cursor after the change = %d, want 1, at or below the read's position %d", changeSeq, core.DeliveryHubNoteThroughForTest(&note))
	}
	read.proceed()

	first := conn.Delta(t, "b")
	testserver.RequireBoardTitles(t, "the first recompute's delta", first.Set["columns"], map[string]string{"HUB-4": "The first change", "HUB-5": "The person's root"})
	held = testserver.ApplyLiveDelta(t, core.LegionBoardViewForTest, held, first)
	rig.PassQuiet(t)
	again := conn.Delta(t, "b")
	testserver.RequireBoardTitles(t, "the delta of the recompute after the reset", again.Set["columns"], map[string]string{"HUB-4": "The first change", "HUB-5": "The second change"})
	landsOnBoard(t, rig, held, again)
	rig.SettlePastQuiet(t)
	if n := rig.RecomputesSince(start); n != 2 {
		t.Fatalf("recomputes across a reset during a read = %d, want 2", n)
	}
}

func TestAnIssueTitleChangeDuringTheReadThatFirstNamesItRecomputesAgain(t *testing.T) {
	t.Parallel()
	var pause *notePause
	rig := testserver.NewStillHubRig(t, func(hub *core.DeliveryHubForTest) { pause = pauseNotes(hub) })
	apitest.SeedLegionBoards(t, rig.Handler, rig.Database, rig.Clock.Now(), "HUB")
	conn, snapshot := openBoard(t, rig)
	rig.SettlePastQuiet(t)

	start := rig.Mark()
	point := pause.At(testserver.NoteIs("recompute read"))
	issue := apitest.SeedLegionIssue(t, rig.Database, "HUB", 20, "Ship widgets", "z", nil, "")
	apitest.SeedLegionObservation(t, rig.Database, "HUB", issue, legion.FieldPhase, `"implementing"`, rig.Clock.Now())
	apitest.LogRetitle(t, rig.Database, "Ship widgets", issue)
	rig.PassQuiet(t)
	point.Wait(t, "recompute read")
	patchHubIssue(t, rig.Handler, issue, map[string]any{"title": "Ship the widgets"})
	rig.WaitForEventCursor(t, apitest.EventHead(t, rig.Database), "the retitle while the read is held")
	point.proceed()

	first := conn.Delta(t, "b")
	testserver.RequireBoardTitles(t, "the first recompute's delta", first.Set["columns"], map[string]string{issue: "Ship widgets"})
	held := testserver.ApplyLiveDelta(t, core.LegionBoardViewForTest, snapshot.Body, first)
	rig.PassQuiet(t)
	again := conn.Delta(t, "b")
	testserver.RequireBoardTitles(t, "the second recompute's delta", again.Set["columns"], map[string]string{issue: "Ship the widgets"})
	landsOnBoard(t, rig, held, again)
	rig.SettlePastQuiet(t)
	if n := rig.RecomputesSince(start); n != 2 {
		t.Fatalf("recomputes for a new issue and its retitle during the read = %d, want 2", n)
	}
}
