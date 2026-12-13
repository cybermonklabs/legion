package metrics

import (
	"bytes"
	"fmt"
	"math"
	"slices"
	"sort"
	"sync/atomic"
)

// Other is the value a fixed-label metric writes for a label value outside the label's list, and
// for one a call leaves out. Every fixed list holds it, so a value the code did not foresee is
// counted and seen rather than dropped, and the series a metric writes stay the ones its lists
// name, however many values its callers pass.
const Other = "other"

// Label is a label whose values come from a fixed list. A fixed-label metric takes its labels at
// registration, and writes the series of every combination of their values from then on. Its
// list gains Other at its end where it does not name it.
type Label struct {
	Name   string
	Values []string
}

// labelSet is the series of a fixed-label metric: one for each combination of its labels' values,
// numbered with the first label's value changing slowest. Nothing in it changes after its
// registration, so a recording reads it with no lock.
type labelSet struct {
	labels []Label
	// index is, for each label, the position of each of its values in its list.
	index []map[string]int
	// strides is, for each label, how far the series number moves for one step of its position.
	strides []int
	// values and formatted are, for each series, its label values and its label text.
	values    [][]string
	formatted []string
	// order is every series number in the order of its label text, the order a scrape writes them.
	order []int
}

// newLabelSet is the label set of the metric name over labels, each list with Other added where it
// lacks it. A label named twice, or a value its list names twice, would write one series twice
// over, which a scrape refuses, so the registration panics, naming the metric, the label and the
// value.
func newLabelSet(name string, labels []Label) labelSet {
	return newLabelSetAfter(name, nil, labels)
}

// newLabelSetAfter is the label set newLabelSet makes, each series of which writes the labels of
// prefix before its own in its label text: one tuple of whole values of a metric whose leading
// labels are kept whole (whole.go). A series' values stay its own labels' values alone.
func newLabelSetAfter(name string, prefix [][2]string, labels []Label) labelSet {
	s, size := newLabelLists(name, labels)
	s.values, s.formatted, s.order = make([][]string, size), make([]string, size), make([]int, size)
	for n := range size {
		values, pairs := make([]string, len(s.labels)), make([][2]string, len(prefix)+len(s.labels))
		copy(pairs, prefix)
		for i, l := range s.labels {
			values[i] = l.Values[n/s.strides[i]%len(l.Values)]
			pairs[len(prefix)+i] = [2]string{l.Name, values[i]}
		}
		s.values[n], s.formatted[n], s.order[n] = values, labelFormat(pairs), n
	}
	sort.Slice(s.order, func(a, b int) bool { return s.formatted[s.order[a]] < s.formatted[s.order[b]] })
	return s
}

// newLabelLists is the label set of the metric name over labels with no series made: each label's
// list, with Other added where it lacks it, the position of each of its values and its stride,
// and the number of series the lists cross into. A label named twice, or a value its list names
// twice, panics, as newLabelSet says.
func newLabelLists(name string, labels []Label) (labelSet, int) {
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
	return s, size
}

// at is the number of the series values name: the i-th value is the i-th label's, and a value
// outside its label's list, or one values leaves out, is that label's Other. Values past the last
// label name no label.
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

// format is the label text of the series numbered n, as at numbers it, for a set that keeps no
// label text of its series (newLabelLists).
func (s *labelSet) format(n int) string {
	pairs := make([][2]string, len(s.labels))
	for i, l := range s.labels {
		pairs[i] = [2]string{l.Name, l.Values[n/s.strides[i]%len(l.Values)]}
	}
	return labelFormat(pairs)
}

// series is the metric name of type typ over the set's labels, as Registry.Series lists it.
func (s *labelSet) series(name, typ string) Series {
	return Series{Name: name, Type: typ, Labels: s.labels, Fixed: true}
}

// ---------------------------------------------------------------------------
// Fixed-label counter
// ---------------------------------------------------------------------------

// FixedCounter is a counter whose labels take their values from fixed lists. Every series of its
// lists is written from its registration on, at 0 until counted, so a rate over any value of
// them starts when the program does rather than at the value's first count.
type FixedCounter struct {
	name   string
	help   string
	set    labelSet
	counts []atomic.Int64
}

// NewFixedCounter creates, registers, and returns a counter over labels, each with its fixed list.
// A counter with no label writes its one series at 0 until counted.
func (r *Registry) NewFixedCounter(name, help string, labels ...Label) *FixedCounter {
	c := &FixedCounter{name: name, help: help, set: newLabelSet(name, labels)}
	c.counts = make([]atomic.Int64, len(c.set.formatted))
	r.register(c)
	return c
}

// Inc increments by 1 the series values name, each the value of the label in its place; a value
// outside its label's list, or one left out, counts as that label's Other.
func (c *FixedCounter) Inc(values ...string) {
	c.Add(1, values...)
}

// Add advances by delta the series values name, as Inc names it. A delta of 0 or less counts
// nothing, as Counter.Add drops it, and a nil counter counts nothing, as a nil Counter does.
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

// ---------------------------------------------------------------------------
// Fixed-label gauge
// ---------------------------------------------------------------------------

// FixedGauge is a gauge whose labels take their values from fixed lists, every series of them
// written from its registration on, at 0 until set. Its values are floats, so it holds seconds and
// timestamps as well as counts.
type FixedGauge struct {
	name string
	help string
	set  labelSet
	bits []atomic.Uint64
}

// NewFixedGauge creates, registers, and returns a gauge over labels, each with its fixed list.
func (r *Registry) NewFixedGauge(name, help string, labels ...Label) *FixedGauge {
	g := &FixedGauge{name: name, help: help, set: newLabelSet(name, labels)}
	g.bits = make([]atomic.Uint64, len(g.set.formatted))
	r.register(g)
	return g
}

// Set stores v as the value of the series values name, each the value of the label in its place;
// a value outside its label's list, or one left out, sets that label's Other. A nil gauge stores
// nothing, as a nil Gauge does.
func (g *FixedGauge) Set(v float64, values ...string) {
	if g == nil {
		return
	}
	g.bits[g.set.at(values)].Store(math.Float64bits(v))
}

// Inc adds 1 to the series values name, as Set names it.
func (g *FixedGauge) Inc(values ...string) { g.add(1, values) }

// Dec subtracts 1 from the series values name, as Set names it.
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

// ---------------------------------------------------------------------------
// Fixed-label gauge function
// ---------------------------------------------------------------------------

// fixedGaugeFunc is a gauge over fixed lists whose series fn computes on each scrape.
type fixedGaugeFunc struct {
	name string
	help string
	set  labelSet
	fn   func(values ...string) float64
}

// NewFixedGaugeFunc registers a gauge over labels, each with its fixed list, whose series are
// computed on each scrape: fn is asked for each combination of the lists' values, Other among
// them, given the values in the labels' order, and the series reads what it answers. So every
// series of the lists is written at every scrape, and fn is never asked for a value outside them.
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

// ---------------------------------------------------------------------------
// Fixed-label histogram
// ---------------------------------------------------------------------------

// FixedHistogram is a histogram whose labels take their values from fixed lists, every series of
// them written from its registration on, with nothing observed until it is. One that
// NewFixedHistogramWithMax registers carries the gauge of its largest recent observation too.
type FixedHistogram struct {
	name    string
	help    string
	bounds  []float64
	set     labelSet
	entries []*histEntry
	// max is the gauge of the largest recent observation of each series, or nil (max.go).
	max *maxGauge
}

// NewFixedHistogram creates, registers, and returns a histogram with buckets over labels, each with
// its fixed list.
func (r *Registry) NewFixedHistogram(name, help string, buckets []float64, labels ...Label) *FixedHistogram {
	h := newFixedHistogram(name, help, buckets, labels)
	r.register(h)
	return h
}

// newFixedHistogram is a histogram with buckets over labels, registered nowhere yet.
func newFixedHistogram(name, help string, buckets []float64, labels []Label) *FixedHistogram {
	h := &FixedHistogram{name: name, help: help, bounds: sortedBounds(buckets), set: newLabelSet(name, labels)}
	h.entries = make([]*histEntry, len(h.set.formatted))
	for n, formatted := range h.set.formatted {
		h.entries[n] = newHistEntry(formatted, len(h.bounds))
	}
	return h
}

// Observe records value in the series values name, each the value of the label in its place; a
// value outside its label's list, or one left out, records in that label's Other. A nil histogram
// records nothing, as a nil Counter counts nothing.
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
