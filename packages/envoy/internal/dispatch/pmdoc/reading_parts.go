package pmdoc

import "slices"

type readingPart struct {
	id         int
	live, next []int
	editFree   bool
}

type unionFind []int

func newUnionFind(size int) unionFind {
	parents := make(unionFind, size)
	for at := range parents {
		parents[at] = at
	}
	return parents
}

func (u unionFind) find(at int) int {
	for u[at] != at {
		u[at] = u[u[at]]
		at = u[at]
	}
	return at
}

func (u unionFind) union(a, b int) {
	if a, b = u.find(a), u.find(b); a != b {
		u[b] = a
	}
}

func (r *readings) parts() []*readingPart {
	live, next := r.live, r.next
	size := len(live.blocks)
	u := newUnionFind(size + len(next.blocks))
	firstLive, firstNext := make([]int, r.keys), make([]int, r.keys)
	for key := range r.keys {
		firstLive[key], firstNext[key] = -1, -1
	}
	for i, key := range live.key {
		if r.forced[i] >= 0 {
			continue
		}
		if firstLive[key] < 0 {
			firstLive[key] = i
		} else {
			u.union(firstLive[key], i)
		}
		if parent := live.parent[i]; parent >= 0 && r.forced[parent] < 0 {
			u.union(parent, i)
		}
	}
	for j, key := range next.key {
		if r.forcedBy[j] >= 0 {
			continue
		}
		if firstNext[key] < 0 {
			firstNext[key] = j
		} else {
			u.union(size+firstNext[key], size+j)
		}
		if parent := next.parent[j]; parent >= 0 && r.forcedBy[parent] < 0 {
			u.union(size+parent, size+j)
		}
	}
	for key := range r.keys {
		if firstLive[key] >= 0 && firstNext[key] >= 0 {
			u.union(firstLive[key], size+firstNext[key])
		}
	}
	liveRegion, nextRegion := make([]int, size), make([]int, len(next.blocks))
	for at := range liveRegion {
		liveRegion[at] = -1
	}
	for at := range nextRegion {
		nextRegion[at] = -1
	}
	r.regions(-1, -1, u, liveRegion, nextRegion)
	for p, q := range r.forced {
		if q >= 0 && len(live.children[p]) > 0 {
			r.regions(p, q, u, liveRegion, nextRegion)
		}
	}
	for i := range live.blocks {
		if parent := live.parent[i]; parent >= 0 && r.forced[parent] < 0 {
			liveRegion[i] = parent
		}
	}
	for j := range next.blocks {
		if parent := next.parent[j]; parent >= 0 && r.forcedBy[parent] < 0 {
			nextRegion[j] = size + parent
		}
	}
	for i, j := range r.forced {
		if j >= 0 && liveRegion[i] >= 0 && nextRegion[j] >= 0 {
			if parent := live.parent[i]; parent < 0 && next.parent[j] >= 0 || parent >= 0 && r.forced[parent] != next.parent[j] {
				u.union(liveRegion[i], nextRegion[j])
			}
		}
	}
	nextKinds := make(map[[2]int]bool)
	for _, siblings := range append([][]int{next.roots}, next.children...) {
		for at := 1; at < len(siblings); at++ {
			before, after := siblings[at-1], siblings[at]
			if r.forcedBy[before] < 0 && r.forcedBy[after] < 0 {
				nextKinds[[2]int{next.kind[before], next.kind[after]}] = true
			}
		}
	}
	for _, siblings := range append([][]int{live.roots}, live.children...) {
		for at := 1; at < len(siblings); at++ {
			before, after := siblings[at-1], siblings[at]
			if r.forced[before] < 0 && r.forced[after] < 0 && nextKinds[[2]int{live.kind[before], live.kind[after]}] {
				u.union(before, after)
			}
		}
	}
	r.scope = make([]int, size)
	byRoot := map[int]*readingPart{}
	var parts []*readingPart
	partOf := func(element int) *readingPart {
		root := u.find(element)
		part := byRoot[root]
		if part == nil {
			part = &readingPart{id: root}
			byRoot[root] = part
			parts = append(parts, part)
		}
		return part
	}
	for i := range live.blocks {
		r.scope[i] = -1
		switch {
		case r.forced[i] < 0:
			part := partOf(i)
			part.live = append(part.live, i)
			r.scope[i] = part.id
		case liveRegion[i] >= 0:
			r.scope[i] = u.find(liveRegion[i])
		}
	}
	r.nextScope = make([]int, len(next.blocks))
	for j := range next.blocks {
		r.nextScope[j] = -1
		switch {
		case r.forcedBy[j] < 0:
			part := partOf(size + j)
			part.next = append(part.next, j)
			r.nextScope[j] = part.id
		case nextRegion[j] >= 0:
			r.nextScope[j] = u.find(nextRegion[j])
		}
	}
	return slices.DeleteFunc(parts, func(part *readingPart) bool { return len(part.live) == 0 })
}

func (r *readings) regions(p, q int, u unionFind, liveRegion, nextRegion []int) {
	live, next := r.live, r.next
	size := len(live.blocks)
	xs, ys := live.siblingsOf(p), next.siblingsOf(q)
	kinds := map[int][]int{}
	for at, y := range ys {
		if r.forcedBy[y] < 0 {
			kinds[next.kind[y]] = append(kinds[next.kind[y]], at)
		}
	}
	lo, hi := make([]int, len(xs)), make([]int, len(xs))
	for at, x := range xs {
		lo[at], hi[at] = len(ys), -1
		switch y := r.forced[x]; {
		case y >= 0 && next.parent[y] == q:
			lo[at], hi[at] = next.sibling[y], next.sibling[y]
		case y < 0:
			if places := kinds[live.kind[x]]; len(places) > 0 {
				lo[at], hi[at] = places[0], places[len(places)-1]
			}
		}
	}
	suffixLo := make([]int, len(xs)+1)
	suffixLo[len(xs)] = len(ys)
	for at := len(xs) - 1; at >= 0; at-- {
		suffixLo[at] = min(suffixLo[at+1], lo[at])
	}
	rep := -1
	from := 0
	close := func(liveTo, nextTo, nextFrom int) {
		for _, x := range xs[from:liveTo] {
			if r.forced[x] < 0 {
				if rep < 0 {
					rep = x
				}
				u.union(rep, x)
			}
		}
		for _, y := range ys[nextFrom:nextTo] {
			if r.forcedBy[y] < 0 {
				if rep < 0 {
					rep = size + y
				}
				u.union(rep, size+y)
			}
		}
		for _, x := range xs[from:liveTo] {
			liveRegion[x] = rep
		}
		for _, y := range ys[nextFrom:nextTo] {
			nextRegion[y] = rep
		}
		rep, from = -1, liveTo
	}
	prefixHi, nextFrom := -1, 0
	for at := 1; at <= len(xs); at++ {
		prefixHi = max(prefixHi, hi[at-1])
		if at < len(xs) && prefixHi >= suffixLo[at] {
			continue
		}
		nextTo := prefixHi + 1
		if at == len(xs) {
			nextTo = len(ys)
		}
		close(at, nextTo, nextFrom)
		nextFrom = nextTo
	}
	if len(xs) == 0 {
		close(0, len(ys), 0)
	}
}

func (r *readings) placesOf(part *readingPart, charge func(int) bool) ([][2][]int, bool) {
	units, fits := readingProduct(int(^uint(0)>>1), 6, len(part.live)+len(part.next))
	if !fits {
		charge(-1)
		return nil, false
	}
	if !charge(units) {
		return nil, false
	}
	scope := r.scopeFor(part)
	units, fits = readingProduct(int(^uint(0)>>1), 2, len(scope.groups)+len(scope.nextGroups))
	if !fits {
		charge(-1)
		return nil, false
	}
	if !charge(units) {
		return nil, false
	}
	live, next := r.live, r.next
	liveGroups := make(map[int][]int, len(scope.groups))
	nextGroups := make(map[int][]int, len(scope.nextGroups))
	for _, group := range scope.groups {
		liveGroups[live.parent[group[0]]] = group
	}
	for _, group := range scope.nextGroups {
		nextGroups[next.parent[group[0]]] = group
	}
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
		places = append(places, [2][]int{liveGroups[p], nextGroups[q]})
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
		places = append(places, [2][]int{liveGroups[p], nextGroups[q]})
	}
	return places, true
}
