package pmdoc

import "slices"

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
	defer func(start int) { r.linkIndex.candidates = r.linkIndex.candidates[:start] }(len(r.linkIndex.candidates))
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
				if y := ys[column]; leaf || m.fitsWithin(x, y) {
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
	if !m.chargeWalk(r.live.end[x] - x - 1) {
		return false
	}
	for offset := 1; offset < r.live.end[x]-x; offset++ {
		m.walks.visit()
		if !r.fitsAt(x, y, offset) {
			m.walks.end()
			return false
		}
	}
	m.walks.end()
	return true
}

func (m *readingMoves) fitsWithin(x, y int) bool {
	r := m.r
	for offset := 1; offset < r.live.end[x]-x; offset++ {
		if !r.fitsAt(x, y, offset) {
			return false
		}
	}
	return true
}

func (r *readings) fitsAt(x, y, offset int) bool {
	held, to := r.forced[x+offset], r.forcedBy[y+offset]
	return held == y+offset || held < 0 && to < 0
}
