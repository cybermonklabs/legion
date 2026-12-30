// Package metrics provides minimal Prometheus-compatible metrics without
// third-party dependencies. It supports counters (with labels), seconds counters
// (with series bound once and charged in nanoseconds), histograms (with labels
// and configurable buckets), gauges, gauge functions evaluated at scrape time,
// and labelled gauge sets whose series a function computes at scrape time.
//
// It also supports metrics whose labels take their values from fixed lists
// that each hold Other (fixed.go): counters, gauges, gauge functions and
// histograms that write every series of their lists from their registration
// on. A float gauge holds seconds and timestamps (float.go), and a histogram
// can carry the gauge of its largest observation over a sliding window
// (max.go). Registry.Series lists every metric a registry serves, with its
// labels and their fixed values.
package metrics

import (
	"bytes"
	"fmt"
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

func TopicPrefix(topic string) string {
	parts := strings.SplitN(topic, ".", 3)
	if len(parts) >= 2 {
		return parts[0] + "." + parts[1]
	}
	return topic
}

var DefaultBuckets = []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10}

var LimitBuckets = []float64{
	0.005, 0.01, 0.025, 0.05, 0.075, 0.1, 0.15, 0.2, 0.25, 0.3, 0.4, 0.5, 0.75,
	1, 1.5, 2, 2.5, 3, 4, 5, 7.5, 10, 15, 20, 30, 60,
}

type Registry struct {
	mu              sync.RWMutex
	counters        []*Counter
	secondsCounters []*SecondsCounter
	histograms      []*Histogram
	gauges          []*Gauge
	gaugeFuncs      []*GaugeFunc
	floatFuncs      []*floatGaugeFunc
	gaugeSets       []*gaugeSet
	gaugeGroups     []*gaugeGroup
	metrics         []metric
}

type metric interface {
	series() Series
	write(w *bytes.Buffer)
}

func (r *Registry) register(ms ...metric) {
	r.mu.Lock()
	r.metrics = append(r.metrics, ms...)
	r.mu.Unlock()
}

func New() *Registry { return &Registry{} }

type Counter struct {
	name    string
	help    string
	divisor int64
	mu      sync.Mutex
	series  map[string]*counterEntry
	names   []string
}

type counterEntry struct {
	labels    [][2]string
	formatted string
	value     atomic.Int64
}

func (r *Registry) NewCounter(name, help string) *Counter {
	c := &Counter{name: name, help: help, series: make(map[string]*counterEntry)}
	r.mu.Lock()
	r.counters = append(r.counters, c)
	r.mu.Unlock()
	return c
}

// NewDurationCounter registers a counter whose Add takes nanoseconds and whose samples are seconds.
// It accumulates integer nanoseconds so subsecond additions lose no precision before a scrape.
func (r *Registry) NewDurationCounter(name, help string) *Counter {
	c := &Counter{name: name, help: help, divisor: int64(time.Second), series: make(map[string]*counterEntry)}
	r.mu.Lock()
	r.counters = append(r.counters, c)
	r.mu.Unlock()
	return c
}

// Inc increments the stored counter by 1, one nanosecond for a duration counter.
func (c *Counter) Inc(labels ...[2]string) {
	c.Add(1, labels...)
}

// Add takes integer units, nanoseconds for a NewDurationCounter.
// Negative deltas are ignored because counter rates require monotonic samples.
// A nil counter counts nothing so callers without a registry can still run.
func (c *Counter) Add(delta int64, labels ...[2]string) {
	if c == nil || delta <= 0 {
		return
	}
	c.entry(labels).value.Add(delta)
}

func (c *Counter) Declare(labels ...[2]string) {
	if c == nil {
		return
	}
	c.entry(labels)
}

// Samples returns each declared or counted series at its current count, for a gauge mirroring the
// counter's series (Registry.NewGaugeSetFunc).
func (c *Counter) Samples() []GaugeSample {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	samples := make([]GaugeSample, 0, len(c.series))
	for _, e := range c.series {
		samples = append(samples, GaugeSample{Labels: e.labels, Value: e.value.Load()})
	}
	return samples
}

func (c *Counter) entry(labels [][2]string) *counterEntry {
	key := labelKey(labels)
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.series[key]
	if !ok {
		e = &counterEntry{labels: slices.Clone(labels), formatted: labelFormat(labels)}
		c.series[key] = e
		c.names = addNames(c.names, labels)
	}
	return e
}

// SecondsCounter is a counter of seconds whose series a caller binds once (Series) and then adds
// time to (SecondsSeries.Add), which a series keeps to the nanosecond. Counter builds a label key
// and takes its lock on every labelled add; a bound series takes neither, so an add allocates
// nothing, for a caller that adds on every request. A scrape writes each series in seconds,
// Prometheus's base unit, with three decimals, cut to the millisecond so that it never reads more
// than the time added, from the scrape after it is bound, so a series bound and never added to
// reads 0.000.
type SecondsCounter struct {
	name   string
	help   string
	mu     sync.Mutex
	series map[string]*SecondsSeries
	names  []string
}

// SecondsSeries is one series of a SecondsCounter, bound to its labels once.
type SecondsSeries struct {
	formatted   string
	nanoseconds atomic.Int64
}

// NewSecondsCounter creates, registers, and returns a new seconds counter with no series.
func (r *Registry) NewSecondsCounter(name, help string) *SecondsCounter {
	c := &SecondsCounter{name: name, help: help, series: make(map[string]*SecondsSeries)}
	r.mu.Lock()
	r.secondsCounters = append(r.secondsCounters, c)
	r.mu.Unlock()
	return c
}

// Series is the counter's series for labels, bound on its first call and the same series on every
// later call with the same labels.
func (c *SecondsCounter) Series(labels ...[2]string) *SecondsSeries {
	key := labelKey(labels)
	c.mu.Lock()
	defer c.mu.Unlock()
	s, ok := c.series[key]
	if !ok {
		s = &SecondsSeries{formatted: labelFormat(labels)}
		c.series[key] = s
		c.names = addNames(c.names, labels)
	}
	return s
}

// Add advances the series by d. A counter only ever rises, so a d of zero or less adds nothing,
// as Counter.Add drops a negative delta. A nil series counts nothing, as a nil Counter does.
func (s *SecondsSeries) Add(d time.Duration) {
	if s == nil || d <= 0 {
		return
	}
	s.nanoseconds.Add(int64(d))
}

type Histogram struct {
	name   string
	help   string
	bounds []float64
	mu     sync.Mutex
	series map[string]*histEntry
	names  []string
}

type histEntry struct {
	formatted string
	buckets   []*atomic.Int64
	count     atomic.Int64
	sumBits   atomic.Uint64
}

func newHistEntry(formatted string, bounds int) *histEntry {
	bc := make([]*atomic.Int64, bounds)
	for i := range bc {
		bc[i] = &atomic.Int64{}
	}
	return &histEntry{formatted: formatted, buckets: bc}
}

func (e *histEntry) observe(bounds []float64, value float64) {
	for i, bound := range bounds {
		if value <= bound {
			e.buckets[i].Add(1)
			break
		}
	}
	e.count.Add(1)
	addFloat(&e.sumBits, value)
}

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

func (h *Histogram) Observe(value float64, labels ...[2]string) {
	h.entry(labelKey(labels), labels).observe(h.bounds, value)
}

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

type HistogramSeries struct {
	histogram *Histogram
	key       string
	labels    [][2]string
	made      atomic.Pointer[histEntry]
}

func (h *Histogram) Series(labels ...[2]string) *HistogramSeries {
	return &HistogramSeries{histogram: h, key: labelKey(labels), labels: slices.Clone(labels)}
}

func (s *HistogramSeries) Observe(value float64) {
	e := s.made.Load()
	if e == nil {
		e = s.histogram.entry(s.key, s.labels)
		s.made.Store(e)
	}
	e.observe(s.histogram.bounds, value)
}

type Gauge struct {
	name  string
	help  string
	value atomic.Int64
}

func (r *Registry) NewGauge(name, help string) *Gauge {
	g := &Gauge{name: name, help: help}
	r.mu.Lock()
	r.gauges = append(r.gauges, g)
	r.mu.Unlock()
	return g
}

func (g *Gauge) Set(v int64) {
	if g == nil {
		return
	}
	g.value.Store(v)
}

func (g *Gauge) Inc() { g.value.Add(1) }

func (g *Gauge) Dec() { g.value.Add(-1) }

type GaugeFunc struct {
	name string
	help string
	fn   func() (int64, bool)
}

func (r *Registry) NewGaugeFunc(name, help string, fn func() int64) {
	r.NewOptionalGaugeFunc(name, help, func() (int64, bool) { return fn(), true })
}

func (r *Registry) NewOptionalGaugeFunc(name, help string, fn func() (int64, bool)) {
	r.mu.Lock()
	r.gaugeFuncs = append(r.gaugeFuncs, &GaugeFunc{name: name, help: help, fn: fn})
	r.mu.Unlock()
}

type floatGaugeFunc struct {
	name string
	help string
	fn   func() float64
}

func (r *Registry) NewFloatGaugeFunc(name, help string, fn func() float64) {
	r.mu.Lock()
	r.floatFuncs = append(r.floatFuncs, &floatGaugeFunc{name: name, help: help, fn: fn})
	r.mu.Unlock()
}

type GaugeSample struct {
	Labels     [][2]string
	Value      int64
	FloatValue float64
}

type gaugeSet struct {
	name string
	help string
	fn   func() []GaugeSample
}

func (r *Registry) NewGaugeSetFunc(name, help string, fn func() []GaugeSample) {
	r.mu.Lock()
	r.gaugeSets = append(r.gaugeSets, &gaugeSet{name: name, help: help, fn: fn})
	r.mu.Unlock()
}

// GaugeFamily is one family of a gauge group. Counter types it a counter, for a family whose
// samples are totals its function only ever raises.
type GaugeFamily struct {
	Name, Help string
	Counter    bool
}

func (f GaugeFamily) typeName() string {
	if f.Counter {
		return "counter"
	}
	return "gauge"
}

type gaugeGroup struct {
	families []GaugeFamily
	fn       func() [][]GaugeSample
}

func (r *Registry) NewGaugeGroupFunc(families []GaugeFamily, fn func() [][]GaugeSample) {
	r.mu.Lock()
	r.gaugeGroups = append(r.gaugeGroups, &gaugeGroup{families: slices.Clone(families), fn: fn})
	r.mu.Unlock()
}

type Timer struct{ start time.Time }

func NewTimer() Timer { return Timer{start: time.Now()} }

func (t Timer) ObserveDuration(h *Histogram, labels ...[2]string) {
	h.Observe(time.Since(t.start).Seconds(), labels...)
}

func (r *Registry) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		_, _ = w.Write(r.render(func(string) bool { return true }))
	})
}

func (r *Registry) Text(names ...string) []byte {
	return r.render(func(name string) bool { return slices.Contains(names, name) })
}

// TextWithPrefix is the exposition text of every metric whose name starts with prefix, exactly as
// /metrics serves them, and evaluates no function of any other metric: what a reader that reads
// every series of a family by its prefix is handed of it.
func (r *Registry) TextWithPrefix(prefix string) []byte {
	return r.render(func(name string) bool { return strings.HasPrefix(name, prefix) })
}

func (r *Registry) render(keep func(name string) bool) []byte {
	r.mu.RLock()
	counters, secondsCounters := slices.Clone(r.counters), slices.Clone(r.secondsCounters)
	histograms, gauges := slices.Clone(r.histograms), slices.Clone(r.gauges)
	gaugeFuncs, floatFuncs, gaugeSets, gaugeGroups, ms := slices.Clone(r.gaugeFuncs), slices.Clone(r.floatFuncs), slices.Clone(r.gaugeSets), slices.Clone(r.gaugeGroups), slices.Clone(r.metrics)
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
			if c.divisor == 0 {
				fmt.Fprintf(&w, "%s%s %d\n", c.name, e.formatted, e.value.Load())
			} else {
				seconds := float64(e.value.Load()) / float64(c.divisor)
				fmt.Fprintf(&w, "%s%s %s\n", c.name, e.formatted, strconv.FormatFloat(seconds, 'g', -1, 64))
			}
		}
		c.mu.Unlock()
	}

	for _, c := range secondsCounters {
		if !keep(c.name) {
			continue
		}
		writeType(&w, c.name, c.help, "counter")
		c.mu.Lock()
		for _, key := range sortedKeys(c.series) {
			s := c.series[key]
			milliseconds := time.Duration(s.nanoseconds.Load()).Milliseconds()
			fmt.Fprintf(&w, "%s%s %d.%03d\n", c.name, s.formatted, milliseconds/1000, milliseconds%1000)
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
			writeType(&w, family.Name, family.Help, family.typeName())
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
	return w.Bytes()
}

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

// Series is one metric a registry serves, as Registry.Series lists it.
type Series struct {
	Name   string
	Type   string
	Labels []Label
	Fixed  bool
}

// Series lists every metric the registry serves, in the order its scrape writes them, for a
// reader such as a label inventory that walks every series a program registers. The list is a
// copy, which shares nothing with the registry. It asks each gauge set's and gauge group's
// function for its samples, as a scrape does, to name the labels they carry.
func (r *Registry) Series() []Series {
	r.mu.RLock()
	counters, secondsCounters := slices.Clone(r.counters), slices.Clone(r.secondsCounters)
	histograms, gauges := slices.Clone(r.histograms), slices.Clone(r.gauges)
	gaugeFuncs, floatFuncs, gaugeSets, gaugeGroups, ms := slices.Clone(r.gaugeFuncs), slices.Clone(r.floatFuncs), slices.Clone(r.gaugeSets), slices.Clone(r.gaugeGroups), slices.Clone(r.metrics)
	r.mu.RUnlock()

	list := make([]Series, 0, len(counters)+len(secondsCounters)+len(histograms)+len(gauges)+len(gaugeFuncs)+len(floatFuncs)+len(gaugeSets)+len(gaugeGroups)+len(ms))
	for _, c := range counters {
		c.mu.Lock()
		labels := namedLabels(c.names)
		c.mu.Unlock()
		list = append(list, Series{Name: c.name, Type: "counter", Labels: labels})
	}
	for _, c := range secondsCounters {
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
			list = append(list, Series{Name: family.Name, Type: family.typeName(), Labels: labels})
		}
	}
	for _, m := range ms {
		s := m.series()
		s.Labels = cloneLabels(s.Labels)
		list = append(list, s)
	}
	return list
}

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

func addNames(names []string, labels [][2]string) []string {
	for _, kv := range labels {
		if !slices.Contains(names, kv[0]) {
			names = append(names, kv[0])
		}
	}
	return names
}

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

func addFloat(bits *atomic.Uint64, delta float64) {
	for {
		old := bits.Load()
		if bits.CompareAndSwap(old, math.Float64bits(math.Float64frombits(old)+delta)) {
			return
		}
	}
}

func writeHistEntry(w *bytes.Buffer, name string, bounds []float64, e *histEntry) {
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

func writeType(w *bytes.Buffer, name, help, typ string) {
	fmt.Fprintf(w, "# HELP %s %s\n", name, help)
	fmt.Fprintf(w, "# TYPE %s %s\n", name, typ)
}

func writeBucket(w *bytes.Buffer, name, inner string, le float64, cum int64) {
	if inner != "" {
		fmt.Fprintf(w, "%s_bucket{%s,le=\"%g\"} %d\n", name, inner, le, cum)
	} else {
		fmt.Fprintf(w, "%s_bucket{le=\"%g\"} %d\n", name, le, cum)
	}
}

func writeInfBucket(w *bytes.Buffer, name, inner string, total int64) {
	if inner != "" {
		fmt.Fprintf(w, "%s_bucket{%s,le=\"+Inf\"} %d\n", name, inner, total)
	} else {
		fmt.Fprintf(w, "%s_bucket{le=\"+Inf\"} %d\n", name, total)
	}
}

func writeSumCount(w *bytes.Buffer, name, inner string, sum float64, count int64) {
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
