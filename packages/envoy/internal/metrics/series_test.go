package metrics

import (
	"strings"
	"testing"
)

// A series named once appears on a scrape only from its first observation, and what it observes
// lands in the one series Observe of the same labels reads, so a hot path that binds its labels
// once and one that passes them each time count together.
func TestASeriesAppearsAtItsFirstObservationAndAddsToItsLabelSet(t *testing.T) {
	registry := New()
	histogram := registry.NewHistogram("test_seconds", "A test histogram.", LimitBuckets)
	series := histogram.Series([2]string{"pool", "shared"})
	if text := string(registry.Text("test_seconds")); strings.Contains(text, `pool="shared"`) {
		t.Fatalf("a series observed nothing yet is on the scrape:\n%s", text)
	}
	series.Observe(0.2)
	histogram.Observe(0.3, [2]string{"pool", "shared"})
	series.Observe(61)
	text := string(registry.Text("test_seconds"))
	for _, want := range []string{
		`test_seconds_bucket{pool="shared",le="0.2"} 1`,
		`test_seconds_bucket{pool="shared",le="0.3"} 2`,
		`test_seconds_bucket{pool="shared",le="60"} 2`,
		`test_seconds_bucket{pool="shared",le="+Inf"} 3`,
		`test_seconds_count{pool="shared"} 3`,
	} {
		if !strings.Contains(text, want+"\n") {
			t.Errorf("the scrape lacks %q:\n%s", want, text)
		}
	}
}
