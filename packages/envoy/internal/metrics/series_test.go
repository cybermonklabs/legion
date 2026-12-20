package metrics

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

// A series named once appears on a scrape only from its first observation, and what it observes
// lands in the one series Observe of the same labels reads, so a hot path that binds its labels
// once and one that passes them each time count together. A value equal to a bound is counted in
// that bound's bucket and not in the one below it: an observation of exactly 0.3 s is within a
// 0.3 s limit.
func TestASeriesAppearsAtItsFirstObservationAndAddsToItsLabelSet(t *testing.T) {
	registry := New()
	histogram := registry.NewHistogram("test_seconds", "A test histogram.", LimitBuckets)
	series := histogram.Series([2]string{"pool", "shared"})
	if text := string(registry.Text("test_seconds")); strings.Contains(text, `pool="shared"`) {
		t.Fatalf("a series observed nothing yet is on the scrape:\n%s", text)
	}
	series.Observe(0.2)
	histogram.Observe(0.3, [2]string{"pool", "shared"})
	series.Observe(0.3)
	series.Observe(61)
	text := string(registry.Text("test_seconds"))
	for _, want := range []string{
		`test_seconds_bucket{pool="shared",le="0.2"} 1`,
		`test_seconds_bucket{pool="shared",le="0.25"} 1`,
		`test_seconds_bucket{pool="shared",le="0.3"} 3`,
		`test_seconds_bucket{pool="shared",le="60"} 3`,
		`test_seconds_bucket{pool="shared",le="+Inf"} 4`,
		`test_seconds_count{pool="shared"} 4`,
	} {
		if !strings.Contains(text, want+"\n") {
			t.Errorf("the scrape lacks %q:\n%s", want, text)
		}
	}
}

// Once its first observation has made the series, observing it allocates nothing.
func TestASeriesObservationAllocatesNothing(t *testing.T) {
	series := New().NewHistogram("test_seconds", "A test histogram.", LimitBuckets).Series([2]string{"pool", "shared"})
	series.Observe(0.2)
	if allocs := testing.AllocsPerRun(1000, func() { series.Observe(0.2) }); allocs != 0 {
		t.Fatalf("an observation of a series its first observation made allocates %v times, want 0", allocs)
	}
}

// Once its first observation has made the series, observing it takes no lock: it returns while
// another goroutine holds the histogram's, as a scrape or a new series' first observation does.
func TestAWarmSeriesDoesNotWaitOnItsHistogramsLock(t *testing.T) {
	registry := New()
	histogram := registry.NewHistogram("test_seconds", "A test histogram.", LimitBuckets)
	series := histogram.Series([2]string{"pool", "shared"})
	series.Observe(0.2)
	histogram.mu.Lock()
	locked := true
	defer func() {
		if locked {
			histogram.mu.Unlock()
		}
	}()
	testwait.Returns(t, "an observation of a series its first observation made, while its histogram's lock is held", func() { series.Observe(0.2) })
	histogram.mu.Unlock()
	locked = false
	if text := string(registry.Text("test_seconds")); !strings.Contains(text, `test_seconds_count{pool="shared"} 2`+"\n") {
		t.Fatalf("the series holds\n%s\nwant both observations", text)
	}
}
