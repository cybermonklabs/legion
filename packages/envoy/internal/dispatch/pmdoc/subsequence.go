package pmdoc

import "slices"

// subsequence is one longest common subsequence of the uploaded keys next and the live keys live,
// as pairs of indexes in order, with ties taken from the front, over the keys both runs hold: a
// key one run lacks can pair with nothing, so both runs are first read without such keys, which
// leaves a rewrite of a long run of blocks a short walk (frontWalk). The walk is charged against
// the budget; one that would pass it answers false and spends the budget, so each later step
// takes its path past the budget too.
func (a *aligner) subsequence(next, live []int) ([]anchorPlace, bool) {
	if len(next) == 0 || len(live) == 0 {
		return nil, true
	}
	inLive := map[int]bool{}
	for _, key := range live {
		inLive[key] = true
	}
	inNext := map[int]bool{}
	var nextKept, nextAt []int
	for index, key := range next {
		inNext[key] = true
		if inLive[key] {
			nextKept, nextAt = append(nextKept, key), append(nextAt, index)
		}
	}
	var liveKept, liveAt []int
	for index, key := range live {
		if inNext[key] {
			liveKept, liveAt = append(liveKept, key), append(liveAt, index)
		}
	}
	pairs, walked := a.walked(nextKept, liveKept)
	for index, place := range pairs {
		pairs[index] = anchorPlace{next: nextAt[place.next], live: liveAt[place.live]}
	}
	return pairs, walked
}

// walked is one walk (frontWalk) of two runs already read without the keys the other lacks, as
// subsequence reads them, with its pairs by their indexes in those runs and its charge against the
// budget; one that would pass it answers false and spends the budget.
func (a *aligner) walked(next, live []int) ([]anchorPlace, bool) {
	if len(next) == 0 || len(live) == 0 {
		return nil, true
	}
	pairs, charge, within := frontWalk(next, live, a.budget)
	if !within {
		a.budget, a.fellBack = 0, true
		return nil, false
	}
	a.budget -= charge
	a.charged += charge
	return pairs, true
}

// walkCharge is the charge of a walk over n and m keys at an edit distance d: at least the cells
// and the snake steps of Myers' greedy layers up to d, since layer e spans at most 2e+1 diagonals
// and the layers slide at most min(n, m) steps along each of the 2d+1 diagonals they span. A
// reference that knows only d charges the same.
func walkCharge(n, m, d int) int {
	return (d+1)*(d+1) + (2*d+1)*min(n, m)
}

// walkCheckpoint is how many layers frontWalk computes again from each layer it keeps: it holds
// one layer in walkCheckpoint and the walkCheckpoint layers of one stretch at a time, and computes
// each layer twice.
const walkCheckpoint = 64

// frontWalk is one longest common subsequence of next and live with ties taken from the front:
// the path a walk of the table of suffix lengths takes from the start, pairing two equal keys,
// else stepping past the uploaded key where that keeps the longest length, else past the live
// key. The walk reads the table through edit distances: past the uploaded key keeps the longest
// length where the rest from there is one edit shorter, and Myers' greedy layers of the reversed
// keys say which cells lie within e edits of the end (http://www.xmailserver.org/diff2.pdf,
// section 3: along one diagonal the distance does not fall, so the cells within e edits are those
// up to the furthest point the layer reaches). The walk needs the layers from the last to the
// first, so it keeps every walkCheckpoint-th layer and computes each stretch again from the one
// before it. It answers the pairs and the walk's charge (walkCharge), or false where the charge
// would pass limit: it stops before the first layer whose charge does, so its work stays within
// twice limit and a pass over the keys.
func frontWalk(next, live []int, limit int) ([]anchorPlace, int, bool) {
	n, m := len(next), len(live)
	if walkCharge(n, m, 0) > limit {
		return nil, 0, false
	}
	layers := reversedLayers{next: next, live: live}
	last := layers.start()
	kept := []greedyLayer{last}
	distance := 0
	var scratch [2][]int
	for last.at(n-m) != n {
		if walkCharge(n, m, distance+1) > limit {
			return nil, 0, false
		}
		distance++
		keep := distance%walkCheckpoint == 0
		last = layers.advance(last, distance-1, distance, &scratch, keep)
		if keep {
			kept = append(kept, last)
		}
	}
	pairs := make([]anchorPlace, 0, min(n, m))
	i, j := 0, 0
	snake := func() {
		for i < n && j < m && next[i] == live[j] {
			pairs = append(pairs, anchorPlace{next: i, live: j})
			i, j = i+1, j+1
		}
	}
	var stretch [walkCheckpoint][]int
	held := make([]greedyLayer, 0, walkCheckpoint)
	for checkpoint := (distance - 1) / walkCheckpoint; distance > 0 && checkpoint >= 0; checkpoint-- {
		from, to := checkpoint*walkCheckpoint, min((checkpoint+1)*walkCheckpoint, distance)
		held = append(held[:0], kept[checkpoint])
		for e := from + 1; e < to; e++ {
			layer := layers.step(held[len(held)-1], e, stretch[e-from])
			stretch[e-from] = layer.furthest
			held = append(held, layer)
		}
		for e := to - 1; e >= from; e-- {
			snake()
			switch {
			case i == n:
				j++
			case j == m:
				i++
			default:
				// Past the uploaded key, the walk stands at (i+1, j), which is (n-i-1, m-j) of the
				// reversed keys: it keeps the longest length where that cell lies within e edits.
				reached, diagonal := n-i-1, (n-i-1)-(m-j)
				if furthest := held[e-from].at(diagonal); furthest >= 0 && reached <= furthest {
					i++
				} else {
					j++
				}
			}
		}
	}
	snake()
	return pairs, walkCharge(n, m, distance), true
}

// increasingPlaces is the longest run of places, read in their order (the live order), whose
// uploaded indexes increase, with ties taken from the front: with S(x) the length of the longest
// such run that starts at place x, it starts at the first place of the largest S and takes each
// time the first later place whose uploaded index is larger and whose S is one less. It costs
// O(k log k) for k places, whose uploaded indexes differ.
func increasingPlaces(places []anchorPlace) []anchorPlace {
	if len(places) == 0 {
		return nil
	}
	starts := make([]int, len(places))
	// best[l] is the largest uploaded index that starts a run of length l+1 among the places read
	// so far, from the back; it falls as l grows, since a longer run's second place starts a
	// shorter one at a larger index.
	var best []int
	longest, first := 0, 0
	for x := len(places) - 1; x >= 0; x-- {
		at := places[x].next
		length, _ := slices.BinarySearchFunc(best, at, func(held, at int) int {
			if held > at {
				return -1
			}
			return 1
		})
		if length == len(best) {
			best = append(best, at)
		} else {
			best[length] = at
		}
		starts[x] = length + 1
		if starts[x] >= longest {
			longest, first = starts[x], x
		}
	}
	run := make([]anchorPlace, 0, longest)
	run = append(run, places[first])
	for x, want := first+1, longest-1; want > 0; x++ {
		if places[x].next > run[len(run)-1].next && starts[x] == want {
			run = append(run, places[x])
			want--
		}
	}
	return run
}

// reversedLayers computes Myers' greedy layers over the reversed keys: layer e holds, for each
// diagonal k = x-y within e of the main one, the furthest x reached with at most e edits from
// the end of both runs.
type reversedLayers struct{ next, live []int }

// greedyLayer is one layer: furthest[k-low] for each diagonal k from low, -1 where none is reached.
type greedyLayer struct {
	low      int
	furthest []int
}

func (l greedyLayer) at(diagonal int) int {
	if diagonal < l.low || diagonal >= l.low+len(l.furthest) {
		return -1
	}
	return l.furthest[diagonal-l.low]
}

func (r reversedLayers) same(x, y int) bool {
	return r.next[len(r.next)-1-x] == r.live[len(r.live)-1-y]
}

func (r reversedLayers) slide(x, y int) int {
	for x < len(r.next) && y < len(r.live) && r.same(x, y) {
		x, y = x+1, y+1
	}
	return x
}

func (r reversedLayers) start() greedyLayer {
	return greedyLayer{low: 0, furthest: []int{r.slide(0, 0)}}
}

// step is layer e from layer e-1, written into the storage of into. A diagonal of the other
// parity than e keeps the furthest point of e-1, and one of e's parity takes the furthest of the
// point it held, a step down from the diagonal above and a step right from the one below, then
// slides along equal keys.
func (r reversedLayers) step(previous greedyLayer, e int, into []int) greedyLayer {
	n, m := len(r.next), len(r.live)
	low, high := max(-e, -m), min(e, n)
	furthest := slices.Grow(into[:0], high-low+1)[:high-low+1]
	for diagonal := low; diagonal <= high; diagonal++ {
		best := previous.at(diagonal)
		if (e-diagonal)&1 == 0 {
			if down := previous.at(diagonal + 1); down >= 0 && down-diagonal <= m {
				best = max(best, down)
			}
			if right := previous.at(diagonal - 1); right >= 0 && right+1 <= n {
				best = max(best, right+1)
			}
			if best >= 0 {
				best = r.slide(best, best-diagonal)
			}
		}
		furthest[diagonal-low] = best
	}
	return greedyLayer{low: low, furthest: furthest}
}

// advance is layer to from layer from of e = at, stepped through the two buffers of scratch, which
// it grows and reuses; keep copies the answer out of them, for a caller that holds it while
// scratch is used again.
func (r reversedLayers) advance(from greedyLayer, at, to int, scratch *[2][]int, keep bool) greedyLayer {
	layer := from
	for e := at + 1; e <= to; e++ {
		buffer := &scratch[e&1]
		layer = r.step(layer, e, *buffer)
		*buffer = layer.furthest
	}
	if keep {
		layer.furthest = slices.Clone(layer.furthest)
	}
	return layer
}
