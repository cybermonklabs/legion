package cleangroups

import (
	"cmp"
	"maps"
	"slices"
)

// landingOrder is set in landing order: each member after every member of set it must land
// after; then, of the members that may come next, the first by rank and number whose oldest
// migration in each directory is older than that of every member still to come that adds to
// the directory, or, where no member is so, the first by rank and number, which then needs a new
// stamp (renumbers).
func (p *planner) landingOrder(set bitset) []int {
	left := set.members()
	slices.SortFunc(left, func(a, b int) int {
		return cmp.Or(cmp.Compare(p.cands[a].Rank, p.cands[b].Rank), cmp.Compare(p.cands[a].Number, p.cands[b].Number))
	})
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
