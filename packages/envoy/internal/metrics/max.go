package metrics

import (
	"bytes"
	"fmt"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
)

// maxWindowBuild is the span of a maximum gauge's window, as time.ParseDuration reads it: two
// minutes, unless a test build sets another with
// -ldflags "-X github.com/sjawhar/envoy/internal/metrics.maxWindowBuild=<d>", so that a test of a
// built program sees an observation leave the window sooner.
var maxWindowBuild = "2m"

// maxWindow is maxWindowBuild as a duration, parsed once, at the first registration of a maximum
// gauge. A value parseMaxWindow refuses panics there, and again at every later registration.
var maxWindow = sync.OnceValue(func() time.Duration { return parseMaxWindow(maxWindowBuild) })

// parseMaxWindow is value as the window's span. A value that is not a positive duration is a
// mistyped build, and a window of zero or less would hold nothing, so it panics, naming the
// variable and the value, rather than serve a maximum the program's readers do not expect.
func parseMaxWindow(value string) time.Duration {
	window, err := time.ParseDuration(value)
	if err != nil || window <= 0 {
		panic(fmt.Sprintf("metrics: maxWindowBuild %q is not a positive duration; a build sets it with -X github.com/sjawhar/envoy/internal/metrics.maxWindowBuild=<d>", value))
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

// maxGauge is a histogram's <name>_max: the largest observation of each of its series over the
// window, on its clock.
type maxGauge struct {
	name   string
	help   string
	set    *labelSet
	clock  clock.Clock
	window time.Duration
	// maxima is each series' sliding maximum, by the histogram's series number.
	maxima []slidingMax
}

// observe records value, made now, in the maximum of the histogram's series n.
func (m *maxGauge) observe(n int, value float64) { m.maxima[n].observe(m.clock, m.window, value) }

func (m *maxGauge) series() Series { return m.set.series(m.name, "gauge") }

func (m *maxGauge) write(w *bytes.Buffer) {
	writeType(w, m.name, m.help, "gauge")
	for _, n := range m.set.order {
		fmt.Fprintf(w, "%s%s %g\n", m.name, m.set.formatted[n], m.maxima[n].read(m.clock, m.window))
	}
}

// slidingMax is the largest observation of one series over a window that ends at its clock's
// present. kept holds, oldest first, each observation still in the window that no later one is at
// least as large as. So the values fall from the oldest to the newest and the oldest is the
// window's maximum; an observation leaves kept when it leaves the window, or when one at least as
// large is made after it, which stays in the window longer. The maximum is exact at every moment,
// and kept holds no more than the falling run of observations the window holds.
// This requires nondecreasing clock readings across both observe and read: insertion order is
// expiry order, and neither operation can recover samples an earlier observation or read dropped.
type slidingMax struct {
	mu   sync.Mutex
	kept []maxSample
}

// maxSample is one observation and the moment its clock read when it was made.
type maxSample struct {
	at    time.Time
	value float64
}

// observe records value at clk's present. Both observe and read take the clock under the same
// lock; with nondecreasing readings, kept's observation order is also its expiry order.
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

// read is the largest observation of the window that ends at clk's present, or 0 when the window
// holds none. It discards expired samples, so its clock reading must not precede any earlier read
// or observation, and a later rewind cannot recover that history.
func (s *slidingMax) read(clk clock.Clock, window time.Duration) float64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.expire(clk.Now(), window)
	if len(s.kept) == 0 {
		return 0
	}
	return s.kept[0].value
}

// expire drops each kept observation that has left the window ending at now: one made window or
// longer before it.
func (s *slidingMax) expire(now time.Time, window time.Duration) {
	i := 0
	for i < len(s.kept) && now.Sub(s.kept[i].at) >= window {
		i++
	}
	s.kept = s.kept[i:]
}
