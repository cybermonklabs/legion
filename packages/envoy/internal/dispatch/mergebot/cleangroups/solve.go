package cleangroups

import (
	"cmp"
	"slices"
)

// A problem is one round's choice among its candidates, indexed in tie order (priority, then
// rank, then number). A set is better than another when it holds more candidates of the highest
// priority class where the two differ in count, and between two sets of equal counts in every
// class, when it holds the lowest index the other lacks: so no number of candidates of a lower
// class outweighs one of a higher class, and where a tie lets either of two candidates go, the
// better ranked stays.
type problem struct {
	adj   []bitset // adj[i]: the candidates i conflicts with
	anc   []bitset // anc[i]: every candidate i must land after, transitively, within the problem
	class []int    // class[i]: i's priority, 0 the highest
}

// limits bound the solver's work in steps rather than in time, so the same input gives the same
// answer on any machine.
type limits struct {
	exactSize  int // the largest connected part searched exactly
	exactNodes int // the search nodes an exact search may visit before it is cut short
	swapSteps  int // the candidate checks the swap search may make
}

// Part is one connected part of a round's conflict graph, as the solver met it: how many
// candidates it held, how many the round took, and how they were chosen.
type Part struct {
	Candidates int    `json:"candidates"`
	Chosen     int    `json:"chosen"`
	Method     string `json:"method"`
}

const (
	// MethodExact is a proven best set.
	MethodExact = "exact"
	// MethodGreedy is a part too large to search exactly: a greedy set, improved by swaps.
	MethodGreedy = "greedy"
	// MethodExactCutShort is an exact search that ran out of nodes: the better of the best set it
	// had found and the greedy set.
	MethodExactCutShort = "exact-cut-short"
)

// solve answers the best set of the problem's candidates with no conflict between them and with
// every candidate a chosen one must land after chosen too, with one Part for each connected part,
// in the order of their lowest indexes. A candidate that conflicts with something it must land
// after is never chosen. The parts are independent, so the union of each part's best set is the
// best set of the whole: class counts add, and the lowest index two sets of equal counts differ
// at lies in one part, where that part's best set holds it.
func solve(p problem, lim limits) (bitset, []Part) {
	n := len(p.adj)
	classes := slices.Sorted(slices.Values(p.class))
	classes = slices.Compact(classes)
	desc := make([]bitset, n)
	for i := range desc {
		desc[i] = newBitset(n)
	}
	for i, ancestors := range p.anc {
		for _, a := range ancestors.members() {
			desc[a].set(i)
		}
	}
	feasible := newBitset(n)
	for i := range n {
		closure := p.anc[i].clone()
		closure.set(i)
		if independent(p.adj, closure) {
			feasible.set(i)
		}
	}
	chosen := newBitset(n)
	seen := newBitset(n)
	var parts []Part
	for _, start := range feasible.members() {
		if seen.has(start) {
			continue
		}
		vertices := []int{start}
		seen.set(start)
		for next := 0; next < len(vertices); next++ {
			v := vertices[next]
			near := p.adj[v].clone()
			near.or(p.anc[v])
			near.or(desc[v])
			near.and(feasible)
			near.andNot(seen)
			for _, u := range near.members() {
				seen.set(u)
				vertices = append(vertices, u)
			}
		}
		slices.Sort(vertices)
		l := newLocal(p, desc, vertices, classes)
		var got bitset
		method := MethodExact
		if len(vertices) <= lim.exactSize {
			s := l.exact(lim.exactNodes)
			got = s.best
			if s.cutShort {
				got = l.better(got, l.greedySwaps(lim.swapSteps))
				method = MethodExactCutShort
			}
		} else {
			got = l.greedySwaps(lim.swapSteps)
			method = MethodGreedy
		}
		for _, i := range got.members() {
			chosen.set(vertices[i])
		}
		parts = append(parts, Part{Candidates: len(vertices), Chosen: got.count(), Method: method})
	}
	return chosen, parts
}

func independent(adj []bitset, set bitset) bool {
	for _, i := range set.members() {
		if adj[i].intersects(set) {
			return false
		}
	}
	return true
}

// A local is one connected part of a problem, its candidates renumbered from 0 in their order.
type local struct {
	m       int
	adj     []bitset
	anc     []bitset
	desc    []bitset
	closure []bitset // closure[i]: i and every candidate it must land after
	class   []int    // class[i]: i's priority class, renumbered from 0 over the problem's classes
	classes []bitset // classes[c]: the candidates of class c
}

func newLocal(p problem, desc []bitset, vertices, classes []int) *local {
	m := len(vertices)
	l := &local{m: m, adj: make([]bitset, m), anc: make([]bitset, m), desc: make([]bitset, m),
		closure: make([]bitset, m), class: make([]int, m), classes: make([]bitset, len(classes))}
	for c := range l.classes {
		l.classes[c] = newBitset(m)
	}
	relabel := func(set bitset) bitset {
		out := newBitset(m)
		for li, v := range vertices {
			if set.has(v) {
				out.set(li)
			}
		}
		return out
	}
	for li, v := range vertices {
		l.adj[li] = relabel(p.adj[v])
		l.anc[li] = relabel(p.anc[v])
		l.desc[li] = relabel(desc[v])
		l.closure[li] = l.anc[li].clone()
		l.closure[li].set(li)
		l.class[li], _ = slices.BinarySearch(classes, p.class[v])
		l.classes[l.class[li]].set(li)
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

// counts is how many members of set each class holds.
func (l *local) counts(set bitset) []int {
	out := make([]int, len(l.classes))
	for c, members := range l.classes {
		in := members.clone()
		in.and(set)
		out[c] = in.count()
	}
	return out
}

// better is the better of two sets (problem). A nil set is no set.
func (l *local) better(a, b bitset) bitset {
	switch {
	case a == nil:
		return b
	case b == nil:
		return a
	}
	if c := slices.Compare(l.counts(a), l.counts(b)); c != 0 {
		if c > 0 {
			return a
		}
		return b
	}
	for i := range a {
		if x := a[i] ^ b[i]; x != 0 {
			if a[i]&(x&-x) != 0 {
				return a
			}
			return b
		}
	}
	return a
}

// dropped is what taking need removes from possible besides need itself: the candidates that
// conflict with need, and every candidate that must land after one of them.
func (l *local) dropped(need, possible bitset) bitset {
	drop := newBitset(l.m)
	for _, u := range need.members() {
		drop.or(l.adj[u])
	}
	drop.and(possible)
	for _, d := range drop.members() {
		drop.or(l.desc[d])
	}
	drop.and(possible)
	drop.andNot(need)
	return drop
}

type exactSearch struct {
	l        *local
	best     bitset
	bestKeep []int // the class counts of best
	nodes    int
	budget   int
	cutShort bool
}

// exact is a branch and bound over the part's candidates in index order: at each node it takes
// the lowest candidate still possible, first with it (and everything it must land after) and then
// without it. Every set reached with a candidate comes before every set reached without it, so
// the first set of the best class counts found is the one a tie keeps, and a branch that cannot
// beat the best counts found so far is cut. Each class's bound is a greedy cover of its possible
// candidates by cliques of the conflict graph: a set without conflicts holds at most one candidate
// of a clique, so no set below the node beats those bounds in any class.
func (l *local) exact(budget int) *exactSearch {
	s := &exactSearch{l: l, budget: budget}
	s.run(newBitset(l.m), l.all(), make([]int, len(l.classes)))
	return s
}

func (s *exactSearch) run(chosen, possible bitset, keep []int) {
	if s.cutShort {
		return
	}
	s.nodes++
	if s.nodes > s.budget {
		s.cutShort = true
		return
	}
	if possible.empty() {
		if s.best == nil || slices.Compare(keep, s.bestKeep) > 0 {
			s.best, s.bestKeep = chosen.clone(), slices.Clone(keep)
		}
		return
	}
	if s.best != nil {
		bound := slices.Clone(keep)
		for c, members := range s.l.classes {
			in := possible.clone()
			in.and(members)
			bound[c] += s.cover(in)
		}
		if slices.Compare(bound, s.bestKeep) <= 0 {
			return
		}
	}
	v := possible.lowest()
	need := s.l.closure[v].clone()
	need.andNot(chosen)
	// Whatever v must land after is chosen or still possible: a candidate leaves possible only
	// with every candidate that must land after it.
	if need.subsetOf(possible) {
		with := chosen.clone()
		with.or(need)
		rest := possible.clone()
		rest.andNot(s.l.dropped(need, possible))
		rest.andNot(need)
		withKeep := slices.Clone(keep)
		for _, u := range need.members() {
			withKeep[s.l.class[u]]++
		}
		s.run(with, rest, withKeep)
	}
	without := possible.clone()
	without.clear(v)
	without.andNot(s.l.desc[v])
	s.run(chosen, without, keep)
}

func (s *exactSearch) cover(possible bitset) int {
	q := possible.clone()
	cliques := 0
	for v := q.lowest(); v >= 0; v = q.lowest() {
		q.clear(v)
		joinable := q.clone()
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

// greedySwaps takes, until nothing more fits, the candidate of the highest class whose taking
// removes the fewest others of that class or higher for each candidate it takes (itself and what
// it must land after), then the fewest others of any class, the lowest index on a tie; then
// improves the set by swaps (improve).
func (l *local) greedySwaps(steps int) bitset {
	chosen := newBitset(l.m)
	possible := l.all()
	type score struct{ class, need, dropHigh, dropAll int }
	for !possible.empty() {
		var take score
		var takeNeed, takeDrop bitset
		for _, v := range possible.members() {
			need := l.closure[v].clone()
			need.andNot(chosen)
			drop := l.dropped(need, possible)
			high := newBitset(l.m)
			for _, members := range l.classes[:l.class[v]+1] {
				high.or(members)
			}
			high.and(drop)
			s := score{class: l.class[v], need: need.count(), dropHigh: high.count(), dropAll: drop.count()}
			if takeNeed == nil || cmp.Or(
				cmp.Compare(s.class, take.class),
				cmp.Compare(s.dropHigh*take.need, take.dropHigh*s.need),
				cmp.Compare(s.dropAll*take.need, take.dropAll*s.need),
			) < 0 {
				take, takeNeed, takeDrop = s, need, drop
			}
		}
		chosen.or(takeNeed)
		possible.andNot(takeNeed)
		possible.andNot(takeDrop)
	}
	return l.improve(chosen, steps)
}

// improve swaps one chosen candidate, from the highest index down, for every candidate that then
// fits, the lowest first, where that makes the set better (problem). Each swap makes the set
// strictly better, so the search ends; steps bounds the candidate checks it makes before it stops
// with the set it has.
func (l *local) improve(chosen bitset, steps int) bitset {
	l.fill(chosen, -1, &steps)
	for steps > 0 {
		swapped := false
		members := chosen.members()
		for k := len(members) - 1; k >= 0 && steps > 0; k-- {
			v := members[k]
			if l.desc[v].intersects(chosen) {
				continue
			}
			trial := chosen.clone()
			trial.clear(v)
			if l.fill(trial, v, &steps).empty() {
				continue
			}
			if !slices.Equal(l.better(trial, chosen), chosen) {
				chosen, swapped = trial, true
				break
			}
		}
		if !swapped {
			break
		}
	}
	return chosen
}

// fill adds to chosen every candidate but skip that fits, the lowest first, until none does, and
// answers what it added. A candidate fits when it conflicts with no chosen one and everything it
// must land after is chosen.
func (l *local) fill(chosen bitset, skip int, steps *int) bitset {
	added := newBitset(l.m)
	for grew := true; grew; {
		grew = false
		for u := range l.m {
			*steps--
			if u == skip || chosen.has(u) || l.adj[u].intersects(chosen) || !l.anc[u].subsetOf(chosen) {
				continue
			}
			chosen.set(u)
			added.set(u)
			grew = true
		}
	}
	return added
}
