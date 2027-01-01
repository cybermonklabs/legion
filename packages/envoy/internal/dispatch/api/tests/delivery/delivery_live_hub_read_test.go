//go:build testhooks

package delivery_test

import (
	"encoding/json"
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
			patchHubIssue(t, rig.Handler, "HUB-4", map[string]any{"title": "The first change"})
			rig.PassQuiet(t)
			point.Wait(t, hold.name)
			patchHubIssue(t, rig.Handler, "HUB-5", map[string]any{"title": "The second change"})
			rig.WaitForEventCursor(t, apitest.EventHead(t, rig.Database), "the second change while the read is held")
			point.proceed()

			delta := conn.Delta(t, "b")
			testserver.RequireBoardTitles(t, "the recompute's delta", delta.Set["columns"], map[string]string{"HUB-4": "The first change", "HUB-5": "The second change"})
			landsOnBoard(t, rig, held, delta)
			rig.SettlePastQuiet(t)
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
	patchHubIssue(t, rig.Handler, "HUB-4", map[string]any{"title": "The first change"})
	rig.PassQuiet(t)
	point.Wait(t, "recompute read")
	apitest.SeedLegionObservation(t, rig.Database, "HUB", "HUB-5", legion.FieldPhase, `"implementing"`, rig.Clock.Now())
	apitest.NotifyChannel(t, rig.Database, legion.StateChannel, "HUB")
	rig.WaitFor(t, start, "the hub to take the notice of the new phase while the read is held", func(note core.DeliveryHubNoteForTest) bool {
		return testserver.NoteIs("notified")(note) && core.DeliveryHubNoteChannelForTest(&note) == legion.StateChannel
	})
	point.proceed()

	requirePhase := func(what string, columns json.RawMessage, want string) {
		t.Helper()
		var board core.LegionBoardResponseForTest
		if err := json.Unmarshal(columns, &board.Columns); err != nil {
			t.Fatalf("%s: decode the board's columns %s: %v", what, columns, err)
		}
		if got := testserver.LegionCard(t, board, "HUB-5").Phase; got != want {
			t.Fatalf("%s shows HUB-5 in %q, want %q", what, got, want)
		}
	}
	first := conn.Delta(t, "b")
	testserver.RequireBoardTitles(t, "the first recompute's delta", first.Set["columns"], map[string]string{"HUB-4": "The first change"})
	requirePhase("the first recompute's delta", first.Set["columns"], legion.PhaseAwaitingPerson)
	held = testserver.ApplyLiveDelta(t, core.LegionBoardViewForTest, held, first)
	rig.PassQuiet(t)
	again := conn.Delta(t, "b")
	requirePhase("the second recompute's delta", again.Set["columns"], legion.PhaseImplementing)
	landsOnBoard(t, rig, held, again)
	rig.SettlePastQuiet(t)
	if n := rig.RecomputesSince(start); n != 2 {
		t.Fatalf("recomputes for a change and a Legion notice after its read = %d, want 2", n)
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
	now := rig.Clock.Now()
	apitest.SeedLegionObservation(t, rig.Database, "HUB", issue, legion.FieldPhase, `"implementing"`, now)
	passAnnouncedQuiet(t, rig, "HUB")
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
