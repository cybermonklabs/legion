package session

import "github.com/sjawhar/envoy/internal/metrics"

// SessionStartsMetric and SessionEndsMetric name the native session registration lifecycle counts.
const (
	SessionStartsMetric = "envoy_session_starts_total"
	SessionEndsMetric   = "envoy_session_ends_total"
	EndCleanStop        = "clean_stop"
	EndReaped           = "reaped"
)

// LifecycleCounts counts only native successful registration writes and removals. Cache changes
// are not lifecycle events: every listener observes them, and MaxAge removes rows without a native
// delete. The registry retains these counters for abandoned calls that can still land.
type LifecycleCounts struct {
	starts *metrics.FixedCounter
	ends   *metrics.FixedCounter
}

// NewLifecycleCounts registers the process-local lifecycle counters. No session identity is a label.
func NewLifecycleCounts(met *metrics.Registry) *LifecycleCounts {
	return &LifecycleCounts{
		starts: met.NewFixedCounter(SessionStartsMetric, "Successful registration writes whose winning attempt found no registration"),
		ends:   met.NewFixedCounter(SessionEndsMetric, "Native removals of present session registrations, by how they ended; MaxAge expiry is not counted", metrics.Label{Name: "how", Values: []string{EndCleanStop, EndReaped}}),
	}
}

// WithSessionLifecycle records native registration starts and ends on counts, which must not change
// after the registry opens. A nil counts records nothing.
func WithSessionLifecycle(counts *LifecycleCounts) SessionRegistryOption {
	return func(o *sessionRegistryOpts) { o.lifecycle = counts }
}

func (c *LifecycleCounts) started() {
	if c != nil {
		c.starts.Inc()
	}
}

func (c *LifecycleCounts) ended(how string) {
	if c != nil {
		c.ends.Inc(how)
	}
}
