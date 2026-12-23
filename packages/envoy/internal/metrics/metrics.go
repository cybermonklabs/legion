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
	mu          sync.RWMutex
	counters    []*Counter
	histograms  []*Histogram
	gauges      []*Gauge
	gaugeFuncs  []*GaugeFunc
	floatFuncs  []*floatGaugeFunc
	gaugeSets   []*gaugeSet
	gaugeGroups []*gaugeGroup
}

func New() *Registry { return &Registry{} }

type Counter struct {
	name   string
	help   string
	mu     sync.Mutex
	series map[string]*counterEntry
}

type counterEntry struct {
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

func (c *Counter) Inc(labels ...[2]string) {
	c.Add(1, labels...)
}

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

func (c *Counter) entry(labels [][2]string) *counterEntry {
	key := labelKey(labels)
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.series[key]
	if !ok {
		e = &counterEntry{formatted: labelFormat(labels)}
		c.series[key] = e
	}
	return e
}

type Histogram struct {
	name   string
	help   string
	bounds []float64
	mu     sync.Mutex
	series map[string]*histEntry
}

type histEntry struct {
	formatted string
	buckets   []*atomic.Int64
	count     atomic.Int64
	sumBits   atomic.Uint64
}

func (r *Registry) NewHistogram(name, help string, buckets []float64) *Histogram {
	b := make([]float64, len(buckets))
	copy(b, buckets)
	sort.Float64s(b)
	h := &Histogram{name: name, help: help, bounds: b, series: make(map[string]*histEntry)}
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
		bc := make([]*atomic.Int64, len(h.bounds))
		for i := range bc {
			bc[i] = &atomic.Int64{}
		}
		e = &histEntry{formatted: labelFormat(labels), buckets: bc}
		h.series[key] = e
	}
	return e
}

func (e *histEntry) observe(bounds []float64, value float64) {
	for i, bound := range bounds {
		if value <= bound {
			e.buckets[i].Add(1)
			break
		}
	}
	e.count.Add(1)
	for {
		old := e.sumBits.Load()
		if e.sumBits.CompareAndSwap(old, math.Float64bits(math.Float64frombits(old)+value)) {
			break
		}
	}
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

type GaugeFamily struct {
	Name, Help string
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

func (r *Registry) render(keep func(name string) bool) []byte {
	r.mu.RLock()
	counters, histograms, gauges := slices.Clone(r.counters), slices.Clone(r.histograms), slices.Clone(r.gauges)
	gaugeFuncs, floatFuncs, gaugeSets, gaugeGroups := slices.Clone(r.gaugeFuncs), slices.Clone(r.floatFuncs), slices.Clone(r.gaugeSets), slices.Clone(r.gaugeGroups)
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
			e := h.series[key]
			inner := stripBraces(e.formatted)
			var cum int64
			for i, bound := range h.bounds {
				cum += e.buckets[i].Load()
				writeBucket(&w, h.name, inner, bound, cum)
			}
			total := e.count.Load()
			sum := math.Float64frombits(e.sumBits.Load())
			writeInfBucket(&w, h.name, inner, total)
			writeSumCount(&w, h.name, inner, sum, total)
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
