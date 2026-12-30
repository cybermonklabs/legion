package marks

import (
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/metrics"
)

// Measure is what the marks of a slice are like at one moment. A time is zero where there is none.
//
// Standing is how many marks stand, and Oldest when the oldest of them was set. WaitsSince is since when mail has waited for
// the session for which it waits longest, by the answers. Each counts until the end of its mark was read, also without that
// mark: its agent may be frozen.
type Measure struct {
	Standing   int
	Oldest     time.Time
	WaitsSince time.Time
}

// Measure reads the marks as they are now.
func (m *Marks) Measure() Measure {
	m.mu.Lock()
	defer m.mu.Unlock()
	var all Measure
	for _, of := range m.sessions {
		for _, known := range of {
			if known.stands {
				all.Standing++
				all.Oldest = earlier(all.Oldest, known.at)
			}
			if !known.answer.hasEnded() {
				all.WaitsSince = earlier(all.WaitsSince, known.answer.Since)
			}
		}
	}
	return all
}

// Register serves the marks of every slice of the process on registry. Each series but the owners' is
// there from the start, and 0 where no mark stands or no mail waits: a missing one says that fan-out does
// not report. The owners' is there for as long as the process can read the store of marks.
func (w *Watch) Register(registry *metrics.Registry) {
	registry.NewGaugeFunc("envoy_marks_standing", "The marks that stand on the sessions of suspended agents",
		func() int64 { return int64(w.measure().Standing) })
	registry.NewFloatGaugeFunc("envoy_marks_oldest_seconds", "How long the oldest mark that stands has stood, 0 for none",
		func() float64 { return w.since(w.measure().Oldest) })
	registry.NewFloatGaugeFunc("envoy_marks_mail_waits_seconds", "The longest that mail has waited for a session under a mark that is not known to have ended, 0 for none",
		func() float64 { return w.since(w.measure().WaitsSince) })
	registry.NewGaugeSetFunc("envoy_marks_owner_incomplete", "1 for each owner of ENVOY_MARK_OWNERS whose complete key does not name the present store of marks, 0 for each other",
		func() []metrics.GaugeSample { return w.incompleteOwners() })
}

func (w *Watch) measure() Measure {
	w.mu.Lock()
	of := slices.Collect(maps.Keys(w.slices))
	w.mu.Unlock()
	var all Measure
	for _, m := range of {
		one := m.Measure()
		all.Standing += one.Standing
		all.Oldest = earlier(all.Oldest, one.Oldest)
		all.WaitsSince = earlier(all.WaitsSince, one.WaitsSince)
	}
	return all
}

func (w *Watch) since(at time.Time) float64 {
	if at.IsZero() {
		return 0
	}
	return max(0, w.now().Sub(at).Seconds())
}

func (w *Watch) incompleteOwners() []metrics.GaugeSample {
	w.mu.Lock()
	defer w.mu.Unlock()
	samples := make([]metrics.GaugeSample, 0, len(w.incomplete))
	for _, owner := range slices.Sorted(maps.Keys(w.incomplete)) {
		value := int64(0)
		if w.incomplete[owner] {
			value = 1
		}
		samples = append(samples, metrics.GaugeSample{Labels: [][2]string{{"owner", owner}}, Value: value})
	}
	return samples
}

func earlier(a, b time.Time) time.Time {
	if a.IsZero() || !b.IsZero() && b.Before(a) {
		return b
	}
	return a
}
