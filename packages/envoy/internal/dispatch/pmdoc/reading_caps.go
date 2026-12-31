package pmdoc

import (
	"maps"
	"math/bits"
	"slices"
)

type readingCap struct {
	live       bool
	key, limit int
}

func (capped readingCap) takes(r *readings, pair [2]int) bool {
	switch {
	case r.same(pair[0], pair[1]):
		return false
	case capped.live:
		return r.live.key[pair[0]] == capped.key
	}
	return r.next.key[pair[1]] == capped.key
}

func (m *readingMoves) own(pair [2]int) int {
	state, radix := 0, 1
	for at, capped := range m.caps {
		if capped.takes(m.r, pair) {
			state += radix
		}
		radix *= m.limits[at] + 1
	}
	return state
}

func (m *readingMoves) binding(places [][2][]int) []readingCap {
	if !m.chargeProduct(len(m.editedLive), 2) || !m.chargeProduct(len(m.editedNext), 2) ||
		!m.chargeProduct(len(m.editedLive), bits.Len(uint(len(m.editedLive)))+1) ||
		!m.chargeProduct(len(m.editedNext), bits.Len(uint(len(m.editedNext)))+1) {
		return nil
	}
	var caps []readingCap
	for _, key := range slices.Sorted(maps.Keys(m.editedLive)) {
		surplus := m.liveFree[key] - m.nextFree[key]
		if len(m.editedLive[key]) <= surplus {
			continue
		}
		edits := m.mostEdited(places, func(x, _ int) bool { return m.r.live.key[x] == key })
		if m.spent {
			return nil
		}
		if edits > surplus {
			caps = append(caps, readingCap{live: true, key: key, limit: surplus})
		}
	}
	for _, key := range slices.Sorted(maps.Keys(m.editedNext)) {
		surplus := m.nextFree[key] - m.liveFree[key]
		if len(m.editedNext[key]) <= surplus {
			continue
		}
		edits := m.mostEdited(places, func(_, y int) bool { return m.r.next.key[y] == key })
		if m.spent {
			return nil
		}
		if edits > surplus {
			caps = append(caps, readingCap{key: key, limit: surplus})
		}
	}
	return caps
}

func (m *readingMoves) outermost(binding []readingCap) []readingCap {
	if !m.chargeProduct(len(binding), 3) {
		return nil
	}
	keys := make(map[readingCap]bool, len(binding))
	for _, capped := range binding {
		keys[readingCap{live: capped.live, key: capped.key}] = true
	}
	inner := map[readingCap]bool{}
	for _, live := range []bool{true, false} {
		blocks, tree := m.part.live, m.r.live
		if !live {
			blocks, tree = m.part.next, m.r.next
		}
		if !m.charge(len(blocks)) {
			return nil
		}
		above := map[int]int{}
		var of func(block int) (int, bool)
		of = func(block int) (int, bool) {
			if known, ok := above[block]; ok {
				return known, true
			}
			if !m.charge(3) {
				return -1, false
			}
			held := -1
			if parent := tree.parent[block]; parent >= 0 {
				var ok bool
				if held, ok = of(parent); !ok {
					return -1, false
				}
				switch key := tree.key[parent]; {
				case !keys[readingCap{live: live, key: key}] || held == key || held == -2:
				case held == -1:
					held = key
				default:
					held = -2
				}
			}
			above[block] = held
			return held, true
		}
		for _, block := range blocks {
			key := tree.key[block]
			if !keys[readingCap{live: live, key: key}] {
				continue
			}
			held, ok := of(block)
			if !ok {
				return nil
			}
			if held == -2 || held >= 0 && held != key {
				inner[readingCap{live: live, key: key}] = true
			}
		}
	}
	outer := make([]readingCap, 0, len(binding))
	for _, capped := range binding {
		if !inner[readingCap{live: capped.live, key: capped.key}] {
			outer = append(outer, capped)
		}
	}
	return outer
}

func (m *readingMoves) allocate(profiles [][]readingValue) (readingValue, [][]bool, bool) {
	states, ok := m.states()
	if !ok || !m.charge(states) || !m.chargeProduct(len(profiles)+1, 2) || !m.charge(len(profiles)) {
		return 0, nil, false
	}
	held := func(values []readingValue) ([]int, bool) {
		if !m.chargeProduct(len(values), 2) {
			return nil, false
		}
		at := make([]int, 0, len(values))
		for state, value := range values {
			if value >= 0 {
				at = append(at, state)
			}
		}
		return at, true
	}
	combine := func(totals, profile []readingValue) ([]readingValue, bool) {
		as, ok := held(totals)
		if !ok {
			return nil, false
		}
		bs, ok := held(profile)
		if !ok || !m.charge(states) || !m.chargeProduct(len(as), len(bs), len(m.limits)+1) {
			return nil, false
		}
		result := make([]readingValue, states)
		for state := range result {
			result[state] = readingNone
		}
		for _, a := range as {
			for _, b := range bs {
				if state := m.limits.sum(a, b); state >= 0 {
					result[state] = max(result[state], totals[a]+profile[b])
				}
			}
		}
		return result, true
	}
	empty := make([]readingValue, states)
	for state := range empty {
		empty[state] = readingNone
	}
	empty[0] = 0
	before, after := make([][]readingValue, len(profiles)+1), make([][]readingValue, len(profiles)+1)
	before[0], after[len(profiles)] = empty, empty
	for at, profile := range profiles {
		if before[at+1], ok = combine(before[at], profile); !ok {
			return 0, nil, false
		}
	}
	for at := len(profiles) - 1; at >= 0; at-- {
		if after[at], ok = combine(after[at+1], profiles[at]); !ok {
			return 0, nil, false
		}
	}
	if !m.charge(states) {
		return 0, nil, false
	}
	optimum := slices.Max(before[len(profiles)])
	allowed := make([][]bool, len(profiles))
	for at, profile := range profiles {
		others, ok := combine(before[at], after[at+1])
		if !ok {
			return 0, nil, false
		}
		owns, ok := held(profile)
		if !ok {
			return 0, nil, false
		}
		totals, ok := held(others)
		if !ok || !m.charge(states) || !m.chargeProduct(len(owns), len(totals), len(m.limits)+1) {
			return 0, nil, false
		}
		allowed[at] = make([]bool, states)
		for _, own := range owns {
			for _, state := range totals {
				if m.limits.sum(own, state) >= 0 && others[state]+profile[own] == optimum {
					allowed[at][own] = true
				}
			}
		}
	}
	return optimum, allowed, true
}
