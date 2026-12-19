package metrics

import (
	"bytes"
	"fmt"
	"math"
	"slices"
	"strings"
)

// A snapshot collector writes several metric families from one immutable snapshot at each scrape,
// so a scrape never pairs a value of one committed state with a value of another: the census's
// committed `uncounted` total with the baseline it counts from, or the floor counting's totals of
// one checkpoint with those of the next. A gauge function per family (NewOptionalGaugeFunc,
// NewFixedGaugeFunc) cannot promise that, since each reads the state again and a commit can land
// between two of them. The collector's one function reads its state once, as the caller keeps it
// (an atomic pointer to an immutable value, never a request to a store or the network), and sets
// every sample of the scrape from that one read.
//
// Its families take their labels from fixed lists that hold Other, as fixed.go's metrics do, and
// Registry.Series lists them with those lists. Unlike a fixed metric, a family writes only the
// series the function set in that scrape: a state the collector does not hold, or does not hold
// yet, writes the families' HELP and TYPE lines and no sample, never a 0 it cannot stand behind.
// A count is kept as the uint64 its state holds and written in decimal, so a count past 2^53 is
// not rounded through a float64. A sparse counter (NewSparseSnapshotCounter) is a family whose
// lists cross into more combinations than a scrape could write, nearly all of them never counted:
// it makes no series for any combination, and a scrape writes the combinations set in it alone.

// SnapshotFamily is one metric family a SnapshotCollector writes: its name, help and TYPE, and its
// labels, each with its fixed list. NewSnapshotCounter, NewSparseSnapshotCounter and
// NewSnapshotGauge declare one, and the one NewSnapshotCollector that registers it writes it.
type SnapshotFamily struct {
	name string
	help string
	typ  string
	set  labelSet
	// sparse reports a family that NewSparseSnapshotCounter declared, whose set makes no series
	// (newLabelLists): a scrape keeps the samples set in it by series number alone.
	sparse bool
	// collector is the collector that registered the family, nil until one did. A family is
	// written by one collector alone (NewSnapshotCollector).
	collector *SnapshotCollector
	// index is the family's place among its collector's families.
	index int
}

// NewSnapshotCounter declares a counter family over labels, each with its fixed list, for a
// SnapshotCollector to register: a committed cumulative total. A label named twice, or a value
// its list names twice, panics, as a fixed counter's registration does.
func NewSnapshotCounter(name, help string, labels ...Label) *SnapshotFamily {
	return &SnapshotFamily{name: name, help: help, typ: "counter", set: newLabelSet(name, labels)}
}

// NewSnapshotGauge declares a gauge family over labels, each with its fixed list, for a
// SnapshotCollector to register: a position or a time that a committed state holds.
func NewSnapshotGauge(name, help string, labels ...Label) *SnapshotFamily {
	return &SnapshotFamily{name: name, help: help, typ: "gauge", set: newLabelSet(name, labels)}
}

// NewSparseSnapshotCounter declares a counter family over labels, each with its fixed list, as
// NewSnapshotCounter does, for lists that cross into more combinations than a scrape could write:
// the family makes no series for any combination of them, and each scrape writes only the
// combinations the collector's function set in that scrape, in the order of their label text. So
// a combination is served from the first scrape that sets it, rather than at 0 from the
// registration on, and a reader takes a combination absent from a scrape as the function made it
// absent: as 0 where the state it reads starts at zero. Registry.Series lists the family as fixed,
// with its lists, as it lists a family NewSnapshotCounter declares.
func NewSparseSnapshotCounter(name, help string, labels ...Label) *SnapshotFamily {
	set, _ := newLabelLists(name, labels)
	return &SnapshotFamily{name: name, help: help, typ: "counter", set: set, sparse: true}
}

func (f *SnapshotFamily) series() Series { return f.set.series(f.name, f.typ) }

// SnapshotCollector writes its families from one call of its function per scrape
// (NewSnapshotCollector).
type SnapshotCollector struct {
	families []*SnapshotFamily
	collect  func(*SnapshotSamples)
}

// NewSnapshotCollector registers families, written at each scrape, and each Text, from one call
// of collect: the scrape hands collect a SnapshotSamples of its own, collect reads its committed
// state once and sets on it each sample it serves (SnapshotSamples.Uint, SnapshotSamples.Float),
// and the scrape writes each family's HELP and TYPE lines and the samples collect set, in the order
// of their label text. A Text that names none of the families does not call collect. collect runs
// with no lock of the registry's held, and may run for two scrapes at once, so the state it reads
// is one it can read from any goroutine without blocking: no request to a store or the network,
// and no lock a writer can hold across one. A family another collector registered, or one listed
// twice, panics.
func (r *Registry) NewSnapshotCollector(collect func(*SnapshotSamples), families ...*SnapshotFamily) {
	c := &SnapshotCollector{families: families, collect: collect}
	for i, f := range families {
		if f.collector != nil {
			panic(fmt.Sprintf("metrics: the snapshot family %s is registered twice", f.name))
		}
		f.collector, f.index = c, i
	}
	r.mu.Lock()
	r.snapshots = append(r.snapshots, c)
	r.mu.Unlock()
}

// SnapshotSamples is the samples one scrape's call of a collector's function sets, one value or
// none for each series of each of its families.
type SnapshotSamples struct {
	collector *SnapshotCollector
	values    [][]snapshotValue
	// counted holds, for each sparse family, the samples set in the scrape by series number, and
	// nil for each other family; it is nil for a collector with no sparse family.
	counted []map[int]*snapshotValue
}

// snapshotValue is one series' sample in one scrape: absent until set, then a count or a float.
type snapshotValue struct {
	set   bool
	float bool
	count uint64
	value float64
}

// at is the value of the series of family values name, which must be a family of the collector
// these samples are for.
func (s *SnapshotSamples) at(family *SnapshotFamily, values []string) *snapshotValue {
	if family.collector != s.collector {
		panic(fmt.Sprintf("metrics: the snapshot family %s is not one of this collector's", family.name))
	}
	n := family.set.at(values)
	if !family.sparse {
		return &s.values[family.index][n]
	}
	counted := s.counted[family.index]
	sample, ok := counted[n]
	if !ok {
		sample = &snapshotValue{}
		counted[n] = sample
	}
	return sample
}

// Uint adds v to the sample of the series of family that values name, each the value of the label
// in its place, and sets that sample even at 0: a value outside its label's list, or one left out,
// is that label's Other, so two values outside a list add up under Other, as a fixed counter's
// counts do. A sum past the largest uint64 stays at the largest, rather than wrapping to a small
// count. A Uint after a Float of the same series replaces the float.
func (s *SnapshotSamples) Uint(family *SnapshotFamily, v uint64, values ...string) {
	sample := s.at(family, values)
	if !sample.set || sample.float {
		*sample = snapshotValue{set: true, count: v}
		return
	}
	if sample.count > math.MaxUint64-v {
		sample.count = math.MaxUint64
		return
	}
	sample.count += v
}

// Float sets the sample of the series of family that values name, as Uint names it, to v: a time
// in seconds, or any value a float holds exactly enough. The last Float of a series stands.
func (s *SnapshotSamples) Float(family *SnapshotFamily, v float64, values ...string) {
	*s.at(family, values) = snapshotValue{set: true, float: true, value: v}
}

// samples is the empty set of samples of one call of c's function.
func (c *SnapshotCollector) samples() *SnapshotSamples {
	s := &SnapshotSamples{collector: c, values: make([][]snapshotValue, len(c.families))}
	for i, f := range c.families {
		if !f.sparse {
			s.values[i] = make([]snapshotValue, len(f.set.formatted))
			continue
		}
		if s.counted == nil {
			s.counted = make([]map[int]*snapshotValue, len(c.families))
		}
		s.counted[i] = map[int]*snapshotValue{}
	}
	return s
}

// write writes each of c's families keep takes, from one call of c's function, which it makes only
// when keep takes one.
func (c *SnapshotCollector) write(w *bytes.Buffer, keep func(name string) bool) {
	if !slices.ContainsFunc(c.families, func(f *SnapshotFamily) bool { return keep(f.name) }) {
		return
	}
	samples := c.samples()
	c.collect(samples)
	for i, f := range c.families {
		if !keep(f.name) {
			continue
		}
		writeType(w, f.name, f.help, f.typ)
		if f.sparse {
			writeSparseSamples(w, f, samples.counted[i])
			continue
		}
		for _, n := range f.set.order {
			writeSnapshotSample(w, f.name, f.set.formatted[n], samples.values[i][n])
		}
	}
}

// writeSparseSamples writes the samples of the sparse family f that counted holds, by series
// number, in the order of their label text.
func writeSparseSamples(w *bytes.Buffer, f *SnapshotFamily, counted map[int]*snapshotValue) {
	type line struct {
		labels string
		sample snapshotValue
	}
	lines := make([]line, 0, len(counted))
	for n, sample := range counted {
		lines = append(lines, line{labels: f.set.format(n), sample: *sample})
	}
	slices.SortFunc(lines, func(a, b line) int { return strings.Compare(a.labels, b.labels) })
	for _, l := range lines {
		writeSnapshotSample(w, f.name, l.labels, l.sample)
	}
}

// writeSnapshotSample writes the sample of the series name labels, its label text, or nothing for
// a sample the scrape did not set.
func writeSnapshotSample(w *bytes.Buffer, name, labels string, sample snapshotValue) {
	switch {
	case !sample.set:
	case sample.float:
		fmt.Fprintf(w, "%s%s %g\n", name, labels, sample.value)
	default:
		fmt.Fprintf(w, "%s%s %d\n", name, labels, sample.count)
	}
}
