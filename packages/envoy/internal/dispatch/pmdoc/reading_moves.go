package pmdoc

import (
	"math/bits"
	"slices"
	"time"
)

type readingMoves struct {
	r                  *readings
	part               *readingPart
	unchanged          readingValue
	scale              readingValue
	counted            func(x, y int) readingValue
	liveFree, nextFree map[int]int
	left               int
	spent              bool
	partners           map[int][]int
	unheld             map[int]bool
	taken              map[int]bool
	editedLive         map[int]map[int]bool
	editedNext         map[int]map[int]bool
	places             map[[2]int]*readingPlace
	caps               []readingCap
	limits             readingLimits
	held               func(x, y int) readingValue
	optimum            readingValue
}

func (r *readings) newReadingMoves(part *readingPart, share int, caps []readingCap) *readingMoves {
	return r.readingMovesCounted(part, share, caps, nil, nil)
}

func (m *readingMoves) counting() *readingMoves {
	return m.r.readingMovesCounted(m.part, m.left, m.caps, m.liveFree, m.nextFree)
}

func (r *readings) readingMovesCounted(part *readingPart, share int, caps []readingCap, liveFree, nextFree map[int]int) *readingMoves {
	m := &readingMoves{r: r, part: part, left: share, caps: caps}
	if !m.chargeProduct(len(caps), 2) || !m.charge(len(part.live)) || !m.charge(len(part.next)) {
		return m
	}
	m.limits = make(readingLimits, len(caps))
	for at, capped := range caps {
		m.limits[at] = capped.limit
	}
	if _, ok := m.states(); !ok {
		return m
	}
	m.unchanged, m.scale = readingValue(len(r.live.blocks)+1), 1
	m.partners, m.unheld, m.taken = map[int][]int{}, map[int]bool{}, map[int]bool{}
	m.editedLive, m.editedNext = map[int]map[int]bool{}, map[int]map[int]bool{}
	m.places = map[[2]int]*readingPlace{}
	if liveFree != nil {
		m.liveFree, m.nextFree = liveFree, nextFree
		return m
	}
	m.liveFree, m.nextFree = make(map[int]int, len(part.live)), make(map[int]int, len(part.next))
	for _, i := range part.live {
		m.liveFree[r.live.key[i]]++
	}
	for _, j := range part.next {
		m.nextFree[r.next.key[j]]++
	}
	return m
}

func (m *readingMoves) charge(units int) bool {
	if m.spent || units < 0 || units > m.left {
		m.spent = true
		return false
	}
	m.left -= units
	return true
}

func (m *readingMoves) chargeProduct(factors ...int) bool {
	units, fits := readingProduct(m.left, factors...)
	if !fits {
		return m.charge(-1)
	}
	return m.charge(units)
}

func (m *readingMoves) states() (int, bool) {
	if !m.charge(len(m.limits)) {
		return 0, false
	}
	states, fits := m.limits.states(m.left)
	if !fits {
		m.charge(-1)
	}
	return states, fits
}

func (r *readings) moved(part *readingPart, left *int) (*readingSet, bool) {
	preparation := &readingMoves{left: *left}
	places, ok := r.placesOf(part, preparation.charge)
	if !ok {
		*left = preparation.left
		return nil, false
	}
	var caps []readingCap
	var strict *readingMoves
	chainChoice := false
	var preset []int
	refuse := func() (*readingSet, bool) {
		*left = strict.left
		return nil, false
	}
	for share := preparation.left; ; share = strict.left {
		strict = r.newReadingMoves(part, share, caps)
		if !strict.spent {
			strict.agreeAll(places)
			chainChoice = strict.chainChoice(places)
			if !chainChoice {
				preset = strict.preset()
			}
		}
		if !strict.spent {
			strict.settle(places)
		}
		var binding []readingCap
		if !strict.spent {
			binding = strict.binding(places)
		}
		if strict.spent {
			return refuse()
		}
		if len(binding) == 0 {
			break
		}
		if !strict.chargeProduct(len(binding), len(caps)+1) || !strict.charge(len(binding)) {
			return refuse()
		}
		for _, capped := range binding {
			if slices.ContainsFunc(caps, func(held readingCap) bool { return held.live == capped.live && held.key == capped.key }) {
				return refuse()
			}
		}
		caps = append(caps, strict.outermost(binding)...)
		if strict.spent {
			return refuse()
		}
	}
	if !chainChoice {
		if r.probe.unrestricted {
			preset = nil
		} else if r.probe.preset != nil {
			pairs := 0
			for _, y := range preset {
				if y >= 0 {
					pairs++
				}
			}
			r.probe.preset(pairs)
		}
		*left = strict.left
		set, ok := r.searchFrom(part, nil, r.scopeFor(part).candidates, preset, left)
		if ok && set.found && len(caps) > 0 && r.probe.capped != nil {
			r.probe.capped(len(caps))
		}
		return set, ok
	}
	chosen := strict.chooseAll(places)
	if strict.spent {
		return refuse()
	}
	pairs, ok := strict.complete(chosen)
	scope := r.scopeFor(part)
	if !ok || strict.spent || !strict.chargeProduct(len(part.live), 4) || !strict.chargeProduct(len(scope.candidates), 3) {
		return refuse()
	}
	set := &readingSet{found: true, agreed: make([]int, len(part.live)), inEveryRun: make([]bool, len(part.live)),
		chosen: make([]int, len(part.live)), fixed: make([]int, len(scope.candidates))}
	for at, x := range part.live {
		y := pairs[x]
		set.chosen[at], set.agreed[at], set.inEveryRun[at] = y, readingDisagree, true
		if !strict.single(x, y) {
			continue
		}
		set.agreed[at] = y
		if y >= 0 && !r.same(x, y) {
			certain := true
			for _, sibling := range r.live.siblingsOf(r.live.parent[x]) {
				if !strict.charge(1) {
					return refuse()
				}
				if r.forced[sibling] < 0 && !strict.single(sibling, pairs[sibling]) {
					certain = false
					break
				}
			}
			if !certain {
				*left = strict.left
				return r.searchWith(part, nil, scope.candidates, left)
			}
			if !strict.chargeProduct(len(r.live.siblingsOf(r.live.parent[x])), 16+2*bits.Len(uint(len(r.live.siblingsOf(r.live.parent[x]))))) {
				return refuse()
			}
			var keeping readingKeeping
			siblings := r.live.siblingsOf(r.live.parent[x])
			for _, u := range siblings {
				v := r.forced[u]
				if v < 0 {
					v = pairs[u]
				}
				if v >= 0 && r.next.parent[v] == r.next.parent[y] {
					keeping.places = append(keeping.places, r.next.sibling[v])
					keeping.lives = append(keeping.lives, u)
					keeping.pinned = append(keeping.pinned, false)
				}
			}
			keeping.fitting()
			longest := keeping.longest()
			index := slices.Index(keeping.lives, x)
			keeping.places = slices.Delete(keeping.places, index, index+1)
			keeping.pinned = slices.Delete(keeping.pinned, index, index+1)
			keeping.fitting()
			set.inEveryRun[at] = keeping.longest() < longest
		}
	}
	for at, x := range scope.candidates {
		set.fixed[at] = readingDisagree
		y := r.forced[x]
		if y < 0 || !strict.anchor(x) {
			continue
		}
		if px, py := r.live.parent[x], r.next.parent[y]; px >= 0 && r.forced[px] != py && (py < 0 || !strict.single(px, py)) {
			continue
		}
		set.fixed[at] = y
	}
	if strict.spent {
		return refuse()
	}
	if len(caps) > 0 && r.probe.capped != nil {
		r.probe.capped(len(caps))
	}
	*left = strict.left
	return set, true
}

type readingPlace struct {
	links []readingLink
	pairs [][2]int
	uses  []int
	inner []int
	table *readingChainTable
}

func (m *readingMoves) links(xs, ys []int) *readingPlace {
	r := m.r
	var key [2]int
	if len(xs) > 0 && len(ys) > 0 {
		key = [2]int{xs[0], ys[0]}
		if place, known := m.places[key]; known {
			return place
		}
	}
	if !m.charge(readingPlaceCharge) || !m.charge(len(xs)) || !m.charge(len(ys)) {
		return nil
	}
	zzMoves[0]++
	defer func(start int) { r.linkIndex.candidates = r.linkIndex.candidates[:start] }(len(r.linkIndex.candidates))
	zzStarted, zzLeft := time.Now(), m.left
	defer func() { zzTime[0] += time.Since(zzStarted); zzUnits[0] += zzLeft - m.left }()
	candidates, ok := m.linkCandidates(xs, ys)
	if !ok {
		return nil
	}
	place := &readingPlace{links: make([]readingLink, 0, len(candidates)), pairs: make([][2]int, 0, len(candidates)), uses: make([]int, 0, len(candidates)), inner: make([]int, 0, len(candidates))}
	add := func(index, column, x, y int, weight readingValue, uses, inner int) {
		place.links = append(place.links, readingLink{i: index, j: column, weight: weight})
		place.pairs = append(place.pairs, [2]int{x, y})
		place.uses = append(place.uses, uses)
		place.inner = append(place.inner, inner)
	}
	for _, candidate := range candidates {
		index, column := candidate.index, candidate.column
		x, y := xs[index], ys[column]
		if !candidate.edit {
			add(index, column, x, y, candidate.weight, 0, -1)
			continue
		}
		profile := m.pairProfile(x, y)
		if m.spent {
			return nil
		}
		own := m.own([2]int{x, y})
		nested := len(r.live.children[x]) > 0 || len(r.next.children[y]) > 0
		for state, weight := range profile {
			uses := m.limits.sum(own, state)
			if weight <= 0 || uses < 0 {
				continue
			}
			inner := -1
			if nested {
				inner = state
			}
			add(index, column, x, y, weight, uses, inner)
		}
	}
	if len(xs) > 0 && len(ys) > 0 {
		m.places[key] = place
	}
	return place
}

type readingLinkCandidate struct {
	index, column int
	weight        readingValue
	edit          bool
}

type readingLinkIndex struct {
	call           int
	stamp, balance []int
	at             []int
	byKey, byKind  [][]int
	keys, kinds    []int
	candidates     []readingLinkCandidate
}

func (m *readingMoves) linkCandidates(xs, ys []int) ([]readingLinkCandidate, bool) {
	r := m.r
	b := &r.linkIndex
	b.call++
	balance := func(key int) int {
		if b.stamp[key] != b.call {
			b.stamp[key], b.balance[key] = b.call, m.nextFree[key]-m.liveFree[key]
		}
		return b.balance[key]
	}
	defer func() {
		for _, y := range ys {
			b.at[y] = -1
		}
		for _, key := range b.keys {
			b.byKey[key] = b.byKey[key][:0]
		}
		for _, kind := range b.kinds {
			b.byKind[kind] = b.byKind[kind][:0]
		}
		b.keys, b.kinds = b.keys[:0], b.kinds[:0]
	}()
	for index, y := range ys {
		b.at[y] = index
		if r.forcedBy[y] >= 0 {
			continue
		}
		key := r.next.key[y]
		if len(b.byKey[key]) == 0 {
			b.keys = append(b.keys, key)
		}
		b.byKey[key] = append(b.byKey[key], index)
		if balance(key) > 0 {
			kind := r.next.kind[y]
			if len(b.byKind[kind]) == 0 {
				b.kinds = append(b.kinds, kind)
			}
			b.byKind[kind] = append(b.byKind[kind], y)
		}
	}
	states, ok := m.states()
	if !ok {
		return nil, false
	}
	most := 0
	for _, x := range xs {
		if r.forced[x] >= 0 {
			if !m.charge(readingLinkCharge) {
				return nil, false
			}
			most++
			continue
		}
		key := r.live.key[x]
		if !r.live.idKey[x] {
			if !m.chargeProduct(len(b.byKey[key]), r.live.end[x]-x, readingLinkCharge) {
				return nil, false
			}
			most += len(b.byKey[key])
		}
		if balance(key) < 0 {
			if !m.chargeProduct(len(b.byKind[r.live.kind[x]]), states, readingLinkCharge, len(m.limits)+1) {
				return nil, false
			}
			most += len(b.byKind[r.live.kind[x]])
		}
	}
	start := len(b.candidates)
	candidates := slices.Grow(b.candidates, most)
	for index, x := range xs {
		if y := r.forced[x]; y >= 0 {
			if b.at[y] >= 0 {
				candidates = append(candidates, readingLinkCandidate{index: index, column: b.at[y], weight: m.unchanged * m.scale})
			}
			continue
		}
		key := r.live.key[x]
		if !r.live.idKey[x] {
			leaf, unchanged := r.live.end[x]-x == 1, m.unchanged*m.scale
			for _, column := range b.byKey[key] {
				if y := ys[column]; leaf || m.fits(x, y) {
					weight := unchanged
					if m.held != nil {
						weight -= m.held(x, y)
					}
					candidates = append(candidates, readingLinkCandidate{index: index, column: column, weight: weight})
				}
			}
		}
		if balance(key) >= 0 {
			continue
		}
		for _, y := range b.byKind[r.live.kind[x]] {
			if r.editable(x, y) {
				candidates = append(candidates, readingLinkCandidate{index: index, column: b.at[y], edit: true})
			}
		}
	}
	b.candidates = candidates
	return candidates[start:], true
}

func (m *readingMoves) fits(x, y int) bool {
	r := m.r
	for offset := 1; offset < r.live.end[x]-x; offset++ {
		if held, to := r.forced[x+offset], r.forcedBy[y+offset]; held != y+offset && (held >= 0 || to >= 0) {
			return false
		}
	}
	return true
}

func (m *readingMoves) pairProfile(x, y int) []readingValue {
	r := m.r
	zzMoves[2]++
	base := m.scale
	if m.counted != nil {
		base += m.counted(x, y)
	}
	states, ok := m.states()
	if !ok || !m.chargeProduct(states, 2) {
		return nil
	}
	profile := make([]readingValue, states)
	for state := range profile {
		profile[state] = readingNone
	}
	profile[0] = base
	if len(r.live.children[x]) > 0 || len(r.next.children[y]) > 0 {
		table, _, ok := m.tableOf(r.live.children[x], r.next.children[y])
		if !ok {
			return nil
		}
		for state, value := range table.profile {
			if value >= 0 {
				profile[state] = base + value
			} else {
				profile[state] = readingNone
			}
		}
	}
	return profile
}

func (m *readingMoves) tableOf(xs, ys []int) (*readingChainTable, *readingPlace, bool) {
	place := m.links(xs, ys)
	if place == nil || m.spent {
		return nil, nil, false
	}
	if place.table != nil {
		return place.table, place, true
	}
	states, ok := m.states()
	if !ok {
		return nil, nil, false
	}
	local, ok := readingLocalize(place.links, readingCaps{limits: m.limits, uses: place.uses}, states, m.chargeProduct)
	zzStarted, zzLeft := time.Now(), m.left
	defer func() { zzTime[1] += time.Since(zzStarted); zzUnits[1] += zzLeft - m.left }()
	if !ok || !m.charge(readingTableCharge) || !m.chargeChains(local, len(place.links), len(ys), false) {
		return nil, nil, false
	}
	zzMoves[1]++
	place.table = readingReadChains(len(xs), len(ys), place.links, local)
	return place.table, place, true
}

func (m *readingMoves) agreeAll(places [][2][]int) {
	if !m.charge(len(places)) {
		return
	}
	profiles := make([][]readingValue, len(places))
	for at, place := range places {
		table, _, ok := m.tableOf(place[0], place[1])
		if !ok {
			return
		}
		profiles[at] = table.profile
	}
	optimum, allowed, ok := m.allocate(profiles)
	if !ok {
		return
	}
	m.optimum = optimum
	for at, place := range places {
		held := 0
		for _, allows := range allowed[at] {
			if allows {
				held++
			}
		}
		for state, allows := range allowed[at] {
			if allows {
				m.agree(place[0], place[1], state, held == 1)
				if m.spent {
					return
				}
			}
		}
	}
}

func (m *readingMoves) agree(xs, ys []int, target int, certain bool) {
	r := m.r
	table, place, ok := m.tableOf(xs, ys)
	if !ok || !m.chargeProduct(len(place.links), table.states, len(m.limits)+1) ||
		!m.chargeProduct(len(xs)+1, 4) || !m.chargeProduct(len(ys)+1, 5) || !m.charge(len(place.links)) {
		return
	}
	chains := table.at(target)
	links, pairs := place.links, place.pairs
	for index, x := range xs {
		switch {
		case !chains.skipped[index]:
		case r.forced[x] >= 0:
			m.unheld[x] = true
		default:
			for block := x; block < r.live.end[x]; block++ {
				m.note(block, -1)
			}
		}
	}
	rowLinks, columnLinks, columnEdits := make([]int, len(xs)), make([]int, len(ys)), make([]int, len(ys))
	for at, link := range links {
		if chains.on[at] {
			rowLinks[link.i]++
			columnLinks[link.j]++
			if !r.same(pairs[at][0], pairs[at][1]) {
				columnEdits[link.j]++
			}
		}
	}
	if certain {
		for index, y := range ys {
			if chains.passed[index] {
				continue
			}
			m.taken[y] = true
			if columnEdits[index] == 0 {
				for block := y + 1; block < r.next.end[y]; block++ {
					m.taken[block] = true
				}
			}
		}
	}
	for at, pair := range pairs {
		if !chains.on[at] {
			continue
		}
		x, y := pair[0], pair[1]
		m.note(x, y)
		if r.same(x, y) {
			for offset := 1; offset < r.live.end[x]-x; offset++ {
				m.note(x+offset, y+offset)
			}
			continue
		}
		if r.forced[x] != y {
			edited := func(sets map[int]map[int]bool, key, block int) {
				if sets[key] == nil {
					sets[key] = map[int]bool{}
				}
				sets[key][block] = true
			}
			edited(m.editedLive, r.live.key[x], x)
			edited(m.editedNext, r.next.key[y], y)
		}
		if inner := place.inner[at]; inner >= 0 {
			i, j := links[at].i, links[at].j
			alone := certain && !chains.skipped[i] && !chains.passed[j] && rowLinks[i] == 1 && columnLinks[j] == 1
			m.agree(r.live.children[x], r.next.children[y], inner, alone)
			if m.spent {
				return
			}
		}
	}
}

func (m *readingMoves) note(x, y int) {
	found := m.partners[x]
	if slices.Contains(found, y) || len(found) >= 2 {
		return
	}
	m.partners[x] = append(found, y)
}

func (m *readingMoves) single(x, y int) bool {
	found := m.partners[x]
	return len(found) == 1 && found[0] == y
}

func (m *readingMoves) preset() []int {
	if !m.chargeProduct(len(m.part.live), 2) {
		return nil
	}
	preset := make([]int, len(m.part.live))
	for at, x := range m.part.live {
		preset[at] = readingUndecided
		if found := m.partners[x]; len(found) == 1 && found[0] >= 0 {
			preset[at] = found[0]
		}
	}
	return preset
}

func (m *readingMoves) mostEdited(places [][2][]int, bounded func(x, y int) bool) int {
	scale := readingValue(len(m.part.live) + 1)
	counting := m.counting()
	if !counting.charge(len(places)) {
		m.left, m.spent = counting.left, true
		return len(m.part.live)
	}
	counting.scale = scale
	counting.counted = func(x, y int) readingValue {
		if bounded(x, y) {
			return 1
		}
		return 0
	}
	profiles := make([][]readingValue, len(places))
	for at, place := range places {
		table, _, ok := counting.tableOf(place[0], place[1])
		if !ok {
			break
		}
		profiles[at] = table.profile
	}
	total := readingValue(0)
	if !counting.spent {
		total, _, _ = counting.allocate(profiles)
	}
	m.left = counting.left
	if counting.spent {
		m.spent = true
		return len(m.part.live)
	}
	return int(total % scale)
}

func (m *readingMoves) chainChoice(places [][2][]int) bool {
	if len(m.caps) != 0 || len(places) != 1 {
		return false
	}
	if !m.chargeProduct(len(m.part.live)+len(m.part.next), 2) {
		return false
	}
	for _, x := range m.part.live {
		if len(m.r.live.children[x]) != 0 ||
			m.nextFree[m.r.live.key[x]] > 0 && (len(m.partners[x]) == 0 || slices.Contains(m.partners[x], -1)) {
			return false
		}
	}
	for _, y := range m.part.next {
		if len(m.r.next.children[y]) != 0 {
			return false
		}
	}
	return true
}

type readingPlaceChoice struct {
	place  *readingPlace
	choice *readingChoice
}

func (m *readingMoves) choiceOf(xs, ys []int) (readingPlaceChoice, bool) {
	r := m.r
	place := m.links(xs, ys)
	if place == nil || m.spent {
		return readingPlaceChoice{}, false
	}
	zzStarted, zzLeft := time.Now(), m.left
	defer func() { zzTime[2] += time.Since(zzStarted); zzUnits[2] += zzLeft - m.left }()
	states, ok := m.states()
	if !ok {
		return readingPlaceChoice{}, false
	}
	local, ok := readingLocalize(place.links, readingCaps{limits: m.limits, uses: place.uses}, states, m.chargeProduct)
	if !ok || !m.chargeChains(local, len(place.links), len(ys), true) ||
		!m.charge(len(xs)) || !m.chargeProduct(len(place.links), 8) {
		return readingPlaceChoice{}, false
	}
	rows := make([][2]int, len(xs))
	for from := 0; from < len(place.pairs); {
		to := from + 1
		for to < len(place.pairs) && place.pairs[to][0] == place.pairs[from][0] {
			to++
		}
		rows[place.links[from].i] = [2]int{from, to}
		from = to
	}
	carry, boundary := make([]int, len(place.links)), make([]int, len(place.links))
	fixed, prior := make([]bool, len(place.links)), make([][]int, len(place.links))
	for index, pair := range place.pairs {
		x, y := pair[0], pair[1]
		if fixed[index] = r.forced[x] == y; fixed[index] {
			continue
		}
		if r.carries(x, y) {
			carry[index] = 1
		}
		live := r.live.siblingsOf(r.live.parent[x])
		next := r.next.siblingsOf(r.next.parent[y])
		i, j := r.live.sibling[x], r.next.sibling[y]
		if i+1 < len(live) && j+1 < len(next) && r.forced[live[i+1]] == next[j+1] {
			boundary[index]++
		}
		if i == 0 || j == 0 {
			continue
		}
		u, v := live[i-1], next[j-1]
		if r.forced[u] == v {
			boundary[index]++
			continue
		}
		var span [2]int
		if row := place.links[index].i; row > 0 && xs[row-1] == u {
			span = rows[row-1]
		}
		if !m.chargeProduct(span[1]-span[0], 2) {
			return readingPlaceChoice{}, false
		}
		for before := span[0]; before < span[1]; before++ {
			if place.pairs[before][1] == v {
				prior[index] = append(prior[index], before)
			}
		}
	}
	for _, before := range prior {
		if !m.chargeProduct(local.states(), len(before)) || !m.chargeProduct(len(before), 2) {
			return readingPlaceChoice{}, false
		}
	}
	zzChose := time.Now()
	choice := readingChooseChains(len(ys), place.links, carry, prior, local, fixed, boundary)
	zzTime[3] += time.Since(zzChose)
	return readingPlaceChoice{place: place, choice: choice}, true
}

func (m *readingMoves) chargeChains(local readingLocal, links, columns int, choose bool) bool {
	states := local.states()
	if choose {
		return m.chargeProduct(states, 2) &&
			m.chargeProduct(states, links, readingChooseCharge+len(local.caps.limits)) &&
			m.chargeProduct(states, columns+1) && m.chargeProduct(states, links)
	}
	return m.charge(states) && m.charge(local.globalStates) &&
		m.chargeProduct(states, links, readingReadCharge+len(local.caps.limits)) &&
		m.chargeProduct(states, columns+1, 2)
}

func (m *readingMoves) chooseAll(places [][2][]int) [][2]int {
	chosen, ok := m.choiceOf(places[0][0], places[0][1])
	if !ok || !m.chargeProduct(len(chosen.place.links), 2) {
		return nil
	}
	var pairs [][2]int
	for _, index := range chosen.choice.chain(0) {
		pairs = append(pairs, chosen.place.pairs[index])
	}
	return pairs
}

func (m *readingMoves) complete(chosen [][2]int) (map[int]int, bool) {
	if !m.charge(len(m.part.live) + len(chosen) + len(m.liveFree)) {
		return nil, false
	}
	pairs := make(map[int]int, len(m.part.live))
	for _, x := range m.part.live {
		pairs[x] = -1
	}
	unchanged := 0
	for _, pair := range chosen {
		if m.r.forced[pair[0]] < 0 {
			pairs[pair[0]] = pair[1]
			if m.r.same(pair[0], pair[1]) {
				unchanged++
			}
		}
	}
	target := 0
	for key, count := range m.liveFree {
		target += min(count, m.nextFree[key])
	}
	return pairs, unchanged == target
}

func (m *readingMoves) settle(places [][2][]int) {
	r, part := m.r, m.part
	if !m.charge(len(part.live) + len(part.next)) {
		return
	}
	liveCopies, nextCopies := map[int][]int{}, map[int][]int{}
	var keys []int
	for _, x := range part.live {
		if key := r.live.key[x]; len(liveCopies[key]) == 0 {
			keys = append(keys, key)
		}
		liveCopies[r.live.key[x]] = append(liveCopies[r.live.key[x]], x)
	}
	for _, y := range part.next {
		nextCopies[r.next.key[y]] = append(nextCopies[r.next.key[y]], y)
	}
	wholeLive, wholeNext := map[int]bool{}, map[int]bool{}
	for key, copies := range liveCopies {
		if len(r.live.children[copies[0]]) == 0 || m.liveFree[key] != m.nextFree[key] {
			continue
		}
		for _, x := range copies {
			for block := x + 1; block < r.live.end[x]; block++ {
				wholeLive[block] = true
			}
		}
		for _, y := range nextCopies[key] {
			for block := y + 1; block < r.next.end[y]; block++ {
				wholeNext[block] = true
			}
		}
	}
	for _, key := range keys {
		if m.liveFree[key] == m.nextFree[key] {
			var outside, outsideNext []int
			for _, x := range liveCopies[key] {
				if !wholeLive[x] {
					outside = append(outside, x)
				}
			}
			for _, y := range nextCopies[key] {
				if !wholeNext[y] {
					outsideNext = append(outsideNext, y)
				}
			}
			if len(outside) == 1 && len(outsideNext) == 1 && m.settleTo(outside[0], outsideNext[0]) {
				continue
			}
		}
		open, others := -1, map[int]bool{}
		for _, x := range liveCopies[key] {
			if !slices.Contains(m.partners[x], -1) {
				for _, y := range m.partners[x] {
					others[y] = true
				}
				continue
			}
			if open >= 0 {
				open = -2
				break
			}
			open = x
		}
		if open == -2 {
			m.settleMatched(places, key, liveCopies[key], nextCopies[key])
			if m.spent {
				return
			}
			continue
		}
		if open < 0 || r.live.idKey[open] || m.editedLive[key][open] {
			continue
		}
		left := -1
		for _, y := range nextCopies[key] {
			if m.taken[y] {
				continue
			}
			if left >= 0 {
				left = -2
				break
			}
			left = y
		}
		if left < 0 || others[left] || m.editedNext[key][left] || !m.fits(open, left) {
			continue
		}
		settled := true
		for offset := range r.live.end[open] - open {
			for _, y := range m.partners[open+offset] {
				settled = settled && (y < 0 || y == left+offset)
			}
		}
		if !settled {
			continue
		}
		for offset := range r.live.end[open] - open {
			m.partners[open+offset] = []int{left + offset}
		}
	}
}

func (m *readingMoves) settleTo(x, y int) bool {
	r := m.r
	key := r.live.key[x]
	if r.live.idKey[x] || m.editedLive[key][x] || m.editedNext[key][y] || !m.fits(x, y) {
		return false
	}
	for offset := range r.live.end[x] - x {
		for _, partner := range m.partners[x+offset] {
			if partner >= 0 && partner != y+offset {
				return false
			}
		}
	}
	for offset := range r.live.end[x] - x {
		m.partners[x+offset] = []int{y + offset}
	}
	return true
}

func (m *readingMoves) settleMatched(places [][2][]int, key int, liveCopies, nextCopies []int) {
	r := m.r
	if len(liveCopies) < 2 || len(liveCopies) != len(nextCopies) || r.live.idKey[liveCopies[0]] || len(m.editedLive[key]) > 0 || len(m.editedNext[key]) > 0 {
		return
	}
	partnerOf := make(map[int]int, len(liveCopies))
	skipped := false
	taken := map[int]bool{}
	for _, x := range liveCopies {
		partner := -1
		for _, y := range m.partners[x] {
			switch {
			case y == -1:
				skipped = true
			case partner >= 0 || taken[y]:
				return
			default:
				partner = y
			}
		}
		if partner < 0 || !slices.Contains(nextCopies, partner) {
			return
		}
		partnerOf[x], taken[partner] = partner, true
	}
	if !skipped {
		return
	}
	fewest, ok := m.fewestHeld(places, key)
	if !ok || fewest < len(liveCopies)-1 {
		return
	}
	for _, x := range liveCopies {
		y := partnerOf[x]
		for offset := range r.live.end[x] - x {
			m.partners[x+offset] = []int{y + offset}
		}
	}
}

func (m *readingMoves) fewestHeld(places [][2][]int, key int) (int, bool) {
	scale := readingValue(len(m.part.live) + 1)
	counting := m.counting()
	if !counting.charge(len(places)) {
		m.left, m.spent = counting.left, true
		return 0, false
	}
	counting.scale = scale
	counting.held = func(x, y int) readingValue {
		if m.r.live.key[x] == key && m.r.same(x, y) {
			return 1
		}
		return 0
	}
	profiles := make([][]readingValue, len(places))
	for at, place := range places {
		table, _, ok := counting.tableOf(place[0], place[1])
		if !ok {
			break
		}
		profiles[at] = table.profile
	}
	total := readingValue(0)
	if !counting.spent {
		total, _, _ = counting.allocate(profiles)
	}
	m.left = counting.left
	if counting.spent {
		m.spent = true
		return 0, false
	}
	return int(scale*m.optimum - total), true
}

func (m *readingMoves) anchor(x int) bool {
	r := m.r
	return len(r.liveOf[r.live.key[x]]) == 1 && len(r.nextOf[r.live.key[x]]) == 1 && !m.unheld[x]
}

const (
	readingReadCharge   = 25
	readingChooseCharge = 36
)

const readingLinkCharge = 10

const (
	readingPlaceCharge = 180
	readingTableCharge = 120
)

var zzMoves [3]int

var zzTime [4]time.Duration

var zzUnits [4]int
