package cleangroups

import (
	"math/bits"
	"slices"
)

// A problem is one round's choice among its candidates, indexed by rank, then number.
// The caller supplies compatible, feasible requirements.
type problem struct {
	adj      []bitset // adj[i]: the candidates i conflicts with
	anc      []bitset // anc[i]: every candidate i must land after, transitively, within the problem
	required bitset
}

// limits bound the solver's work in steps rather than in time.
type limits struct {
	exactNodes int
	swapSteps  int
}

// Part is one connected part of a round's graph, as the solver met it.
type Part struct {
	Candidates int    `json:"candidates"`
	Chosen     int    `json:"chosen"`
	Method     Method `json:"method"`
}

// Method is how the solver chose a part's set (Part.Method).
type Method string

const (
	MethodExact       Method = "exact"
	MethodApproximate Method = "approximate"
)

// Each connected part is independent: cardinalities add, and the first rank on which
// two sets differ is in one part. Include dependency edges when finding the parts.
func solve(p problem, lim limits) (bitset, []Part) {
	n := len(p.adj)
	desc := make([]bitset, n)
	for i := range desc {
		desc[i] = newBitset(n)
	}
	for i, ancestors := range p.anc {
		for k, w := range ancestors {
			for ; w != 0; w &= w - 1 {
				desc[k<<6+bits.TrailingZeros64(w)].set(i)
			}
		}
	}
	feasible := newBitset(n)
	closure := newBitset(n)
	for i := range n {
		copy(closure, p.anc[i])
		closure.set(i)
		if independent(p.adj, closure) {
			feasible.set(i)
		}
	}
	chosen := newBitset(n)
	seen := newBitset(n)
	near := newBitset(n)
	parts := []Part{}
	for _, start := range feasible.members() {
		if seen.has(start) {
			continue
		}
		vertices := []int{start}
		seen.set(start)
		for next := 0; next < len(vertices); next++ {
			v := vertices[next]
			copy(near, p.adj[v])
			near.or(p.anc[v])
			near.or(desc[v])
			near.and(feasible)
			near.andNot(seen)
			for k, w := range near {
				for ; w != 0; w &= w - 1 {
					u := k<<6 + bits.TrailingZeros64(w)
					seen.set(u)
					vertices = append(vertices, u)
				}
			}
		}
		slices.Sort(vertices)
		l := newLocal(p, desc, vertices)
		seed := l.greedySwaps(lim.swapSteps)
		s := l.exact(seed, lim.exactNodes)
		method := MethodExact
		if s.cutShort {
			method = MethodApproximate
		}
		for k, w := range s.best {
			for ; w != 0; w &= w - 1 {
				chosen.set(vertices[k<<6+bits.TrailingZeros64(w)])
			}
		}
		parts = append(parts, Part{Candidates: len(vertices), Chosen: s.size, Method: method})
	}
	return chosen, parts
}

func independent(adj []bitset, set bitset) bool {
	for k, w := range set {
		for ; w != 0; w &= w - 1 {
			if adj[k<<6+bits.TrailingZeros64(w)].intersects(set) {
				return false
			}
		}
	}
	return true
}

// A local is one connected part, with its candidates renumbered in tie order.
type local struct {
	m        int
	adj      []bitset
	anc      []bitset
	desc     []bitset
	closure  []bitset
	required bitset
}

func newLocal(p problem, desc []bitset, vertices []int) *local {
	m := len(vertices)
	l := &local{m: m, adj: make([]bitset, m), anc: make([]bitset, m), desc: make([]bitset, m),
		closure: make([]bitset, m), required: newBitset(m)}
	for li, v := range vertices {
		l.adj[li] = p.adj[v].restrict(vertices)
		l.anc[li] = p.anc[v].restrict(vertices)
		l.desc[li] = desc[v].restrict(vertices)
		l.closure[li] = l.anc[li].clone()
		l.closure[li].set(li)
		if p.required != nil && p.required.has(v) {
			l.required.or(l.closure[li])
		}
	}
	return l
}

func (l *local) all() bitset {
	s := newBitset(l.m)
	for i := range l.m {
		s.set(i)
	}
	return s
}

// preferred is the rank tie break: the lowest differing candidate stays.
func preferred(a, b bitset) bool {
	for i := range a {
		if x := a[i] ^ b[i]; x != 0 {
			return a[i]&(x&-x) != 0
		}
	}
	return false
}

// dropped finds the candidates that conflict with need, and those that must land after them.
func (l *local) dropped(drop, need, possible bitset) {
	clear(drop)
	for k, w := range need {
		for ; w != 0; w &= w - 1 {
			drop.or(l.adj[k<<6+bits.TrailingZeros64(w)])
		}
	}
	drop.and(possible)
	for k, w := range drop {
		for ; w != 0; w &= w - 1 {
			drop.or(l.desc[k<<6+bits.TrailingZeros64(w)])
		}
	}
	drop.and(possible)
	drop.andNot(need)
}

func (l *local) optional() bitset {
	possible := l.all()
	possible.andNot(l.required)
	if !l.required.empty() {
		drop := newBitset(l.m)
		l.dropped(drop, l.required, possible)
		possible.andNot(drop)
	}
	return possible
}

type exactSearch struct {
	l        *local
	best     bitset
	size     int
	nodes    int
	budget   int
	cutShort bool
	drop     bitset
	coverSet bitset
	joinable bitset
}

// Search takes the lowest possible index with its prerequisites before trying without it.
// Only bounds strictly below the best size prune: a tie can still improve on the seed's rank.
func (l *local) exact(seed bitset, budget int) *exactSearch {
	s := &exactSearch{l: l, best: seed, size: seed.count(), budget: budget}
	possible := l.optional()
	if s.size == l.required.count()+possible.count() {
		return s // The seed already takes every candidate that can coexist with the requirements.
	}
	s.drop, s.coverSet, s.joinable = newBitset(l.m), newBitset(l.m), newBitset(l.m)
	s.run(l.required, possible, l.required.count())
	return s
}

// run consumes possible but does not modify chosen.
func (s *exactSearch) run(chosen, possible bitset, size int) {
	if s.cutShort {
		return
	}
	if s.nodes == s.budget {
		s.cutShort = true
		return
	}
	s.nodes++
	if size+possible.count() < s.size {
		return
	}
	v := possible.lowest()
	if v < 0 {
		if size > s.size || size == s.size && preferred(chosen, s.best) {
			copy(s.best, chosen)
			s.size = size
		}
		return
	}
	if size+s.cover(possible) < s.size {
		return
	}
	need := s.l.closure[v].clone()
	need.andNot(chosen)
	if need.subsetOf(possible) {
		s.l.dropped(s.drop, need, possible)
		rest := possible.clone()
		rest.andNot(s.drop)
		rest.andNot(need)
		n := need.count()
		need.or(chosen)
		s.run(need, rest, size+n)
	}
	possible.clear(v)
	possible.andNot(s.l.desc[v])
	s.run(chosen, possible, size)
}

// A clique cover bounds how many possible candidates can coexist: at most one per clique.
func (s *exactSearch) cover(possible bitset) int {
	q, joinable := s.coverSet, s.joinable
	copy(q, possible)
	cliques := 0
	for v := q.lowest(); v >= 0; v = q.lowest() {
		q.clear(v)
		copy(joinable, q)
		joinable.and(s.l.adj[v])
		for u := joinable.lowest(); u >= 0; u = joinable.lowest() {
			q.clear(u)
			joinable.clear(u)
			joinable.and(s.l.adj[u])
		}
		cliques++
	}
	return cliques
}

// Seed with the cheapest additions by how many choices they rule out per member added.
func (l *local) greedySwaps(steps int) bitset {
	chosen, possible := l.required.clone(), l.optional()
	need, drop := newBitset(l.m), newBitset(l.m)
	takeNeed, takeDrop := newBitset(l.m), newBitset(l.m)
	for !possible.empty() {
		takeN, takeD := 0, 0
		for k, w := range possible {
			for ; w != 0; w &= w - 1 {
				v := k<<6 + bits.TrailingZeros64(w)
				copy(need, l.closure[v])
				need.andNot(chosen)
				l.dropped(drop, need, possible)
				n, d := need.count(), drop.count()
				if takeN == 0 || d*takeN < takeD*n {
					takeN, takeD = n, d
					copy(takeNeed, need)
					copy(takeDrop, drop)
				}
			}
		}
		chosen.or(takeNeed)
		possible.andNot(takeNeed)
		possible.andNot(takeDrop)
	}
	return l.improve(chosen, steps)
}

// Only swap optional members that no remaining member needs. A partially filled trial
// cannot replace the seed when it runs out of steps.
func (l *local) improve(chosen bitset, steps int) bitset {
	l.fill(chosen, -1, nil)
	if steps <= 0 {
		return chosen
	}
	trial := newBitset(l.m)
	for steps > 0 {
		swapped := false
		size := chosen.count()
		for v := l.m - 1; v >= 0 && steps > 0; v-- {
			if !chosen.has(v) || l.required.has(v) || l.desc[v].intersects(chosen) {
				continue
			}
			copy(trial, chosen)
			trial.clear(v)
			if !l.fill(trial, v, &steps) {
				return chosen
			}
			if n := trial.count(); n > size || n == size && preferred(trial, chosen) {
				chosen, trial = trial, chosen
				swapped = true
				break
			}
		}
		if !swapped {
			break
		}
	}
	return chosen
}

func (l *local) fill(chosen bitset, skip int, steps *int) bool {
	for grew := true; grew; {
		grew = false
		for u := range l.m {
			if steps != nil {
				if *steps == 0 {
					return false
				}
				*steps--
			}
			if u == skip || chosen.has(u) || l.adj[u].intersects(chosen) || !l.anc[u].subsetOf(chosen) {
				continue
			}
			chosen.set(u)
			grew = true
		}
	}
	return true
}
