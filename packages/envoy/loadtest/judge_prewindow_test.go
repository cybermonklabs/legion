package main

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
)

// TestTheJudgeJudgesThePrewindowPhase: a run with a pre-window phase and a base has each line of
// the phase (prewindowMeasures) among the judge's measures, the base of each covered loop among
// them, so the run's verdict holds them.
func TestTheJudgeJudgesThePrewindowPhase(t *testing.T) {
	t.Parallel()
	bg := prewindowRun(10, hundred, timesBase(10), []float64{40, 75}, 60)
	ms := runJudgeMeasures(judgeInput{Background: bg})
	bases := 0
	for _, m := range prewindowMeasures(bg) {
		if !hasMeasure(ms, m.ID) {
			t.Errorf("the judge's measures hold no %s", m.ID)
		}
		if strings.HasSuffix(m.ID, ".base") {
			bases++
		}
	}
	if bases == 0 {
		t.Error("the phase gives no background.<loop>.base line")
	}
}

// TestTheWindowsOwnMeasuresNameWhatCameFromBeforeIt: an oldest-unsent reading v taken at t is of
// an event committed at t − v, so the readings of the window's first minutes that reach back before
// its start are counted apart, and the greatest reading is the greatest of the window's own events;
// readings outside the window count for neither. A live delivery the server timed from its event's
// created_at stays in its path's line, which two slow ones of 100 fail, and the report gives their
// count beside it.
func TestTheWindowsOwnMeasuresNameWhatCameFromBeforeIt(t *testing.T) {
	t.Parallel()
	ws, we := winStart, winStart.Add(time.Hour)
	reading := func(at time.Time, v float64) processScrape {
		return processScrape{At: at, Series: map[string]float64{outbox.OldestUnsentMetric: v}}
	}
	procs := []dispatchProcess{
		{Address: "10.0.0.1:8080", Scrapes: []processScrape{
			reading(ws.Add(-5*time.Second), 900), reading(ws.Add(10*time.Second), 300), reading(ws.Add(20*time.Second), 310),
			reading(ws.Add(30*time.Second), 5),
		}},
		{Address: "10.0.0.2:8080", Scrapes: []processScrape{reading(ws.Add(40*time.Second), 8), reading(we.Add(5*time.Second), 1000)}},
	}
	got := outboxOldestUnsentOf(procs, ws, we)
	if got.Max == nil || *got.Max != 8 || got.BeforeWindow != 2 || got.BeforeWindowMax == nil || *got.BeforeWindowMax != 310 {
		t.Fatalf("the window's oldest-unsent readings are %+v (max %v, before-window max %v), want the greatest own 8 and 2 before the window, the greatest 310",
			got, shown(got.Max), shown(got.BeforeWindowMax))
	}

	delta := map[string]float64{}
	bus := map[string]string{"path": string(events.DeliveredBus)}
	histObs(delta, liveDeliveryMetric, bus, slices.Repeat([]float64{0.1}, 98)...)
	histObs(delta, liveDeliveryMetric, bus, 90, 95)
	delta[metricKey(liveDeliveryBeforeStartMetric, bus)] = 2
	ms := runJudgeMeasures(judgeInput{Window: windowSeries{Delta: delta}, OutboxOldestUnsentMax: got.Max,
		OutboxBeforeWindow: got.BeforeWindow, OutboxBeforeWindowMax: got.BeforeWindowMax})
	if m := measureByID(t, ms, liveP99ID(events.DeliveredBus)); m.State != measureFail {
		t.Errorf("98 publishes at 0.1 s and 2 timed from their created_at at 90 and 95 s: %s is %s, want a fail with every frame counted", m.ID, m.State)
	}
	for id, want := range map[string]float64{"live.bus.before_start": 2, measureOutboxBeforeWindow: 2, measureOutboxBeforeWindowMax: 310, "outbox.oldest_unsent.max": 8} {
		if m := measureByID(t, ms, id); m.Gated || m.Value == nil || *m.Value != want {
			t.Errorf("%s is %+v, want %g reported, not gated", id, m, want)
		}
	}
}
