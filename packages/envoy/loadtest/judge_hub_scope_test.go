package main

import (
	"strings"
	"testing"
)

// Each recompute line of the live hub says that the hub's expiry of a view is outside the
// recompute series, beside whatever else it says; the dirty-age line says nothing of it.
func TestEachRecomputeLineSaysExpiryIsOutsideItsSeries(t *testing.T) {
	t.Parallel()
	delta := map[string]float64{}
	dirtyAges(delta, 0.1)
	recomputeTimes(delta, 0.1)
	for _, m := range hubMeasures(judgeInput{Window: windowSeries{Delta: delta}, Merges: &mergesRecord{}}) {
		says := strings.Contains(m.Reason, "expiry")
		switch m.ID {
		case measureHubRecomputeP95, measureHubRecomputeP99:
			if !says || !strings.Contains(m.Reason, "under 100") {
				t.Errorf("%s says %q; want its own reason and that the hub's expiry is outside the recompute series", m.ID, m.Reason)
			}
		default:
			if says {
				t.Errorf("%s says %q, which names the recompute series' scope", m.ID, m.Reason)
			}
		}
	}
}

// A measured build that exports no hub series leaves the hub's three times reported and not gated,
// each naming the series it lacks; a window whose scrapes were lost leaves them gated.
func TestABuildWithNoHubSeriesVoidsNoRun(t *testing.T) {
	t.Parallel()
	metrics := map[string]string{measureHubDirtyAgeP99: hubDirtyAgeMetric, measureHubRecomputeP95: hubRecomputeMetric, measureHubRecomputeP99: hubRecomputeMetric}
	for _, c := range []struct {
		name   string
		window windowSeries
		gated  bool
	}{
		{"a build of no hub series", windowSeries{Delta: map[string]float64{}}, false},
		{"a window of lost scrapes", windowSeries{Unmeasured: true, Reason: "a process had no scrape"}, true},
	} {
		ms := hubMeasures(judgeInput{Window: c.window, Merges: &mergesRecord{}})
		for id, metric := range metrics {
			m := measureByID(t, ms, id)
			if m.State != measureUnmeasured || m.Gated != c.gated || m.Reason == "" || strings.Contains(m.Reason, metric) == c.gated {
				t.Errorf("%s: %s is %+v, want it unmeasured, gated %t, naming the series only where the build lacks it", c.name, id, m, c.gated)
			}
		}
	}
}
