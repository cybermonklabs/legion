package metrics

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
)

// WholeLabels are the labels of a metric whose leading labels are kept whole: a counter
// (NewWholeCounter) or a histogram with its maximum gauge (NewWholeHistogramWithMax). Whole names
// the leading labels, each written with the value its caller passes, with no list and no Other.
// Fixed declares the labels after them, each with every value any tuple of whole values may serve;
// its list gains Other at its end where it does not name it, as a fixed metric's does.
//
// A whole value cannot be known before it comes, so the metric serves no series before its first
// count, and each tuple of whole values serves its own block of series from its first count on,
// every one at 0 until counted. Lists gives the values of each fixed label that one tuple serves,
// in Fixed's order, each a value its label declares; Other is added to each list. A nil Lists, or a
// nil list in its answer, serves the label's whole declared list for that tuple. So a tuple serves
// only the fixed values it can take, rather than every value any tuple takes. Lists runs once for
// each tuple, at its first count, under the metric's lock, so it reads nothing of the metric.
type WholeLabels struct {
	Whole []string
	Fixed []Label
	Lists func(whole []string) [][]string
}

// wholeSet is the series of a metric whose leading labels are kept whole: a block for each tuple of
// whole values counted so far, made at that tuple's first count and never dropped.
type wholeSet struct {
	name  string
	whole []string
	// fixed is the fixed labels as Fixed declares them, each with Other; labels is every label as
	// Registry.Series lists it, the whole ones with no list first.
	fixed  labelSet
	labels []Label
	lists  func(whole []string) [][]string
	// fresh gives a new block the storage of its series: a counter's counts, or a histogram's
	// entries and maxima.
	fresh func(*wholeBlock)

	mu     sync.RWMutex
	blocks map[string]*wholeBlock
	// order is every block in the order of its whole values' label text, the order a scrape writes
	// them.
	order []*wholeBlock
}

// wholeBlock is the series of one tuple of whole values: set over the tuple's fixed lists, each
// series' label text beginning with the tuple's (key), and the storage its metric keeps for them.
type wholeBlock struct {
	key     string
	set     labelSet
	counts  []atomic.Int64
	entries []*histEntry
	maxima  []slidingMax
}

// newWholeSet is the whole set of the metric name over labels. A label named twice, among the whole
// labels or between them and the fixed ones, would write one label twice in a series, which a
// scrape refuses, so the registration panics, naming the metric and the label; the fixed lists are
// refused as a fixed metric's are (newLabelSet).
func newWholeSet(name string, labels WholeLabels, fresh func(*wholeBlock)) *wholeSet {
	s := &wholeSet{name: name, whole: slices.Clone(labels.Whole), fixed: newLabelSet(name, labels.Fixed), lists: labels.Lists, fresh: fresh, blocks: make(map[string]*wholeBlock)}
	for i, label := range s.whole {
		if slices.Contains(s.whole[:i], label) || slices.ContainsFunc(labels.Fixed, func(l Label) bool { return l.Name == label }) {
			panic(fmt.Sprintf("metrics: %s declares the label %q twice", name, label))
		}
		s.labels = append(s.labels, Label{Name: label})
	}
	s.labels = append(s.labels, s.fixed.labels...)
	return s
}

// series is the metric name of type typ over the set's labels, as Registry.Series lists it: fixed,
// since it writes no label but these and no fixed value outside its declared list.
func (s *wholeSet) series(name, typ string) Series {
	return Series{Name: name, Type: typ, Labels: s.labels, Fixed: true}
}

// block is the block of the tuple of whole values that values begins with, made now at the tuple's
// first count, and the rest of values, the fixed labels' values. A whole value values leaves out is
// the empty value.
func (s *wholeSet) block(values []string) (*wholeBlock, []string) {
	var fixed []string
	if len(values) > len(s.whole) {
		fixed = values[len(s.whole):]
	}
	key := wholeKey(s.whole, values)
	s.mu.RLock()
	b := s.blocks[key]
	s.mu.RUnlock()
	if b != nil {
		return b, fixed
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if b := s.blocks[key]; b != nil {
		return b, fixed
	}
	whole := make([]string, len(s.whole))
	prefix := make([][2]string, len(s.whole))
	for i, label := range s.whole {
		if i < len(values) {
			whole[i] = values[i]
		}
		prefix[i] = [2]string{label, whole[i]}
	}
	b = &wholeBlock{key: key, set: newLabelSetAfter(s.name, prefix, s.tupleLabels(key, whole))}
	s.fresh(b)
	s.blocks[key] = b
	at, _ := slices.BinarySearchFunc(s.order, key, func(b *wholeBlock, key string) int { return strings.Compare(b.key, key) })
	s.order = slices.Insert(s.order, at, b)
	return b, fixed
}

// tupleLabels is the fixed labels the tuple of whole values whole serves, its label text key: each
// with the list Lists gives it, or its declared list where Lists gives none. A value its label does
// not declare would write a series Registry.Series does not list, so it panics, naming the metric,
// the label, the value and the tuple.
func (s *wholeSet) tupleLabels(key string, whole []string) []Label {
	var lists [][]string
	if s.lists != nil {
		lists = s.lists(whole)
	}
	labels := make([]Label, len(s.fixed.labels))
	for i, declared := range s.fixed.labels {
		if i >= len(lists) || lists[i] == nil {
			labels[i] = declared
			continue
		}
		for _, value := range lists[i] {
			if _, ok := s.fixed.index[i][value]; !ok {
				panic(fmt.Sprintf("metrics: %s serves the value %q of its label %q for %s, a value the label does not declare", s.name, value, declared.Name, key))
			}
		}
		labels[i] = Label{Name: declared.Name, Values: lists[i]}
	}
	return labels
}

// snapshot is every block made so far, in the order a scrape writes them.
func (s *wholeSet) snapshot() []*wholeBlock {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return slices.Clone(s.order)
}

// wholeKey is the label text of the whole labels names with the values values begins with, the
// empty value for each it leaves out, as labelFormat writes it, so two tuples have one key only
// when they write one label text.
func wholeKey(names, values []string) string {
	var b strings.Builder
	b.WriteByte('{')
	for i, name := range names {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(name)
		b.WriteString(`="`)
		if i < len(values) {
			b.WriteString(labelValueEscaper.Replace(values[i]))
		}
		b.WriteByte('"')
	}
	b.WriteByte('}')
	return b.String()
}

// ---------------------------------------------------------------------------
// Whole-label counter
// ---------------------------------------------------------------------------

// WholeCounter is a counter whose leading labels are kept whole and whose other labels take their
// values from fixed lists (WholeLabels).
type WholeCounter struct {
	name string
	help string
	set  *wholeSet
}

// NewWholeCounter creates, registers, and returns a counter over labels.
func (r *Registry) NewWholeCounter(name, help string, labels WholeLabels) *WholeCounter {
	c := &WholeCounter{name: name, help: help}
	c.set = newWholeSet(name, labels, func(b *wholeBlock) { b.counts = make([]atomic.Int64, len(b.set.formatted)) })
	r.register(c)
	return c
}

// Inc increments by 1 the series values name: the whole labels' values first, then the fixed
// labels', each in its label's place. A fixed value outside its tuple's list, or one left out,
// counts as that label's Other.
func (c *WholeCounter) Inc(values ...string) {
	c.Add(1, values...)
}

// Add advances by delta the series values name, as Inc names it. A delta of 0 or less counts
// nothing and serves no new tuple, and a nil counter counts nothing, as a nil Counter does.
func (c *WholeCounter) Add(delta int64, values ...string) {
	if c == nil || delta <= 0 {
		return
	}
	b, fixed := c.set.block(values)
	b.counts[b.set.at(fixed)].Add(delta)
}

func (c *WholeCounter) series() Series { return c.set.series(c.name, "counter") }

func (c *WholeCounter) write(w *bytes.Buffer) {
	writeType(w, c.name, c.help, "counter")
	for _, b := range c.set.snapshot() {
		for _, n := range b.set.order {
			fmt.Fprintf(w, "%s%s %d\n", c.name, b.set.formatted[n], b.counts[n].Load())
		}
	}
}

// ---------------------------------------------------------------------------
// Whole-label histogram with its maximum gauge
// ---------------------------------------------------------------------------

// WholeHistogram is a histogram whose leading labels are kept whole and whose other labels take
// their values from fixed lists (WholeLabels), with the gauge of its largest recent observation.
type WholeHistogram struct {
	name   string
	help   string
	bounds []float64
	set    *wholeSet
	max    *wholeMaxGauge
}

// NewWholeHistogramWithMax creates, registers, and returns a histogram with buckets over labels,
// and beside it the gauge <name>_max over the same labels: for each series of the histogram, its
// largest observation in the last two minutes (maxWindowBuild), on clk, as
// NewFixedHistogramWithMax's is and under its rule that clock readings never go back across
// observations and reads; a nil clk is the real clock.
func (r *Registry) NewWholeHistogramWithMax(name, help string, buckets []float64, clk clock.Clock, labels WholeLabels) *WholeHistogram {
	if clk == nil {
		clk = clock.Real()
	}
	window := maxWindow()
	h := &WholeHistogram{name: name, help: help, bounds: sortedBounds(buckets)}
	h.set = newWholeSet(name, labels, func(b *wholeBlock) {
		b.entries = make([]*histEntry, len(b.set.formatted))
		for n, formatted := range b.set.formatted {
			b.entries[n] = newHistEntry(formatted, len(h.bounds))
		}
		b.maxima = make([]slidingMax, len(b.set.formatted))
	})
	h.max = &wholeMaxGauge{
		name:   name + "_max",
		help:   fmt.Sprintf("The largest %s observation in the last %s", name, window),
		set:    h.set,
		clock:  clk,
		window: window,
	}
	r.register(h, h.max)
	return h
}

// Observe records value in the series values name, as WholeCounter.Inc names it, and in that
// series' maximum. A nil histogram records nothing.
func (h *WholeHistogram) Observe(value float64, values ...string) {
	if h == nil {
		return
	}
	b, fixed := h.set.block(values)
	n := b.set.at(fixed)
	b.entries[n].observe(h.bounds, value)
	b.maxima[n].observe(h.max.clock, h.max.window, value)
}

func (h *WholeHistogram) series() Series { return h.set.series(h.name, "histogram") }

func (h *WholeHistogram) write(w *bytes.Buffer) {
	writeType(w, h.name, h.help, "histogram")
	for _, b := range h.set.snapshot() {
		for _, n := range b.set.order {
			writeHistEntry(w, h.name, h.bounds, b.entries[n])
		}
	}
}

// wholeMaxGauge is a whole-label histogram's <name>_max: the largest observation of each of its
// series over the window, on its clock.
type wholeMaxGauge struct {
	name   string
	help   string
	set    *wholeSet
	clock  clock.Clock
	window time.Duration
}

func (m *wholeMaxGauge) series() Series { return m.set.series(m.name, "gauge") }

func (m *wholeMaxGauge) write(w *bytes.Buffer) {
	writeType(w, m.name, m.help, "gauge")
	for _, b := range m.set.snapshot() {
		for _, n := range b.set.order {
			fmt.Fprintf(w, "%s%s %g\n", m.name, b.set.formatted[n], b.maxima[n].read(m.clock, m.window))
		}
	}
}
