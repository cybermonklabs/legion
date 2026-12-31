package pmdoc

import "slices"

type readingSuffix struct {
	xs, ys         []int
	from, nextFrom int
	edit           int
	surplus        map[int]readingSurplus
}

type readingSurplus struct{ kind, live, next, right int }

func (r *readings) suffixOf(part *readingPart, a *readingAlign, edits bool) (readingSuffix, bool) {
	if len(part.live) == 0 || len(part.next) == 0 {
		return readingSuffix{}, false
	}
	live, next := r.live, r.next
	if !a.charge(len(part.live)) || !a.charge(len(part.next)) {
		return readingSuffix{}, false
	}
	p, q := live.parent[part.live[0]], next.parent[part.next[0]]
	if p >= 0 && r.forced[p] != q || p < 0 && q >= 0 {
		return readingSuffix{}, false
	}
	for _, i := range part.live {
		if live.parent[i] != p || live.end[i] != i+1 || edits && live.idKey[i] {
			return readingSuffix{}, false
		}
	}
	for _, j := range part.next {
		if next.parent[j] != q || next.end[j] != j+1 {
			return readingSuffix{}, false
		}
	}
	if edits && !r.childrenInScope(part, p, q, a) {
		return readingSuffix{}, false
	}
	xs, ys := live.siblingsOf(p), next.siblingsOf(q)
	if !a.charge(min(len(xs), len(ys))) || !a.charge(len(xs)) {
		return readingSuffix{}, false
	}
	edit, tail := -1, 0
	for ; tail < min(len(xs), len(ys)); tail++ {
		x, y := xs[len(xs)-1-tail], ys[len(ys)-1-tail]
		if r.forced[x] >= 0 || r.forcedBy[y] >= 0 {
			if r.forced[x] != y {
				break
			}
			continue
		}
		if live.key[x] == next.key[y] {
			continue
		}
		if !edits || edit >= 0 || !r.editable(x, y) {
			break
		}
		edit = len(xs) - 1 - tail
	}
	from := len(xs) - tail
	for from < len(xs) && r.forced[xs[from]] < 0 {
		from++
	}
	if from == len(xs) || from == 0 {
		return readingSuffix{}, false
	}
	if edit < from {
		edit = -1
	}
	nextFrom := from + len(ys) - len(xs)
	if !a.charge(from) {
		return readingSuffix{}, false
	}
	for _, x := range xs[:from] {
		if y := r.forced[x]; y >= 0 && next.parent[y] == q && next.sibling[y] >= nextFrom {
			return readingSuffix{}, false
		}
	}
	if !a.chargeProduct(2, len(xs)+len(ys)) {
		return readingSuffix{}, false
	}
	surplus := make(map[int]readingSurplus, len(xs)+len(ys))
	for at, x := range xs {
		if r.forced[x] >= 0 {
			continue
		}
		c := surplus[live.key[x]]
		c.kind = live.kind[x]
		if at < from {
			c.live++
		} else {
			c.right++
		}
		surplus[live.key[x]] = c
	}
	for at, y := range ys {
		if r.forcedBy[y] >= 0 {
			continue
		}
		c := surplus[next.key[y]]
		c.kind = next.kind[y]
		if at < nextFrom {
			c.next++
		} else {
			c.right--
		}
		surplus[next.key[y]] = c
	}
	if !a.charge(len(surplus)) {
		return readingSuffix{}, false
	}
	for _, c := range surplus {
		if c.live > c.next && c.right < 0 || c.live < c.next && c.right > 0 {
			return readingSuffix{}, false
		}
	}
	return readingSuffix{xs: xs, ys: ys, from: from, nextFrom: nextFrom, edit: edit, surplus: surplus}, true
}

func (r *readings) childrenInScope(part *readingPart, p, q int, a *readingAlign) bool {
	scope := r.scopeFor(part)
	if !a.charge(len(scope.groups)) || !a.charge(len(scope.nextGroups)) {
		return false
	}
	whole := func(groups [][]int, tree *readingTree, parent int) bool {
		for _, group := range groups {
			if tree.parent[group[0]] == parent {
				return len(group) == len(tree.siblingsOf(parent))
			}
		}
		return false
	}
	return whole(scope.groups, r.live, p) && whole(scope.nextGroups, r.next, q)
}

func (s *readingSuffix) leftOver(a *readingAlign) (most, own int, ok bool) {
	if !a.chargeProduct(2, len(s.surplus)) {
		return 0, 0, false
	}
	kinds := make(map[int][4]int, len(s.surplus))
	for _, c := range s.surplus {
		held := kinds[c.kind]
		if total := c.live - c.next + c.right; total > 0 {
			held[0] += min(c.live, total)
		} else {
			held[1] += min(c.next, -total)
		}
		if c.live > c.next {
			held[2] += c.live - c.next
		} else {
			held[3] += c.next - c.live
		}
		kinds[c.kind] = held
	}
	for _, held := range kinds {
		most += min(held[0], held[1])
		own += min(held[2], held[3])
	}
	return most, own, true
}

func (r *readings) cut(part *readingPart, left *int) bool {
	if !r.noEdits(part) {
		return false
	}
	a := readingAlign{readingMeter: readingMeter{left: *left}, r: r}
	defer func() { *left = a.left }()
	s, ok := r.suffixOf(part, &a, false)
	if !ok || !a.chargeProduct(6, len(s.xs)-s.from) || !a.chargeProduct(2, len(part.live)+len(part.next)) {
		return false
	}
	start := len(r.cutPairs)
	for at, x := range s.xs[s.from:] {
		if y := s.ys[s.nextFrom+at]; r.forced[x] < 0 && r.scope[x] == part.id && r.nextScope[y] == part.id {
			r.cutPairs = append(r.cutPairs, [2]int{x, y})
			r.forced[x], r.forcedBy[y] = y, x
			r.chosen[x], r.standing[x] = y, true
			if r.scopes != nil {
				r.searcher.match[x], r.searcher.inverse[y] = y, x
			}
		}
	}
	if len(r.cutPairs) == start {
		return false
	}
	part.live = slices.DeleteFunc(part.live, func(i int) bool { return r.forced[i] >= 0 })
	part.next = slices.DeleteFunc(part.next, func(j int) bool { return r.forcedBy[j] >= 0 })
	return true
}

func (r *readings) suffixStrict(part *readingPart, left *int) (*readingSet, bool) {
	if r.noEdits(part) {
		return nil, false
	}
	a := readingAlign{readingMeter: readingMeter{left: *left}, r: r}
	defer func() { *left = a.left }()
	s, ok := r.suffixOf(part, &a, true)
	if !ok {
		return nil, false
	}
	most := 0
	if s.edit >= 0 {
		var own int
		if most, own, ok = s.leftOver(&a); !ok || most > own {
			return nil, false
		}
	}
	if !a.charge(len(part.live) + len(part.next)) {
		return nil, false
	}
	live, next := r.live, r.next
	before, nextBefore := 0, 0
	for before < len(part.live) && live.sibling[part.live[before]] < s.from {
		before++
	}
	for nextBefore < len(part.next) && next.sibling[part.next[nextBefore]] < s.nextFrom {
		nextBefore++
	}
	held, nextHeld := part.live[before:], part.next[nextBefore:]
	if before == 0 || len(held) == 0 || len(held) != len(nextHeld) {
		return nil, false
	}
	scope := r.scopeFor(part)
	if !a.chargeProduct(2, len(held)) || !a.chargeProduct(2, len(scope.live)+len(scope.next)) {
		return nil, false
	}
	for at, x := range held {
		r.forced[x], r.forcedBy[nextHeld[at]] = nextHeld[at], x
	}
	r.restoreSearch(part)
	defer func() {
		for at, x := range held {
			r.forced[x], r.forcedBy[nextHeld[at]] = -1, -1
		}
		r.restoreSearch(part)
	}()
	prefix := &readingPart{id: part.id, live: part.live[:before:before], next: part.next[:nextBefore:nextBefore]}
	*left = a.left
	strict, ok := r.strictOf(prefix, left)
	a.left = *left
	if !ok {
		return nil, false
	}
	edited := 0
	if s.edit >= 0 {
		if !a.charge(len(prefix.live)) {
			return nil, false
		}
		edits := 0
		for at, x := range prefix.live {
			if y := strict.chosen[at]; y >= 0 && !r.same(x, y) {
				edits++
			}
		}
		if edits < most {
			return nil, false
		}
		edited = 1
	}
	if !a.chargeProduct(4, len(part.live)) {
		return nil, false
	}
	set := &readingSet{found: true, unchanged: strict.unchanged + len(held) - edited, edits: strict.edits + edited, moves: strict.moves,
		agreed: make([]int, len(part.live)), inEveryRun: make([]bool, len(part.live)), chosen: make([]int, len(part.live)), fixed: strict.fixed}
	copy(set.agreed, strict.agreed)
	copy(set.inEveryRun, strict.inEveryRun)
	copy(set.chosen, strict.chosen)
	for at, y := range nextHeld {
		set.agreed[before+at], set.inEveryRun[before+at], set.chosen[before+at] = y, true, y
	}
	return set, true
}
