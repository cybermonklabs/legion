package pmdoc

import "math/bits"

type readingSearch struct {
	readingMeter
	r                  *readings
	part               *readingPart
	order              *readingFree
	match, inverse     []int
	changed            []bool
	liveLeft, nextFree []int
	liveCount          int
	nextCount          int
	nextOf             map[int][]int
	pairable           int
	cross              readingCross
	set                readingSet
	candidates         []int
	fixed              []bool
	took               []int
	groups             [][]int
	groupOf            map[int]int
	partialMoves       []int
	keeping            readingKeeping
	pooled             []int
	pooledAs           []int
	pool               readingPool
	copies             [][]int
	copyClass          []int
	copyRoot           unionFind
	copyTarget         []int
	copyKept           []bool
	copyTouched        []int
	want               []int
	shortens           bool
	twin               []bool
	unchangedBound     int
	editsBound         int
	settled            bool
}

const readingUndecided = -2

func (r *readings) searchWith(part *readingPart, order *readingFree, candidates []int, left *int) (*readingSet, bool) {
	return r.searchFrom(part, order, candidates, nil, left)
}

func (r *readings) searchFrom(part *readingPart, order *readingFree, candidates, preset []int, left *int) (*readingSet, bool) {
	scope := r.scopeFor(part)
	s := r.searcher
	s.r, s.part, s.order, s.candidates = r, part, order, candidates
	s.readingMeter, s.pairable = readingMeter{left: *left, readingCounts: r.readingCounts}, 0
	defer func() { *left = s.left }()
	s.set = readingSet{unchanged: -1, edits: -1}
	s.groups, s.groupOf, s.nextOf = scope.groups, scope.groupOf, scope.nextOf
	if !s.chargeProduct(2, len(scope.live)) || !s.chargeProduct(2, len(scope.next)) ||
		!s.chargeProduct(3, len(part.live)) || !s.charge(len(part.next)) || !s.charge(len(candidates)) ||
		!s.chargeProduct(2, len(s.groups)) {
		return nil, false
	}
	s.partialMoves = readingBuffer(s.partialMoves, len(s.groups))
	for at := range s.partialMoves {
		s.partialMoves[at] = -1
	}
	r.restoreSearch(part)
	defer r.restoreSearch(part)
	s.set.agreed = make([]int, len(part.live))
	if order == nil {
		s.set.inEveryRun, s.set.chosen = make([]bool, len(part.live)), make([]int, len(part.live))
		s.set.fixed = make([]int, len(candidates))
	} else if !order.edits {
		if !s.charge(len(part.live)) {
			return nil, false
		}
		s.set.keptUnchanged = make([]bool, len(part.live))
	}
	for _, i := range part.live {
		s.match[i] = readingUndecided
		s.count(r.live.key[i], 1, false)
	}
	for _, j := range part.next {
		s.count(r.next.key[j], 1, true)
	}
	unchanged, edits := 0, 0
	if preset != nil {
		var ok bool
		if unchanged, edits, ok = s.presetPairs(preset); !ok {
			return nil, false
		}
	}
	s.shortens = order != nil && !r.searchesWhole() && !r.skipsShortcuts()
	if !s.readCopies() || !s.readPreference() || !s.readCross() || !s.readTwins() {
		return nil, false
	}
	s.settled = false
	s.unchangedBound, s.editsBound = s.mostUnchanged(unchanged), s.mostEdits(edits)
	s.visit(0, unchanged, edits, 0)
	if s.spent {
		return nil, false
	}
	set := s.set
	return &set, true
}

func (s *readingSearch) presetPairs(preset []int) (unchanged, edits int, ok bool) {
	live, next := s.r.live, s.r.next
	if !s.chargeProduct(2, len(s.part.live)) {
		return 0, 0, false
	}
	for at, i := range s.part.live {
		j := preset[at]
		if j == readingUndecided || s.match[i] != readingUndecided || live.idKey[i] {
			continue
		}
		if j < 0 {
			s.invalidate(i)
			s.match[i] = -1
			s.count(live.key[i], -1, false)
			continue
		}
		if s.inverse[j] >= 0 {
			continue
		}
		if !s.r.same(i, j) {
			if s.r.editable(i, j) {
				s.take(i, j, true)
				edits++
			}
			continue
		}
		size := live.end[i] - i
		if next.end[j]-j != size || !s.chargeProduct(2, size) {
			if s.spent {
				return 0, 0, false
			}
			continue
		}
		fits := true
		for offset := range size {
			held, to := s.match[i+offset], s.inverse[j+offset]
			fits = fits && (held == readingUndecided && to < 0 || held == j+offset)
		}
		if !fits {
			continue
		}
		for offset := range size {
			if s.match[i+offset] == readingUndecided {
				s.take(i+offset, j+offset, false)
				unchanged++
			}
		}
	}
	return unchanged, edits, true
}

func (s *readingSearch) moves(fixed []bool, partial bool) (int, bool) {
	groupPasses := 1
	if partial {
		groupPasses++
	}
	if !s.chargeProduct(groupPasses, len(s.groups)) {
		return 0, false
	}
	total := 0
	for at, group := range s.groups {
		if partial && s.partialMoves[at] != -1 {
			if s.partialMoves[at] < 0 {
				return 0, false
			}
			total += s.partialMoves[at]
			continue
		}
		logarithm := bits.Len(uint(len(group)))
		passes := 6 + logarithm
		if fixed != nil {
			passes += 5 + logarithm
		}
		if !s.chargeProduct(len(group), passes) {
			return 0, false
		}
		moves, _, valid := s.r.moves([][]int{group}, s.match, s.changed, s.order, fixed, partial, &s.keeping)
		if partial {
			s.partialMoves[at] = moves
			if !valid {
				s.partialMoves[at] = -2
			}
		}
		if !valid {
			return 0, false
		}
		total += moves
	}
	return total, true
}

func (s *readingSearch) count(key, delta int, next bool) {
	s.pairable -= min(s.liveLeft[key], s.nextFree[key])
	if next {
		s.nextFree[key] += delta
		s.nextCount += delta
	} else {
		s.liveLeft[key] += delta
		s.liveCount += delta
	}
	s.pairable += min(s.liveLeft[key], s.nextFree[key])
	if s.cross.on {
		s.crossRefresh(key)
	}
}

func (s *readingSearch) invalidate(i int) {
	if group, known := s.groupOf[s.r.live.parent[i]]; known {
		s.partialMoves[group] = -1
	}
	if group, known := s.groupOf[i]; known {
		s.partialMoves[group] = -1
	}
}

func (s *readingSearch) take(i, j int, changed bool) {
	live, next := s.r.live, s.r.next
	s.invalidate(i)
	s.settle(i, j)
	s.changed[i], s.inverse[j] = changed, i
	s.crossNext(j, -1)
	s.count(live.key[i], -1, false)
	s.count(next.key[j], -1, true)
}

func (s *readingSearch) drop(i, j int) {
	live, next := s.r.live, s.r.next
	s.invalidate(i)
	s.settle(i, readingUndecided)
	s.changed[i], s.inverse[j] = false, -1
	s.crossNext(j, 1)
	s.count(live.key[i], 1, false)
	s.count(next.key[j], 1, true)
}

func (s *readingSearch) visit(at, unchanged, edits, away int) {
	if s.stopped() {
		return
	}
	free := s.part.live
	from := at
	for at < len(free) && s.match[free[at]] != readingUndecided && at-from <= s.left {
		at++
	}
	if !s.charge(at - from) {
		return
	}
	if at == len(free) {
		s.leaf(unchanged, edits)
		return
	}
	if !s.charge(1) {
		return
	}
	if most := s.mostUnchanged(unchanged); most < s.set.unchanged || most == s.set.unchanged && s.set.found && away > s.set.moves {
		return
	}
	if s.mostUnchanged(unchanged) == s.set.unchanged && s.set.found && !s.r.searchesWhole() {
		moves, valid := s.moves(nil, true)
		if !valid || moves+s.cross.total > s.set.moves {
			return
		}
		if moves+s.cross.total == s.set.moves && s.ranksEdits() && s.mostEdits(edits) < s.set.edits {
			return
		}
	}
	live, next := s.r.live, s.r.next
	i := free[at]
	size := live.end[i] - i
	want := s.preferred(at)
	mirrored := s.shortens && s.twin[at] && s.match[free[at-1]] < 0
	if !s.charge(len(live.children[i])) {
		return
	}
	need, needed := readingUndecided, false
	for _, child := range live.children[i] {
		if v := s.match[child]; v >= 0 && s.changed[child] {
			if needed && need != next.parent[v] {
				return
			}
			need, needed = next.parent[v], true
		}
	}
	if needed && need < 0 {
		return
	}
	if !live.idKey[i] && !mirrored {
		candidates := s.nextOf[live.key[i]]
		if !s.chargeProduct(len(candidates)+1, size) {
			return
		}
		for k := -1; k < len(candidates); k++ {
			var j int
			if k < 0 {
				if want < 0 || !s.r.same(i, want) {
					continue
				}
				j = want
			} else if j = candidates[k]; j == want {
				continue
			}
			if needed && j != need || next.end[j]-j != size || s.inverse[j] >= 0 {
				continue
			}
			fits, taken := true, 0
			for offset := range size {
				held, to := s.match[i+offset], s.inverse[j+offset]
				switch {
				case held == readingUndecided && to < 0:
				case held == j+offset:
					taken++
				default:
					fits = false
				}
			}
			if !fits {
				continue
			}
			moved := 0
			if parent := live.parent[i]; s.r.scope[i] == s.part.id && (parent < 0 && next.parent[j] >= 0 || parent >= 0 && s.match[parent] != readingUndecided && next.parent[j] != s.match[parent]) {
				moved = 1
			}
			if !s.chargeProduct(s.cross.charge(8, 1), size) {
				return
			}
			mark := len(s.took)
			for offset := range size {
				if s.match[i+offset] == readingUndecided {
					s.take(i+offset, j+offset, false)
					s.took = append(s.took, offset)
				}
			}
			s.visit(at+1, unchanged+len(s.took)-mark, edits, away+moved)
			for _, offset := range s.took[mark:] {
				s.drop(i+offset, j+offset)
			}
			s.took = s.took[:mark]
			if s.stopped() {
				return
			}
		}
	}
	var siblings []int
	host := -2
	switch parent := live.parent[i]; {
	case mirrored, !s.ranksEdits() && len(live.children[i]) == 0:
	case parent < 0:
		siblings, host = next.roots, -1
	case s.match[parent] >= 0:
		siblings, host = next.children[s.match[parent]], s.match[parent]
	}
	if !s.charge(len(siblings)) {
		return
	}
	pooling := s.order != nil && s.order.edits && len(live.children[i]) == 0 && !s.r.searchesWhole()
	leftOutFirst := s.order != nil && (!s.order.edits || len(live.children[i]) == 0)
	switch {
	case want == -1:
		leftOutFirst = true
	case want >= 0 && !s.r.same(i, want):
		leftOutFirst = pooling && s.shortens && s.pools(i, want)
	}
	for phase := range 2 {
		if (phase == 0) != leftOutFirst {
			lo, hi := s.gapOf(i, host, unchanged, len(siblings))
			span := siblings[lo:hi]
			for k := -1; k < len(span); k++ {
				var j int
				if k < 0 {
					if want < 0 || s.r.same(i, want) || next.parent[want] != host || next.sibling[want] < lo || next.sibling[want] >= hi {
						continue
					}
					j = want
				} else if j = span[k]; j == want {
					continue
				}
				if needed && j != need || s.inverse[j] >= 0 || !s.r.editable(i, j) || !s.ranksEdits() && len(live.children[i]) == 0 {
					continue
				}
				if pooling && s.pools(i, j) {
					continue
				}
				if fits, ok := s.pinFits(i, j); !ok {
					return
				} else if !fits {
					continue
				}
				if ordered, ok := s.copyOrdered(at, j); !ok {
					return
				} else if !ordered {
					continue
				}
				if !s.charge(s.cross.charge(8, len(live.children[i]))) {
					return
				}
				s.take(i, j, true)
				s.visit(at+1, unchanged, edits+1, away)
				s.drop(i, j)
				if s.stopped() {
					return
				}
			}
			continue
		}
		if needed {
			continue
		}
		if !s.charge(s.cross.charge(8, len(live.children[i]))) {
			return
		}
		s.invalidate(i)
		s.settle(i, -1)
		s.count(live.key[i], -1, false)
		if pooling {
			s.pooled = append(s.pooled, i)
		}
		s.visit(at+1, unchanged, edits, away)
		if pooling {
			s.pooled = s.pooled[:len(s.pooled)-1]
			s.pooledAs[i] = readingUndecided
		}
		s.count(live.key[i], 1, false)
		s.invalidate(i)
		s.settle(i, readingUndecided)
		if s.stopped() {
			return
		}
	}
}

func (s *readingSearch) readPreference() bool {
	s.want = s.want[:0]
	if s.order == nil || s.order.prefer == nil {
		return true
	}
	live, next, free := s.r.live, s.r.next, s.part.live
	if !s.chargeProduct(4, len(free)) {
		return false
	}
	s.want = readingBuffer(s.want, len(free))
	probes := bits.Len(uint(len(free)))
	target := func(walk *readingWalk, block int) int {
		low, high := 0, len(free)
		for low < high {
			walk.visit()
			middle := int(uint(low+high) >> 1)
			if free[middle] < block {
				low = middle + 1
			} else {
				high = middle
			}
		}
		if low < len(free) && free[low] == block {
			return s.want[low]
		}
		return s.match[block]
	}
	for at, i := range free {
		j := s.order.prefer[at]
		if j >= 0 && !s.r.same(i, j) {
			parent := live.parent[i]
			parentsDiffer := parent < 0 && next.parent[j] >= 0
			if parent >= 0 {
				walk, ok := s.chargeWalk(probes)
				if !ok {
					return false
				}
				parentsDiffer = target(&walk, parent) != next.parent[j]
			}
			switch {
			case parentsDiffer:
				j = -1
			case !s.ranksEdits() && len(live.children[i]) == 0:
				j = -1
			case !s.ranksEdits():
				walk, ok := s.chargeWalk(probes+1, live.end[i]-i)
				if !ok {
					return false
				}
				kept := false
				for block := i + 1; block < live.end[i] && !kept; block++ {
					walk.visit()
					to := target(&walk, block)
					kept = to > j && to < next.end[j] && s.r.same(block, to)
				}
				if !kept {
					j = -1
				}
			}
		}
		s.want[at] = j
	}
	return true
}

func (s *readingSearch) preferred(at int) int {
	if len(s.want) == 0 {
		return readingUndecided
	}
	return s.want[at]
}

func (s *readingSearch) pinFits(i, j int) (fits, ok bool) {
	pinned := func(u, v int) bool {
		return s.order == nil || s.order.edits && s.order.liveRun[u] != s.order.nextRun[v]
	}
	if !pinned(i, j) {
		return true, true
	}
	live, next := s.r.live, s.r.next
	siblings := live.siblingsOf(live.parent[i])
	if !s.charge(len(siblings)) {
		return false, false
	}
	for _, u := range siblings {
		v := s.match[u]
		if u == i || v < 0 || !s.changed[u] || next.parent[v] != next.parent[j] || !pinned(u, v) {
			continue
		}
		if (live.sibling[u] < live.sibling[i]) != (next.sibling[v] < next.sibling[j]) {
			return false, true
		}
	}
	return true, true
}

func (s *readingSearch) gapOf(i, host, unchanged, count int) (lo, hi int) {
	set, live, next := &s.set, s.r.live, s.r.next
	if !s.shortens || !s.order.edits || live.text[i] < 0 || !set.found || set.moves > 0 || s.mostUnchanged(unchanged) > set.unchanged {
		return 0, count
	}
	lo, hi = 0, count
	siblings, at := live.siblingsOf(live.parent[i]), live.sibling[i]
	for _, step := range [2]int{-1, 1} {
		if at+step < 0 || at+step >= len(siblings) {
			continue
		}
		u := siblings[at+step]
		if v := s.match[u]; v >= 0 && !s.changed[u] && s.r.scope[u] == s.part.id && next.parent[v] == host {
			if step < 0 {
				lo = next.sibling[v] + 1
			} else {
				hi = next.sibling[v]
			}
		}
	}
	return lo, max(lo, hi)
}

func (s *readingSearch) ranksEdits() bool {
	return s.order == nil || s.order.edits
}

func (s *readingSearch) pools(i, j int) bool {
	return len(s.r.next.children[j]) == 0 && s.order.liveRun[i] == s.order.nextRun[j]
}

func (s *readingSearch) mostUnchanged(unchanged int) int {
	return unchanged + s.pairable
}

func (s *readingSearch) mostEdits(edits int) int {
	return edits + min(s.liveCount, s.nextCount) - s.pairable + len(s.pooled)
}

func (s *readingSearch) stopped() bool {
	return s.spent || s.settled
}

func (s *readingSearch) keepsBelowEachEdit() bool {
	live, next := s.r.live, s.r.next
	for _, i := range s.part.live {
		j := s.match[i]
		if j < 0 || !s.changed[i] || live.end[i] == i+1 {
			continue
		}
		if !s.charge(live.end[i] - i) {
			return false
		}
		kept := false
		for block := i + 1; block < live.end[i] && !kept; block++ {
			to := s.match[block]
			kept = to > j && to < next.end[j] && !s.changed[block]
		}
		if !kept {
			return false
		}
	}
	return true
}

func (s *readingSearch) leaf(unchanged, edits int) {
	set := &s.set
	if unchanged < set.unchanged {
		return
	}
	if !s.charge(len(s.part.live) + len(s.candidates)) {
		return
	}
	for _, i := range s.candidates {
		s.fixed[i] = false
	}
	if s.order != nil && !s.order.edits && !s.r.searchesWhole() && !s.keepsBelowEachEdit() {
		return
	}
	var fixed []bool
	if s.order == nil {
		fixed = s.fixed
	}
	moves, valid := s.moves(fixed, false)
	if !valid {
		return
	}
	if len(s.pooled) > 0 {
		pooled, ok := s.poolEdits()
		if !ok {
			return
		}
		edits += pooled
	}
	switch {
	case !set.found || unchanged > set.unchanged || moves < set.moves || moves == set.moves && s.ranksEdits() && edits > set.edits:
		set.found, set.count = true, 0
		set.unchanged, set.edits, set.moves = unchanged, edits, moves
	case moves > set.moves || s.ranksEdits() && edits < set.edits:
		return
	}
	if s.order != nil && !s.order.edits && !s.chargeProduct(2, len(s.part.live)) {
		return
	}
	s.fold()
}

func (s *readingSearch) fold() {
	r, set := s.r, &s.set
	first := set.count == 0
	set.count++
	for at, i := range s.part.live {
		j := s.match[i]
		if s.order != nil && s.order.edits && s.pooledAs[i] != readingUndecided {
			j = s.pooledAs[i]
		}
		if first {
			set.agreed[at] = j
		} else if set.agreed[at] != j {
			set.agreed[at] = readingDisagree
		}
		if s.order != nil && !s.order.edits {
			if first {
				set.keptUnchanged[at] = false
			}
			set.keptUnchanged[at] = set.keptUnchanged[at] || j >= 0 && r.same(i, j)
		}
	}
	if s.order != nil {
		s.foldTwins()
		if !s.order.edits {
			s.foldCopies()
		}
		s.settled = s.cannotChange()
		return
	}
	if !s.chargeProduct(4, len(s.part.live)) || !s.charge(len(s.candidates)) || !s.charge(len(s.groups)) {
		return
	}
	for at, i := range s.candidates {
		j := s.match[i]
		if j < 0 || !s.fixed[i] {
			j = readingDisagree
		}
		if first {
			set.fixed[at] = j
		} else if set.fixed[at] != j {
			set.fixed[at] = readingDisagree
		}
	}
	for at, i := range s.part.live {
		if first {
			set.inEveryRun[at] = s.changed[i]
		}
		set.inEveryRun[at] = set.inEveryRun[at] && set.agreed[at] >= 0
		s.fixed[i] = set.inEveryRun[at]
	}
	for _, group := range s.groups {
		if !s.charge(len(group)) {
			return
		}
		needed := false
		for _, i := range group {
			if s.changed[i] && s.fixed[i] {
				needed = true
				break
			}
		}
		if !needed {
			continue
		}
		if !s.chargeProduct(len(group), 12+2*bits.Len(uint(len(group)))) {
			return
		}
		for _, i := range group {
			s.fixed[i] = false
		}
		s.r.moves([][]int{group}, s.match, nil, nil, s.fixed, false, &s.keeping)
	}
	for at, i := range s.part.live {
		set.inEveryRun[at] = set.inEveryRun[at] && s.fixed[i]
	}
	carried, adjacent := r.tieScore(s.part.live, s.match)
	if !first && (carried < set.carried || carried == set.carried && adjacent < set.adjacent) {
		return
	}
	if !s.charge(len(s.part.live)) {
		return
	}
	if !first && carried == set.carried && adjacent == set.adjacent && !s.less(set.chosen) {
		return
	}
	set.carried, set.adjacent = carried, adjacent
	for at, i := range s.part.live {
		set.chosen[at] = s.match[i]
	}
}

func (s *readingSearch) cannotChange() bool {
	set := &s.set
	if !s.shortens || set.unchanged != s.unchangedBound || set.moves > 0 || s.order.edits && set.edits != s.editsBound {
		return false
	}
	walk, ok := s.chargeWalk(len(set.agreed))
	if !ok {
		return false
	}
	for at, j := range set.agreed {
		walk.visit()
		if j != readingDisagree || !s.order.edits && !set.keptUnchanged[at] {
			return false
		}
	}
	return true
}

func (s *readingSearch) less(chosen []int) bool {
	rank := func(j int) int {
		if j < 0 {
			return len(s.r.next.blocks)
		}
		return j
	}
	for at, i := range s.part.live {
		if a, b := rank(s.match[i]), rank(chosen[at]); a != b {
			return a < b
		}
	}
	return false
}
