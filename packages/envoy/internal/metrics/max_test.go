package metrics

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
)

// sampleOf is the value the scrape body writes for series, a metric's name with its label text,
// and false when the body writes no sample of it.
func sampleOf(body, series string) (string, bool) {
	for _, line := range strings.Split(body, "\n") {
		if value, ok := strings.CutPrefix(line, series+" "); ok {
			return value, true
		}
	}
	return "", false
}

// A histogram's maximum gauge, <name>_max, holds the largest observation of the last two minutes
// for each of its label sets, exactly: an observation at 0 s is the maximum at 119 s and gone at
// 121 s, where a smaller one made at 60 s is then the maximum; a window that has emptied reads 0,
// as one with no observation yet does; and a smaller observation made after the larger left is
// the maximum at once. A label set nothing observed reads 0 throughout, and the histogram's own
// series count every observation, whatever has left the window.
func TestAMaxGaugeHoldsTheLargestObservationOfTheLastTwoMinutes(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	fake := clocktest.New(start)
	r := New()
	receipts := r.NewFixedHistogramWithMax("envoy_test_receipt_seconds", "Seconds from a send to its receipt", []float64{1, 10}, fake,
		Label{Name: "path", Values: []string{"direct", "role"}})
	body := scrape(t, r)
	for _, line := range []string{
		"# HELP envoy_test_receipt_seconds_max The largest envoy_test_receipt_seconds observation in the last 2m0s\n",
		"# TYPE envoy_test_receipt_seconds_max gauge\n",
	} {
		if !strings.Contains(body, line) {
			t.Fatalf("the scrape lacks %q:\n%s", line, body)
		}
	}

	for _, step := range []struct {
		name    string
		at      time.Duration
		observe []float64
		want    string
	}{
		{"an empty window", 0, nil, "0"},
		{"an observation at 0 s", 0, []float64{5}, "5"},
		{"a smaller observation at 60 s", 60 * time.Second, []float64{2}, "5"},
		{"119 s after the larger", 119 * time.Second, nil, "5"},
		{"121 s after the larger", 121 * time.Second, nil, "2"},
		{"the window emptied", 181 * time.Second, nil, "0"},
		{"a smaller one after the larger left", 181 * time.Second, []float64{1}, "1"},
	} {
		fake.Set(start.Add(step.at))
		for _, value := range step.observe {
			receipts.Observe(value, "direct")
		}
		body := scrape(t, r)
		if got, ok := sampleOf(body, `envoy_test_receipt_seconds_max{path="direct"}`); !ok || got != step.want {
			t.Fatalf("%s: the direct path's maximum reads %q (written: %v); want %q:\n%s", step.name, got, ok, step.want, body)
		}
		for _, path := range []string{"role", Other} {
			if got, ok := sampleOf(body, `envoy_test_receipt_seconds_max{path="`+path+`"}`); !ok || got != "0" {
				t.Fatalf("%s: the %s path's maximum reads %q (written: %v); want 0:\n%s", step.name, path, got, ok, body)
			}
		}
	}
	body = scrape(t, r)
	if got, ok := sampleOf(body, `envoy_test_receipt_seconds_count{path="direct"}`); !ok || got != "3" {
		t.Fatalf("the histogram counts %q observations of the direct path (written: %v); want 3:\n%s", got, ok, body)
	}
}

// The maximum's window runs on the clock its histogram was registered with, for its observations
// and its reads both: on a fake standing 25 years behind the wall, an observation is the maximum
// until the fake, not the wall, has moved past the window, and leaves at that move with no wall
// time gone by. A histogram registered with no clock runs its window on the real clock.
func TestTheMaximumUsesTheCallersClock(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Date(2001, 1, 1, 0, 0, 0, 0, time.UTC))
	r := New()
	onFake := r.NewFixedHistogramWithMax("envoy_test_fake_seconds", "Seconds on the test's clock", []float64{1}, fake)
	onReal := r.NewFixedHistogramWithMax("envoy_test_real_seconds", "Seconds on the real clock", []float64{1}, nil)

	onFake.Observe(4)
	if body := scrape(t, r); !strings.Contains(body, "\nenvoy_test_fake_seconds_max 4\n") {
		t.Fatalf("an observation on the fake is not the maximum on the fake's own moment:\n%s", body)
	}
	fake.Advance(119 * time.Second)
	if body := scrape(t, r); !strings.Contains(body, "\nenvoy_test_fake_seconds_max 4\n") {
		t.Fatalf("an observation left the window before the fake moved past it:\n%s", body)
	}
	fake.Advance(2 * time.Second)
	if body := scrape(t, r); !strings.Contains(body, "\nenvoy_test_fake_seconds_max 0\n") {
		t.Fatalf("an observation stayed in the window after the fake moved past it:\n%s", body)
	}

	if got := onReal.max.clock; got != clock.Real() {
		t.Fatalf("a histogram registered with no clock runs its maximum on %T; want the real clock", got)
	}
	onReal.Observe(6)
	if body := scrape(t, r); !strings.Contains(body, "\nenvoy_test_real_seconds_max 6\n") {
		t.Fatalf("an observation on the real clock is not the maximum:\n%s", body)
	}
}

// refusalOf is what parseMaxWindow refuses value with, or the window it takes value as when it
// refuses nothing.
func refusalOf(value string) (window time.Duration, refusal string) {
	defer func() {
		if r := recover(); r != nil {
			refusal = fmt.Sprint(r)
		}
	}()
	return parseMaxWindow(value), ""
}

// A window the build sets to a value that is not a positive duration is refused loudly, naming
// the variable and its value, at its first use, the registration of a maximum gauge; a positive
// duration is the window, and the package's own value is two minutes.
func TestAMaxWindowThatIsNoPositiveDurationIsRefused(t *testing.T) {
	t.Parallel()
	for _, value := range []string{"two minutes", "0s", "-2m", ""} {
		window, refusal := refusalOf(value)
		if !strings.Contains(refusal, "maxWindowBuild") || !strings.Contains(refusal, strconv.Quote(value)) {
			t.Errorf("the window %q is taken as %v and refused with %q; want a refusal naming maxWindowBuild and the value", value, window, refusal)
		}
	}
	if window, refusal := refusalOf("10s"); window != 10*time.Second || refusal != "" {
		t.Errorf("the window 10s reads as %v, refused with %q", window, refusal)
	}
	if window, refusal := refusalOf(maxWindowBuild); window != 2*time.Minute || refusal != "" {
		t.Errorf("the package's window reads as %v, refused with %q; want 2m0s", window, refusal)
	}
}
