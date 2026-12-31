package store

import (
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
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
	waits   *metrics.FixedHistogram
	held    *metrics.FixedHistogram
	longest *metrics.FixedGauge
	places  *metrics.FixedGauge
	most    map[string]time.Duration
}

// RegisterTurnMetrics serves on registry how the writers of p wait for their turn (BeginInTurn),
// each by writer: a request that has committed nothing, a request that has, and the server's own.
func (p *Pool) RegisterTurnMetrics(registry *metrics.Registry) {
	writers := metrics.Label{Name: "writer", Values: []string{turnOfRequest, turnOfCommitted, turnOfServer}}
	if p.TurnLimits().Wait > 0 {
		registry.NewGaugeFunc("envoy_dispatch_owner_turn_wait_bound_seconds",
			"How long a request waits in all for its turn on the issues, documents and projects it writes, before it is refused with EDIT_QUEUE_FULL.",
			func() int64 { return int64(p.TurnLimits().Wait / time.Second) })
	}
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
