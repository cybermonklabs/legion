package metrics

import (
	"bytes"
	"fmt"
	"sync"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
)

var maxWindowBuild = "2m"

var maxWindow = sync.OnceValue(func() time.Duration { return parseMaxWindow(maxWindowBuild) })

func parseMaxWindow(value string) time.Duration {
	window, err := time.ParseDuration(value)
	if err != nil || window <= 0 {
		panic(fmt.Sprintf("metrics: maxWindowBuild %q is not a positive duration; a build sets it with -X github.com/cybermonklabs/legion/packages/envoy/internal/metrics.maxWindowBuild=<d>", value))
	}
	return window
}

// NewFixedHistogramWithMax creates, registers, and returns a histogram as NewFixedHistogram does,
// and beside it the gauge <name>_max over the same labels: for each series of the histogram, its
// largest observation in the last two minutes (maxWindowBuild), exact over a sliding window, and 0
// while the window holds none. The window runs on clk, which stamps each observation and places
// each read, so a test that moves its clock moves the window; a nil clk is the real clock.
// Clock readings across observations and reads must be nondecreasing for the gauge's lifetime:
// reads discard expired samples too. Set a test's initial epoch before its first observation or
// read, then only advance it. The real clock retains time.Now's monotonic component. A rewind
// neither resets the maximum nor recovers discarded history; a new scenario needs a fresh gauge.
func (r *Registry) NewFixedHistogramWithMax(name, help string, buckets []float64, clk clock.Clock, labels ...Label) *FixedHistogram {
	if clk == nil {
		clk = clock.Real()
	}
	window := maxWindow()
	h := newFixedHistogram(name, help, buckets, labels)
	h.max = &maxGauge{
		name:   name + "_max",
		help:   fmt.Sprintf("The largest %s observation in the last %s", name, window),
		set:    &h.set,
		clock:  clk,
		window: window,
		maxima: make([]slidingMax, len(h.set.formatted)),
	}
	r.register(h, h.max)
	return h
}

type maxGauge struct {
	name   string
	help   string
	set    *labelSet
	clock  clock.Clock
	window time.Duration
	maxima []slidingMax
}

func (m *maxGauge) observe(n int, value float64) { m.maxima[n].observe(m.clock, m.window, value) }

func (m *maxGauge) series() Series { return m.set.series(m.name, "gauge") }

func (m *maxGauge) write(w *bytes.Buffer) {
	writeType(w, m.name, m.help, "gauge")
	for _, n := range m.set.order {
		fmt.Fprintf(w, "%s%s %g\n", m.name, m.set.formatted[n], m.maxima[n].read(m.clock, m.window))
	}
}

type slidingMax struct {
	mu   sync.Mutex
	kept []maxSample
}

type maxSample struct {
	at    time.Time
	value float64
}

func (s *slidingMax) observe(clk clock.Clock, window time.Duration, value float64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := clk.Now()
	s.expire(now, window)
	n := len(s.kept)
	for n > 0 && s.kept[n-1].value <= value {
		n--
	}
	s.kept = append(s.kept[:n], maxSample{at: now, value: value})
}

func (s *slidingMax) read(clk clock.Clock, window time.Duration) float64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.expire(clk.Now(), window)
	if len(s.kept) == 0 {
		return 0
	}
	return s.kept[0].value
}

func (s *slidingMax) expire(now time.Time, window time.Duration) {
	i := 0
	for i < len(s.kept) && now.Sub(s.kept[i].at) >= window {
		i++
	}
	s.kept = s.kept[i:]
}
