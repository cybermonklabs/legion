// Package metrics provides minimal Prometheus-compatible metrics without
// third-party dependencies. It supports counters (with labels), histograms
// (with labels and configurable buckets), gauges, gauge functions evaluated at
// scrape time, and labelled gauge sets whose series a function computes at
// scrape time.
//
// It also supports metrics whose labels take their values from fixed lists
// that each hold Other (fixed.go): counters, gauges, gauge functions and
// histograms that write every series of their lists from their registration
// on. A counter or a histogram can also keep its leading labels whole, each
// tuple of their values serving its own block of fixed series from its first
// count (whole.go), and a bound holds whole labels whose values a client
// chooses to a form and a number of tuples (bound.go). A float gauge holds
// seconds and timestamps (float.go), and a histogram can carry the gauge of
// its largest observation over a sliding window (max.go). A snapshot collector
// writes several fixed-label families from one read of one immutable committed
// state per scrape (counter_snapshot.go). Registry.Series lists every metric a
// registry serves, with its labels and their fixed values.
package metrics

import (
	"bytes"
	"fmt"
	"io"
	"math"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// TopicPrefix returns the first two dot-separated segments of a topic.
// E.g. "notifications.github.acme.widgets.issue.42.comment" → "notifications.github".
func TopicPrefix(topic string) string {
	parts := strings.SplitN(topic, ".", 3)
	if len(parts) >= 2 {
		return parts[0] + "." + parts[1]
	}
	return topic
}

// DefaultBuckets are the standard histogram buckets for delivery duration.
var DefaultBuckets = []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10}

// LimitBuckets are the bounds, in seconds, of Dispatch's request histogram
// (envoy_dispatch_http_request_duration_seconds). Each response-time limit Dispatch is judged
// against (0.3, 0.5, 1, 2 and 2.5 s) is a bound, so a verdict counts the observations at or below
// its limit exactly, and the bounds are close enough that a percentile interpolated inside one
// bucket lands near the percentile of the observations themselves. Above 60 s is the +Inf bucket
// alone.
var LimitBuckets = []float64{
	0.005, 0.01, 0.025, 0.05, 0.075, 0.1, 0.15, 0.2, 0.25, 0.3, 0.4, 0.5, 0.75,
	1, 1.5, 2, 2.5, 3, 4, 5, 7.5, 10, 15, 20, 30, 60,
}

// Registry collects metrics and serves them in Prometheus text exposition format.
type Registry struct {
	mu          sync.RWMutex
	counters    []*Counter
	histograms  []*Histogram
	gauges      []*Gauge
	gaugeFuncs  []*GaugeFunc
	floatFuncs  []*floatGaugeFunc
	gaugeSets   []*gaugeSet
	gaugeGroups []*gaugeGroup
	// metrics holds the kinds of fixed.go, float.go, max.go and whole.go, in the order they were
	// registered.
	metrics []metric
	// snapshots holds the snapshot collectors (counter_snapshot.go), in the order they were
	// registered; each writes all its families from one call of its function.
	snapshots []*SnapshotCollector
	// bounds holds the bounds on labels a client chooses (bound.go), by their label names.
	bounds map[string]*LabelBound
}

// metric is a metric of the kinds fixed.go, float.go, max.go and whole.go define, as the registry
// serves and lists it.
type metric interface {
	// series is the metric as Registry.Series lists it, sharing its slices with the metric.
	series() Series
	// write writes the metric's HELP, TYPE and sample lines.
	write(w *bytes.Buffer)
}

// register adds ms to the registry's metrics, together, in their order.
func (r *Registry) register(ms ...metric) {
	r.mu.Lock()
	r.metrics = append(r.metrics, ms...)
	r.mu.Unlock()
}

// New creates an empty metrics registry.
func New() *Registry { return &Registry{} }

// ---------------------------------------------------------------------------
// Counter
// ---------------------------------------------------------------------------

// Counter is a monotonically increasing metric with optional labels.
type Counter struct {
	name   string
	help   string
	mu     sync.Mutex
	series map[string]*counterEntry
	// names is every label name a series of the counter carries, in the order they first came.
	names []string
}

type counterEntry struct {
	formatted string // pre-rendered label string, e.g. `{source="agent"}`
	value     atomic.Int64
}

// NewCounter creates, registers, and returns a new counter.
func (r *Registry) NewCounter(name, help string) *Counter {
	c := &Counter{name: name, help: help, series: make(map[string]*counterEntry)}
	r.mu.Lock()
	r.counters = append(r.counters, c)
	r.mu.Unlock()
	return c
}

// Inc increments the counter for the given label set by 1.
func (c *Counter) Inc(labels ...[2]string) {
	c.Add(1, labels...)
}

// Add advances the counter for the given label set by delta, for a caller that counts a batch it
// has already tallied - the messages one session's reaped record had stored for it - rather than
// taking the series lock once per unit. A counter only ever rises, so a negative delta is
// dropped: a series that went backwards would make every rate computed over it meaningless, and
// there is no value to answer with instead.
//
// A nil counter counts nothing rather than panicking, so a struct field a caller leaves unset -
// every listener test that builds a handler config by hand - still runs the code under test. A
// deployed binary registers every counter it names at start, in one place (cmd/listener/main.go),
// so no deployed path can be the one that leaves one unset.
func (c *Counter) Add(delta int64, labels ...[2]string) {
	if c == nil || delta <= 0 {
		return
	}
	c.entry(labels).value.Add(delta)
}

// Declare creates the series of the given label set at 0 where the counter has none, and moves
// no series that has one, so a scrape shows a series that has not risen yet as 0 rather than not
// at all: a reader of a rate, or of a rise from the counter's start, then reads the series from
// the moment it was declared, not from its first rise. Add creates no series for a delta of 0 or
// less, so this is the one call that makes a series at 0. A nil counter declares nothing, as it
// counts nothing (Add).
func (c *Counter) Declare(labels ...[2]string) {
	if c == nil {
		return
	}
	c.entry(labels)
}

// entry is the counter's series of labels, created at 0 where it has none.
func (c *Counter) entry(labels [][2]string) *counterEntry {
	key := labelKey(labels)
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.series[key]
	if !ok {
		e = &counterEntry{formatted: labelFormat(labels)}
		c.series[key] = e
		c.names = addNames(c.names, labels)
	}
	return e
}

// ---------------------------------------------------------------------------
// Histogram
// ---------------------------------------------------------------------------

// Histogram records the distribution of observed values in pre-defined buckets.
type Histogram struct {
	name   string
	help   string
	bounds []float64
	mu     sync.Mutex
	series map[string]*histEntry
	// names is every label name a series of the histogram carries, in the order they first came.
	names []string
}

type histEntry struct {
	formatted string // pre-rendered label string
	buckets   []*atomic.Int64
	count     atomic.Int64
	sumBits   atomic.Uint64 // float64 stored as bits for lock-free CAS
}

// newHistEntry is a series of a histogram with bounds buckets, its label text formatted, with
// nothing observed.
func newHistEntry(formatted string, bounds int) *histEntry {
	bc := make([]*atomic.Int64, bounds)
	for i := range bc {
		bc[i] = &atomic.Int64{}
	}
	return &histEntry{formatted: formatted, buckets: bc}
}

// observe records value in the series: in the first bucket of bounds that holds it, in its count
// and in its sum.
func (e *histEntry) observe(bounds []float64, value float64) {
	// Increment only the first matching bucket (non-cumulative storage).
	for i, bound := range bounds {
		if value <= bound {
			e.buckets[i].Add(1)
			break
		}
	}
	e.count.Add(1)
	addFloat(&e.sumBits, value)
}

// sortedBounds is a copy of buckets in ascending order, as a histogram keeps its bounds.
func sortedBounds(buckets []float64) []float64 {
	b := make([]float64, len(buckets))
	copy(b, buckets)
	sort.Float64s(b)
	return b
}

// NewHistogram creates, registers, and returns a new histogram.
func (r *Registry) NewHistogram(name, help string, buckets []float64) *Histogram {
	h := &Histogram{name: name, help: help, bounds: sortedBounds(buckets), series: make(map[string]*histEntry)}
	r.mu.Lock()
	r.histograms = append(r.histograms, h)
	r.mu.Unlock()
	return h
}

// Observe records a value in the histogram for the given label set.
func (h *Histogram) Observe(value float64, labels ...[2]string) {
	h.entry(labelKey(labels), labels).observe(h.bounds, value)
}

// entry is the series of key, labelled labels, made the first time it is asked for.
func (h *Histogram) entry(key string, labels [][2]string) *histEntry {
	h.mu.Lock()
	defer h.mu.Unlock()
	e, ok := h.series[key]
	if !ok {
		e = newHistEntry(labelFormat(labels), len(h.bounds))
		h.series[key] = e
		h.names = addNames(h.names, labels)
	}
	return e
}

// HistogramSeries is one label set of a histogram, named once, for a caller that observes it on
// a hot path: once its first observation has made the series, an observation is one atomic load
// and the series' atomic adds, and takes no lock and allocates nothing. The series appears on a
// scrape only from its first observation, as the series one Observe makes does.
type HistogramSeries struct {
	histogram *Histogram
	key       string
	labels    [][2]string
	made      atomic.Pointer[histEntry]
}

// Series is h's series labelled labels, which it keeps a copy of.
func (h *Histogram) Series(labels ...[2]string) *HistogramSeries {
	return &HistogramSeries{histogram: h, key: labelKey(labels), labels: slices.Clone(labels)}
}

// Observe records value in the series.
func (s *HistogramSeries) Observe(value float64) {
	e := s.made.Load()
	if e == nil {
		e = s.histogram.entry(s.key, s.labels)
		s.made.Store(e)
	}
	e.observe(s.histogram.bounds, value)
}

// ---------------------------------------------------------------------------
// Gauge
// ---------------------------------------------------------------------------

// Gauge is a metric that can increase and decrease.
type Gauge struct {
	name  string
	help  string
	value atomic.Int64
}

// NewGauge creates, registers, and returns a new gauge.
func (r *Registry) NewGauge(name, help string) *Gauge {
	g := &Gauge{name: name, help: help}
	r.mu.Lock()
	r.gauges = append(r.gauges, g)
	r.mu.Unlock()
	return g
}

// Set stores v as the current gauge value. A nil gauge stores nothing rather than panicking, as a
// nil Counter counts nothing (Counter.Add): a struct field a listener test leaves unset when it
// builds a handler config by hand still runs the code under test, and a deployed binary registers
// every gauge it names at start (cmd/listener/main.go).
func (g *Gauge) Set(v int64) {
	if g == nil {
		return
	}
	g.value.Store(v)
}

// Inc adds 1 to the gauge.
func (g *Gauge) Inc() { g.value.Add(1) }

// Dec subtracts 1 from the gauge.
func (g *Gauge) Dec() { g.value.Add(-1) }

// ---------------------------------------------------------------------------
// GaugeFunc
// ---------------------------------------------------------------------------

// GaugeFunc evaluates fn at scrape time to produce a gauge value. When fn reports no value, the
// scrape carries the gauge's HELP and TYPE lines and no sample, so a value that cannot be stood
// behind reads as missing rather than as a number.
type GaugeFunc struct {
	name string
	help string
	fn   func() (int64, bool)
}

// NewGaugeFunc registers a gauge whose value is computed by fn on each scrape.
func (r *Registry) NewGaugeFunc(name, help string, fn func() int64) {
	r.NewOptionalGaugeFunc(name, help, func() (int64, bool) { return fn(), true })
}

// NewOptionalGaugeFunc registers a gauge whose value is computed by fn on each scrape, and which
// writes no sample on a scrape where fn reports false: a reader sees the series as absent there,
// never as a value fn could not stand behind.
func (r *Registry) NewOptionalGaugeFunc(name, help string, fn func() (int64, bool)) {
	r.mu.Lock()
	r.gaugeFuncs = append(r.gaugeFuncs, &GaugeFunc{name: name, help: help, fn: fn})
	r.mu.Unlock()
}

// floatGaugeFunc is a gauge whose float value fn computes at each scrape.
type floatGaugeFunc struct {
	name string
	help string
	fn   func() float64
}

// NewFloatGaugeFunc registers a gauge whose value is a float fn computes on each scrape, for a
// value no int64 holds: a fraction, or a value that is not a number. It writes every value as the
// text format writes a float (strconv.FormatFloat's shortest form), so not-a-number is `NaN` and
// the infinities are `+Inf` and `-Inf`: a reader sees a value no number stands for, never a zero.
// NewGaugeFunc's int64 gauges write their values as integers.
func (r *Registry) NewFloatGaugeFunc(name, help string, fn func() float64) {
	r.mu.Lock()
	r.floatFuncs = append(r.floatFuncs, &floatGaugeFunc{name: name, help: help, fn: fn})
	r.mu.Unlock()
}

// ---------------------------------------------------------------------------
// Gauge set
// ---------------------------------------------------------------------------

// GaugeSample is one named gauge series. A nonzero FloatValue overrides Value.
type GaugeSample struct {
	Labels     [][2]string
	Value      int64
	FloatValue float64
}

// gaugeSet is a labelled gauge whose series fn computes on each scrape.
type gaugeSet struct {
	name string
	help string
	fn   func() []GaugeSample
}

// NewGaugeSetFunc registers a labelled gauge whose series are computed by fn on each scrape: one
// sample for each GaugeSample fn answers, written in the order of their label text so two scrapes
// of one set read alike, and none for a series fn no longer answers. So a series leaves the scrape
// the moment what it counts is gone, with no call anywhere to remove it, and a set that is empty
// writes the gauge's HELP and TYPE lines and no sample. fn answers each label set at most once,
// since the text format holds one sample per series.
func (r *Registry) NewGaugeSetFunc(name, help string, fn func() []GaugeSample) {
	r.mu.Lock()
	r.gaugeSets = append(r.gaugeSets, &gaugeSet{name: name, help: help, fn: fn})
	r.mu.Unlock()
}

// GaugeFamily declares one gauge of a group (NewGaugeGroupFunc): its name and help.
type GaugeFamily struct {
	Name, Help string
}

// gaugeGroup is gauges whose samples fn computes together on each scrape.
type gaugeGroup struct {
	families []GaugeFamily
	fn       func() [][]GaugeSample
}

// NewGaugeGroupFunc registers gauges whose samples fn computes in one call on each scrape, so every
// sample a scrape writes of them comes from the same state. fn answers one slice of samples for
// each family, in the order families declares them, each written as a gauge set's are; a family
// whose slice is empty or missing writes its HELP and TYPE lines and no sample.
func (r *Registry) NewGaugeGroupFunc(families []GaugeFamily, fn func() [][]GaugeSample) {
	r.mu.Lock()
	r.gaugeGroups = append(r.gaugeGroups, &gaugeGroup{families: slices.Clone(families), fn: fn})
	r.mu.Unlock()
}

// ---------------------------------------------------------------------------
// Timer
// ---------------------------------------------------------------------------

// Timer measures elapsed time for histogram observations.
type Timer struct{ start time.Time }

// NewTimer starts a new timer.
func NewTimer() Timer { return Timer{start: time.Now()} }

// ObserveDuration records the elapsed seconds since the timer was created.
func (t Timer) ObserveDuration(h *Histogram, labels ...[2]string) {
	h.Observe(time.Since(t.start).Seconds(), labels...)
}

// ---------------------------------------------------------------------------
// Handler
// ---------------------------------------------------------------------------

// Handler returns an http.Handler that writes all registered metrics in
// Prometheus text exposition format (text/plain; version=0.0.4).
//
// It renders the whole text first (render) and then writes it, holding no lock while it writes: a
// scrape's write waits on its client when the client stops reading - until the server's write
// timeout where the server sets one, and Dispatch's sets none - and a lock held across it would
// hold every recording that takes the lock - Counter.Add and Histogram.Observe take their
// metric's, registration the registry's - for as long. Dispatch, the listener and the broker
// record as they answer requests and serve this handler, so a scrape client that stops reading
// would otherwise stop them answering.
func (r *Registry) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		_, _ = w.Write(r.render(func(string) bool { return true }))
	})
}

// Text is the exposition text of the metrics named, alone, exactly as /metrics serves them: what a
// reader that cannot reach /metrics is handed of it instead. The listener logs its old-form
// counter and start-time gauge this way for packages/envoy/scripts/legacy-subjects-gate.sh, whose
// operator may read the listener's log and not its pod. A name no metric has adds nothing.
func (r *Registry) Text(names ...string) []byte {
	return r.render(func(name string) bool { return slices.Contains(names, name) })
}

// render is the exposition text of the registry's metrics whose name keep takes. It holds the
// registry's lock only to copy the list of metrics, and each metric's only while it reads that
// metric's series into the text, and writes to no client. A snapshot collector's function runs
// with no lock of the registry's held.
func (r *Registry) render(keep func(name string) bool) []byte {
	r.mu.RLock()
	counters, histograms, gauges := slices.Clone(r.counters), slices.Clone(r.histograms), slices.Clone(r.gauges)
	gaugeFuncs, floatFuncs, gaugeSets, gaugeGroups, ms := slices.Clone(r.gaugeFuncs), slices.Clone(r.floatFuncs), slices.Clone(r.gaugeSets), slices.Clone(r.gaugeGroups), slices.Clone(r.metrics)
	snapshots := slices.Clone(r.snapshots)
	r.mu.RUnlock()

	var w bytes.Buffer
	for _, c := range counters {
		if !keep(c.name) {
			continue
		}
		writeType(&w, c.name, c.help, "counter")
		c.mu.Lock()
		for _, key := range sortedKeys(c.series) {
			e := c.series[key]
			fmt.Fprintf(&w, "%s%s %d\n", c.name, e.formatted, e.value.Load())
		}
		c.mu.Unlock()
	}

	for _, h := range histograms {
		if !keep(h.name) {
			continue
		}
		writeType(&w, h.name, h.help, "histogram")
		h.mu.Lock()
		for _, key := range sortedKeys(h.series) {
			writeHistEntry(&w, h.name, h.bounds, h.series[key])
		}
		h.mu.Unlock()
	}

	for _, g := range gauges {
		if !keep(g.name) {
			continue
		}
		writeType(&w, g.name, g.help, "gauge")
		fmt.Fprintf(&w, "%s %d\n", g.name, g.value.Load())
	}

	for _, gf := range gaugeFuncs {
		if !keep(gf.name) {
			continue
		}
		writeType(&w, gf.name, gf.help, "gauge")
		if value, ok := gf.fn(); ok {
			fmt.Fprintf(&w, "%s %d\n", gf.name, value)
		}
	}

	for _, ff := range floatFuncs {
		if !keep(ff.name) {
			continue
		}
		writeType(&w, ff.name, ff.help, "gauge")
		w.WriteString(ff.name + " " + strconv.FormatFloat(ff.fn(), 'g', -1, 64) + "\n")
	}

	for _, gs := range gaugeSets {
		if !keep(gs.name) {
			continue
		}
		writeType(&w, gs.name, gs.help, "gauge")
		writeSamples(&w, gs.name, gs.fn())
	}

	for _, gg := range gaugeGroups {
		var samples [][]GaugeSample
		called := false
		for i, family := range gg.families {
			if !keep(family.Name) {
				continue
			}
			if !called {
				samples, called = gg.fn(), true
			}
			writeType(&w, family.Name, family.Help, "gauge")
			if i < len(samples) {
				writeSamples(&w, family.Name, samples[i])
			}
		}
	}

	for _, m := range ms {
		if !keep(m.series().Name) {
			continue
		}
		m.write(&w)
	}
	for _, c := range snapshots {
		c.write(&w, keep)
	}
	return w.Bytes()
}

// writeSamples writes one line for each of a gauge's samples, in the order of their label text, so
// two scrapes of one gauge read alike whatever order its function answered them in.
func writeSamples(w *bytes.Buffer, name string, samples []GaugeSample) {
	lines := make([]string, len(samples))
	for i, s := range samples {
		if s.FloatValue != 0 {
			lines[i] = name + labelFormat(s.Labels) + " " + strconv.FormatFloat(s.FloatValue, 'g', -1, 64) + "\n"
			continue
		}
		lines[i] = fmt.Sprintf("%s%s %d\n", name, labelFormat(s.Labels), s.Value)
	}
	sort.Strings(lines)
	for _, line := range lines {
		w.WriteString(line)
	}
}

// ---------------------------------------------------------------------------
// Series
// ---------------------------------------------------------------------------

// Series is one metric a registry serves, as Registry.Series lists it.
type Series struct {
	// Name is the metric's name, as its HELP and TYPE lines write it.
	Name string
	// Type is the metric's TYPE: counter, gauge or histogram.
	Type string
	// Labels are the metric's labels, in the order its samples write them. A fixed metric's each
	// carry their list, Other among its values, but the leading labels a whole.go metric keeps
	// whole, which carry no values. Another metric's carry no values, and are the label names its
	// samples carry at the read: none for a metric with no sample yet.
	Labels []Label
	// Fixed reports that the metric writes no label but Labels, and no label value outside the
	// list of a label that carries one: a metric of fixed.go, max.go or whole.go, a family of a
	// snapshot collector (counter_snapshot.go), or one that writes no label at all, a FloatGauge, a
	// Gauge or a gauge function. A Counter, a Histogram, a gauge set and a gauge group write
	// whatever labels their callers pass them, so they are not fixed.
	Fixed bool
}

// Series lists every metric the registry serves, in the order its scrape writes them, for a
// reader such as a label inventory that walks every series a program registers. The list is a
// copy, which shares nothing with the registry. It asks each gauge set's and gauge group's
// function for its samples, as a scrape does, to name the labels they carry. It lists each family
// of a snapshot collector with its fixed labels and calls no collector's function.
func (r *Registry) Series() []Series {
	r.mu.RLock()
	counters, histograms, gauges := slices.Clone(r.counters), slices.Clone(r.histograms), slices.Clone(r.gauges)
	gaugeFuncs, floatFuncs, gaugeSets, gaugeGroups, ms := slices.Clone(r.gaugeFuncs), slices.Clone(r.floatFuncs), slices.Clone(r.gaugeSets), slices.Clone(r.gaugeGroups), slices.Clone(r.metrics)
	snapshots := slices.Clone(r.snapshots)
	r.mu.RUnlock()

	list := make([]Series, 0, len(counters)+len(histograms)+len(gauges)+len(gaugeFuncs)+len(floatFuncs)+len(gaugeSets)+len(gaugeGroups)+len(ms))
	for _, c := range counters {
		c.mu.Lock()
		labels := namedLabels(c.names)
		c.mu.Unlock()
		list = append(list, Series{Name: c.name, Type: "counter", Labels: labels})
	}
	for _, h := range histograms {
		h.mu.Lock()
		labels := namedLabels(h.names)
		h.mu.Unlock()
		list = append(list, Series{Name: h.name, Type: "histogram", Labels: labels})
	}
	for _, g := range gauges {
		list = append(list, Series{Name: g.name, Type: "gauge", Fixed: true})
	}
	for _, gf := range gaugeFuncs {
		list = append(list, Series{Name: gf.name, Type: "gauge", Fixed: true})
	}
	for _, ff := range floatFuncs {
		list = append(list, Series{Name: ff.name, Type: "gauge", Fixed: true})
	}
	for _, gs := range gaugeSets {
		list = append(list, Series{Name: gs.name, Type: "gauge", Labels: namedLabels(sampleNames(gs.fn()))})
	}
	for _, gg := range gaugeGroups {
		samples := gg.fn()
		for i, family := range gg.families {
			var labels []Label
			if i < len(samples) {
				labels = namedLabels(sampleNames(samples[i]))
			}
			list = append(list, Series{Name: family.Name, Type: "gauge", Labels: labels})
		}
	}
	for _, m := range ms {
		s := m.series()
		s.Labels = cloneLabels(s.Labels)
		list = append(list, s)
	}
	for _, c := range snapshots {
		for _, f := range c.families {
			s := f.series()
			s.Labels = cloneLabels(s.Labels)
			list = append(list, s)
		}
	}
	return list
}

// namedLabels is a Label for each of names, with no values, or nil for no names.
func namedLabels(names []string) []Label {
	if len(names) == 0 {
		return nil
	}
	labels := make([]Label, len(names))
	for i, name := range names {
		labels[i] = Label{Name: name}
	}
	return labels
}

// sampleNames is every label name samples carry, taken in the order of their label text, as a
// gauge set writes them.
func sampleNames(samples []GaugeSample) []string {
	texts := make([]string, len(samples))
	order := make([]int, len(samples))
	for i, s := range samples {
		texts[i], order[i] = labelFormat(s.Labels), i
	}
	slices.SortFunc(order, func(a, b int) int { return strings.Compare(texts[a], texts[b]) })
	var names []string
	for _, i := range order {
		names = addNames(names, samples[i].Labels)
	}
	return names
}

// addNames is names with each label name of labels it does not hold yet added, in labels' order.
func addNames(names []string, labels [][2]string) []string {
	for _, kv := range labels {
		if !slices.Contains(names, kv[0]) {
			names = append(names, kv[0])
		}
	}
	return names
}

// cloneLabels is a copy of labels that shares no slice with them.
func cloneLabels(labels []Label) []Label {
	if labels == nil {
		return nil
	}
	clone := make([]Label, len(labels))
	for i, l := range labels {
		clone[i] = Label{Name: l.Name, Values: slices.Clone(l.Values)}
	}
	return clone
}

// ---------------------------------------------------------------------------
// Internal helpers
// ---------------------------------------------------------------------------

// addFloat adds delta to the float64 that bits holds, by compare-and-swap, so no lock is taken.
func addFloat(bits *atomic.Uint64, delta float64) {
	for {
		old := bits.Load()
		if bits.CompareAndSwap(old, math.Float64bits(math.Float64frombits(old)+delta)) {
			return
		}
	}
}

// writeHistEntry writes one series of a histogram: its cumulative buckets, its +Inf bucket, its
// sum and its count.
func writeHistEntry(w io.Writer, name string, bounds []float64, e *histEntry) {
	inner := stripBraces(e.formatted)
	var cum int64
	for i, bound := range bounds {
		cum += e.buckets[i].Load()
		writeBucket(w, name, inner, bound, cum)
	}
	total := e.count.Load()
	sum := math.Float64frombits(e.sumBits.Load())
	writeInfBucket(w, name, inner, total)
	writeSumCount(w, name, inner, sum, total)
}

func writeType(w io.Writer, name, help, typ string) {
	fmt.Fprintf(w, "# HELP %s %s\n", name, help)
	fmt.Fprintf(w, "# TYPE %s %s\n", name, typ)
}

func writeBucket(w io.Writer, name, inner string, le float64, cum int64) {
	if inner != "" {
		fmt.Fprintf(w, "%s_bucket{%s,le=\"%g\"} %d\n", name, inner, le, cum)
	} else {
		fmt.Fprintf(w, "%s_bucket{le=\"%g\"} %d\n", name, le, cum)
	}
}

func writeInfBucket(w io.Writer, name, inner string, total int64) {
	if inner != "" {
		fmt.Fprintf(w, "%s_bucket{%s,le=\"+Inf\"} %d\n", name, inner, total)
	} else {
		fmt.Fprintf(w, "%s_bucket{le=\"+Inf\"} %d\n", name, total)
	}
}

func writeSumCount(w io.Writer, name, inner string, sum float64, count int64) {
	if inner != "" {
		fmt.Fprintf(w, "%s_sum{%s} %g\n", name, inner, sum)
		fmt.Fprintf(w, "%s_count{%s} %d\n", name, inner, count)
	} else {
		fmt.Fprintf(w, "%s_sum %g\n", name, sum)
		fmt.Fprintf(w, "%s_count %d\n", name, count)
	}
}

func labelKey(labels [][2]string) string {
	if len(labels) == 0 {
		return ""
	}
	var b strings.Builder
	for i, kv := range labels {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(kv[0])
		b.WriteByte('=')
		b.WriteString(kv[1])
	}
	return b.String()
}

// labelValueEscaper writes a label value as the Prometheus text format requires: a backslash, a
// double quote and a line feed each as a backslash escape. A value a caller takes from text it
// does not choose - a secret's store id, an owner tag - can hold any of the three, and unescaped
// one would end the value, or the whole sample line, early. A value holding none of them is
// written as it is, byte for byte.
var labelValueEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)

func labelFormat(labels [][2]string) string {
	if len(labels) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteByte('{')
	for i, kv := range labels {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(kv[0])
		b.WriteString(`="`)
		b.WriteString(labelValueEscaper.Replace(kv[1]))
		b.WriteByte('"')
	}
	b.WriteByte('}')
	return b.String()
}

func stripBraces(s string) string {
	if len(s) >= 2 && s[0] == '{' && s[len(s)-1] == '}' {
		return s[1 : len(s)-1]
	}
	return s
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
