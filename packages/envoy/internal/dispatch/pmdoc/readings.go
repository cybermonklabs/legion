package pmdoc

import (
	"math/bits"
	"slices"
)

func (a *aligner) align(live, next *Node, probe ...readingProbe) *readings {
	r := a.decideReadings(live, next, probe...)
	r.apply()
	return r
}

type readingProbe struct {
	exhaustive   bool
	unrestricted bool
	preset       func(pairs int)
	capped       func(contents int)
	part         func(r *readings, part *readingPart, strict *readingSet, degraded bool, share, spent int)
	phase        func(r *readings, part *readingPart, phase string, complete bool, share, spent int)
	preparation  func(complete bool, share, spent int)
	loose        func(r *readings, part *readingPart, strict, loose *readingSet)
}

func (a *aligner) decideReadings(live, next *Node, probe ...readingProbe) *readings {
	r := a.newReadings(live, next, probe...)
	r.force()
	r.decide()
	return r
}

type readingTree struct {
	root     *Node
	blocks   []*Node
	parent   []int
	sibling  []int
	children [][]int
	roots    []int
	end      []int
	key      []int
	class    []int
	kind     []int
	text     []int
	idKey    []bool
	claimed  []bool
}

const textblockKind = "\x00textblock"

type readingNames struct {
	keys  map[blockKey]int
	kinds map[string]int
	texts map[string]int
}

func number[K comparable](numbers map[K]int, name K) int {
	value, known := numbers[name]
	if !known {
		value = len(numbers)
		numbers[name] = value
	}
	return value
}

func (a *aligner) readReadingTree(root *Node, live bool, names readingNames) *readingTree {
	t := &readingTree{root: root}
	var read func(node *Node, parent int)
	read = func(node *Node, parent int) {
		for at, child := range blockChildren(node) {
			block := len(t.blocks)
			key := a.writtenKey(child)
			kind, text := child.Type, -1
			if isTextblock(kind) {
				kind, text = textblockKind, number(names.texts, TextContent(child))
			}
			t.blocks = append(t.blocks, child)
			t.parent = append(t.parent, parent)
			t.sibling = append(t.sibling, at)
			t.children = append(t.children, nil)
			t.key = append(t.key, number(names.keys, key))
			t.class = append(t.class, a.classes[child])
			t.kind = append(t.kind, number(names.kinds, kind))
			t.text = append(t.text, text)
			t.idKey = append(t.idKey, key.id != "")
			claimed := a.named[child] != ""
			if live {
				claimed = IsTypedBlock(child.Type) && a.namers[child.ID()] > 0
			}
			t.claimed = append(t.claimed, claimed)
			t.end = append(t.end, 0)
			if parent < 0 {
				t.roots = append(t.roots, block)
			} else {
				t.children[parent] = append(t.children[parent], block)
			}
			read(child, block)
			t.end[block] = len(t.blocks)
		}
	}
	read(root, -1)
	return t
}

func (r *readings) editable(i, j int) bool {
	live, next := r.live, r.next
	if live.kind[i] != next.kind[j] || live.key[i] == next.key[j] || live.claimed[i] || next.claimed[j] {
		return false
	}
	return live.blocks[i].Type == next.blocks[j].Type || live.text[i] == next.text[j]
}

func (r *readings) same(i, j int) bool {
	return r.live.key[i] == r.next.key[j] && !r.live.idKey[i]
}

func (t *readingTree) siblingsOf(parent int) []int {
	if parent < 0 {
		return t.roots
	}
	return t.children[parent]
}

type readings struct {
	a                      *aligner
	live, next             *readingTree
	keys, kinds            int
	forced, forcedBy       []int
	chosen                 []int
	standing               []bool
	undecided              []bool
	withheld               []bool
	scope, nextScope       []int
	liveOf, nextOf         [][]int
	probe                  readingProbe
	scopes                 map[int]*readingScope
	searcher               *readingSearch
	liveRun, nextRun       []int
	liveAnchor, nextAnchor []bool
	anchors                [][2]int
	linkIndex              readingLinkIndex
}

func (a *aligner) newReadings(live, next *Node, probe ...readingProbe) *readings {
	names := readingNames{keys: map[blockKey]int{}, kinds: map[string]int{}, texts: map[string]int{}}
	r := &readings{a: a, searcher: &readingSearch{}}
	if len(probe) > 0 {
		r.probe = probe[0]
	}
	r.live, r.next = a.readReadingTree(live, true, names), a.readReadingTree(next, false, names)
	r.keys, r.kinds = len(names.keys), len(names.kinds)
	r.forced, r.forcedBy = make([]int, len(r.live.blocks)), make([]int, len(r.next.blocks))
	r.chosen = make([]int, len(r.live.blocks))
	for at := range r.forced {
		r.forced[at], r.chosen[at] = -1, -1
	}
	for at := range r.forcedBy {
		r.forcedBy[at] = -1
	}
	r.standing, r.undecided, r.withheld = make([]bool, len(r.live.blocks)), make([]bool, len(r.live.blocks)), make([]bool, len(r.live.blocks))
	return r
}

func (r *readings) force() {
	live, next := r.live, r.next
	r.liveOf, r.nextOf = make([][]int, r.keys), make([][]int, r.keys)
	liveOf, nextOf := r.liveOf, r.nextOf
	for block, key := range live.key {
		liveOf[key] = append(liveOf[key], block)
	}
	for block, key := range next.key {
		nextOf[key] = append(nextOf[key], block)
	}
	freeLive, freeNext := make([]int, r.keys), make([]int, r.keys)
	var queue []int
	for key := range r.keys {
		freeLive[key], freeNext[key] = len(liveOf[key]), len(nextOf[key])
	}
	keep := func(i, j int) {
		size := live.end[i] - i
		if live.idKey[i] && r.a.written[live.blocks[i]] != r.a.written[next.blocks[j]] {
			size = 1
		} else if next.end[j]-j != size {
			return
		}
		for offset := range size {
			if at, to := r.forced[i+offset], r.forcedBy[j+offset]; (at >= 0 || to >= 0) && at != j+offset {
				return
			}
		}
		for offset := range size {
			if r.forced[i+offset] >= 0 {
				continue
			}
			r.forced[i+offset], r.forcedBy[j+offset] = j+offset, i+offset
			own := live.key[i+offset]
			freeLive[own]--
			freeNext[next.key[j+offset]]--
			if freeLive[own] == 1 && freeNext[own] == 1 {
				queue = append(queue, own)
			}
			if other := next.key[j+offset]; other != own && freeLive[other] == 1 && freeNext[other] == 1 {
				queue = append(queue, other)
			}
		}
	}
	for key := range r.keys {
		if freeLive[key] == 1 && freeNext[key] == 1 {
			queue = append(queue, key)
		}
	}
	free := func(blocks []int, taken []int) int {
		for _, block := range blocks {
			if taken[block] < 0 {
				return block
			}
		}
		return -1
	}
	for len(queue) > 0 {
		key := queue[0]
		queue = queue[1:]
		if freeLive[key] == 1 && freeNext[key] == 1 {
			keep(free(liveOf[key], r.forced), free(nextOf[key], r.forcedBy))
		}
	}
}

type readingScope struct {
	live, next, candidates []int
	groups, nextGroups     [][]int
	nextOf                 map[int][]int
	groupOf                map[int]int
}

func (r *readings) scopeFor(part *readingPart) *readingScope {
	return r.scopes[part.id]
}

func (r *readings) prepareScopes() bool {
	if r.scopes != nil {
		return true
	}
	left := r.a.budget
	for _, term := range [][2]int{{32, len(r.live.blocks)}, {25, len(r.next.blocks)}, {8, r.keys}, {1, r.kinds}} {
		units, fits := readingProduct(left, term[0], term[1])
		if !fits {
			return r.a.spend(-1)
		}
		left -= units
	}
	if !r.a.spend(r.a.budget - left) {
		return false
	}
	r.scopes = map[int]*readingScope{}
	s := r.searcher
	s.match, s.inverse = slices.Clone(r.forced), slices.Clone(r.forcedBy)
	s.changed, s.fixed = make([]bool, len(r.live.blocks)), make([]bool, len(r.live.blocks))
	s.pooledAs = make([]int, len(r.live.blocks))
	for at := range s.pooledAs {
		s.pooledAs[at] = readingUndecided
	}
	s.liveLeft, s.nextFree = make([]int, r.keys), make([]int, r.keys)
	s.cross.open, s.cross.kept, s.cross.bound = make([]int, r.keys), make([]int, r.keys), make([]int, r.keys)
	r.linkIndex.at, r.linkIndex.byKey, r.linkIndex.byKind = make([]int, len(r.next.blocks)), make([][]int, r.keys), make([][]int, r.kinds)
	r.linkIndex.stamp, r.linkIndex.balance = make([]int, r.keys), make([]int, r.keys)
	for y := range r.linkIndex.at {
		r.linkIndex.at[y] = -1
	}
	r.liveRun, r.nextRun = make([]int, len(r.live.blocks)), make([]int, len(r.next.blocks))
	r.liveAnchor, r.nextAnchor = make([]bool, len(r.live.blocks)), make([]bool, len(r.next.blocks))
	liveGroups, nextGroups := map[[2]int]int{}, map[[2]int]int{}
	scopeOf := func(id int) *readingScope {
		scope := r.scopes[id]
		if scope == nil {
			scope = &readingScope{nextOf: map[int][]int{}, groupOf: map[int]int{}}
			r.scopes[id] = scope
		}
		return scope
	}
	for i, id := range r.scope {
		if id < 0 {
			continue
		}
		scope := scopeOf(id)
		scope.live = append(scope.live, i)
		parent := [2]int{id, r.live.parent[i]}
		group, known := liveGroups[parent]
		if !known {
			group = len(scope.groups)
			liveGroups[parent] = group
			scope.groups = append(scope.groups, nil)
			scope.groupOf[r.live.parent[i]] = group
		}
		scope.groups[group] = append(scope.groups[group], i)
		key := r.live.key[i]
		if len(r.liveOf[key]) == 1 && len(r.nextOf[key]) == 1 {
			scope.candidates = append(scope.candidates, i)
		}
	}
	for j, id := range r.nextScope {
		if id < 0 {
			continue
		}
		scope := scopeOf(id)
		scope.next = append(scope.next, j)
		parent := [2]int{id, r.next.parent[j]}
		group, known := nextGroups[parent]
		if !known {
			group = len(scope.nextGroups)
			nextGroups[parent] = group
			scope.nextGroups = append(scope.nextGroups, nil)
		}
		scope.nextGroups[group] = append(scope.nextGroups[group], j)
		key := r.next.key[j]
		scope.nextOf[key] = append(scope.nextOf[key], j)
	}
	return true
}

func (r *readings) restoreSearch(part *readingPart) {
	scope := r.scopeFor(part)
	s := r.searcher
	for _, i := range scope.live {
		s.match[i], s.changed[i], s.fixed[i], s.pooledAs[i] = r.forced[i], false, false, readingUndecided
		s.liveLeft[r.live.key[i]] = 0
	}
	for _, j := range scope.next {
		s.inverse[j] = r.forcedBy[j]
		s.nextFree[r.next.key[j]] = 0
	}
	s.took, s.pooled = s.took[:0], s.pooled[:0]
	s.pairable, s.liveCount, s.nextCount = 0, 0, 0
	s.cross.on = false
}

func (r *readings) decide() {
	for i, j := range r.forced {
		if j >= 0 {
			r.chosen[i], r.standing[i] = j, true
		}
	}
	parts := r.parts()
	preparationShare := r.a.budget
	prepared := len(parts) == 0 || r.prepareScopes()
	if r.probe.preparation != nil {
		r.probe.preparation(prepared, preparationShare, preparationShare-r.a.budget)
	}
	slices.SortStableFunc(parts, func(x, y *readingPart) int { return len(x.live) + len(x.next) - len(y.live) - len(y.next) })
	for at, part := range parts {
		share := r.a.budget / (len(parts) - at)
		left := share
		var strict *readingSet
		ok := false
		if prepared {
			r.certifyNoEdits(part, &left)
			strict, ok = r.strictOf(part, &left)
		}
		if r.probe.phase != nil {
			r.probe.phase(r, part, "strict", ok, share, share-left)
		}
		degraded := false
		if ok {
			degraded = r.decideFree(part, strict, &left)
		} else {
			strict = nil
			for _, i := range part.live {
				r.undecided[i] = true
			}
		}
		if r.probe.part != nil {
			r.probe.part(r, part, strict, degraded, share, share-left)
		}
		r.a.spend(share - left)
	}
}

func (r *readings) strictOf(part *readingPart, left *int) (*readingSet, bool) {
	if strict, ok := r.sorted(part, left); ok {
		return strict, true
	}
	if r.cut(part, left) {
		if len(part.live) == 0 {
			return &readingSet{found: true}, true
		}
		if strict, ok := r.sorted(part, left); ok {
			return strict, true
		}
	}
	if strict, ok := r.suffixStrict(part, left); ok {
		return strict, true
	}
	if strict, ok := r.moved(part, left); ok {
		return strict, true
	}
	strict, ok := r.searchWith(part, nil, r.scopeFor(part).candidates, left)
	return strict, ok && strict.found
}

func (r *readings) certifyNoEdits(part *readingPart, left *int) {
	units, fits := readingProduct(*left, 3, len(part.live)+len(part.next))
	if !fits {
		return
	}
	*left -= units
	type content struct {
		key   int
		mixed bool
	}
	read := func(tree *readingTree, blocks []int) map[int]content {
		kinds := make(map[int]content, len(blocks))
		for _, block := range blocks {
			if tree.claimed[block] {
				continue
			}
			kind, key := tree.kind[block], tree.key[block]
			held, known := kinds[kind]
			if !known {
				held.key = key
			} else if held.key != key {
				held.mixed = true
			}
			kinds[kind] = held
		}
		return kinds
	}
	live, next := read(r.live, part.live), read(r.next, part.next)
	for kind, held := range live {
		if other, shared := next[kind]; shared && (held.mixed || other.mixed || held.key != other.key) {
			return
		}
	}
	part.editFree = true
}

func (r *readings) noEdits(part *readingPart) bool { return part.editFree }

func (r *readings) agreeOn(part *readingPart, strict, loose, edited *readingSet) {
	for at, i := range part.live {
		j := strict.chosen[at]
		switch {
		case j < 0 || r.same(i, j):
			if loose != nil {
				r.standing[i] = strict.agreed[at] == j && loose.agreed[at] == j
			}
		case loose != nil:
			r.standing[i] = r.standing[i] && !loose.keptUnchanged[at]
		case edited != nil:
			r.standing[i] = strict.agreed[at] == j && edited.agreed[at] == j && strict.inEveryRun[at]
		}
	}
}

func (r *readings) adjacent(match []int, i, j int) bool {
	live, next := r.live, r.next
	at, to := live.sibling[i], next.sibling[j]
	if at == 0 || to == 0 {
		return false
	}
	return match[live.siblingsOf(live.parent[i])[at-1]] == next.siblingsOf(next.parent[j])[to-1]
}

type readingSet struct {
	found                   bool
	count                   int
	unchanged, edits, moves int
	agreed                  []int
	inEveryRun              []bool
	keptUnchanged           []bool
	fixed                   []int
	chosen                  []int
	carried, adjacent       int
}

const readingDisagree = -3

func (r *readings) decideFree(part *readingPart, strict *readingSet, left *int) bool {
	for at, i := range part.live {
		r.chosen[i], r.standing[i] = strict.chosen[at], false
	}
	if r.noEdits(part) {
		r.agreeOn(part, strict, strict, strict)
		return false
	}
	setupShare := *left
	setupDone := func(complete bool) {
		if r.probe.phase != nil {
			r.probe.phase(r, part, "free-setup", complete, setupShare, setupShare-*left)
		}
	}
	if !r.searcher.spendWithin(left, len(part.live)) {
		setupDone(false)
		r.withhold(part, strict)
		return true
	}
	needEdited, needLoose := false, false
	for at, i := range part.live {
		j := strict.chosen[at]
		switch {
		case j < 0 || strict.agreed[at] != j:
		case r.same(i, j):
			needLoose = true
		case strict.inEveryRun[at]:
			needEdited, needLoose = true, true
		}
	}
	if !needEdited && !needLoose {
		setupDone(true)
		return false
	}
	scope := r.scopeFor(part)
	s := r.searcher
	if !s.spendProduct(3, len(scope.candidates)) || !s.spend(len(scope.live)+len(scope.next)) {
		setupDone(false)
		r.withhold(part, strict)
		return true
	}
	r.anchors = r.anchors[:0]
	for at, i := range scope.candidates {
		if j := strict.fixed[at]; j >= 0 {
			r.anchors = append(r.anchors, [2]int{i, j})
		}
	}
	liveRun, nextRun := r.runsFor(part, r.anchors)
	setupDone(true)
	if needEdited {
		phaseShare := *left
		edited, ok := r.searchWith(part, &readingFree{liveRun: liveRun, nextRun: nextRun, edits: true, prefer: strict.chosen}, nil, left)
		if r.probe.phase != nil {
			r.probe.phase(r, part, "edited", ok && edited.found, phaseShare, phaseShare-*left)
		}
		if !ok || !edited.found {
			r.withhold(part, strict)
			return true
		}
		r.agreeOn(part, strict, nil, edited)
	}
	if needLoose {
		phaseShare := *left
		loose, ok := r.searchWith(part, &readingFree{liveRun: liveRun, nextRun: nextRun, prefer: strict.chosen}, nil, left)
		if r.probe.phase != nil {
			r.probe.phase(r, part, "loose", ok && loose.found, phaseShare, phaseShare-*left)
		}
		if !ok || !loose.found {
			r.withhold(part, strict)
			return true
		}
		if r.probe.loose != nil {
			r.probe.loose(r, part, strict, loose)
		}
		r.agreeOn(part, strict, loose, nil)
	}
	return false
}

func (r *readings) withhold(part *readingPart, strict *readingSet) {
	for at, i := range part.live {
		j := strict.chosen[at]
		switch {
		case j < 0 || strict.agreed[at] != j:
		case r.same(i, j):
			r.withheld[i] = true
		case strict.inEveryRun[at]:
			r.withheld[i] = true
		}
		if r.withheld[i] {
			r.standing[i] = false
		}
	}
}

type readingFree struct {
	liveRun, nextRun []int
	edits            bool
	prefer           []int
}

func (r *readings) runsFor(part *readingPart, anchors [][2]int) (liveRun, nextRun []int) {
	scope := r.scopeFor(part)
	for _, pair := range anchors {
		r.liveAnchor[pair[0]], r.nextAnchor[pair[1]] = true, true
	}
	runs := func(groups [][]int, anchor []bool, run []int) {
		for _, siblings := range groups {
			before := 0
			for _, block := range siblings {
				run[block] = before
				if anchor[block] {
					before++
				}
			}
		}
	}
	runs(scope.groups, r.liveAnchor, r.liveRun)
	runs(scope.nextGroups, r.nextAnchor, r.nextRun)
	for _, pair := range anchors {
		r.liveAnchor[pair[0]], r.nextAnchor[pair[1]] = false, false
	}
	return r.liveRun, r.nextRun
}

type readingSearch struct {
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
	left               *int
	spent              bool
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
	copyRoot           []int
	copyTarget         []int
	copyKept           []bool
	copyTouched        []int
	want               []int
}

const readingUndecided = -2

func (r *readings) searchWith(part *readingPart, order *readingFree, candidates []int, left *int) (*readingSet, bool) {
	return r.searchFrom(part, order, candidates, nil, left)
}

func (r *readings) searchFrom(part *readingPart, order *readingFree, candidates, preset []int, left *int) (*readingSet, bool) {
	scope := r.scopeFor(part)
	s := r.searcher
	s.r, s.part, s.order, s.left, s.candidates = r, part, order, left, candidates
	s.spent, s.pairable = false, 0
	s.set = readingSet{unchanged: -1, edits: -1}
	s.groups, s.groupOf, s.nextOf = scope.groups, scope.groupOf, scope.nextOf
	if !s.spendProduct(2, len(scope.live)) || !s.spendProduct(2, len(scope.next)) ||
		!s.spendProduct(3, len(part.live)) || !s.spend(len(part.next)) || !s.spend(len(candidates)) ||
		!s.spendProduct(2, len(s.groups)) {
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
		if !s.spend(len(part.live)) {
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
	if !s.readCopies() || !s.readPreference() || !s.readCross() {
		return nil, false
	}
	s.visit(0, unchanged, edits, 0)
	if s.spent {
		return nil, false
	}
	set := s.set
	return &set, true
}

func (s *readingSearch) presetPairs(preset []int) (unchanged, edits int, ok bool) {
	live, next := s.r.live, s.r.next
	if !s.spendProduct(2, len(s.part.live)) {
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
		if next.end[j]-j != size || !s.spendProduct(2, size) {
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

func (s *readingSearch) spendWithin(left *int, units int) bool {
	s.left, s.spent = left, false
	return s.spend(units)
}

func (s *readingSearch) spend(units int) bool {
	if s.spent || units < 0 || units > *s.left {
		s.spent = true
		return false
	}
	*s.left -= units
	return true
}

func readingProduct(limit int, factors ...int) (int, bool) {
	if limit < 0 {
		return 0, false
	}
	for _, factor := range factors {
		if factor < 0 {
			return 0, false
		}
	}
	for _, factor := range factors {
		if factor == 0 {
			return 0, true
		}
	}
	units := 1
	for _, factor := range factors {
		if units > limit/factor {
			return 0, false
		}
		units *= factor
	}
	return units, units <= limit
}

func (s *readingSearch) spendProduct(factors ...int) bool {
	units, fits := readingProduct(*s.left, factors...)
	if !fits {
		return s.spend(-1)
	}
	return s.spend(units)
}

func (s *readingSearch) moves(fixed []bool, partial bool) (int, bool) {
	groupPasses := 1
	if partial {
		groupPasses++
	}
	if !s.spendProduct(groupPasses, len(s.groups)) {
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
		if !s.spendProduct(len(group), passes) {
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
	if s.spent {
		return
	}
	free := s.part.live
	from := at
	for at < len(free) && s.match[free[at]] != readingUndecided {
		at++
	}
	if !s.spend(at - from) {
		return
	}
	if at == len(free) {
		s.leaf(unchanged, edits)
		return
	}
	if !s.spend(1) {
		return
	}
	if unchanged+s.pairable < s.set.unchanged || unchanged+s.pairable == s.set.unchanged && s.set.found && away > s.set.moves {
		return
	}
	if unchanged+s.pairable == s.set.unchanged && s.set.found && !s.r.probe.exhaustive {
		moves, valid := s.moves(nil, true)
		if !valid || moves+s.cross.total > s.set.moves {
			return
		}
		if moves+s.cross.total == s.set.moves && s.ranksEdits() && edits+min(s.liveCount, s.nextCount)-s.pairable+len(s.pooled) < s.set.edits {
			return
		}
	}
	live, next := s.r.live, s.r.next
	i := free[at]
	size := live.end[i] - i
	want := s.preferred(at)
	if !s.spend(len(live.children[i])) {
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
	if !live.idKey[i] {
		candidates := s.nextOf[live.key[i]]
		if !s.spendProduct(len(candidates)+1, size) {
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
			if !s.spendProduct(s.cross.charge(8, 1), size) {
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
			if s.spent {
				return
			}
		}
	}
	var siblings []int
	host := -2
	switch parent := live.parent[i]; {
	case !s.ranksEdits() && len(live.children[i]) == 0:
	case parent < 0:
		siblings, host = next.roots, -1
	case s.match[parent] >= 0:
		siblings, host = next.children[s.match[parent]], s.match[parent]
	}
	if !s.spend(len(siblings)) {
		return
	}
	pooling := s.order != nil && s.order.edits && len(live.children[i]) == 0 && !s.r.probe.exhaustive
	leftOutFirst := s.order != nil && (!s.order.edits || len(live.children[i]) == 0)
	switch {
	case want == -1:
		leftOutFirst = true
	case want >= 0 && !s.r.same(i, want):
		leftOutFirst = false
	}
	for phase := range 2 {
		if (phase == 0) != leftOutFirst {
			for k := -1; k < len(siblings); k++ {
				var j int
				if k < 0 {
					if want < 0 || s.r.same(i, want) || next.parent[want] != host {
						continue
					}
					j = want
				} else if j = siblings[k]; j == want {
					continue
				}
				if needed && j != need || s.inverse[j] >= 0 || !s.r.editable(i, j) || !s.ranksEdits() && len(live.children[i]) == 0 {
					continue
				}
				if pooling && len(next.children[j]) == 0 && s.order.liveRun[i] == s.order.nextRun[j] {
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
				if !s.spend(s.cross.charge(8, len(live.children[i]))) {
					return
				}
				s.take(i, j, true)
				s.visit(at+1, unchanged, edits+1, away)
				s.drop(i, j)
				if s.spent {
					return
				}
			}
			continue
		}
		if needed {
			continue
		}
		if !s.spend(s.cross.charge(8, len(live.children[i]))) {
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
		}
		s.count(live.key[i], 1, false)
		s.invalidate(i)
		s.settle(i, readingUndecided)
		if s.spent {
			return
		}
	}
}

type readingCross struct {
	on         bool
	place      map[[2]int]int
	live, next []int
	open, kept []int
	bound      []int
	total      int
}

func (c *readingCross) charge(units, children int) int {
	if !c.on {
		return units
	}
	return 2*units + 8*children
}

func (s *readingSearch) readCross() bool {
	c := &s.cross
	c.on, c.total = false, 0
	if s.r.probe.exhaustive {
		return true
	}
	live, next := s.r.live, s.r.next
	if !s.spendProduct(8, len(s.part.live)+len(s.part.next)+len(c.place)) {
		return false
	}
	if c.place == nil {
		c.place = map[[2]int]int{}
	}
	clear(c.place)
	for _, j := range s.part.next {
		place := [2]int{next.key[j], next.parent[j]}
		if _, known := c.place[place]; !known {
			c.place[place] = len(c.place)
		}
		c.open[next.key[j]], c.kept[next.key[j]], c.bound[next.key[j]] = 0, 0, 0
	}
	c.live, c.next = readingBuffer(c.live, len(c.place)), readingBuffer(c.next, len(c.place))
	clear(c.live)
	clear(c.next)
	for _, i := range s.part.live {
		c.open[live.key[i]], c.kept[live.key[i]], c.bound[live.key[i]] = 0, 0, 0
	}
	c.on = true
	for _, j := range s.part.next {
		if s.inverse[j] < 0 {
			s.crossNext(j, 1)
		}
	}
	for _, i := range s.part.live {
		if s.match[i] == readingUndecided {
			s.crossLive(i, 1)
		}
	}
	for _, i := range s.part.live {
		s.crossRefresh(live.key[i])
	}
	return true
}

func (s *readingSearch) settle(i, to int) {
	children := s.r.live.children[i]
	if s.cross.on {
		for _, child := range children {
			if s.match[child] == readingUndecided {
				s.crossLive(child, -1)
			}
		}
		if s.match[i] == readingUndecided {
			s.crossLive(i, -1)
		}
	}
	s.match[i] = to
	if s.cross.on {
		if to == readingUndecided {
			s.crossLive(i, 1)
		}
		for _, child := range children {
			if s.match[child] == readingUndecided {
				s.crossLive(child, 1)
			}
		}
	}
}

func (s *readingSearch) crossLive(i, delta int) {
	c, live := &s.cross, s.r.live
	key, want := live.key[i], -1
	if parent := live.parent[i]; parent >= 0 {
		switch to := s.match[parent]; {
		case to == readingUndecided:
			c.open[key] += delta
			s.crossRefresh(key)
			return
		case to < 0:
			return
		default:
			want = to
		}
	}
	if place, known := c.place[[2]int{key, want}]; known {
		c.kept[key] -= min(c.live[place], c.next[place])
		c.live[place] += delta
		c.kept[key] += min(c.live[place], c.next[place])
		s.crossRefresh(key)
	}
}

func (s *readingSearch) crossNext(j, delta int) {
	c, next := &s.cross, s.r.next
	if !c.on {
		return
	}
	key := next.key[j]
	if place, known := c.place[[2]int{key, next.parent[j]}]; known {
		c.kept[key] -= min(c.live[place], c.next[place])
		c.next[place] += delta
		c.kept[key] += min(c.live[place], c.next[place])
		s.crossRefresh(key)
	}
}

func (s *readingSearch) crossRefresh(key int) {
	c := &s.cross
	bound := max(0, min(s.liveLeft[key], s.nextFree[key])-c.kept[key]-c.open[key])
	c.total += bound - c.bound[key]
	c.bound[key] = bound
}

func (s *readingSearch) readPreference() bool {
	s.want = s.want[:0]
	if s.order == nil || s.order.prefer == nil {
		return true
	}
	live, next, free := s.r.live, s.r.next, s.part.live
	if !s.spendProduct(4, len(free)) {
		return false
	}
	s.want = readingBuffer(s.want, len(free))
	target := func(block int) int {
		if at, found := slices.BinarySearch(free, block); found {
			return s.want[at]
		}
		return s.match[block]
	}
	for at, i := range free {
		j := s.order.prefer[at]
		if j >= 0 && !s.r.same(i, j) {
			parent := live.parent[i]
			switch {
			case parent < 0 && next.parent[j] >= 0, parent >= 0 && target(parent) != next.parent[j]:
				j = -1
			case !s.ranksEdits() && len(live.children[i]) == 0:
				j = -1
			case !s.ranksEdits():
				if !s.spendProduct(bits.Len(uint(len(free)))+1, live.end[i]-i) {
					return false
				}
				kept := false
				for block := i + 1; block < live.end[i] && !kept; block++ {
					to := target(block)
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
	if !s.spend(len(siblings)) {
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

func (s *readingSearch) ranksEdits() bool {
	return s.order == nil || s.order.edits
}

type readingPool struct {
	edges              [][]int
	columns            []int
	columnOf           map[int]int
	rowMatch, colMatch []int
	rowSaved, colSaved []int
	seen               []int
	stamp              int
}

func (s *readingSearch) poolEdits() (int, bool) {
	r, p := s.r, &s.pool
	live, next := r.live, r.next
	if p.columnOf == nil {
		p.columnOf = map[int]int{}
	}
	defer func() {
		for _, column := range p.columns {
			delete(p.columnOf, column)
		}
	}()
	p.columns = p.columns[:0]
	for len(p.edges) < len(s.pooled) {
		p.edges = append(p.edges, nil)
	}
	edges := 0
	for row, i := range s.pooled {
		p.edges[row] = p.edges[row][:0]
		var siblings []int
		switch parent := live.parent[i]; {
		case parent < 0:
			siblings = next.roots
		case s.match[parent] >= 0:
			siblings = next.children[s.match[parent]]
		}
		if !s.spend(len(siblings)) {
			return 0, false
		}
		for _, j := range siblings {
			if s.inverse[j] >= 0 || len(next.children[j]) > 0 || s.order.nextRun[j] != s.order.liveRun[i] || !r.editable(i, j) {
				continue
			}
			column, known := p.columnOf[j]
			if !known {
				column = len(p.columns)
				p.columnOf[j] = column
				p.columns = append(p.columns, j)
			}
			p.edges[row] = append(p.edges[row], column)
			edges++
		}
	}
	rows := len(s.pooled)
	if !s.spendProduct(rows+1, rows+len(p.columns)+edges+1, rows+1) {
		return 0, false
	}
	p.rowMatch, p.colMatch = readingBuffer(p.rowMatch, rows), readingBuffer(p.colMatch, len(p.columns))
	for at := range p.rowMatch {
		p.rowMatch[at] = -1
	}
	for at := range p.colMatch {
		p.colMatch[at] = -1
	}
	p.seen = readingBuffer(p.seen, len(p.columns))
	clear(p.seen)
	p.stamp = 0
	size := 0
	for row := range rows {
		p.stamp++
		if p.augment(row, -1, -1) {
			size++
		}
	}
	p.rowSaved, p.colSaved = readingBuffer(p.rowSaved, len(p.rowMatch)), readingBuffer(p.colSaved, len(p.colMatch))
	copy(p.rowSaved, p.rowMatch)
	copy(p.colSaved, p.colMatch)
	rowSaved, colSaved := p.rowSaved, p.colSaved
	for row, i := range s.pooled {
		column := rowSaved[row]
		switch {
		case column < 0 && len(p.edges[row]) == 0:
			s.pooledAs[i] = -1
		case column < 0:
			s.pooledAs[i] = readingDisagree
		default:
			copy(p.rowMatch, rowSaved)
			copy(p.colMatch, colSaved)
			p.rowMatch[row], p.colMatch[column] = -1, -1
			traded := false
			for from := range rows {
				if p.rowMatch[from] >= 0 {
					continue
				}
				p.stamp++
				if p.augment(from, row, column) {
					traded = true
					break
				}
			}
			if traded {
				s.pooledAs[i] = readingDisagree
			} else {
				s.pooledAs[i] = p.columns[column]
			}
		}
	}
	return size, true
}

func (p *readingPool) augment(row, bannedRow, bannedColumn int) bool {
	for _, column := range p.edges[row] {
		if row == bannedRow && column == bannedColumn || p.seen[column] == p.stamp {
			continue
		}
		p.seen[column] = p.stamp
		if held := p.colMatch[column]; held < 0 || p.augment(held, bannedRow, bannedColumn) {
			p.rowMatch[row], p.colMatch[column] = column, row
			return true
		}
	}
	return false
}

func (s *readingSearch) readCopies() bool {
	s.copies, s.copyClass = s.copies[:0], s.copyClass[:0]
	if s.order == nil || s.order.edits || s.r.probe.exhaustive {
		return true
	}
	live, free := s.r.live, s.part.live
	if !s.spendProduct(12, len(free)) {
		return false
	}
	s.copyClass = readingBuffer(s.copyClass, len(free))
	s.copyRoot = readingBuffer(s.copyRoot, len(free))
	s.copyTarget = readingBuffer(s.copyTarget, len(free))
	s.copyKept = slices.Grow(s.copyKept[:0], len(free))[:len(free)]
	type place struct{ parent, run, key, size int }
	classOf := make(map[place]int)
	for at, i := range free {
		s.copyClass[at], s.copyRoot[at] = -1, -1
		size := live.end[i] - i
		if len(live.children[i]) == 0 || at+size > len(free) || free[at+size-1] != i+size-1 {
			continue
		}
		if !s.spend(size) {
			return false
		}
		whole := true
		for block := i; block < i+size && whole; block++ {
			whole = s.match[block] == readingUndecided && !live.idKey[block] && !live.claimed[block]
		}
		if !whole {
			continue
		}
		key := place{live.parent[i], s.order.liveRun[i], live.key[i], size}
		class, known := classOf[key]
		if !known {
			class = len(s.copies)
			classOf[key] = class
			s.copies = append(s.copies, nil)
		}
		s.copies[class] = append(s.copies[class], at)
	}
	kept := s.copies[:0]
	for _, members := range s.copies {
		if len(members) < 2 {
			continue
		}
		for _, at := range members {
			s.copyClass[at] = len(kept)
		}
		kept = append(kept, members)
	}
	s.copies = kept
	return true
}

func (s *readingSearch) tradable(i int) bool {
	j := s.match[i]
	return j == -1 || j >= 0 && s.changed[i] && s.order.liveRun[i] == s.order.nextRun[j]
}

func (s *readingSearch) copyOrdered(at, j int) (ordered, ok bool) {
	if len(s.copyClass) == 0 || s.copyClass[at] < 0 || s.order.liveRun[s.part.live[at]] != s.order.nextRun[j] {
		return true, true
	}
	members := s.copies[s.copyClass[at]]
	if !s.spend(len(members)) {
		return false, false
	}
	for _, other := range members {
		if other >= at {
			break
		}
		earlier := s.part.live[other]
		if s.tradable(earlier) && (s.match[earlier] == -1 || s.match[earlier] > j) {
			return false, true
		}
	}
	return true, true
}

func (s *readingSearch) foldCopies() {
	if len(s.copies) == 0 {
		return
	}
	r, set, free := s.r, &s.set, s.part.live
	find := func(at int) int {
		for s.copyRoot[at] != at {
			s.copyRoot[at] = s.copyRoot[s.copyRoot[at]]
			at = s.copyRoot[at]
		}
		return at
	}
	s.copyTouched = s.copyTouched[:0]
	for _, members := range s.copies {
		if !s.spend(len(members)) {
			return
		}
		first, trades := -1, 0
		for _, at := range members {
			if s.tradable(free[at]) {
				trades++
				if first < 0 {
					first = at
				}
			}
		}
		if trades < 2 {
			continue
		}
		size := r.live.end[free[first]] - free[first]
		if !s.spendProduct(2, len(members)) || !s.spendProduct(8, trades, size) {
			return
		}
		for _, at := range members {
			if !s.tradable(free[at]) {
				continue
			}
			for offset := range size {
				if s.copyRoot[at+offset] < 0 {
					s.copyRoot[at+offset] = at + offset
					s.copyTouched = append(s.copyTouched, at+offset)
				}
			}
		}
		for _, at := range members {
			if at == first || !s.tradable(free[at]) {
				continue
			}
			for offset := range size {
				if x, y := find(first+offset), find(at+offset); x != y {
					s.copyRoot[y] = x
				}
			}
		}
	}
	if !s.spendProduct(4, len(s.copyTouched)) {
		return
	}
	for _, at := range s.copyTouched {
		s.copyTarget[at], s.copyKept[at] = readingUndecided, false
	}
	for _, at := range s.copyTouched {
		root, i := find(at), free[at]
		j := s.match[i]
		switch target := s.copyTarget[root]; {
		case target == readingUndecided:
			s.copyTarget[root] = j
		case target != j:
			s.copyTarget[root] = readingDisagree
		}
		s.copyKept[root] = s.copyKept[root] || j >= 0 && r.same(i, j)
	}
	for _, at := range s.copyTouched {
		root := find(at)
		if s.copyTarget[root] == readingDisagree {
			set.agreed[at] = readingDisagree
		}
		set.keptUnchanged[at] = set.keptUnchanged[at] || s.copyKept[root]
	}
	for _, at := range s.copyTouched {
		s.copyRoot[at] = -1
	}
}

func (s *readingSearch) keepsBelowEachEdit() bool {
	live, next := s.r.live, s.r.next
	for _, i := range s.part.live {
		j := s.match[i]
		if j < 0 || !s.changed[i] || live.end[i] == i+1 {
			continue
		}
		if !s.spend(live.end[i] - i) {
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
	if !s.spend(len(s.part.live) + len(s.candidates)) {
		return
	}
	for _, i := range s.candidates {
		s.fixed[i] = false
	}
	if s.order != nil && !s.order.edits && !s.r.probe.exhaustive && !s.keepsBelowEachEdit() {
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
		defer func() {
			for _, i := range s.pooled {
				s.pooledAs[i] = readingUndecided
			}
		}()
		edits += pooled
	}
	switch {
	case !set.found || unchanged > set.unchanged || moves < set.moves || moves == set.moves && s.ranksEdits() && edits > set.edits:
		set.found, set.count = true, 0
		set.unchanged, set.edits, set.moves = unchanged, edits, moves
	case moves > set.moves || s.ranksEdits() && edits < set.edits:
		return
	}
	if s.order != nil && !s.order.edits && !s.spendProduct(2, len(s.part.live)) {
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
		if !s.order.edits {
			s.foldCopies()
		}
		return
	}
	if !s.spendProduct(4, len(s.part.live)) || !s.spend(len(s.candidates)) || !s.spend(len(s.groups)) {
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
		if !s.spend(len(group)) {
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
		if !s.spendProduct(len(group), 12+2*bits.Len(uint(len(group)))) {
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
	carried, adjacent := 0, 0
	for _, i := range s.part.live {
		j := s.match[i]
		if j < 0 {
			continue
		}
		if r.carries(i, j) {
			carried++
		}
		if r.adjacent(s.match, i, j) {
			adjacent++
		}
		siblings := r.live.siblingsOf(r.live.parent[i])
		if at := r.live.sibling[i] + 1; at < len(siblings) {
			after := siblings[at]
			if to := r.forced[after]; to >= 0 && r.adjacent(s.match, after, to) {
				adjacent++
			}
		}
	}
	if !first && (carried < set.carried || carried == set.carried && adjacent < set.adjacent) {
		return
	}
	if !s.spend(len(s.part.live)) {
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

func (r *readings) moves(groups [][]int, match []int, changed []bool, order *readingFree, fixed []bool, partial bool, keeping *readingKeeping) (moves, reads int, valid bool) {
	live, next := r.live, r.next
	k := keeping
	for _, group := range groups {
		reads += len(group)
		k.places, k.lives, k.pinned = k.places[:0], k.lives[:0], k.pinned[:0]
		for _, i := range group {
			j := match[i]
			if j < 0 {
				continue
			}
			edited := changed != nil && changed[i]
			parent, want := live.parent[i], -1
			if parent >= 0 {
				if partial && match[parent] == readingUndecided {
					continue
				}
				if want = match[parent]; want < 0 {
					want = -3
				}
			}
			if next.parent[j] != want {
				if edited {
					return 0, reads, false
				}
				moves++
				continue
			}
			if order != nil && edited && order.liveRun[i] == order.nextRun[j] {
				continue
			}
			k.places, k.lives, k.pinned = append(k.places, next.sibling[j]), append(k.lives, i), append(k.pinned, edited && (order == nil || order.edits))
		}
		reads += 2 * len(k.places)
		if !k.fitting() {
			return 0, reads, false
		}
		longest := k.longest()
		reads += len(k.fits)
		moves += len(k.places) - longest
		if fixed != nil {
			reads += 3 * len(k.fits)
			k.markInEvery(longest, fixed)
		}
	}
	return moves, reads, true
}

type readingKeeping struct {
	places, lives                            []int
	pinned                                   []bool
	pins, fits, run, ending, starting, onRun []int
}

func (k *readingKeeping) fitting() bool {
	k.pins, k.fits = k.pins[:0], k.fits[:0]
	for at, pin := range k.pinned {
		if pin {
			if len(k.pins) > 0 && k.places[k.pins[len(k.pins)-1]] > k.places[at] {
				return false
			}
			k.pins = append(k.pins, at)
		}
	}
	next := 0
	for at, place := range k.places {
		for next < len(k.pins) && k.pins[next] < at {
			next++
		}
		if !k.pinned[at] && (next > 0 && k.places[k.pins[next-1]] > place || next < len(k.pins) && k.places[k.pins[next]] < place) {
			continue
		}
		k.fits = append(k.fits, at)
	}
	return true
}

func (k *readingKeeping) longest() int {
	k.run = k.run[:0]
	k.ending = readingBuffer(k.ending, len(k.places))
	for _, at := range k.fits {
		length, _ := slices.BinarySearch(k.run, k.places[at])
		if length == len(k.run) {
			k.run = append(k.run, k.places[at])
		} else {
			k.run[length] = k.places[at]
		}
		k.ending[at] = length + 1
	}
	return len(k.run)
}

func (k *readingKeeping) markInEvery(longest int, fixed []bool) {
	k.run = k.run[:0]
	k.starting = readingBuffer(k.starting, len(k.places))
	for index := len(k.fits) - 1; index >= 0; index-- {
		at := k.fits[index]
		length, _ := slices.BinarySearch(k.run, -k.places[at])
		if length == len(k.run) {
			k.run = append(k.run, -k.places[at])
		} else {
			k.run[length] = -k.places[at]
		}
		k.starting[at] = length + 1
	}
	k.onRun = readingBuffer(k.onRun, longest+1)
	clear(k.onRun)
	for _, at := range k.fits {
		if k.ending[at]+k.starting[at]-1 == longest {
			k.onRun[k.ending[at]]++
		}
	}
	for _, at := range k.fits {
		if k.ending[at]+k.starting[at]-1 == longest && k.onRun[k.ending[at]] == 1 {
			fixed[k.lives[at]] = true
		}
	}
}

func readingBuffer(buffer []int, n int) []int {
	if cap(buffer) < n {
		return make([]int, n)
	}
	return buffer[:n]
}

func (r *readings) apply() {
	live, next, pairs := r.live, r.next, r.a.pairs
	for i, j := range r.chosen {
		if j < 0 || r.undecided[i] {
			continue
		}
		pair := alignedPair{next: next.blocks[j], standsIn: r.standing[i]}
		if r.carries(i, j) {
			pair.carry = pair.next
		}
		pairs[live.blocks[i]] = pair
	}
	type seen struct{ live, next, at int }
	counts := map[int]seen{}
	for i, block := range live.blocks {
		count := counts[r.a.classes[block]]
		count.live, count.at = count.live+1, i
		counts[r.a.classes[block]] = count
	}
	for _, block := range next.blocks {
		count := counts[r.a.classes[block]]
		count.next++
		counts[r.a.classes[block]] = count
	}
	carriedBy := make(map[*Node]*Node, len(pairs))
	for held, pair := range pairs {
		if pair.carry != nil {
			carriedBy[pair.carry] = held
		}
	}
	for _, uploaded := range next.blocks {
		count := counts[r.a.classes[uploaded]]
		if count.live != 1 || count.next != 1 {
			continue
		}
		held := live.blocks[count.at]
		if other := carriedBy[uploaded]; other != nil && other != held {
			pair := pairs[other]
			pair.carry = nil
			pairs[other] = pair
		}
		pair, paired := pairs[held]
		if !paired {
			pair.next = uploaded
		}
		pair.carry = uploaded
		pairs[held] = pair
	}
	r.carryFallback()
	for i, block := range live.blocks {
		if r.undecided[i] || r.withheld[i] {
			r.a.unread[block] = true
		}
	}
}

func (r *readings) carryFallback() {
	if !slices.Contains(r.undecided, true) {
		return
	}
	live, next, pairs := r.live, r.next, r.a.pairs
	liveAt, nextAt := make(map[*Node]int, len(live.blocks)), make(map[*Node]int, len(next.blocks))
	for i, block := range live.blocks {
		liveAt[block] = i
	}
	for j, block := range next.blocks {
		nextAt[block] = j
	}
	held := make([]bool, len(next.blocks))
	for _, pair := range pairs {
		held[nextAt[pair.next]] = true
		if pair.carry != nil {
			held[nextAt[pair.carry]] = true
		}
	}
	places := [][2]*Node{{live.root, next.root}}
	for _, block := range live.blocks {
		if pair, paired := pairs[block]; paired && len(block.Children) > 0 {
			places = append(places, [2]*Node{block, pair.next})
		}
	}
	made := make([]bool, len(live.blocks))
	pass := func(block, uploaded *Node) {
		x, xok := liveAt[block]
		y, yok := nextAt[uploaded]
		if !xok || !yok || !r.undecided[x] || held[y] || pairs[block].carry != nil || !r.carries(x, y) {
			return
		}
		pairs[block] = alignedPair{next: uploaded, carry: uploaded}
		held[y], made[x] = true, true
	}
	same := func(uploaded, block *Node) bool {
		return equalNode(uploaded, block, func(uploaded, block *Node) bool {
			typ, typed := typedBlock(uploaded.Type)
			if !typed {
				return attrsEqualButBlockID(uploaded.Attrs, block.Attrs)
			}
			return attrsEqualButServerState(uploaded.Attrs, block.Attrs, typ.Attributes, uploaded.ID() == "")
		})
	}
	equal := func(uploaded, block normalizedChild) bool {
		if uploaded.isText() || block.isText() {
			return uploaded.isText() && block.isText() && slices.EqualFunc(uploaded.text, block.text, same)
		}
		return same(uploaded.element, block.element)
	}
	common := func(xs, ys []normalizedChild) (left, right int) {
		limit := min(len(xs), len(ys))
		for left < limit && equal(ys[left], xs[left]) {
			left++
		}
		for left+right < limit && equal(ys[len(ys)-right-1], xs[len(xs)-right-1]) {
			right++
		}
		return left, right
	}
	kind := func(x, y normalizedChild) bool {
		if x.isText() || y.isText() {
			return x.isText() && y.isText()
		}
		return x.element.Type == y.element.Type
	}
	factor := func(block, uploaded *Node) int {
		var liveBuffer, nextBuffer [8]normalizedChild
		xs := appendPNodeContent(liveBuffer[:0], block.Children)
		ys := appendPNodeContent(nextBuffer[:0], uploaded.Children)
		left, right := common(xs, ys)
		return left + right
	}
	var whole func(block, uploaded *Node)
	whole = func(block, uploaded *Node) {
		pass(block, uploaded)
		for at, child := range block.Children {
			whole(child, uploaded.Children[at])
		}
	}
	var read func(block, uploaded *Node)
	keep := func(block, uploaded *Node) {
		if same(uploaded, block) {
			whole(block, uploaded)
			return
		}
		if IsTypedBlock(uploaded.Type) {
			if id, named := storedBlockID(uploaded); !named || id != block.ID() {
				return
			}
		} else if isUntypedContainer(uploaded.Type) {
			pass(block, uploaded)
		}
		read(block, uploaded)
	}
	read = func(block, uploaded *Node) {
		var liveBuffer, nextBuffer [8]normalizedChild
		xs := appendPNodeContent(liveBuffer[:0], block.Children)
		ys := appendPNodeContent(nextBuffer[:0], uploaded.Children)
		left, right := common(xs, ys)
		for k := range left {
			if !xs[k].isText() {
				whole(xs[k].element, ys[k].element)
			}
		}
		for k := 1; k <= right; k++ {
			x, y := xs[len(xs)-k], ys[len(ys)-k]
			if !x.isText() {
				whole(x.element, y.element)
			}
		}
		leftAt, rightAt := -1, -1
		var leftFactor, rightFactor int
		for len(xs)-left-right > 0 && len(ys)-left-right > 0 {
			lx, ly := xs[left], ys[left]
			rx, ry := xs[len(xs)-right-1], ys[len(ys)-right-1]
			if lx.isText() && ly.isText() {
				left++
				continue
			}
			leftMatches := !lx.isText() && kind(lx, ly)
			rightMatches := !rx.isText() && kind(rx, ry)
			if leftMatches && rightMatches {
				if leftAt != left {
					leftFactor, leftAt = factor(lx.element, ly.element), left
				}
				if rightAt != right {
					rightFactor, rightAt = factor(rx.element, ry.element), right
				}
				if leftFactor < rightFactor {
					leftMatches = false
				} else {
					rightMatches = false
				}
			}
			switch {
			case leftMatches:
				keep(lx.element, ly.element)
				left++
			case rightMatches:
				keep(rx.element, ry.element)
				right++
			default:
				run := 1
				for left+run < len(xs)-right && left+run < len(ys)-right && !kind(xs[left+run], ys[left+run]) {
					run++
				}
				left += run
			}
		}
	}
	for _, place := range places {
		read(place[0], place[1])
	}
	var gapPairs [][2]int
	run := func(x, y int) {
		block, uploaded := live.blocks[x], next.blocks[y]
		whole(block, uploaded)
		if len(live.children[x]) == 0 && len(next.children[y]) == 0 && live.class[x] == next.class[y] {
			gapPairs = append(gapPairs, [2]int{x, y})
		}
	}
	forcedBefore := make([]int, len(next.blocks))
	for q := -1; q < len(next.blocks); q++ {
		count := 0
		for _, y := range next.siblingsOf(q) {
			forcedBefore[y] = count
			if r.forcedBy[y] >= 0 {
				count++
			}
		}
	}
	for p := -1; p < len(live.blocks); p++ {
		siblings, from := live.siblingsOf(p), -1
		for at, x := range siblings {
			y := r.forced[x]
			if y < 0 {
				continue
			}
			before := from
			from = at
			if before < 0 {
				continue
			}
			first := r.forced[siblings[before]]
			if next.parent[first] != next.parent[y] || next.sibling[first] >= next.sibling[y] || forcedBefore[y] != forcedBefore[first]+1 {
				continue
			}
			uploaded := next.siblingsOf(next.parent[y])
			xs, ys := siblings[before+1:at], uploaded[next.sibling[first]+1:next.sibling[y]]
			limit, left, right := min(len(xs), len(ys)), 0, 0
			for left < limit && same(next.blocks[ys[left]], live.blocks[xs[left]]) {
				run(xs[left], ys[left])
				left++
			}
			for left+right < limit && same(next.blocks[ys[len(ys)-right-1]], live.blocks[xs[len(xs)-right-1]]) {
				run(xs[len(xs)-right-1], ys[len(ys)-right-1])
				right++
			}
		}
	}
	r.growGapCarries(gapPairs, made, held, nextAt)
}

func (r *readings) growGapCarries(gapPairs [][2]int, made, held []bool, nextAt map[*Node]int) {
	live, next, pairs := r.live, r.next, r.a.pairs
	gap := make(map[int]int, len(gapPairs))
	for _, pair := range gapPairs {
		gap[pair[0]] = pair[1]
	}
	carrier := make(map[int]int, len(gapPairs))
	for x, fallback := range made {
		if fallback {
			carrier[nextAt[pairs[live.blocks[x]].carry]] = x
		}
	}
	var path [][2]int
	for x := range live.blocks {
		if _, paired := gap[x]; !paired || !r.undecided[x] || pairs[live.blocks[x]].carry != nil {
			continue
		}
		path = path[:0]
		for v := x; len(path) <= len(gapPairs); {
			y, paired := gap[v]
			if carry := pairs[live.blocks[v]].carry; !paired || carry != nil && nextAt[carry] == y || !r.carries(v, y) {
				break
			}
			path = append(path, [2]int{v, y})
			if !held[y] {
				held[y] = true
				for _, step := range path {
					uploaded := next.blocks[step[1]]
					pairs[live.blocks[step[0]]] = alignedPair{next: uploaded, carry: uploaded}
					made[step[0]], carrier[step[1]] = true, step[0]
				}
				break
			}
			w, movable := carrier[y]
			if !movable {
				break
			}
			v = w
		}
	}
}

func (r *readings) carries(i, j int) bool {
	if r.live.class[i] == r.next.class[j] {
		return true
	}
	held, uploaded := r.live.blocks[i], r.next.blocks[j]
	return isUntypedContainer(held.Type) && sameContainerAttrs(uploaded, held)
}
