package measures

import (
	"cmp"
	"math/bits"
	"slices"
	"sync"
)

// The rank index of a list of parts (IndexSamples): the stored figures fold one series' days into
// a range ending on each of many end days, of each of FigureLengths (evals, figures.go), and every
// range reads its median and 90th percentile from the samples of its days. Read by selection
// across the days' lists (kth), each range paid a selection over every day it holds, and each range
// of a page's moved end days held the same days less one and plus one as the range before it: on a
// 28-day seed, over pages of 8 production jobs' writes each, the range folds were 35% of the
// refresher's CPU, most of it those selections, and with the index 22%, the folds' CPU less than
// half of what it was (dispatch://INFRA-2918, T33's recompute). The index sorts every sample of
// the series once, and keeps one version of a count of those sorted places for each prefix of the
// list's parts of the series, each version the one before it with the next part's samples added (a
// persistent segment tree, which shares every node a part's samples do not reach). A window of
// consecutive parts, the days of one range, is two versions: its Len their difference at the root,
// and its k-th sample one descent of both, O(log n) whatever the number of days and samples the
// window holds.
//
// Every rank it answers is the one the sort of the window's samples puts there, bit for bit: the
// index is built only of a series whose every part's samples ascend and hold no -0 and no NaN
// (SortableSamples), as MergedSamples reads lists as they stand, so of the values it sorts no two
// that compare equal differ in their bits, and a rank's value is the same whichever of them the
// sort puts there.

// IndexSamples gives parts a rank index of their own (the comment above), of each series whose
// every part among parts holds samples that ascend and hold no -0 and no NaN, and at least one part
// holds one, so MergedSamples reads the samples of a window of consecutive parts of such a series,
// in parts' order, from the index (indexedSamples). The index of a series is built the first time
// a window of it is read, once whatever the number of goroutines that read it. parts must stand as
// they are from then on: the index holds what their samples held.
func IndexSamples(parts []DayPart) {
	type seen struct{ sortable, samples bool }
	series := map[string]seen{}
	for index := range parts {
		part := &parts[index]
		was, held := series[part.Series]
		series[part.Series] = seen{
			sortable: (!held || was.sortable) && ascends(part.Samples),
			samples:  was.samples || len(part.Samples) > 0,
		}
	}
	index := &sampleIndex{series: map[string]*seriesRanks{}}
	for at := range parts {
		part := &parts[at]
		if one := series[part.Series]; !one.sortable || !one.samples {
			continue
		}
		ranks := index.series[part.Series]
		if ranks == nil {
			ranks = &seriesRanks{}
			index.series[part.Series] = ranks
		}
		part.samples, part.ordinal = index, int32(len(ranks.lists))
		ranks.lists = append(ranks.lists, part.Samples)
	}
}

// sampleIndex is the rank index of one list of parts (IndexSamples), by series.
type sampleIndex struct {
	series map[string]*seriesRanks
}

// seriesRanks is one series' index: the samples of each of its parts, in the list's order, and the
// tree of their ranks, built once on the first read (window).
type seriesRanks struct {
	lists [][]float64
	once  sync.Once
	tree  rankTree
}

// window is the samples of the series' parts from to to (by their places among the list's parts of
// the series) as one ascending list.
func (r *seriesRanks) window(from, to int32) SortedSamples {
	r.once.Do(func() { r.tree.build(r.lists) })
	n := r.tree.count(from, to)
	if n == 0 {
		return SortedSamples{}
	}
	return SortedSamples{ranks: &r.tree, from: from, to: to, n: n}
}

// indexedSamples is the samples of series among parts read from their index (IndexSamples), where
// every part of series among them carries one and the same index and they are consecutive parts of
// the list it indexed, in its order, and false otherwise: a part no list indexed, two lists' parts,
// or a list's parts with one left out between them.
func indexedSamples(parts []DayPart, series string) (SortedSamples, bool) {
	var index *sampleIndex
	first, count := int32(0), int32(0)
	for at := range parts {
		part := &parts[at]
		if part.Series != series {
			continue
		}
		switch {
		case part.samples == nil:
			return SortedSamples{}, false
		case count == 0:
			index, first = part.samples, part.ordinal
		case part.samples != index || part.ordinal != first+count:
			return SortedSamples{}, false
		}
		count++
	}
	if count == 0 {
		return SortedSamples{}, false
	}
	return index.series[series].window(first, first+count), true
}

// rankTree is the persistent segment tree of one series' index (the comment above): values, every
// sample in ascending order; for each node its two children and how many of the samples under it
// the node's version counts, node 0 the empty tree; and roots[j] the version that counts the
// samples of the series' first j parts.
type rankTree struct {
	values               []float64
	left, right, counted []int32
	roots                []int32
}

// build makes the tree of lists, each part's samples in the list's order.
func (t *rankTree) build(lists [][]float64) {
	type sample struct {
		value float64
		part  int32
	}
	total := 0
	for _, list := range lists {
		total += len(list)
	}
	all := make([]sample, 0, total)
	for part, list := range lists {
		for _, value := range list {
			all = append(all, sample{value: value, part: int32(part)})
		}
	}
	// No value is NaN or -0 (IndexSamples), so < orders them as the sort does; equal values are
	// one value, and the part breaks their tie only so the build is the same every time.
	slices.SortFunc(all, func(a, b sample) int { return cmp.Or(cmp.Compare(a.value, b.value), cmp.Compare(a.part, b.part)) })
	// places is each part's sorted places, part by part (from), in the order the sort put them.
	from := make([]int32, len(lists)+1)
	for part, list := range lists {
		from[part+1] = from[part] + int32(len(list))
	}
	places := make([]int32, total)
	next := slices.Clone(from[:len(lists)])
	t.values = make([]float64, total)
	for place, one := range all {
		t.values[place] = one.value
		places[next[one.part]] = int32(place)
		next[one.part]++
	}
	nodes := total*(bits.Len(uint(total))+1) + 1
	t.left, t.right, t.counted = make([]int32, 1, nodes), make([]int32, 1, nodes), make([]int32, 1, nodes)
	t.roots = make([]int32, len(lists)+1)
	root := int32(0)
	for part := range lists {
		for _, place := range places[from[part]:from[part+1]] {
			root = t.insert(root, place)
		}
		t.roots[part+1] = root
	}
}

// insert is the version of node with one more sample counted at place: a copy of each node on the
// path from the root to place's leaf, every other node shared.
func (t *rankTree) insert(node, place int32) int32 {
	top := t.copied(node)
	at, lo, hi := top, int32(0), int32(len(t.values))
	for hi-lo > 1 {
		mid := lo + (hi-lo)/2
		if place < mid {
			child := t.copied(t.left[at])
			t.left[at], at, hi = child, child, mid
		} else {
			child := t.copied(t.right[at])
			t.right[at], at, lo = child, child, mid
		}
	}
	return top
}

// copied is a new node with node's children and one more sample counted than node.
func (t *rankTree) copied(node int32) int32 {
	t.left, t.right, t.counted = append(t.left, t.left[node]), append(t.right, t.right[node]), append(t.counted, t.counted[node]+1)
	return int32(len(t.counted) - 1)
}

// count is how many samples the parts from to to hold.
func (t *rankTree) count(from, to int32) int {
	return int(t.counted[t.roots[to]] - t.counted[t.roots[from]])
}

// kth is the k-th smallest sample (from 0) of the parts from to to; k is below their count.
func (t *rankTree) kth(from, to int32, k int) float64 {
	a, b := t.roots[from], t.roots[to]
	lo, hi, rank := int32(0), int32(len(t.values)), int32(k)
	for hi-lo > 1 {
		mid := lo + (hi-lo)/2
		if below := t.counted[t.left[b]] - t.counted[t.left[a]]; rank < below {
			a, b, hi = t.left[a], t.left[b], mid
		} else {
			rank -= below
			a, b, lo = t.right[a], t.right[b], mid
		}
	}
	return t.values[lo]
}
