package pmdoc

import "slices"

func (a *aligner) align(live, next *Node) *readings {
	r := a.newReadings(live, next)
	r.force()
	r.decide()
	r.apply()
	return r
}

type readingEventKind uint8

const (
	readingEventPreparation readingEventKind = iota + 1
	readingEventStart
	readingEventPhase
	readingEventPart
	readingEventPreset
	readingEventCapped
)

type readingPhase string

const (
	readingPhaseStrict    readingPhase = "strict"
	readingPhaseFreeSetup readingPhase = "free-setup"
	readingPhaseEdited    readingPhase = "edited"
	readingPhaseLoose     readingPhase = "loose"
)

type readingEvent struct {
	kind         readingEventKind
	phase        readingPhase
	part         *readingPart
	strict       *readingSet
	reading      *readingSet
	complete     bool
	degraded     bool
	share, spent int
	count        int
}

func (r *readings) emit(event readingEvent) {
	if r.trace != nil {
		r.trace(r, event)
	}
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

func (r *readings) sameWritten(i, j int) bool {
	return r.a.written[r.live.blocks[i]] == r.a.written[r.next.blocks[j]]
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
	chosen, standsAlone    []int
	standing               []bool
	undecided              []bool
	withheld               []bool
	scope, nextScope       []int
	liveOf, nextOf         [][]int
	cutPairs               [][2]int
	scopes                 map[int]*readingScope
	searcher               *readingSearch
	liveRun, nextRun       []int
	liveAnchor, nextAnchor []bool
	anchors                [][2]int
	linkIndex              readingLinkIndex
	exhaustive             bool
	noShortcuts            bool
	noCertainPairs         bool
	unrestricted           bool
	reverseParts           bool
	reversePooled          bool
	trace                  func(*readings, readingEvent)
	walks                  *readingWalks
}

func (a *aligner) newReadings(live, next *Node) *readings {
	names := readingNames{keys: map[blockKey]int{}, kinds: map[string]int{}, texts: map[string]int{}}
	r := &readings{a: a, searcher: &readingSearch{}}
	r.live, r.next = a.readReadingTree(live, true, names), a.readReadingTree(next, false, names)
	r.keys, r.kinds = len(names.keys), len(names.kinds)
	r.forced, r.forcedBy = make([]int, len(r.live.blocks)), make([]int, len(r.next.blocks))
	r.chosen, r.standsAlone = make([]int, len(r.live.blocks)), make([]int, len(r.live.blocks))
	for at := range r.forced {
		r.forced[at], r.chosen[at], r.standsAlone[at] = -1, -1, -1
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
		if live.idKey[i] && !r.sameWritten(i, j) {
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
	if !r.noShortcuts && !r.noCertainPairs {
		for _, pair := range r.sharedEndPairs() {
			keep(pair[0], pair[1])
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

func (r *readings) sharedEndPairs() [][2]int {
	live, next := r.live.roots, r.next.roots
	shorter := min(len(live), len(next))
	start, end := 0, 0
	for start < shorter && r.sameWritten(live[start], next[start]) {
		start++
	}
	for end < shorter-start && r.sameWritten(live[len(live)-1-end], next[len(next)-1-end]) {
		end++
	}
	pairs := make([][2]int, 0, start+end)
	for at := range start {
		pairs = append(pairs, [2]int{live[at], next[at]})
	}
	for at := range end {
		pairs = append(pairs, [2]int{live[len(live)-1-at], next[len(next)-1-at]})
	}
	inside := make([]int, r.keys)
	for _, pair := range pairs {
		for i := pair[0]; i < r.live.end[pair[0]]; i++ {
			inside[r.live.key[i]]++
		}
		for j := pair[1]; j < r.next.end[pair[1]]; j++ {
			inside[r.next.key[j]]++
		}
	}
	return slices.DeleteFunc(pairs, func(pair [2]int) bool {
		key := r.live.key[pair[0]]
		return inside[key] < len(r.liveOf[key])+len(r.nextOf[key])
	})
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
	left := r.a.left
	for _, term := range [][2]int{{32, len(r.live.blocks)}, {25, len(r.next.blocks)}, {8, r.keys}, {1, r.kinds}} {
		units, fits := readingProduct(left, term[0], term[1])
		if !fits {
			return r.a.charge(-1)
		}
		left -= units
	}
	if !r.a.charge(r.a.left - left) {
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
	preparationShare := r.a.left
	prepared := len(parts) == 0 || r.prepareScopes()
	r.emit(readingEvent{kind: readingEventPreparation, complete: prepared, share: preparationShare, spent: preparationShare - r.a.left})
	slices.SortStableFunc(parts, func(x, y *readingPart) int { return len(x.live) + len(x.next) - len(y.live) - len(y.next) })
	if r.reverseParts {
		slices.Reverse(parts)
	}
	for at, part := range parts {
		share := r.a.left / (len(parts) - at)
		left := share
		r.emit(readingEvent{kind: readingEventStart, part: part, share: share})
		var inEvery [][2]int
		if !r.noShortcuts {
			inEvery = r.everyLCS(part, &left)
		}
		var strict *readingSet
		ok := false
		if prepared {
			r.certifyNoEdits(part, &left)
			strict, ok = r.strictOf(part, &left)
		}
		r.emit(readingEvent{kind: readingEventPhase, part: part, phase: readingPhaseStrict, complete: ok, share: share, spent: share - left})
		degraded := false
		if ok {
			degraded = r.decideFree(part, strict, &left)
		} else {
			strict = nil
			for _, i := range part.live {
				r.undecided[i] = true
			}
		}
		r.releaseCut(ok)
		r.standInEveryLCS(inEvery)
		r.emit(readingEvent{kind: readingEventPart, part: part, strict: strict, degraded: degraded, share: share, spent: share - left})
		r.a.charge(share - left)
	}
}

func (r *readings) releaseCut(keep bool) {
	for _, pair := range r.cutPairs {
		x, y := pair[0], pair[1]
		r.forced[x], r.forcedBy[y] = -1, -1
		if !keep {
			r.chosen[x], r.standing[x], r.undecided[x] = -1, false, true
		}
		if r.scopes != nil {
			r.searcher.match[x], r.searcher.inverse[y] = -1, -1
		}
	}
	r.cutPairs = r.cutPairs[:0]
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

func (r *readings) tieScore(free, match []int) (carried, adjacent int) {
	live := r.live
	for _, i := range free {
		j := match[i]
		if j < 0 {
			continue
		}
		if r.carries(i, j) {
			carried++
		}
		if r.adjacent(match, i, j) {
			adjacent++
		}
		siblings := live.siblingsOf(live.parent[i])
		if at := live.sibling[i] + 1; at < len(siblings) {
			if after := siblings[at]; r.forced[after] >= 0 && r.adjacent(match, after, r.forced[after]) {
				adjacent++
			}
		}
	}
	return carried, adjacent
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
	setup := readingMeter{left: *left}
	setupDone := func(complete bool) {
		*left = setup.left
		r.emit(readingEvent{kind: readingEventPhase, part: part, phase: readingPhaseFreeSetup, complete: complete, share: setupShare, spent: setupShare - *left})
	}
	if !setup.charge(len(part.live)) {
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
	if !setup.chargeProduct(3, len(scope.candidates)) || !setup.charge(len(scope.live)+len(scope.next)) {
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
		r.emit(readingEvent{kind: readingEventPhase, part: part, phase: readingPhaseEdited, complete: ok && edited.found, share: phaseShare, spent: phaseShare - *left, reading: edited})
		if !ok || !edited.found {
			r.withhold(part, strict)
			return true
		}
		r.agreeOn(part, strict, nil, edited)
	}
	if needLoose {
		phaseShare := *left
		loose, ok := r.searchWith(part, &readingFree{liveRun: liveRun, nextRun: nextRun, prefer: strict.chosen}, nil, left)
		r.emit(readingEvent{kind: readingEventPhase, part: part, phase: readingPhaseLoose, complete: ok && loose.found, share: phaseShare, spent: phaseShare - *left, reading: loose})
		if !ok || !loose.found {
			r.withhold(part, strict)
			return true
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
	for i, j := range r.standsAlone {
		if j >= 0 {
			pair := pairs[live.blocks[i]]
			pair.next, pair.standsIn = next.blocks[j], true
			pairs[live.blocks[i]] = pair
		}
	}
	for i, block := range live.blocks {
		if r.undecided[i] && r.standsAlone[i] < 0 || r.withheld[i] {
			r.a.unread[block] = true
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
