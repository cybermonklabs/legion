package pmdoc

import "slices"

// The moves path. Where the readings of a part in order fall short of the most it can keep
// (sorted), or its forced pairs stand out of order, a best reading moves blocks, and the search
// would read every matching to find the best ones. The moves path reads them from the best chains
// of each place instead (readingReadChains): a place is the children of a pair of parents, forced,
// both roots or an edit in place, and a reading's chain in a place is the pairs of its children
// that its longest run there holds, which holds every edit in place (moves).
//
// The best chains are the strict readings where every best reading keeps as many blocks
// unchanged as the part's counts allow, each content as many times as the side with fewer free
// copies holds it (target). Then a reading's edits in place are pins of an increasing run in each
// place, so its edits and the unchanged pairs its runs hold are a chain of each place's links, and
// its moves are its pairs outside the runs: the forced pairs no run holds and the pairs of free
// blocks the runs leave, all of them unchanged, since an edit is in its run. Their number is its
// unchanged pairs less its runs' unchanged links, and its unchanged pairs are as many in every
// such reading - each content keeps as many pairs, a container kept unchanged keeping its
// descendants in their places, and each content of a container's descendants as many of them as
// its pairs hold - so fewer moves is more unchanged links. An unchanged link outranks every edit a
// place's chains can hold (unchanged), so the most unchanged links, then the most edits, are the
// best chains, an edit's weight with the best chains of its children. That holds where no best
// chain edits more copies of a content than
// its surplus leaves over; where one would, the chains are read within caps on those edits
// (reading_caps.go). The path decides a part where one best reading - a best chain of each place
// with the most ids carried, each free block it leaves paired with a copy of its content left
// over, a move - keeps the target.
//
// A block stands in where every best reading keeps it at one block. A forced pair does in every
// reading. A free block of a place stands where every best chain holds it at one uploaded block:
// a chain that skips it moves it, and the copies left to pair it with are the reading's. An
// unchanged pair also stands only where every reading with the free order that counts no edits
// keeps it there (loose), and an edit in place only where every unchanged pair of its place keeps
// order with it in every best reading, which holds where no forced pair of the place, and no copy a
// moved block of the place could pair with, stands out of order with it, and where every reading
// with the free order that ranks edits as the strict readings do keeps it there (edited). The
// search reads those free orders exactly over the part (agreeFree), as the search path does; where
// one passes the share, no block of the part it judges stands in (degraded).

// readingMoves is one part's strict readings, read from the best chains of its places.
type readingMoves struct {
	r    *readings
	part *readingPart
	// unchanged is an unchanged link's weight: more than the tree's blocks, so more than all the
	// edits one chain can hold, each of which weighs one.
	unchanged readingValue
	// scale multiplies each link's weight, and counted adds to each edit's the count of it the
	// part's surplus bounds (mostEdited); 1 and nil read the chains alone.
	scale              readingValue
	counted            func(x, y int) readingValue
	liveFree, nextFree map[int]int
	left               int
	spent              bool
	profiles           map[[2]int][]readingValue
	partners           map[int][]int
	unheld             map[int]bool
	taken              map[int]bool
	editedLive         map[int]map[int]bool
	editedNext         map[int]map[int]bool
	carriedOf          map[[3]int]int
	insides            map[[3]int][][2]int
	choices            map[[2]int]readingPlaceChoice
	// places is each place's links (links), by its first live and uploaded children, and tables
	// their best chains (tableOf), each read once.
	places map[[2]int]*readingPlace
	tables map[*readingPlace]*readingChainTable
	// caps bounds the edits of each content whose surplus binds (binding), and limits is their
	// limits, whose states every place's chains read (readingCaps).
	caps   []readingCap
	limits readingLimits
	// held takes from each unchanged link's weight a count of it fewestHeld bounds; nil reads the
	// chains alone. optimum is the best readings' value agreeAll read.
	held    func(x, y int) readingValue
	optimum readingValue
}

func (r *readings) newReadingMoves(part *readingPart, share int, caps []readingCap) *readingMoves {
	m := &readingMoves{
		r: r, part: part, unchanged: readingValue(len(r.live.blocks) + 1), scale: 1,
		liveFree: map[int]int{}, nextFree: map[int]int{}, left: share,
		profiles: map[[2]int][]readingValue{},
		partners: map[int][]int{}, unheld: map[int]bool{}, taken: map[int]bool{},
		editedLive: map[int]map[int]bool{}, editedNext: map[int]map[int]bool{},
		carriedOf: map[[3]int]int{}, insides: map[[3]int][][2]int{}, choices: map[[2]int]readingPlaceChoice{}, places: map[[2]int]*readingPlace{},
		tables: map[*readingPlace]*readingChainTable{},
		caps:   caps,
	}
	for _, capped := range caps {
		m.limits = append(m.limits, capped.limit)
	}
	// Every table of the caps' states is charged at least their number, so a number past the
	// share refuses before any product of it could wrap.
	if !m.limits.within(share) {
		m.spent = true
	}
	for _, i := range part.live {
		m.liveFree[r.live.key[i]]++
	}
	for _, j := range part.next {
		m.nextFree[r.next.key[j]]++
	}
	return m
}

// charge spends units of the share, answering false and spent where it runs out, and every
// later charge false too.
func (m *readingMoves) charge(units int) bool {
	if m.spent || units < 0 || units > m.left {
		m.spent = true
		return false
	}
	m.left -= units
	return true
}

// moved decides part where its readings are those of its places' best chains (the moves path),
// within share of the budget, answering false, recording nothing, where they are not or the share
// runs out. Where the surplus binds, it reads them again within caps (reading_caps.go), the
// outermost binding contents first, and refuses where a content still binds within its cap.
func (r *readings) moved(part *readingPart, share int) bool {
	places := r.placesOf(part)
	var caps []readingCap
	var strict *readingMoves
	for left := share; ; left = strict.left {
		strict = r.newReadingMoves(part, left, caps)
		if !strict.spent {
			strict.agreeAll(places)
		}
		if !strict.spent {
			strict.settle(places)
		}
		var binding []readingCap
		if !strict.spent {
			binding = strict.binding(places)
		}
		if strict.spent {
			r.a.spend(share - strict.left)
			return false
		}
		if len(binding) == 0 {
			break
		}
		for _, capped := range binding {
			if slices.ContainsFunc(caps, func(held readingCap) bool { return held.live == capped.live && held.key == capped.key }) {
				r.a.spend(share - strict.left)
				return false
			}
		}
		caps = append(caps, strict.outermost(binding)...)
		if strict.spent {
			r.a.spend(share - strict.left)
			return false
		}
	}
	chosen := strict.chooseAll(places)
	if strict.spent {
		r.a.spend(share - strict.left)
		return false
	}
	pairs, ok := strict.complete(chosen)
	if !ok {
		r.a.spend(share - strict.left)
		return false
	}
	for x, y := range pairs {
		r.chosen[x] = y
	}
	if len(caps) > 0 {
		r.capped++
		r.capContents = max(r.capContents, len(caps))
	}
	var unchanged, edits []int
	for at, x := range part.live {
		y := pairs[x]
		r.standing[x] = false
		if y < 0 || !strict.single(x, y) {
			continue
		}
		if r.same(x, y) {
			unchanged = append(unchanged, at)
		} else if strict.inOrder(x, y) {
			edits = append(edits, at)
		}
	}
	left := strict.left
	if len(unchanged) > 0 || len(edits) > 0 {
		liveRun, nextRun := r.movedRuns(part, strict)
		loose := r.agreeFree(part, pairs, unchanged, &readingFree{liveRun: liveRun, nextRun: nextRun}, &left)
		edited := r.agreeFree(part, pairs, edits, &readingFree{liveRun: liveRun, nextRun: nextRun, edits: true}, &left)
		if !loose || !edited {
			r.degraded++
		}
	}
	r.a.spend(share - left)
	return true
}

// agreeFree records standing each free live block of part at an index of at whose pair every best
// reading with the free order free keeps, read exactly by the search (searchWith) within left, as
// the search path's loose and edited readings are (search). It answers false, and none of them
// stands in, where the search passes left.
func (r *readings) agreeFree(part *readingPart, pairs map[int]int, at []int, free *readingFree, left *int) bool {
	if len(at) == 0 {
		return true
	}
	set, ok := r.searchWith(part, free, nil, left)
	if !ok || !set.found {
		return false
	}
	for _, index := range at {
		x := part.live[index]
		r.standing[x] = set.agreed[index] == pairs[x]
	}
	return true
}

// movedRuns is the runs of the free order of part (readingFree): they end where the search path's
// do (search), at the unique pairs every strict reading keeps in place, here those whose parents
// every best reading pairs and that no best chain skips (unheld).
func (r *readings) movedRuns(part *readingPart, strict *readingMoves) (liveRun, nextRun []int) {
	anchor, nextAnchor := make([]bool, len(r.live.blocks)), make([]bool, len(r.next.blocks))
	for x, y := range r.forced {
		if y < 0 || r.scope[x] != part.id || !strict.anchor(x) {
			continue
		}
		px, py := r.live.parent[x], r.next.parent[y]
		if px >= 0 && r.forced[px] != py && (py < 0 || !strict.single(px, py)) {
			continue
		}
		anchor[x], nextAnchor[y] = true, true
	}
	return readingRuns(r.live, anchor), readingRuns(r.next, nextAnchor)
}

// readingPlace is one place's links, xs live and ys uploaded, with the pair of blocks each holds,
// the state of the caps it holds (uses: its own edit of a capped copy with its children's chain),
// and the state its children's chain holds (inner, -1 for a pair whose children read no chain).
type readingPlace struct {
	links []readingLink
	pairs [][2]int
	uses  []int
	inner []int
}

// links is the links of one place, xs live and ys uploaded: each forced pair inside the place,
// each pair of free blocks of one written content, and, with edits counting or a container's
// children keeping some, each pair that may be an edit in place of blocks that a surplus of their
// content leaves over, once for each state of the caps its children's chains may hold, each worth
// its weight in that state (pairProfile). It charges the links from the counts before it builds
// any, so a place whose links pass the share allocates none of them: a content of a live and b
// uploaded copies has a*b, and an edit as many as the states.
func (m *readingMoves) links(xs, ys []int) *readingPlace {
	r := m.r
	var key [2]int
	if len(xs) > 0 && len(ys) > 0 {
		key = [2]int{xs[0], ys[0]}
		if place, known := m.places[key]; known {
			return place
		}
	}
	if !m.charge(len(xs) + len(ys)) {
		return nil
	}
	at := make(map[int]int, len(ys))
	byKey, byKind := map[int][]int{}, map[int][]int{}
	for index, y := range ys {
		at[y] = index
		if r.forcedBy[y] >= 0 {
			continue
		}
		key := r.next.key[y]
		byKey[key] = append(byKey[key], index)
		if m.nextFree[key] > m.liveFree[key] {
			byKind[r.next.kind[y]] = append(byKind[r.next.kind[y]], y)
		}
	}
	states := m.limits.states()
	units := 0
	for _, x := range xs {
		if r.forced[x] >= 0 {
			continue
		}
		key := r.live.key[x]
		if !r.live.idKey[x] {
			units += len(byKey[key]) * (r.live.end[x] - x)
		}
		if m.liveFree[key] > m.nextFree[key] {
			units += len(byKind[r.live.kind[x]]) * states
		}
	}
	if !m.charge(units * readingLinkCharge) {
		return nil
	}
	place := &readingPlace{}
	add := func(index, column, x, y int, weight readingValue, uses, inner int) {
		place.links = append(place.links, readingLink{i: index, j: column, weight: weight})
		place.pairs = append(place.pairs, [2]int{x, y})
		place.uses = append(place.uses, uses)
		place.inner = append(place.inner, inner)
	}
	for index, x := range xs {
		if y := r.forced[x]; y >= 0 {
			if column, inside := at[y]; inside {
				add(index, column, x, y, m.unchanged*m.scale, 0, -1)
			}
			continue
		}
		key := r.live.key[x]
		if !r.live.idKey[x] {
			for _, column := range byKey[key] {
				if y := ys[column]; m.fits(x, y) {
					weight := m.unchanged * m.scale
					if m.held != nil {
						weight -= m.held(x, y)
					}
					add(index, column, x, y, weight, 0, -1)
				}
			}
		}
		if m.liveFree[key] <= m.nextFree[key] {
			continue
		}
		for _, y := range byKind[r.live.kind[x]] {
			if !r.editable(x, y) {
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
				add(index, at[y], x, y, weight, uses, inner)
			}
		}
	}
	if len(xs) > 0 && len(ys) > 0 {
		m.places[key] = place
	}
	return place
}

// fits reports whether live x may be kept unchanged at uploaded y: each block below them is free,
// or forced to the block at its own place below y.
func (m *readingMoves) fits(x, y int) bool {
	r := m.r
	for offset := 1; offset < r.live.end[x]-x; offset++ {
		if held, to := r.forced[x+offset], r.forcedBy[y+offset]; held != y+offset && (held >= 0 || to >= 0) {
			return false
		}
	}
	return true
}

// pairProfile is what keeping live x at uploaded y as an edit in place is worth, by the state of
// the caps its children's chains hold: the edit's weight with the best chain of their children
// that holds exactly that state (readingNone where none does), nil where the share runs out.
func (m *readingMoves) pairProfile(x, y int) []readingValue {
	r := m.r
	pair := [2]int{x, y}
	if profile, known := m.profiles[pair]; known {
		return profile
	}
	base := m.scale
	if m.counted != nil {
		base += m.counted(x, y)
	}
	profile := make([]readingValue, m.limits.states())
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
	m.profiles[pair] = profile
	return profile
}

// tableOf is the best chains of the place of xs and ys by state (links, readingReadChains),
// charged before it reads them its localisation of the caps, the links times the states and its
// trees of the states by the columns.
func (m *readingMoves) tableOf(xs, ys []int) (*readingChainTable, *readingPlace, bool) {
	place := m.links(xs, ys)
	if place == nil || m.spent {
		return nil, nil, false
	}
	if table, known := m.tables[place]; known {
		return table, place, true
	}
	if !m.chargeLocal(place) {
		return nil, nil, false
	}
	local := readingLocalize(place.links, readingCaps{limits: m.limits, uses: place.uses})
	if !m.charge(local.states() * (len(place.links)*readingReadCharge + len(ys) + 1)) {
		return nil, nil, false
	}
	table := readingReadChains(len(xs), len(ys), place.links, local)
	m.tables[place] = table
	return table, place, true
}

// agreeAll records the partners of the part's live blocks over its best readings: each place's
// best chains in each state some best allocation of the caps among the places gives it
// (allocate), a place read in one state alone being certain to hold what all of them hold.
func (m *readingMoves) agreeAll(places [][2][]int) {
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
			}
		}
	}
}

// agree records the partners of the live blocks of one place over its best chains that hold
// exactly target: each free block a best chain skips, and each below it, is kept nowhere by that
// reading, each link a best chain holds keeps its live block at its uploaded one, each block below
// an unchanged pair at its own place, and an edit's children read their own best chains, in the
// state the edit's link gives them. It records, for the surplus, the free blocks a best chain
// edits; and where certain says every best reading holds the place in that state, each uploaded
// block every best chain holds a link of, which every best reading takes (taken), with the blocks
// below it where every such link is unchanged; the children of an edit every best chain holds, its
// two blocks in no other link, are certain too.
func (m *readingMoves) agree(xs, ys []int, target int, certain bool) {
	r := m.r
	table, place, ok := m.tableOf(xs, ys)
	if !ok || !m.charge(len(place.links)*table.states) {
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
		}
	}
}

// note records y among x's partners, keeping at most two distinct ones.
func (m *readingMoves) note(x, y int) {
	found := m.partners[x]
	if slices.Contains(found, y) || len(found) >= 2 {
		return
	}
	m.partners[x] = append(found, y)
}

// single reports whether every best reading the partners read keeps live x at uploaded y.
func (m *readingMoves) single(x, y int) bool {
	found := m.partners[x]
	return len(found) == 1 && found[0] == y
}

// mostEdited is the most edits in place of which one best reading's chains, of every place and
// of each edit's children, holds that bounded reports: each link's weight is scaled above every
// such count, and each such edit adds one, so the best readings of those weights, within the caps,
// are best readings holding the most of them.
func (m *readingMoves) mostEdited(places [][2][]int, bounded func(x, y int) bool) int {
	scale := readingValue(len(m.part.live) + 1)
	counting := m.r.newReadingMoves(m.part, m.left, m.caps)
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

// readingPlaceChoice is one place's links with the chain chosen in each state (readingChoice).
type readingPlaceChoice struct {
	place  *readingPlace
	choice *readingChoice
}

// choiceOf is the chains of one place chosen for the ids, one for each state of the caps: a best
// chain with the most ids carried (readingChooseChains, carried) and the most pairs adjacent, as
// the search counts them: a free pair whose blocks' previous siblings are paired, by a forced pair
// or by the chain. It answers false where the share runs out.
func (m *readingMoves) choiceOf(xs, ys []int) (readingPlaceChoice, bool) {
	r := m.r
	place := m.links(xs, ys)
	if place == nil || m.spent {
		return readingPlaceChoice{}, false
	}
	if !m.chargeLocal(place) {
		return readingPlaceChoice{}, false
	}
	local := readingLocalize(place.links, readingCaps{limits: m.limits, uses: place.uses})
	if !m.charge(local.states() * (len(place.links)*readingChooseCharge + len(ys) + 1)) {
		return readingPlaceChoice{}, false
	}
	// The links of each live block lie together, in the order of the place's rows (links), so the
	// links of a pair are found among its live block's.
	linksOf := make(map[int][2]int, len(xs))
	for from := 0; from < len(place.pairs); {
		to := from + 1
		for to < len(place.pairs) && place.pairs[to][0] == place.pairs[from][0] {
			to++
		}
		linksOf[place.pairs[from][0]] = [2]int{from, to}
		from = to
	}
	at := func(u, v int) []int {
		var found []int
		span := linksOf[u]
		for index := span[0]; index < span[1]; index++ {
			if place.pairs[index][1] == v {
				found = append(found, index)
			}
		}
		return found
	}
	previous := func(tree *readingTree, block int) int {
		if tree.sibling[block] == 0 {
			return -1
		}
		return tree.siblingsOf(tree.parent[block])[tree.sibling[block]-1]
	}
	carry, led, prior := make([]int, len(place.links)), make([]bool, len(place.links)), make([][]int, len(place.links))
	for index, pair := range place.pairs {
		x, y := pair[0], pair[1]
		carry[index] = m.carried(x, y, place.inner[index])
		if m.spent {
			return readingPlaceChoice{}, false
		}
		if r.forced[x] == y {
			continue
		}
		u, v := previous(r.live, x), previous(r.next, y)
		if u < 0 || v < 0 {
			continue
		}
		if led[index] = r.forced[u] == v; !led[index] {
			prior[index] = at(u, v)
		}
	}
	// Each link reads, in each state, every link that follows it as its blocks' previous
	// siblings' pair.
	followers := 0
	for _, before := range prior {
		followers += len(before)
	}
	if !m.charge(local.states() * followers) {
		return readingPlaceChoice{}, false
	}
	choice := readingChooseChains(len(ys), place.links, carry, led, prior, local)
	return readingPlaceChoice{place: place, choice: choice}, true
}

// chargeLocal charges a place's localisation of the caps (readingLocalize) and the part's profile
// of its chains (globalProfile): a read of each link's uses, and the part's states, which bound
// the place's own.
func (m *readingMoves) chargeLocal(place *readingPlace) bool {
	return m.charge(len(place.links) + 2*m.limits.states())
}

// pairsOf is the pairs of a place's chain chosen in state, with those of each edit's children.
func (m *readingMoves) pairsOf(chosen readingPlaceChoice, state int) [][2]int {
	var pairs [][2]int
	for _, index := range chosen.choice.chain(state) {
		pair := chosen.place.pairs[index]
		pairs = append(pairs, pair)
		pairs = append(pairs, m.insides[[3]int{pair[0], pair[1], chosen.place.inner[index]}]...)
	}
	return pairs
}

// chooseAll is the pairs of one best reading of the part: each place's chosen chain (choiceOf) in
// the state an allocation of the caps among the places gives it, that of the highest rank among
// them, with each place taking the least state among equal ones, from the first place on.
func (m *readingMoves) chooseAll(places [][2][]int) [][2]int {
	states := m.limits.states()
	choices := make([]readingPlaceChoice, len(places))
	for at, place := range places {
		chosen, ok := m.choiceOf(place[0], place[1])
		if !ok {
			return nil
		}
		choices[at] = chosen
	}
	if !m.charge(len(places) * states * states) {
		return nil
	}
	none := readingRank{weight: readingNone}
	best := make([][]readingRank, len(places)+1)
	given := make([][]int, len(places)+1)
	best[0] = make([]readingRank, states)
	for state := range states {
		best[0][state] = none
	}
	best[0][0] = readingRank{}
	for at, chosen := range choices {
		best[at+1], given[at+1] = make([]readingRank, states), make([]int, states)
		for state := range states {
			best[at+1][state], given[at+1][state] = none, -1
			for own := range states {
				rank := chosen.choice.rank(own)
				before := m.limits.difference(state, own)
				if rank.weight < 0 || before < 0 || best[at][before].weight < 0 {
					continue
				}
				if total := best[at][before].plus(rank); given[at+1][state] < 0 || total.above(best[at+1][state]) {
					best[at+1][state], given[at+1][state] = total, own
				}
			}
		}
	}
	state := -1
	for held, rank := range best[len(places)] {
		if rank.weight >= 0 && (state < 0 || rank.above(best[len(places)][state])) {
			state = held
		}
	}
	var pairs [][2]int
	for at := len(places); at > 0 && state >= 0; at-- {
		own := given[at][state]
		pairs = append(pairs, m.pairsOf(choices[at-1], own)...)
		state = m.limits.difference(state, own)
	}
	return pairs
}

// carried is how many ids keeping live x at uploaded y carries (carries): each block below an
// unchanged pair at its own place, and an edit's own with those of the pairs its children's
// chain chosen in the state inner keeps (choiceOf), which it records (insides).
func (m *readingMoves) carried(x, y, inner int) int {
	r, key := m.r, [3]int{x, y, inner}
	if r.live.end[x]-x == 1 && inner < 0 {
		if r.carries(x, y) {
			return 1
		}
		return 0
	}
	if count, known := m.carriedOf[key]; known {
		return count
	}
	count := 0
	if r.same(x, y) {
		for offset := range r.live.end[x] - x {
			if r.carries(x+offset, y+offset) {
				count++
			}
		}
	} else {
		if r.carries(x, y) {
			count++
		}
		if inner >= 0 {
			pair := [2]int{x, y}
			chosen, known := m.choices[pair]
			if !known {
				var ok bool
				if chosen, ok = m.choiceOf(r.live.children[x], r.next.children[y]); !ok {
					return 0
				}
				m.choices[pair] = chosen
			}
			inside := m.pairsOf(chosen, inner)
			m.insides[key] = inside
			for _, held := range inside {
				if !r.same(held[0], held[1]) && r.carries(held[0], held[1]) {
					count++
				}
			}
			for _, held := range inside {
				if r.same(held[0], held[1]) {
					for offset := range r.live.end[held[0]] - held[0] {
						if r.carries(held[0]+offset, held[1]+offset) {
							count++
						}
					}
				}
			}
		}
	}
	m.carriedOf[key] = count
	return count
}

// complete is the pairs of the free live blocks in one best reading: each pair of the chosen
// chains and each block below an unchanged pair at its own place, then each free block they leave
// paired, containers before leaves and each in document order, with the first copy of its content
// they leave on the upload side whose blocks are all still free, its descendants at their own
// places: an earlier block can have taken a block below that copy, and a leaf that took one below
// a copy of a container left over would keep that container from its own copy. The fill is
// greedy, not exact: it answers false where that reading keeps fewer blocks unchanged than the
// target, so a fill its order misses refuses the part rather than follow a reading that is not a
// best one.
func (m *readingMoves) complete(chosen [][2]int) (map[int]int, bool) {
	r, part := m.r, m.part
	if !m.charge(len(part.live) + len(part.next)) {
		return nil, false
	}
	pairs := make(map[int]int, len(part.live))
	taken := map[int]bool{}
	keep := func(x, y int) {
		pairs[x] = y
		taken[y] = true
		if r.same(x, y) {
			for offset := 1; offset < r.live.end[x]-x; offset++ {
				pairs[x+offset], taken[y+offset] = y+offset, true
			}
		}
	}
	for _, pair := range chosen {
		if r.forced[pair[0]] < 0 {
			keep(pair[0], pair[1])
		}
	}
	free := func(y int) bool {
		for block := y; block < r.next.end[y]; block++ {
			if taken[block] {
				return false
			}
		}
		return true
	}
	left := map[int][]int{}
	for _, j := range part.next {
		if !taken[j] {
			left[r.next.key[j]] = append(left[r.next.key[j]], j)
		}
	}
	target := 0
	for key, count := range m.liveFree {
		target += min(count, m.nextFree[key])
	}
	for _, leaves := range []bool{false, true} {
		for _, x := range part.live {
			if _, paired := pairs[x]; paired || r.live.idKey[x] || (len(r.live.children[x]) == 0) != leaves {
				continue
			}
			copies := left[r.live.key[x]]
			for len(copies) > 0 && !free(copies[0]) {
				copies = copies[1:]
			}
			if len(copies) > 0 {
				keep(x, copies[0])
				copies = copies[1:]
			}
			left[r.live.key[x]] = copies
		}
	}
	unchanged := 0
	for _, x := range part.live {
		if y, paired := pairs[x]; paired && r.same(x, y) {
			unchanged++
		} else if !paired {
			pairs[x] = -1
		}
	}
	return pairs, unchanged == target
}

// inOrder reports whether every best reading keeps live x's edit at uploaded y in order with
// every unchanged pair of its place (editInOrder): each forced pair of the place, and each copy
// under y's parent that a free block of x's parent could pair with where the best chains do not
// all hold that block at one place, keeps its order with the edit.
func (m *readingMoves) inOrder(x, y int) bool {
	r := m.r
	live, next := r.live, r.next
	q := next.parent[y]
	copies := map[int][]int{}
	for _, v := range next.siblingsOf(q) {
		if r.forcedBy[v] < 0 {
			copies[next.key[v]] = append(copies[next.key[v]], v)
		}
	}
	before := func(u, v int) bool {
		return (live.sibling[u] < live.sibling[x]) == (next.sibling[v] < next.sibling[y])
	}
	for _, u := range live.siblingsOf(live.parent[x]) {
		if u == x {
			continue
		}
		if v := r.forced[u]; v >= 0 {
			if next.parent[v] == q && !before(u, v) {
				return false
			}
			continue
		}
		if found := m.partners[u]; len(found) == 1 && found[0] >= 0 {
			if v := found[0]; !r.same(u, v) || next.parent[v] != q || before(u, v) {
				continue
			}
			return false
		}
		if !m.charge(len(copies[live.key[u]])) {
			return false
		}
		for _, v := range copies[live.key[u]] {
			if !before(u, v) {
				return false
			}
		}
	}
	return true
}

// settle gives each free live block that some best chain skips the copy every best reading then
// pairs it with, where there is one. A container content with as many free copies on each side is
// kept whole, every copy, by every best reading, since each copy's own block can be kept unchanged
// only at a copy of its content, so the copies of any content below them pair below them; where
// one free live and one free uploaded copy of a content kept every time are left outside such
// containers, every best reading pairs those two. Otherwise, where every other free copy of its
// content on its side is
// held by every best chain, each free uploaded copy of it but one is taken by every best reading
// (taken), that one is no other block's partner, and no chain holds the block elsewhere or edits
// it, every reading that skips the block pairs it with that copy, as the target asks, and each
// block below it at its own place. A content whose copies the best chains skip more than one of is
// settled by its matching over the places (settleMatched).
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
	// In document order, so a container settles before the blocks below it, which it settles.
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

// settleTo gives live x and each block below it uploaded y and the block at its own place below
// it, where x may be kept unchanged there and no best chain holds it elsewhere or edits it, and
// answers whether it did.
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

// settleMatched gives the free copies of one content key, as many on each side, the partners every
// best reading gives them, where the best chains hold each live copy at one uploaded copy alone,
// those partners are all the uploaded copies, one each, no chain edits a copy, and no best reading
// skips two copies (fewestHeld): a reading that skips a copy then holds every other copy at its
// partner, so the one uploaded copy it leaves is the skipped copy's partner, which its move takes,
// as the target asks.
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

// fewestHeld is the fewest links of key's content one best reading's chains hold: each link's
// weight is scaled above their number, and each link of the content kept unchanged takes one away,
// so the best readings of those weights are best readings holding the fewest. It answers false
// where the share runs out.
func (m *readingMoves) fewestHeld(places [][2][]int, key int) (int, bool) {
	scale := readingValue(len(m.part.live) + 1)
	counting := m.r.newReadingMoves(m.part, m.left, m.caps)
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

// anchor reports whether forced live x is a unique pair that every best strict chain reading its
// place holds.
func (m *readingMoves) anchor(x int) bool {
	r := m.r
	return len(r.liveOf[r.live.key[x]]) == 1 && len(r.nextOf[r.live.key[x]]) == 1 && !m.unheld[x]
}

// The charges of a place's chains, per link and state, each its time over a search step's, which
// is charged one and takes about 3 ns on a native machine: the best chains with their marks
// (readingReadChains and at) take about 75 ns a link, and a chosen chain (readingChooseChains)
// about 82 ns.
const (
	readingReadCharge   = 25
	readingChooseCharge = 27
)

// readingLinkCharge is what building one link of a place is charged, before any is built, so a
// place whose links pass the share allocates none of them: each takes about 30 ns, its weight,
// its pair and its states appended, measured as the chains are.
const readingLinkCharge = 10
