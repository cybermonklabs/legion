package cleangroups

import (
	"maps"
	"slices"
)

// Order prerequisites and migrations before considering reservations. If prerequisites force
// newer migrations first, renumbers reports the older stamps.
func (p *planner) landingOrder(set, required bitset) []int {
	left := set.members()
	if !required.empty() {
		slices.SortFunc(left, func(i, j int) int {
			switch {
			case required.has(i) == required.has(j):
				return i - j
			case required.has(i):
				return -1
			default:
				return 1
			}
		})
	}
	placed := newBitset(p.n)
	order := make([]int, 0, len(left))
	for len(left) > 0 {
		pick, fallback := -1, -1
		for k, i := range left {
			need := p.anc[i].clone()
			need.and(set)
			if !need.subsetOf(placed) {
				continue
			}
			if fallback < 0 {
				fallback = k
			}
			if p.oldestMigrations(i, left) {
				pick = k
				break
			}
		}
		if pick < 0 {
			pick = fallback
		}
		order = append(order, left[pick])
		placed.set(left[pick])
		left = slices.Delete(left, pick, pick+1)
	}
	return order
}

// oldestMigrations reports whether, in each directory i adds migrations to, no other member of
// left adds an older one.
func (p *planner) oldestMigrations(i int, left []int) bool {
	for dir, stamps := range p.migrations[i] {
		for _, j := range left {
			if other := p.migrations[j][dir]; j != i && len(other) > 0 && other[0] < stamps[0] {
				return false
			}
		}
	}
	return true
}

// renumbers lists the members of order, in order, whose migrations are not above the newest stamp
// of their directory before them, given newest, each directory's newest stamp before order lands,
// and from, the member that added it (none for the base). It moves both past order.
func (p *planner) renumbers(order []int, newest map[string]string, from map[string]int) []Renumber {
	out := []Renumber{}
	for _, i := range order {
		number := p.cands[i].Number
		for _, dir := range slices.Sorted(maps.Keys(p.migrations[i])) {
			stamps := p.migrations[i][dir]
			var low []string
			for _, stamp := range stamps {
				if stamp <= newest[dir] {
					low = append(low, stamp)
				}
			}
			if len(low) > 0 {
				out = append(out, Renumber{Number: number, Directory: dir, Stamps: low, Newest: newest[dir], NewestFrom: from[dir]})
			}
			if last := stamps[len(stamps)-1]; last > newest[dir] {
				newest[dir], from[dir] = last, number
			}
		}
	}
	return out
}
