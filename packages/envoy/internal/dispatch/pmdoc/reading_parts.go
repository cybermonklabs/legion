package pmdoc

import "slices"

// The parts of the free blocks. A reading can pair a free live block only with a free uploaded
// block of its content, anywhere, or of its kind under its parent's match, so two blocks that no
// chain of such candidates joins are decided apart, and so are the blocks of two places that no
// reading's pairs connect. Among a parent pair's children, a cut between live index a and uploaded
// index b is clean where every pair a reading could make there, forced or a candidate of a free
// block, has its live block before a exactly where its uploaded block is before b: no reading then
// crosses it, so each reading's moves there are the sum of the moves of the two sides, since a
// longest run of a sum is the sum of the two sides' longest runs. A part is the free blocks that
// candidates, a clean cut's region, a container and its children, or a forced pair that moves
// between two regions join; its readings are read alone, and its moves counted over the pairs
// whose live block it holds (scope).

// readingPart is one part of the free blocks: its free live and uploaded blocks in document order.
type readingPart struct {
	id         int
	live, next []int
}

// unionFind joins the blocks of both trees, the live ones first.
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

// parts joins the free blocks into parts and records, for each live block, the part that counts
// its pair (scope), -1 for a block of a region no free block lies in.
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
	// region is the element standing for each block's region of its parent pair's children, or
	// for a block under a free container that container, -1 for a region no free block lies in.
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
	// A forced pair that moves between two places joins them: the run count of a move reads the
	// kept blocks on both sides.
	for i, j := range r.forced {
		if j >= 0 && liveRegion[i] >= 0 && nextRegion[j] >= 0 {
			if parent := live.parent[i]; parent < 0 && next.parent[j] >= 0 || parent >= 0 && r.forced[parent] != next.parent[j] {
				u.union(liveRegion[i], nextRegion[j])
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

// regions cuts the children of live parent p and uploaded parent q, paired or both roots, at each
// clean cut, joining the free blocks of each region and recording each child's region.
func (r *readings) regions(p, q int, u unionFind, liveRegion, nextRegion []int) {
	live, next := r.live, r.next
	size := len(live.blocks)
	xs, ys := live.siblingsOf(p), next.siblingsOf(q)
	// kinds is the places of the free uploaded children of each type, in order.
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
	// An uploaded child forced to a live child of p is a pair too, which the live side read.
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
