package metrics

import (
	"bytes"
	"fmt"
	"math"
	"slices"
	"sort"
	"sync/atomic"
)

const Other = "other"

type Label struct {
	Name   string
	Values []string
}

type labelSet struct {
	labels    []Label
	index     []map[string]int
	strides   []int
	values    [][]string
	formatted []string
	order     []int
}

func newLabelSet(name string, labels []Label) labelSet {
	s := labelSet{labels: make([]Label, len(labels)), index: make([]map[string]int, len(labels)), strides: make([]int, len(labels))}
	size := 1
	for i, l := range labels {
		if slices.ContainsFunc(labels[:i], func(earlier Label) bool { return earlier.Name == l.Name }) {
			panic(fmt.Sprintf("metrics: %s declares the label %q twice", name, l.Name))
		}
		values := slices.Clone(l.Values)
		if !slices.Contains(values, Other) {
			values = append(values, Other)
		}
		index := make(map[string]int, len(values))
		for position, value := range values {
			if _, ok := index[value]; ok {
				panic(fmt.Sprintf("metrics: %s lists the value %q of its label %q twice", name, value, l.Name))
			}
			index[value] = position
		}
		s.labels[i], s.index[i] = Label{Name: l.Name, Values: values}, index
		size *= len(values)
	}
	stride := 1
	for i := len(s.labels) - 1; i >= 0; i-- {
		s.strides[i] = stride
		stride *= len(s.labels[i].Values)
	}

	s.values, s.formatted, s.order = make([][]string, size), make([]string, size), make([]int, size)
	for n := range size {
		values, pairs := make([]string, len(s.labels)), make([][2]string, len(s.labels))
		for i, l := range s.labels {
			values[i] = l.Values[n/s.strides[i]%len(l.Values)]
			pairs[i] = [2]string{l.Name, values[i]}
		}
		s.values[n], s.formatted[n], s.order[n] = values, labelFormat(pairs), n
	}
	sort.Slice(s.order, func(a, b int) bool { return s.formatted[s.order[a]] < s.formatted[s.order[b]] })
	return s
}

func (s *labelSet) at(values []string) int {
	n := 0
	for i, index := range s.index {
		position, ok := 0, false
		if i < len(values) {
			position, ok = index[values[i]]
		}
		if !ok {
			position = index[Other]
		}
		n += position * s.strides[i]
	}
	return n
}

func (s *labelSet) series(name, typ string) Series {
	return Series{Name: name, Type: typ, Labels: s.labels, Fixed: true}
}

type FixedCounter struct {
	name   string
	help   string
	set    labelSet
	counts []atomic.Int64
}

func (r *Registry) NewFixedCounter(name, help string, labels ...Label) *FixedCounter {
	c := &FixedCounter{name: name, help: help, set: newLabelSet(name, labels)}
	c.counts = make([]atomic.Int64, len(c.set.formatted))
	r.register(c)
	return c
}

func (c *FixedCounter) Inc(values ...string) {
	c.Add(1, values...)
}

func (c *FixedCounter) Add(delta int64, values ...string) {
	if c == nil || delta <= 0 {
		return
	}
	c.counts[c.set.at(values)].Add(delta)
}

func (c *FixedCounter) series() Series { return c.set.series(c.name, "counter") }

func (c *FixedCounter) write(w *bytes.Buffer) {
	writeType(w, c.name, c.help, "counter")
	for _, n := range c.set.order {
		fmt.Fprintf(w, "%s%s %d\n", c.name, c.set.formatted[n], c.counts[n].Load())
	}
}

type FixedGauge struct {
	name string
	help string
	set  labelSet
	bits []atomic.Uint64
}

func (r *Registry) NewFixedGauge(name, help string, labels ...Label) *FixedGauge {
	g := &FixedGauge{name: name, help: help, set: newLabelSet(name, labels)}
	g.bits = make([]atomic.Uint64, len(g.set.formatted))
	r.register(g)
	return g
}

func (g *FixedGauge) Set(v float64, values ...string) {
	if g == nil {
		return
	}
	g.bits[g.set.at(values)].Store(math.Float64bits(v))
}

func (g *FixedGauge) Inc(values ...string) { g.add(1, values) }

func (g *FixedGauge) Dec(values ...string) { g.add(-1, values) }

func (g *FixedGauge) add(delta float64, values []string) {
	if g == nil {
		return
	}
	addFloat(&g.bits[g.set.at(values)], delta)
}

func (g *FixedGauge) series() Series { return g.set.series(g.name, "gauge") }

func (g *FixedGauge) write(w *bytes.Buffer) {
	writeType(w, g.name, g.help, "gauge")
	for _, n := range g.set.order {
		fmt.Fprintf(w, "%s%s %g\n", g.name, g.set.formatted[n], math.Float64frombits(g.bits[n].Load()))
	}
}

type fixedGaugeFunc struct {
	name string
	help string
	set  labelSet
	fn   func(values ...string) float64
}

func (r *Registry) NewFixedGaugeFunc(name, help string, fn func(values ...string) float64, labels ...Label) {
	r.register(&fixedGaugeFunc{name: name, help: help, set: newLabelSet(name, labels), fn: fn})
}

func (g *fixedGaugeFunc) series() Series { return g.set.series(g.name, "gauge") }

func (g *fixedGaugeFunc) write(w *bytes.Buffer) {
	writeType(w, g.name, g.help, "gauge")
	for _, n := range g.set.order {
		fmt.Fprintf(w, "%s%s %g\n", g.name, g.set.formatted[n], g.fn(g.set.values[n]...))
	}
}

type FixedHistogram struct {
	name    string
	help    string
	bounds  []float64
	set     labelSet
	entries []*histEntry
	max     *maxGauge
}

func (r *Registry) NewFixedHistogram(name, help string, buckets []float64, labels ...Label) *FixedHistogram {
	h := newFixedHistogram(name, help, buckets, labels)
	r.register(h)
	return h
}

func newFixedHistogram(name, help string, buckets []float64, labels []Label) *FixedHistogram {
	h := &FixedHistogram{name: name, help: help, bounds: sortedBounds(buckets), set: newLabelSet(name, labels)}
	h.entries = make([]*histEntry, len(h.set.formatted))
	for n, formatted := range h.set.formatted {
		h.entries[n] = newHistEntry(formatted, len(h.bounds))
	}
	return h
}

func (h *FixedHistogram) Observe(value float64, values ...string) {
	if h == nil {
		return
	}
	n := h.set.at(values)
	h.entries[n].observe(h.bounds, value)
	if h.max != nil {
		h.max.observe(n, value)
	}
}

func (h *FixedHistogram) series() Series { return h.set.series(h.name, "histogram") }

func (h *FixedHistogram) write(w *bytes.Buffer) {
	writeType(w, h.name, h.help, "histogram")
	for _, n := range h.set.order {
		writeHistEntry(w, h.name, h.bounds, h.entries[n])
	}
}
