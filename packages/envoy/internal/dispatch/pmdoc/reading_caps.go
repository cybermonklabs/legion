package pmdoc

import (
	"maps"
	"slices"
)

// The caps of the moves path. Its best chains are read place by place, and a copy that a place's
// chain edits weighs one there, while the same copy kept unchanged at a copy of another place is
// a move outside every chain, so the best chains may edit more copies of a content than the other
// side leaves over, and then keep fewer of them unchanged than the part's counts allow (target):
// those chains are no best readings. A best reading keeps the target, so it edits at most a content's surplus of
// its copies on the side that has more, and the readings that keep the target are exactly the
// chains that keep each such cap. A cap is the part's, not a place's: a content's copies may lie
// in several places, and inside containers whose children's chains spend the same count.
//
// So the chains carry the caps in their state, the uses they hold of each capped content, from
// 0 to its limit (readingLimits, readingChainTable). An edit of a capped copy uses one of it; a
// container's edit in place is one link for each state its children's chains may hold, worth the
// edit with the best children's chain holding exactly that state (pairProfile), and using that
// state with its own use. A place's best chain holding a state is then a best combination of the
// links' own weights and states, the children's chains included, as the chains of a place are
// without caps; and the part's best readings are the best allocation of the caps among its places
// (allocate): one chain from each, in states whose sum keeps every limit, of the greatest total.
// Within an allocation the places are independent, as they are without caps, so a block's
// partners are read in each place over its best chains in each state some best allocation gives
// it, and an edit's children in each state its links on those chains give them; every best
// reading is one of those combinations, and each of them is a best reading.
//
// A cap is read only where its content binds (binding): some best reading edits more of its
// copies than its surplus. The outermost binding contents are capped first (outermost), since a
// paragraph that is a cell's only child binds through its cell; the readings are then read again,
// and a content that still binds within its cap, or a new one that binds, is capped in turn, and
// the path refuses where a capped content binds again.

// readingCap bounds the edits in place of one content's copies on one side (live, else
// uploaded) to limit, the copies its surplus leaves over.
type readingCap struct {
	live       bool
	key, limit int
}

// takes reports whether pair is an edit in place of a copy of capped's content on its side.
func (capped readingCap) takes(r *readings, pair [2]int) bool {
	switch {
	case r.same(pair[0], pair[1]):
		return false
	case capped.live:
		return r.live.key[pair[0]] == capped.key
	}
	return r.next.key[pair[1]] == capped.key
}

// own is the state pair holds itself: a use of each capped content it edits a copy of.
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

// binding is the caps the surplus asks of the best readings: each content of which some best
// reading edits more copies, on either side, than the other side's copies leave over, so that it
// would keep fewer unchanged than the target, capped at that surplus. The blocks some best chain
// edits bound those any one edits, and where they pass the surplus, the most any best reading
// edits decides (mostEdited).
func (m *readingMoves) binding(places [][2][]int) []readingCap {
	var caps []readingCap
	for _, key := range slices.Sorted(maps.Keys(m.editedLive)) {
		if surplus := m.liveFree[key] - m.nextFree[key]; len(m.editedLive[key]) > surplus && m.mostEdited(places, func(x, _ int) bool { return m.r.live.key[x] == key }) > surplus {
			caps = append(caps, readingCap{live: true, key: key, limit: surplus})
		}
	}
	for _, key := range slices.Sorted(maps.Keys(m.editedNext)) {
		if surplus := m.nextFree[key] - m.liveFree[key]; len(m.editedNext[key]) > surplus && m.mostEdited(places, func(_, y int) bool { return m.r.next.key[y] == key }) > surplus {
			caps = append(caps, readingCap{key: key, limit: surplus})
		}
	}
	return caps
}

// outermost is the binding contents no free copy of which lies below a copy of another binding
// content of its side. It reads each side's part once, each block's ancestors once, charged one
// each, and answers nothing where the share runs out.
func (m *readingMoves) outermost(binding []readingCap) []readingCap {
	r := m.r
	inner := map[readingCap]bool{}
	for _, live := range []bool{true, false} {
		blocks, tree := m.part.live, r.live
		if !live {
			blocks, tree = m.part.next, r.next
		}
		keys := map[int]bool{}
		for _, capped := range binding {
			if capped.live == live {
				keys[capped.key] = true
			}
		}
		if len(keys) == 0 {
			continue
		}
		// above is the binding key the ancestors of a block hold, -1 for none and -2 for two.
		above := map[int]int{}
		var of func(block int) int
		of = func(block int) int {
			if known, ok := above[block]; ok {
				return known
			}
			if !m.charge(1) {
				return -1
			}
			held := -1
			if parent := tree.parent[block]; parent >= 0 {
				held = of(parent)
				switch key := tree.key[parent]; {
				case !keys[key] || held == key || held == -2:
				case held == -1:
					held = key
				default:
					held = -2
				}
			}
			above[block] = held
			return held
		}
		for _, block := range blocks {
			key := tree.key[block]
			if !keys[key] {
				continue
			}
			if held := of(block); held == -2 || held >= 0 && held != key {
				inner[readingCap{live: live, key: key}] = true
			}
		}
	}
	if m.spent {
		return nil
	}
	var outer []readingCap
	for _, capped := range binding {
		if !inner[readingCap{live: capped.live, key: capped.key}] {
			outer = append(outer, capped)
		}
	}
	return outer
}

// allocate is the best allocation of the caps among a part's places: the greatest total of one
// chain from each place, a chain holding exactly a state that profiles gives its value in (below
// zero where none does), in states whose sum keeps every limit; and, for each place, each state
// some best allocation gives it. It reads the best totals of the places before each place in each
// state and of those after it, so a place's state is in a best allocation where its value with
// the best of the two in states that keep the limits with it reaches the optimum. Each step reads
// the states that hold a value alone, charged their product, and it answers false where the share
// runs out.
func (m *readingMoves) allocate(profiles [][]readingValue) (readingValue, [][]bool, bool) {
	states := m.limits.states()
	held := func(values []readingValue) []int {
		var at []int
		for state, value := range values {
			if value >= 0 {
				at = append(at, state)
			}
		}
		return at
	}
	combine := func(totals, profile []readingValue) ([]readingValue, bool) {
		if !m.charge(states + len(totals) + len(profile)) {
			return nil, false
		}
		as, bs := held(totals), held(profile)
		if !m.charge(len(as) * len(bs)) {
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
	if !m.charge(states) {
		return 0, nil, false
	}
	empty := make([]readingValue, states)
	for state := range empty {
		empty[state] = readingNone
	}
	empty[0] = 0
	before, after := make([][]readingValue, len(profiles)+1), make([][]readingValue, len(profiles)+1)
	before[0], after[len(profiles)] = empty, empty
	var ok bool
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
	optimum := slices.Max(before[len(profiles)])
	allowed := make([][]bool, len(profiles))
	for at, profile := range profiles {
		others, ok := combine(before[at], after[at+1])
		if !ok {
			return 0, nil, false
		}
		owns, totals := held(profile), held(others)
		if !m.charge(len(owns) * len(totals)) {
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
