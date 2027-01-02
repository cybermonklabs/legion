package store

import (
	"time"

	"github.com/sjawhar/envoy/internal/metrics"
)

const (
	turnGranted = "granted"
	turnExpired = "expired"
	turnFull    = "full"
	turnFailed  = "failed"

	turnOfRequest   = "request"
	turnOfCommitted = "committed"
	turnOfServer    = "server"
)

type turnMetrics struct {
	waits           *metrics.FixedHistogram
	held            *metrics.FixedHistogram
	longest         *metrics.FixedGauge
	places          *metrics.FixedGauge
	most            map[string]time.Duration
	holdsEnded      *metrics.FixedCounter
	holdsEndedAgain *metrics.FixedCounter
	lastEndedAgain  *metrics.FixedGauge
	holdsPassed     *metrics.FixedCounter
	longWaits       *metrics.FixedCounter
}

// RegisterTurnMetrics serves on registry how the writers of p wait for their turn (BeginInTurn),
// each by writer: a request that has committed no write of its own, a request that has, and a write
// without WithTurnRequest's mark.
func (p *Pool) RegisterTurnMetrics(registry *metrics.Registry) {
	writers := metrics.Label{Name: "writer", Values: []string{turnOfRequest, turnOfCommitted, turnOfServer}}
	if p.TurnLimits().Wait > 0 {
		registry.NewGaugeFunc("envoy_dispatch_owner_turn_wait_bound_seconds",
			"How long a request waits in all for its turn on the issues, documents and projects it writes, before it is refused with EDIT_QUEUE_FULL.",
			func() int64 { return int64(p.TurnLimits().Wait / time.Second) })
	}
	steps := metrics.Label{Name: "step", Values: BackgroundStepNames}
	served := &turnMetrics{
		waits: registry.NewFixedHistogram("envoy_dispatch_owner_turn_wait_seconds",
			"The time from a write's start to its turn, or to the end of its wait, without the load of an edit's document, by writer and outcome.",
			metrics.LimitBuckets, writers,
			metrics.Label{Name: "outcome", Values: []string{turnGranted, turnExpired, turnFull, turnFailed}}),
		held: registry.NewFixedHistogram("envoy_dispatch_owner_turn_held_seconds",
			"The time that a write kept its turn, from its locks to the end of its transaction or of its last publish, by writer.",
			metrics.LimitBuckets, writers),
		longest: registry.NewFixedGauge("envoy_dispatch_owner_turn_longest_wait_seconds",
			"The longest wait for a turn since this process started, by writer.", writers),
		places: registry.NewFixedGauge("envoy_dispatch_owner_turn_places_in_use",
			"Writers that wait in Postgres for a lock of another process, each with a connection."),
		most: map[string]time.Duration{},
		holdsEnded: registry.NewFixedCounter("envoy_dispatch_background_holds_ended_total",
			"Steps of the server that were stopped because they kept their locks for as long as they may, by step.", steps),
		holdsEndedAgain: registry.NewFixedCounter("envoy_dispatch_background_holds_ended_again_total",
			"The third such end in a row for one item of the step's work, or for a step that works on a batch, and each one after it, by step.", steps),
		// A collector can drop the first sample of a counter and count from there, so an end before
		// the first scrape of a process shows only in a gauge.
		lastEndedAgain: registry.NewFixedGauge("envoy_dispatch_background_last_hold_ended_again_timestamp_seconds",
			"When this process last counted an end in envoy_dispatch_background_holds_ended_again_total, by step; 0 for never.", steps),
		holdsPassed: registry.NewFixedCounter("envoy_dispatch_background_holds_passed_total",
			"Steps that kept their locks for longer than 5 s, by step.", steps),
		longWaits: registry.NewFixedCounter("envoy_dispatch_background_long_waits_total",
			"The third time in a row that a step began again because it did not get its locks, and each time after it, by step.", steps),
	}
	p.turns.mu.Lock()
	defer p.turns.mu.Unlock()
	p.turns.metrics = served
}

func (m *turnMetrics) waited(writer, outcome string, took time.Duration) {
	if m == nil {
		return
	}
	m.waits.Observe(took.Seconds(), writer, outcome)
	if took > m.most[writer] {
		m.most[writer] = took
		m.longest.Set(took.Seconds(), writer)
	}
}

func (m *turnMetrics) kept(writer string, took time.Duration) {
	if m != nil {
		m.held.Observe(took.Seconds(), writer)
	}
}

func (m *turnMetrics) placesInUse(places int) {
	if m != nil {
		m.places.Set(float64(places))
	}
}

func (m *turnMetrics) holdEnded(step string, inARow int, at time.Time) {
	if m == nil {
		return
	}
	m.holdsEnded.Inc(step)
	if inARow >= 3 {
		m.holdsEndedAgain.Inc(step)
		m.lastEndedAgain.Set(float64(at.UnixMilli())/1000, step)
	}
}

func (m *turnMetrics) holdPassed(step string) {
	if m != nil {
		m.holdsPassed.Inc(step)
	}
}

func (m *turnMetrics) longWait(step string) {
	if m != nil {
		m.longWaits.Inc(step)
	}
}
