package measures

import (
	"iter"
	"maps"
	"sort"
	"time"
)

// SeriesParts is a set of parts as the folds of several of its series read it: the Legion folds
// (legion/metrics) and an eval's statistics (evals.FoldStatistics). Of is the parts a fold of one
// series reads and adds up, in the order it adds them, and Series names each series a part of the
// set is of. A fold passes over a part of another series among those Of answers, as FoldSeries
// does, so a set can answer every part it holds for each series (EveryPart). A fold so reads the
// same parts of its series in the same order, and answers the same figures bit for bit, whichever
// set holds them. A set held by series (PartsBySeries) answers each series' parts alone, so the
// fold of one series of many visits no part of the others: a stored figure of legion-phase-time
// folds each bar of each of its three cuts over the days of its range, and each of those folds
// passed over the parts of every bar of every cut (dispatch://INFRA-2918, cut 4).
type SeriesParts interface {
	// Of is the parts among which every part of series in the set is, in the order a fold adds
	// them up.
	Of(series string) []DayPart
	// Series is each series a part of the set is of, in no order, and once or more each.
	Series() iter.Seq[string]
}

// EveryPart is parts as one list, which Of answers whole for every series: the set a fold reads
// where nothing holds the parts apart, which passes over the parts of other series as the folds of
// []DayPart do.
type EveryPart []DayPart

// Of is every part.
func (p EveryPart) Of(string) []DayPart {
	return p
}

// Series is the series of each part, in the parts' order, once for each part of it.
func (p EveryPart) Series() iter.Seq[string] {
	return func(yield func(string) bool) {
		for index := range p {
			if !yield(p[index].Series) {
				return
			}
		}
	}
}

// PartsBySeries is parts held by series (BySeries): each series' parts, in the order of the list
// they were taken from.
type PartsBySeries map[string][]DayPart

// BySeries is parts held by series, each series' parts copied in parts' order into one array of
// them all. A part carries its index as it stands (IndexSamples), so a list indexed before is
// read from that index by series too: each series' parts are consecutive parts of the list in its
// order. Of a list in day order, each series' parts are in day order, which Days reads.
func BySeries(parts []DayPart) PartsBySeries {
	counts := map[string]int{}
	for index := range parts {
		counts[parts[index].Series]++
	}
	held := make(PartsBySeries, len(counts))
	all := make([]DayPart, 0, len(parts))
	for index := range parts {
		series := parts[index].Series
		own, found := held[series]
		if !found {
			// Each series takes the next counts[series] places of all, so no append of one
			// series' parts grows into another's.
			own = all[len(all) : len(all) : len(all)+counts[series]]
			all = all[:len(all)+counts[series]]
		}
		held[series] = append(own, parts[index])
	}
	return held
}

// Of is series' parts.
func (p PartsBySeries) Of(series string) []DayPart {
	return p[series]
}

// Series is each series p holds parts of, once each.
func (p PartsBySeries) Series() iter.Seq[string] {
	return maps.Keys(p)
}

// Days is p's parts of the days [from, to), where each series' parts are in day order (BySeries of
// a list in day order): of each series, the run of its parts of those days. Of searches the run of
// the series it is asked, and holds no part of another series, nor of another day.
func (p PartsBySeries) Days(from, to time.Time) SeriesParts {
	return seriesDays{held: p, from: from, to: to}
}

// seriesDays is the parts of the days [from, to) of a set held by series (PartsBySeries.Days).
type seriesDays struct {
	held     PartsBySeries
	from, to time.Time
}

// Of is series' parts of the days.
func (d seriesDays) Of(series string) []DayPart {
	return DaysOf(d.held[series], d.from, d.to)
}

// DaysOf is the run of parts, in day order, of the days [from, to), from no later than to: the
// second search starts where the first ends.
func DaysOf(parts []DayPart, from, to time.Time) []DayPart {
	first := sort.Search(len(parts), func(k int) bool { return !parts[k].Day.Before(from) })
	last := first + sort.Search(len(parts)-first, func(k int) bool { return !parts[first+k].Day.Before(to) })
	return parts[first:last]
}

// Series is each series with a part of the days, once each.
func (d seriesDays) Series() iter.Seq[string] {
	return func(yield func(string) bool) {
		for series, parts := range d.held {
			first := sort.Search(len(parts), func(k int) bool { return !parts[k].Day.Before(d.from) })
			if first < len(parts) && parts[first].Day.Before(d.to) && !yield(series) {
				return
			}
		}
	}
}
