package pmdoc

import (
	"math/bits"
	"slices"
)

type readingValue int64

const readingNone readingValue = -1 << 62

type readingAlign struct {
	r                    *readings
	weight               readingValue
	liveSlack, nextSlack int
	left                 int
	values               map[[2]int]readingValue
	partners             map[int][]int
	inside               map[[2]int][][2]int
	ranks                map[[2]int]readingRank
	held, nextHeld       map[int]bool
	spent                bool
}

func (r *readings) sorted(part *readingPart, left *int) (*readingSet, bool) {
	a := &readingAlign{r: r, weight: readingValue(len(part.live) + 1), left: *left}
	defer func() { *left = a.left }()
	if !a.chargeProduct(6, len(part.live)+len(part.next)) {
		return nil, false
	}
	live, next := r.live, r.next
	liveFree, nextFree := map[int]int{}, map[int]int{}
	kindOf := map[int]int{}
	for _, i := range part.live {
		liveFree[live.key[i]]++
		kindOf[live.key[i]] = live.kind[i]
	}
	for _, j := range part.next {
		nextFree[next.key[j]]++
		kindOf[next.key[j]] = next.kind[j]
	}
	unchanged := 0
	liveKinds, nextKinds := map[int]int{}, map[int]int{}
	for key, count := range liveFree {
		unchanged += min(count, nextFree[key])
		if over := count - nextFree[key]; over > 0 {
			liveKinds[kindOf[key]] += over
		}
	}
	for key, count := range nextFree {
		if over := count - liveFree[key]; over > 0 {
			nextKinds[kindOf[key]] += over
		}
	}
	edits := 0
	for kind, count := range liveKinds {
		edits += min(count, nextKinds[kind])
	}
	pairs := unchanged + edits
	a.liveSlack, a.nextSlack = len(part.live)-pairs, len(part.next)-pairs
	a.values, a.partners = map[[2]int]readingValue{}, map[int][]int{}
	a.inside, a.ranks = map[[2]int][][2]int{}, map[[2]int]readingRank{}
	a.held, a.nextHeld = map[int]bool{}, map[int]bool{}
	if a.liveSlack < 0 || a.nextSlack < 0 {
		return nil, false
	}
	target := readingValue(unchanged)*a.weight + readingValue(edits)
	total := readingValue(0)
	places, ok := r.placesOf(part, a.charge)
	if !ok {
		return nil, false
	}
	for _, group := range places {
		value, _, ok := a.place(group[0], group[1], true, true)
		if !ok {
			return nil, false
		}
		total += value
	}
	if a.spent || total != target {
		return nil, false
	}
	var chosen [][2]int
	for _, group := range places {
		_, trace, ok := a.place(group[0], group[1], false, true)
		if !ok || !a.charge(len(trace)) {
			return nil, false
		}
		chosen = append(chosen, trace...)
	}
	return a.set(part, chosen, unchanged, edits)
}

func (a *readingAlign) set(part *readingPart, chosen [][2]int, unchanged, edits int) (*readingSet, bool) {
	r, s := a.r, a.r.searcher
	scope := r.scopeFor(part)
	if !a.chargeProduct(4, len(scope.live)+len(scope.next)) {
		return nil, false
	}
	r.restoreSearch(part)
	defer r.restoreSearch(part)
	if !a.choose(chosen, s.match) || !a.chargeProduct(7, len(part.live)) ||
		!a.chargeProduct(2, len(scope.candidates)) || !a.charge(len(scope.groups)) {
		return nil, false
	}
	for _, i := range part.live {
		if j := s.match[i]; j >= 0 && !r.same(i, j) {
			s.changed[i] = true
		}
	}
	moves := 0
	for _, group := range scope.groups {
		logarithm := bits.Len(uint(len(group)))
		if !a.chargeProduct(len(group), 11+2*logarithm) {
			return nil, false
		}
		count, _, valid := r.moves([][]int{group}, s.match, s.changed, nil, s.fixed, false, &s.keeping)
		if !valid {
			return nil, false
		}
		moves += count
	}
	set := &readingSet{
		found: true, unchanged: unchanged, edits: edits, moves: moves,
		agreed: make([]int, len(part.live)), inEveryRun: make([]bool, len(part.live)),
		chosen: make([]int, len(part.live)), fixed: make([]int, len(scope.candidates)),
	}
	live := r.live
	for at, i := range part.live {
		set.agreed[at] = a.agreed(i)
		if set.agreed[at] == readingUndecided {
			return nil, false
		}
		set.inEveryRun[at] = true
		j := s.match[i]
		set.chosen[at] = j
		if j < 0 {
			continue
		}
		if r.carries(i, j) {
			set.carried++
		}
		if r.adjacent(s.match, i, j) {
			set.adjacent++
		}
		siblings := live.siblingsOf(live.parent[i])
		if after := live.sibling[i] + 1; after < len(siblings) {
			if to := r.forced[siblings[after]]; to >= 0 && r.adjacent(s.match, siblings[after], to) {
				set.adjacent++
			}
		}
	}
	for at, i := range scope.candidates {
		j := r.forced[i]
		if j < 0 {
			j = a.agreed(i)
		}
		if j < 0 || !s.fixed[i] {
			j = readingDisagree
		}
		set.fixed[at] = j
	}
	return set, true
}

func (a *readingAlign) agreed(x int) int {
	switch found := a.partners[x]; len(found) {
	case 0:
		return readingUndecided
	case 1:
		return found[0]
	default:
		return readingDisagree
	}
}

func (a *readingAlign) choose(pairs [][2]int, match []int) bool {
	r := a.r
	for _, pair := range pairs {
		x, y := pair[0], pair[1]
		if !a.charge(1) {
			return false
		}
		match[x] = y
		switch {
		case y < 0:
		case r.same(x, y):
			if !a.charge(r.live.end[x] - x - 1) {
				return false
			}
			for offset := 1; offset < r.live.end[x]-x; offset++ {
				match[x+offset] = y + offset
			}
		default:
			if !a.choose(a.inside[pair], match) {
				return false
			}
		}
	}
	return true
}

func (a *readingAlign) place(xs, ys []int, value, top bool) (readingValue, [][2]int, bool) {
	r := a.r
	if !a.ordered(xs, ys) {
		if a.spent || !top {
			return 0, nil, false
		}
		return a.stretch(xs, ys, value)
	}
	if !a.charge(len(xs)+1) || !a.chargeProduct(2, len(ys)) {
		return 0, nil, false
	}
	at := make(map[int]int, len(ys))
	for index, y := range ys {
		at[y] = index
	}
	total := readingValue(0)
	var chosen [][2]int
	fromX, fromY := 0, 0
	for index := 0; index <= len(xs); index++ {
		to := len(ys)
		if index < len(xs) {
			y := r.forced[xs[index]]
			if y < 0 {
				continue
			}
			to = at[y]
			if !value {
				if !a.note(xs[index], y) || !a.below(xs[index], y) {
					return 0, nil, false
				}
			}
		}
		gap, trace, ok := a.gap(xs[fromX:min(index, len(xs))], ys[fromY:to], value)
		if !ok {
			return 0, nil, false
		}
		total += gap
		if !a.charge(len(trace)) {
			return 0, nil, false
		}
		chosen = append(chosen, trace...)
		fromX, fromY = index+1, to+1
	}
	return total, chosen, true
}

func (a *readingAlign) stretch(xs, ys []int, value bool) (readingValue, [][2]int, bool) {
	r := a.r
	live, next := r.live, r.next
	if len(xs) == 0 || len(ys) == 0 {
		return 0, nil, false
	}
	if !a.chargeProduct(2, len(xs)+len(ys)) {
		return 0, nil, false
	}
	p, q := live.parent[xs[0]], next.parent[ys[0]]
	inXs, inYs := make(map[int]bool, len(xs)), make(map[int]bool, len(ys))
	for _, x := range xs {
		inXs[x] = true
	}
	for _, y := range ys {
		inYs[y] = true
	}
	run := func(kids []int, taken []int, end []int, in map[int]bool) (from, to int, ok bool) {
		from, to = -1, -1
		for index, kid := range kids {
			if taken[kid] >= 0 {
				continue
			}
			if from >= 0 && index != to || end[kid] != kid+1 || !in[kid] {
				return 0, 0, false
			}
			if from < 0 {
				from = index
			}
			to = index + 1
		}
		return from, to, from >= 0
	}
	liveKids, nextKids := live.siblingsOf(p), next.siblingsOf(q)
	if !a.chargeProduct(2, len(liveKids)) || !a.charge(len(nextKids)) {
		return 0, nil, false
	}
	from, to, ok := run(liveKids, r.forced, live.end, inXs)
	if !ok {
		return 0, nil, false
	}
	nextFrom, nextTo, ok := run(nextKids, r.forcedBy, next.end, inYs)
	if !ok {
		return 0, nil, false
	}
	crossers := 0
	for index, x := range liveKids {
		y := r.forced[x]
		if y < 0 || next.parent[y] != q {
			continue
		}
		if index < from && next.sibling[y] >= nextTo || index >= to && next.sibling[y] < nextFrom {
			crossers++
		}
	}
	kept, chosen, ok := a.gap(liveKids[from:to], nextKids[nextFrom:nextTo], value)
	if !ok || kept/a.weight <= readingValue(crossers) {
		return 0, nil, false
	}
	return kept, chosen, true
}

func (a *readingAlign) note(x, y int) bool {
	if !a.charge(1) {
		return false
	}
	found := a.partners[x]
	for _, held := range found {
		if held == y {
			return true
		}
	}
	if len(found) < 2 {
		if !a.charge(1) {
			return false
		}
		a.partners[x] = append(found, y)
	}
	return true
}

func (a *readingAlign) below(x, y int) bool {
	live := a.r.live
	if live.key[x] != a.r.next.key[y] || live.idKey[x] {
		return true
	}
	if !a.charge(live.end[x] - x - 1) {
		return false
	}
	for offset := 1; offset < live.end[x]-x; offset++ {
		if !a.note(x+offset, y+offset) {
			return false
		}
	}
	return true
}

func (a *readingAlign) nowhere(x int) bool {
	if !a.charge(a.r.live.end[x] - x) {
		return false
	}
	for block := x; block < a.r.live.end[x]; block++ {
		if !a.note(block, -1) {
			return false
		}
	}
	return true
}

func (a *readingAlign) holds(tree *readingTree, taken []int, held map[int]bool, block int) bool {
	if found, known := held[block]; known {
		return found
	}
	if !a.charge(len(tree.children[block]) + 1) {
		return false
	}
	found := false
	for _, child := range tree.children[block] {
		if taken[child] >= 0 || a.holds(tree, taken, held, child) {
			found = true
			break
		}
	}
	if a.spent {
		return false
	}
	held[block] = found
	return found
}

func (a *readingAlign) pairValue(x, y int) readingValue {
	if !a.charge(1) {
		return readingNone
	}
	r := a.r
	live, next := r.live, r.next
	if r.forced[x] >= 0 || r.forcedBy[y] >= 0 || live.kind[x] != next.kind[y] {
		return readingNone
	}
	key := [2]int{x, y}
	if value, known := a.values[key]; known {
		return value
	}
	if !a.charge(1) {
		return readingNone
	}
	value := readingNone
	switch {
	case r.same(x, y):
		size := live.end[x] - x
		if next.end[y]-y != size || !a.charge(size) {
			break
		}
		kept := 0
		for offset := range size {
			switch at, to := r.forced[x+offset], r.forcedBy[y+offset]; {
			case at < 0 && to < 0:
				kept++
			case at != y+offset:
				kept = -1
			}
			if kept < 0 {
				break
			}
		}
		if kept >= 0 {
			value = readingValue(kept) * a.weight
		}
	case !r.editable(x, y):
	case len(live.children[x]) == 0 && len(next.children[y]) == 0:
		value = 1
	case !a.childrenPairWithin(x, y):
	default:
		if inside, _, ok := a.place(live.children[x], next.children[y], true, false); ok {
			value = inside + 1
		}
	}
	if a.spent {
		return readingNone
	}
	a.values[key] = value
	return value
}

func (a *readingAlign) childrenPairWithin(x, y int) bool {
	r := a.r
	if !a.charge(len(r.live.children[x])) || !a.charge(len(r.next.children[y])) {
		return false
	}
	for _, child := range r.live.children[x] {
		if to := r.forced[child]; to >= 0 && r.next.parent[to] != y {
			return false
		}
	}
	for _, child := range r.next.children[y] {
		if from := r.forcedBy[child]; from >= 0 && r.live.parent[from] != x {
			return false
		}
	}
	return true
}

func (a *readingAlign) gap(xs, ys []int, value bool) (readingValue, [][2]int, bool) {
	if a.spent {
		return 0, nil, false
	}
	r := a.r
	if !a.charge(len(xs) + len(ys)) {
		return 0, nil, false
	}
	stays, nextStays := make([]bool, len(xs)), make([]bool, len(ys))
	for at, x := range xs {
		stays[at] = a.holds(r.live, r.forced, a.held, x)
	}
	for at, y := range ys {
		nextStays[at] = a.holds(r.next, r.forcedBy, a.nextHeld, y)
	}
	if a.spent {
		return 0, nil, false
	}
	if len(xs) == 0 || len(ys) == 0 {
		if slices.Contains(stays, true) || slices.Contains(nextStays, true) {
			return 0, nil, false
		}
		if len(xs) == 0 || value {
			return 0, nil, true
		}
		if !a.chargeProduct(2, len(xs)) {
			return 0, nil, false
		}
		chosen := make([][2]int, len(xs))
		for at, x := range xs {
			if !a.nowhere(x) {
				return 0, nil, false
			}
			chosen[at] = [2]int{x, -1}
		}
		return 0, chosen, true
	}
	low, high := -a.nextSlack, a.liveSlack
	if len(xs)-len(ys) < low || len(xs)-len(ys) > high {
		return 0, nil, false
	}
	width := high - low + 1
	cells, fits := readingProduct(a.left, len(xs)+1, width)
	if !fits {
		a.charge(-1)
		return 0, nil, false
	}
	if !a.chargeProduct(2, cells) {
		return 0, nil, false
	}
	cell := func(i, j int) int {
		if j < 0 || j > len(ys) || i-j < low || i-j > high {
			return -1
		}
		return i*width + (j - i + high)
	}
	forward := make([]readingValue, cells)
	for at := range forward {
		forward[at] = readingNone
	}
	get := func(table []readingValue, i, j int) readingValue {
		if at := cell(i, j); at >= 0 {
			return table[at]
		}
		return readingNone
	}
	forward[cell(0, 0)] = 0
	for i := 0; i <= len(xs); i++ {
		for j := max(0, i-high); j <= min(len(ys), i-low); j++ {
			if i == 0 && j == 0 {
				continue
			}
			best := readingNone
			if i > 0 && !stays[i-1] {
				best = max(best, get(forward, i-1, j))
			}
			if j > 0 && !nextStays[j-1] {
				best = max(best, get(forward, i, j-1))
			}
			if i > 0 && j > 0 {
				if before := get(forward, i-1, j-1); before > readingNone {
					if pair := a.pairValue(xs[i-1], ys[j-1]); pair > readingNone {
						best = max(best, before+pair)
					}
					if a.spent {
						return 0, nil, false
					}
				}
			}
			forward[cell(i, j)] = best
		}
	}
	optimum := get(forward, len(xs), len(ys))
	if optimum <= readingNone {
		return 0, nil, false
	}
	if value {
		return optimum, nil, true
	}
	if !a.chargeProduct(2, cells) {
		return 0, nil, false
	}
	backward := make([]readingValue, cells)
	for at := range backward {
		backward[at] = readingNone
	}
	backward[cell(len(xs), len(ys))] = 0
	for i := len(xs); i >= 0; i-- {
		for j := min(len(ys), i-low); j >= max(0, i-high); j-- {
			if i == len(xs) && j == len(ys) {
				continue
			}
			best := readingNone
			if i < len(xs) && !stays[i] {
				best = max(best, get(backward, i+1, j))
			}
			if j < len(ys) && !nextStays[j] {
				best = max(best, get(backward, i, j+1))
			}
			if i < len(xs) && j < len(ys) {
				if after := get(backward, i+1, j+1); after > readingNone {
					if pair := a.pairValue(xs[i], ys[j]); pair > readingNone {
						best = max(best, pair+after)
					}
					if a.spent {
						return 0, nil, false
					}
				}
			}
			backward[cell(i, j)] = best
		}
	}
	if !a.charge(cells) {
		return 0, nil, false
	}
	for i := range xs {
		for j := max(0, i-high); j <= min(len(ys), i-low); j++ {
			before := get(forward, i, j)
			if before <= readingNone {
				continue
			}
			if !stays[i] {
				if after := get(backward, i+1, j); after > readingNone && before+after == optimum {
					if !a.nowhere(xs[i]) {
						return 0, nil, false
					}
				}
			}
			if j < len(ys) {
				pair := a.pairValue(xs[i], ys[j])
				if a.spent {
					return 0, nil, false
				}
				if after := get(backward, i+1, j+1); pair > readingNone && after > readingNone && before+pair+after == optimum {
					if !a.note(xs[i], ys[j]) || !a.below(xs[i], ys[j]) {
						return 0, nil, false
					}
					pair := [2]int{xs[i], ys[j]}
					if _, known := a.inside[pair]; !known && !r.same(pair[0], pair[1]) && len(r.live.children[pair[0]]) > 0 {
						if !a.charge(1) {
							return 0, nil, false
						}
						_, inside, ok := a.place(r.live.children[pair[0]], r.next.children[pair[1]], false, false)
						if !ok {
							return 0, nil, false
						}
						a.inside[pair] = inside
					}
				}
			}
		}
	}
	if !a.chargeProduct(12, cells) || !a.charge(len(xs)) || !a.charge(len(xs)+len(ys)) {
		return 0, nil, false
	}
	type choice struct {
		rank  readingRank
		first [2]int
		step  byte
	}
	best := make([][2]choice, cells)
	none := [2]int{len(r.live.blocks), len(r.next.blocks)}
	for i := len(xs); i >= 0; i-- {
		for j := min(len(ys), i-low); j >= max(0, i-high); j-- {
			at, here := cell(i, j), get(backward, i, j)
			before := get(forward, i, j)
			if here <= readingNone || before <= readingNone || before+here != optimum {
				continue
			}
			if i == len(xs) && j == len(ys) {
				best[at] = [2]choice{{first: none}, {first: none}}
				continue
			}
			paired := false
			own := readingRank{}
			if i < len(xs) && j < len(ys) {
				pair := a.pairValue(xs[i], ys[j])
				after := get(backward, i+1, j+1)
				paired = pair > readingNone && after > readingNone && pair+after == here
				if paired {
					own = a.pairRank(xs[i], ys[j])
					own.adjacent += a.forcedAdjacent(xs[i], ys[j])
				}
			}
			if a.spent {
				return 0, nil, false
			}
			for state := range 2 {
				held := choice{rank: readingRank{weight: readingNone}, first: none}
				take := func(candidate choice) {
					if candidate.rank.above(held.rank) || candidate.rank == held.rank &&
						(candidate.first[0] < held.first[0] || candidate.first[0] == held.first[0] && candidate.first[1] < held.first[1]) {
						held = candidate
					}
				}
				if paired {
					rank := own.plus(best[cell(i+1, j+1)][1].rank)
					if state == 1 && i > 0 && j > 0 && a.consecutive(xs[i-1], ys[j-1], xs[i], ys[j]) {
						rank.adjacent++
					}
					take(choice{rank: rank, first: [2]int{xs[i], ys[j]}, step: 'p'})
				}
				if i < len(xs) && !stays[i] && get(backward, i+1, j) == here {
					candidate := best[cell(i+1, j)][0]
					candidate.step = 'd'
					take(candidate)
				}
				if j < len(ys) && !nextStays[j] && get(backward, i, j+1) == here {
					candidate := best[cell(i, j+1)][0]
					candidate.step = 'i'
					take(candidate)
				}
				best[at][state] = held
			}
		}
	}
	chosen := make([][2]int, 0, len(xs))
	for i, j, state := 0, 0, 0; i < len(xs) || j < len(ys); {
		switch best[cell(i, j)][state].step {
		case 'p':
			chosen = append(chosen, [2]int{xs[i], ys[j]})
			i, j, state = i+1, j+1, 1
		case 'd':
			chosen = append(chosen, [2]int{xs[i], -1})
			i, state = i+1, 0
		case 'i':
			j, state = j+1, 0
		}
	}
	return optimum, chosen, true
}

func (a *readingAlign) pairRank(x, y int) readingRank {
	if !a.charge(1) {
		return readingRank{}
	}
	pair := [2]int{x, y}
	if rank, known := a.ranks[pair]; known {
		return rank
	}
	r, rank := a.r, readingRank{}
	if r.same(x, y) {
		live := r.live
		if !a.charge(live.end[x] - x + 1) {
			return rank
		}
		for offset := range live.end[x] - x {
			block := x + offset
			free := r.forced[block] < 0
			if free && r.carries(block, y+offset) {
				rank.carry++
			}
			if offset == 0 || live.sibling[block] == 0 {
				continue
			}
			if free || r.forced[live.children[live.parent[block]][live.sibling[block]-1]] < 0 {
				rank.adjacent++
			}
		}
	} else {
		if !a.charge(len(a.inside[pair]) + 1) {
			return rank
		}
		if r.carries(x, y) {
			rank.carry++
		}
		beforeX, beforeY := -1, -1
		for _, inside := range a.inside[pair] {
			u, v := inside[0], inside[1]
			if v >= 0 {
				rank = rank.plus(a.pairRank(u, v))
				if a.spent {
					return readingRank{}
				}
				rank.adjacent += a.forcedAdjacent(u, v)
				if a.consecutive(beforeX, beforeY, u, v) {
					rank.adjacent++
				}
			}
			beforeX, beforeY = u, v
		}
	}
	a.ranks[pair] = rank
	return rank
}

func (a *readingAlign) consecutive(x, y, u, v int) bool {
	live, next := a.r.live, a.r.next
	return x >= 0 && y >= 0 && live.parent[x] == live.parent[u] && next.parent[y] == next.parent[v] &&
		live.sibling[x]+1 == live.sibling[u] && next.sibling[y]+1 == next.sibling[v]
}

func (a *readingAlign) forcedAdjacent(x, y int) int {
	r := a.r
	xs, ys := r.live.siblingsOf(r.live.parent[x]), r.next.siblingsOf(r.next.parent[y])
	i, j := r.live.sibling[x], r.next.sibling[y]
	count := 0
	if i > 0 && j > 0 && r.forced[xs[i-1]] == ys[j-1] {
		count++
	}
	if i+1 < len(xs) && j+1 < len(ys) && r.forced[xs[i+1]] == ys[j+1] {
		count++
	}
	return count
}

func (a *readingAlign) ordered(xs, ys []int) bool {
	if !a.chargeProduct(3, len(xs)+len(ys)) {
		return false
	}
	r := a.r
	at := make(map[int]int, len(ys))
	for index, y := range ys {
		at[y] = index
	}
	inXs := make(map[int]bool, len(xs))
	for _, x := range xs {
		inXs[x] = true
	}
	for _, y := range ys {
		if i := r.forcedBy[y]; i >= 0 && !inXs[i] {
			return false
		}
	}
	lastY := -1
	for _, x := range xs {
		if y := r.forced[x]; y >= 0 {
			to, inside := at[y]
			if !inside || to <= lastY {
				return false
			}
			lastY = to
		}
	}
	return true
}

func (a *readingAlign) chargeProduct(factors ...int) bool {
	units, fits := readingProduct(a.left, factors...)
	if !fits {
		return a.charge(-1)
	}
	return a.charge(units)
}

func (a *readingAlign) charge(units int) bool {
	if a.spent || units < 0 || units > a.left {
		a.spent = true
		return false
	}
	a.left -= units
	return true
}
