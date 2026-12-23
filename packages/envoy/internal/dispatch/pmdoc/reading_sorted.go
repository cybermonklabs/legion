package pmdoc

import "slices"

// Readings in order. Each reading keeps at most every copy of a content that one side holds as
// many times as the other unchanged (unchanged, summed over the contents), and, with that many,
// at most as many edits in place of each kind as the free blocks of that kind it leaves on the
// side that has fewer (edits). Where some reading of a part that keeps each of its pairs in order
// under its parent's match, a forced pair under a free container included, reaches both, every
// best reading of the part does and moves nothing, since nothing ranks above it; so each best
// reading keeps every pair in order, and they are the alignments of each place's children that
// keep the most blocks unchanged, then edited in place: a weighted longest common subsequence,
// read between the forced pairs, which every such alignment keeps, and inside each container
// edited in place over its children the same way. They are the strict readings; the loose ones,
// which may only take stand-ins away, are read from each run of each place (loose), not searched.

// readingValue is what an alignment keeps, unchanged above edited in place, in one number.
type readingValue int64

const readingNone readingValue = -1 << 62

// readingAlign is one part's alignment of its places in order.
type readingAlign struct {
	r      *readings
	weight readingValue
	// slack bounds how far an alignment that keeps the most pairs runs from the diagonal: no
	// further than the blocks it leaves unpaired on the side it moves along.
	liveSlack, nextSlack int
	left                 int
	values               map[[2]int]readingValue
	// partners is each live block's uploaded blocks over the best alignments, one entry per
	// distinct one at most two, with -1 for an alignment that keeps it nowhere; inside is, for
	// each changed container pair on a best alignment, the alignment of its children gap chose,
	// and carriedOf the ids each pair carries (carried).
	partners  map[int][]int
	inside    map[[2]int][][2]int
	carriedOf map[[2]int]int
	spent     bool
}

// sorted decides part where some reading in order reaches the most it can keep, within share of
// the budget, answering false where none does, or where the share runs out. Then the strict
// readings are its best alignments in order, and a block stands in where they all keep it at one
// block and the loose readings do too (loose).
func (r *readings) sorted(part *readingPart, share int) bool {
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
	// The free blocks of a content beyond the other side's count are the ones a reading that
	// keeps the most unchanged leaves over: which copies those are is the reading's, but how many
	// of each type is not.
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
	a := &readingAlign{
		r: r, weight: readingValue(len(part.live) + 1),
		liveSlack: len(part.live) - pairs, nextSlack: len(part.next) - pairs,
		left: share, values: map[[2]int]readingValue{}, partners: map[int][]int{},
		inside: map[[2]int][][2]int{}, carriedOf: map[[2]int]int{},
	}
	if a.liveSlack < 0 || a.nextSlack < 0 {
		return false
	}
	target := readingValue(unchanged)*a.weight + readingValue(edits)
	total := readingValue(0)
	var places [][2][]int
	for _, group := range r.placesOf(part) {
		value, _, ok := a.place(group[0], group[1], true)
		if !ok {
			r.a.spend(share - a.left)
			return false
		}
		total += value
		places = append(places, group)
	}
	if a.spent || total != target {
		r.a.spend(share - a.left)
		return false
	}
	var chosen [][2]int
	for _, group := range places {
		_, trace, _ := a.place(group[0], group[1], false)
		chosen = append(chosen, trace...)
	}
	// An alignment pairs a free container only where that keeps the most, so the one gap chose
	// can leave a container unpaired, or paired elsewhere, whose forced child then moves to
	// another parent, which a reading that edits it in place there does not.
	if !a.charge(2 * len(r.live.blocks)) {
		r.a.spend(share - a.left)
		return false
	}
	match := slices.Clone(r.forced)
	a.choose(chosen, match)
	for i, j := range r.forced {
		if p := live.parent[i]; j >= 0 && r.scope[i] == part.id && p >= 0 && r.forced[p] < 0 && match[p] != next.parent[j] {
			r.a.spend(share - a.left)
			return false
		}
	}
	var moved map[int]bool
	var refused []int
	ok := !a.spent
	if ok && edits > 0 {
		moved, refused, ok = a.loose(places)
	}
	r.a.spend(share - a.left)
	if !ok || a.spent {
		return false
	}
	r.refused = append(r.refused, refused...)
	for _, i := range part.live {
		r.standing[i] = len(a.partners[i]) == 1 && !moved[i]
	}
	a.choose(chosen, r.chosen)
	return true
}

// choose records in match an alignment gap chose, the one best reading the ids follow (chosen):
// each of its pairs, each block below an unchanged pair at its own place, and inside each changed
// container the alignment its children took.
func (a *readingAlign) choose(pairs [][2]int, match []int) {
	r := a.r
	for _, pair := range pairs {
		x, y := pair[0], pair[1]
		match[x] = y
		switch {
		case y < 0:
		case r.live.key[x] == r.next.key[y] && !r.live.idKey[x]:
			for offset := 1; offset < r.live.end[x]-x; offset++ {
				match[x+offset] = y + offset
			}
		default:
			a.choose(a.inside[pair], match)
		}
	}
}

// placesOf is the places of part: for each pair of parents, forced or both roots, that holds a
// free block of part, its live children and its uploaded children that part's scope holds.
func (r *readings) placesOf(part *readingPart) [][2][]int {
	live, next := r.live, r.next
	seen := map[int]bool{}
	var places [][2][]int
	for _, i := range part.live {
		p := live.parent[i]
		if p >= 0 && r.forced[p] < 0 || seen[p] {
			continue
		}
		seen[p] = true
		q := -1
		if p >= 0 {
			q = r.forced[p]
		}
		var xs, ys []int
		for _, x := range live.siblingsOf(p) {
			if r.scope[x] == part.id {
				xs = append(xs, x)
			}
		}
		for _, y := range next.siblingsOf(q) {
			if r.nextScope[y] == part.id {
				ys = append(ys, y)
			}
		}
		places = append(places, [2][]int{xs, ys})
	}
	for _, j := range part.next {
		q := next.parent[j]
		if q >= 0 && r.forcedBy[q] < 0 {
			continue
		}
		p := -1
		if q >= 0 {
			p = r.forcedBy[q]
		}
		if seen[p] {
			continue
		}
		seen[p] = true
		var xs, ys []int
		for _, x := range live.siblingsOf(p) {
			if r.scope[x] == part.id {
				xs = append(xs, x)
			}
		}
		for _, y := range next.siblingsOf(q) {
			if r.nextScope[y] == part.id {
				ys = append(ys, y)
			}
		}
		places = append(places, [2][]int{xs, ys})
	}
	return places
}

// place aligns one place's children, xs live and ys uploaded, in order: where each forced pair
// among them pairs inside them in order, the free blocks between two forced pairs align as a gap,
// and where they do not, the place aligns only where its free blocks form one stretch (stretch).
// With value it answers the most the place keeps; without, it records the partners of its blocks
// over the best alignments, and answers one of those alignments of its free blocks (gap).
func (a *readingAlign) place(xs, ys []int, value bool) (readingValue, [][2]int, bool) {
	r := a.r
	if !a.ordered(xs, ys) {
		return a.stretch(xs, ys, value)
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
				a.note(xs[index], y)
				a.below(xs[index], y)
			}
		}
		gap, trace, ok := a.gap(xs[fromX:min(index, len(xs))], ys[fromY:to], value)
		if !ok {
			return 0, nil, false
		}
		total += gap
		chosen = append(chosen, trace...)
		fromX, fromY = index+1, to+1
	}
	return total, chosen, true
}

// stretch aligns a place whose forced pairs stand out of order, where its free children form one
// stretch: a run of the live parent's children and a run of the uploaded parent's children, every
// other child of both parents forced, and every free child of a stretch a leaf. Each kept pair of a
// reading is in one of four sets: live before the stretch and kept before it on the upload side
// (B1) or after it (B2), and live after it and kept before it (A1) or after it (A2). An increasing
// run through the stretch holds only B1, stretch and A2 pairs, so its longest is the longest run of
// B1, of the stretch's pairs and of A2; one that misses the stretch holds at most the longest run
// of B1, of A2, and every pair of B2 and A1, the crossers. These sets are of forced pairs, which
// every reading keeps. So where an alignment of the stretch in order keeps more pairs unchanged
// than there are crossers, every best reading keeps the stretch in order: a run that misses the
// stretch leaves each of those pairs out, more moves than the crossers the reading in order
// leaves out, and a run through it that does not keep it in order leaves out at least one of
// them, since an edit is in its run, which costs a move the reading in order does not make. A
// reading that keeps a free block of the stretch in another parent moves it too. So the best
// readings of the place are the best alignments of the stretch in order (gap), and the
// stretch's pairs are leaves, so a pair of them counts once in the alignment's value.
func (a *readingAlign) stretch(xs, ys []int, value bool) (readingValue, [][2]int, bool) {
	r := a.r
	live, next := r.live, r.next
	if len(xs) == 0 || len(ys) == 0 {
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
	// run is the one run of free children of a parent, each a leaf of the place, or false.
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

// note records y among x's partners.
func (a *readingAlign) note(x, y int) {
	found := a.partners[x]
	for _, held := range found {
		if held == y {
			return
		}
	}
	if len(found) < 2 {
		a.partners[x] = append(found, y)
	}
}

// below records the partners of the blocks below a pair kept unchanged, each at its own place.
func (a *readingAlign) below(x, y int) {
	live := a.r.live
	if live.key[x] != a.r.next.key[y] || live.idKey[x] {
		return
	}
	for offset := 1; offset < live.end[x]-x; offset++ {
		a.note(x+offset, y+offset)
	}
}

// nowhere records that a best alignment keeps x, and each block below it, nowhere.
func (a *readingAlign) nowhere(x int) {
	for block := x; block < a.r.live.end[x]; block++ {
		a.note(block, -1)
	}
}

// pairValue is what keeping live x at uploaded y keeps in order: x and every block below it where
// their content is the same, and else one edit in place with what the alignment of their children
// keeps; readingNone where the two cannot pair in order, which they cannot where a forced child of
// either pairs with a child of another parent: that pair would then move.
func (a *readingAlign) pairValue(x, y int) readingValue {
	r := a.r
	live, next := r.live, r.next
	if r.forced[x] >= 0 || r.forcedBy[y] >= 0 || live.kind[x] != next.kind[y] {
		return readingNone
	}
	key := [2]int{x, y}
	if value, known := a.values[key]; known {
		return value
	}
	value := readingNone
	switch {
	case live.key[x] == next.key[y] && !live.idKey[x]:
		size := live.end[x] - x
		value = readingValue(size) * a.weight
		for offset := range size {
			if r.forced[x+offset] >= 0 || r.forcedBy[y+offset] >= 0 {
				value = readingNone
				break
			}
		}
	case !r.editable(x, y):
	case len(live.children[x]) == 0 && len(next.children[y]) == 0:
		value = 1
	case !a.childrenPairWithin(x, y):
	default:
		if inside, _, ok := a.place(live.children[x], next.children[y], true); ok {
			value = inside + 1
		}
	}
	a.values[key] = value
	return value
}

// childrenPairWithin reports whether each forced child of live x pairs with a child of uploaded y,
// and each forced child of y with a child of x.
func (a *readingAlign) childrenPairWithin(x, y int) bool {
	r := a.r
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

// gap aligns the free blocks xs and ys between two forced pairs by a weighted longest common
// subsequence in a band about the diagonal, the slack's width: with value it answers the most it
// keeps, and without, it records each block's partners over the best alignments, from the best
// alignment of each prefix (forward) and of each suffix (backward), and answers one of them: the
// one that pairs each block as soon as a best alignment of the suffix can, each live block with
// its uploaded block or -1, and keeps, for each changed container on a best alignment, the same
// alignment of its children (inside).
func (a *readingAlign) gap(xs, ys []int, value bool) (readingValue, [][2]int, bool) {
	if len(xs) == 0 {
		return 0, nil, true
	}
	if len(ys) == 0 {
		if value {
			return 0, nil, true
		}
		chosen := make([][2]int, len(xs))
		for at, x := range xs {
			a.nowhere(x)
			chosen[at] = [2]int{x, -1}
		}
		return 0, chosen, true
	}
	low, high := -a.nextSlack, a.liveSlack
	if len(xs)-len(ys) < low || len(xs)-len(ys) > high {
		return 0, nil, false
	}
	width := high - low + 1
	cells := (len(xs) + 1) * width
	if cells > a.left {
		a.spent = true
		return 0, nil, false
	}
	a.left -= cells
	// cell is the index of (i, j) in a table of rows i, each holding the band of j from i-high to
	// i-low, or -1 outside it.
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
			if i > 0 {
				best = max(best, get(forward, i-1, j))
			}
			if j > 0 {
				best = max(best, get(forward, i, j-1))
			}
			if i > 0 && j > 0 {
				if before := get(forward, i-1, j-1); before > readingNone {
					if pair := a.pairValue(xs[i-1], ys[j-1]); pair > readingNone {
						best = max(best, before+pair)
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
			if i < len(xs) {
				best = max(best, get(backward, i+1, j))
			}
			if j < len(ys) {
				best = max(best, get(backward, i, j+1))
			}
			if i < len(xs) && j < len(ys) {
				if after := get(backward, i+1, j+1); after > readingNone {
					if pair := a.pairValue(xs[i], ys[j]); pair > readingNone {
						best = max(best, pair+after)
					}
				}
			}
			backward[cell(i, j)] = best
		}
	}
	for i := range xs {
		for j := max(0, i-high); j <= min(len(ys), i-low); j++ {
			before := get(forward, i, j)
			if before <= readingNone {
				continue
			}
			if after := get(backward, i+1, j); after > readingNone && before+after == optimum {
				a.nowhere(xs[i])
			}
			if j < len(ys) {
				pair := a.pairValue(xs[i], ys[j])
				if after := get(backward, i+1, j+1); pair > readingNone && after > readingNone && before+pair+after == optimum {
					a.note(xs[i], ys[j])
					a.below(xs[i], ys[j])
					if a.r.live.key[xs[i]] != a.r.next.key[ys[j]] && len(a.r.live.children[xs[i]]) > 0 {
						_, inside, _ := a.place(a.r.live.children[xs[i]], a.r.next.children[ys[j]], false)
						a.inside[[2]int{xs[i], ys[j]}] = inside
					}
				}
			}
		}
	}
	// steps calls take with each step of a best alignment from cell (i, j), in the order a tie
	// takes them: a pair first, then past the live block, then past the uploaded block, and with
	// the ids the step carries.
	steps := func(i, j int, take func(i, j, carried int)) {
		here := get(backward, i, j)
		if here <= readingNone {
			return
		}
		if i < len(xs) && j < len(ys) {
			pair := a.pairValue(xs[i], ys[j])
			if after := get(backward, i+1, j+1); pair > readingNone && after > readingNone && pair+after == here {
				take(i+1, j+1, a.carried(xs[i], ys[j]))
			}
		}
		if i < len(xs) && get(backward, i+1, j) == here {
			take(i+1, j, 0)
		}
		if j < len(ys) && get(backward, i, j+1) == here {
			take(i, j+1, 0)
		}
	}
	// most is, from each cell, the most ids a best alignment of the suffix carries.
	most := make([]int, cells)
	for i := len(xs); i >= 0; i-- {
		for j := min(len(ys), i-low); j >= max(0, i-high); j-- {
			steps(i, j, func(toI, toJ, carried int) { most[cell(i, j)] = max(most[cell(i, j)], carried+most[cell(toI, toJ)]) })
		}
	}
	chosen := make([][2]int, 0, len(xs))
	for i, j := 0, 0; i < len(xs) || j < len(ys); {
		nextI, nextJ := -1, -1
		steps(i, j, func(toI, toJ, carried int) {
			if nextI < 0 && carried+most[cell(toI, toJ)] == most[cell(i, j)] {
				nextI, nextJ = toI, toJ
			}
		})
		switch {
		case nextI > i && nextJ > j:
			chosen = append(chosen, [2]int{xs[i], ys[j]})
		case nextI > i:
			chosen = append(chosen, [2]int{xs[i], -1})
		}
		i, j = nextI, nextJ
	}
	return optimum, chosen, !a.spent
}

// carried is how many ids keeping live x at uploaded y carries (carries): each block below an
// unchanged pair at its own place, and a changed container's own with those of the alignment of
// its children gap chose (inside).
func (a *readingAlign) carried(x, y int) int {
	pair := [2]int{x, y}
	if count, known := a.carriedOf[pair]; known {
		return count
	}
	r, count := a.r, 0
	if r.live.key[x] == r.next.key[y] {
		for offset := range r.live.end[x] - x {
			if r.carries(x+offset, y+offset) {
				count++
			}
		}
	} else {
		if r.carries(x, y) {
			count++
		}
		for _, inside := range a.inside[pair] {
			if inside[1] >= 0 {
				count += a.carried(inside[0], inside[1])
			}
		}
	}
	a.carriedOf[pair] = count
	return count
}

// ordered reports whether each forced pair among a place's children, xs live and ys uploaded,
// pairs inside them in order.
func (a *readingAlign) ordered(xs, ys []int) bool {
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

// charge spends units of the share, answering false and spent where it runs out.
func (a *readingAlign) charge(units int) bool {
	if units > a.left {
		a.spent = true
		return false
	}
	a.left -= units
	return true
}
