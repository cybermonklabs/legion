//go:build testhooks

package delivery_test

import (
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/testwait"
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
			apitest.SeedLegionStates(t, rig.Handler, rig.Database, rig.Clock.Now(), "HUB")
			conn, snapshot := openIssue(t, rig)
			held := snapshot.Body
			rig.SettlePastQuiet(t)

			start := rig.Mark()
			point := pause.At(hold.match)
			changeHub(t, rig, "The first failure")
			rig.PassQuiet(t)
			point.Wait(t, hold.name)
			rig.WaitForEventCursor(t, changeHub(t, rig, "The second failure"), "the second change while the read is held")
			point.proceed()

			requireReadFailure(t, "the issue after the recompute", landsOnIssue(t, rig, held, conn.Delta(t, "b")), "The second failure")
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
	apitest.SeedLegionStates(t, rig.Handler, rig.Database, rig.Clock.Now(), "HUB")
	conn, snapshot := openIssue(t, rig)
	held := snapshot.Body
	rig.SettlePastQuiet(t)

	start := rig.Mark()
	point := pause.At(testserver.NoteIs("recompute read"))
	changeHub(t, rig, "The first failure")
	rig.PassQuiet(t)
	point.Wait(t, "recompute read")
	apitest.SeedLegionObservation(t, rig.Database, "HUB", hubIssue, legion.FieldPhase, `"reviewing"`, rig.Clock.Now())
	apitest.NotifyChannel(t, rig.Database, legion.StateChannel, "HUB")
	rig.WaitFor(t, start, "the hub to take the notice of the new phase while the read is held", func(note core.DeliveryHubNoteForTest) bool {
		return testserver.NoteIs("notified")(note) && core.DeliveryHubNoteChannelForTest(&note) == legion.StateChannel
	})
	point.proceed()

	held = testserver.ApplyLiveDelta(t, core.LegionIssueViewForTest, held, conn.Delta(t, "b"))
	requireReadFailure(t, "the issue after the first recompute", held, "The first failure")
	if phase := apitest.DecodeLegionIssue(t, held).State.Phase; phase == legion.PhaseReviewing {
		t.Fatalf("the issue after the first recompute is in %s, which was recorded after its read", phase)
	}
	rig.PassQuiet(t)
	requireReviewing(t, landsOnIssue(t, rig, held, conn.Delta(t, "b")))
	rig.SettlePastQuiet(t)
	if n := rig.RecomputesSince(start); n != 2 {
		t.Fatalf("recomputes for a change and a Legion notice after its read = %d, want 2", n)
	}
}
