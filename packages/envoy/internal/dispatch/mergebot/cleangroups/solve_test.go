package cleangroups

import (
	"fmt"
	"math/bits"
	"math/rand/v2"
	"slices"
	"testing"
)

var testLimits = limits{exactSize: 64, exactNodes: 1 << 20, swapSteps: 1 << 20}

// randomProblem is n candidates in classes 0..classes-1, with each pair in conflict at the odds
// edges, and a random order of landing in which each later candidate must land after each earlier
// one at the odds after. That order is drawn apart from the indexes, so a candidate can rank
// better than one it must land after.
func randomProblem(rng *rand.Rand, n, classes int, edges, after float64) problem {
	p := problem{adj: make([]bitset, n), anc: make([]bitset, n), class: make([]int, n)}
	for i := range n {
		p.adj[i] = newBitset(n)
		p.anc[i] = newBitset(n)
		p.class[i] = rng.IntN(classes)
	}
	for i := range n {
		for j := i + 1; j < n; j++ {
			if rng.Float64() < edges {
				p.adj[i].set(j)
				p.adj[j].set(i)
			}
		}
	}
	order := rng.Perm(n)
	for a := range n {
		for b := a + 1; b < n; b++ {
			if rng.Float64() < after {
				p.anc[order[b]].set(order[a])
			}
		}
	}
	// Close anc over itself: order lists each candidate after everything it lands after.
	for _, i := range order {
		for _, j := range p.anc[i].members() {
			p.anc[i].or(p.anc[j])
		}
	}
	return p
}

// bruteForce tries every subset: of those that have no conflict and hold everything each member
// must land after, the one with the most members of class 0, then of class 1 and so on, and of
// those the one holding the lowest index where two differ.
func bruteForce(p problem) uint64 {
	n := len(p.adj)
	adj := make([]uint64, n)
	anc := make([]uint64, n)
	var byClass []uint64
	for i := range n {
		adj[i], anc[i] = p.adj[i][0], p.anc[i][0]
		for len(byClass) <= p.class[i] {
			byClass = append(byClass, 0)
		}
		byClass[p.class[i]] |= 1 << i
	}
	counts := func(set uint64) []int {
		out := make([]int, len(byClass))
		for c, members := range byClass {
			out[c] = bits.OnesCount64(set & members)
		}
		return out
	}
	var best uint64
	var bestCounts []int
	for set := uint64(0); set < 1<<n; set++ {
		ok := true
		for i := range n {
			if set&(1<<i) != 0 && (adj[i]&set != 0 || anc[i]&^set != 0) {
				ok = false
				break
			}
		}
		if !ok {
			continue
		}
		c := counts(set)
		differ := set ^ best
		if order := slices.Compare(c, bestCounts); bestCounts == nil || order > 0 || order == 0 && set&(differ&-differ) != 0 {
			best, bestCounts = set, c
		}
	}
	return best
}

func describe(p problem) string {
	var edges, after []string
	for i := range p.adj {
		for _, j := range p.adj[i].members() {
			if i < j {
				edges = append(edges, fmt.Sprintf("%d-%d", i, j))
			}
		}
		for _, j := range p.anc[i].members() {
			after = append(after, fmt.Sprintf("%d>%d", i, j))
		}
	}
	return fmt.Sprintf("n=%d classes=%v edges=%v after=%v", len(p.adj), p.class, edges, after)
}

// valid reports why set is no answer to p: a conflict inside it, or a member without something it
// must land after; "" where it is one.
func valid(p problem, set bitset) string {
	for _, i := range set.members() {
		if p.adj[i].intersects(set) {
			return fmt.Sprintf("%d conflicts inside the set", i)
		}
		if !p.anc[i].subsetOf(set) {
			return fmt.Sprintf("%d is chosen without what it must land after", i)
		}
	}
	return ""
}

// The exact search finds the set brute force finds: the most candidates of the highest class,
// then of each lower class, the better ranks on a tie, and every candidate's After in the set, on
// graphs from empty to dense.
func TestTheExactSearchMatchesBruteForce(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewPCG(9486, 1))
	for trial := range 6000 {
		n := 1 + rng.IntN(13)
		classes := 1 + trial%3
		edges := []float64{0, 0.1, 0.3, 0.6, 0.9}[trial%5]
		after := []float64{0, 0, 0.1, 0.3}[trial%4]
		p := randomProblem(rng, n, classes, edges, after)
		got, parts := solve(p, testLimits)
		if want := bruteForce(p); got[0] != want {
			t.Fatalf("trial %d, %s: solve chose %v, brute force %v", trial, describe(p), got.members(), bitset{want}.members())
		}
		for _, part := range parts {
			if part.Method != MethodExact {
				t.Fatalf("trial %d, %s: a part of %d was solved by %s", trial, describe(p), part.Candidates, part.Method)
			}
		}
	}
}

// A candidate that conflicts with one it must land after is never chosen, nor is one that must
// land after it, however many others that would let in.
func TestACandidateInConflictWithWhatItMustLandAfterIsNeverChosen(t *testing.T) {
	t.Parallel()
	p := problem{adj: make([]bitset, 4), anc: make([]bitset, 4), class: make([]int, 4)}
	for i := range 4 {
		p.adj[i], p.anc[i] = newBitset(4), newBitset(4)
	}
	// 1 must land after 0 and conflicts with it; 2 must land after 1; 3 conflicts with 0.
	p.adj[0].set(1)
	p.adj[1].set(0)
	p.adj[0].set(3)
	p.adj[3].set(0)
	p.anc[1].set(0)
	p.anc[2].set(1)
	p.anc[2].set(0)
	got, _ := solve(p, testLimits)
	if !slices.Equal(got.members(), []int{0}) {
		t.Fatalf("solve chose %v, want [0]: 0 and 3 tie, 0 ranks better, and 1 and 2 cannot land", got.members())
	}
}

// One candidate of a higher class outweighs any number of a lower class that conflict with it.
func TestOneCandidateOfAHigherClassOutweighsManyOfALowerClass(t *testing.T) {
	t.Parallel()
	const n = 5
	p := problem{adj: make([]bitset, n), anc: make([]bitset, n), class: []int{1, 1, 1, 1, 0}}
	for i := range n {
		p.adj[i], p.anc[i] = newBitset(n), newBitset(n)
	}
	for i := range 4 {
		p.adj[i].set(4)
		p.adj[4].set(i)
	}
	got, _ := solve(p, testLimits)
	if !slices.Equal(got.members(), []int{4}) {
		t.Fatalf("solve chose %v, want [4]: the one P0 candidate, though four P1 candidates conflict with it", got.members())
	}
}

// A part larger than the exact limit takes the greedy set improved by swaps, and an exact search
// cut short takes the better of its best set and that one: either way the set has no conflict,
// holds what each member must land after, leaves no candidate out that would still fit, and is
// the same on every run.
func TestTheGreedyAndCutShortSetsAreValidMaximalAndRepeatable(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewPCG(9486, 2))
	for trial := range 600 {
		n := 1 + rng.IntN(90)
		p := randomProblem(rng, n, 1+trial%3, []float64{0.02, 0.1, 0.4}[trial%3], []float64{0, 0.05}[trial%2])
		for _, lim := range []struct {
			limits
			method Method
		}{
			{limits{exactSize: 0, exactNodes: 1 << 20, swapSteps: 1 << 20}, MethodGreedy},
			{limits{exactSize: 128, exactNodes: 3, swapSteps: 1 << 20}, MethodExactCutShort},
			{limits{exactSize: 0, exactNodes: 1 << 20, swapSteps: 0}, MethodGreedy},
		} {
			got, parts := solve(p, lim.limits)
			if why := valid(p, got); why != "" {
				t.Fatalf("trial %d, %s, %+v: %s", trial, describe(p), lim, why)
			}
			for i := range n {
				if got.has(i) || p.adj[i].intersects(got) || !p.anc[i].subsetOf(got) {
					continue
				}
				closure := p.anc[i].clone()
				closure.set(i)
				if independent(p.adj, closure) {
					t.Fatalf("trial %d, %s, %+v: %d still fits beside %v", trial, describe(p), lim, i, got.members())
				}
			}
			again, _ := solve(p, lim.limits)
			if !slices.Equal(got, again) {
				t.Fatalf("trial %d, %s, %+v: two runs chose %v and %v", trial, describe(p), lim, got.members(), again.members())
			}
			for _, part := range parts {
				if part.Candidates > 1 && part.Method != lim.method && !(lim.method == MethodExactCutShort && part.Method == MethodExact) {
					t.Fatalf("trial %d, %+v: a part of %d was solved by %s", trial, lim, part.Candidates, part.Method)
				}
			}
		}
	}
}

// On small parts the greedy set with swaps reaches the best class counts in most draws, and more
// often than without swaps; a change that breaks the swaps or the greedy order shows here as a
// fall in that share.
func TestTheSwapsReachTheBestCountsOnMostSmallParts(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewPCG(9486, 3))
	const trials = 2000
	best, withoutSwaps := 0, 0
	for trial := range trials {
		p := randomProblem(rng, 4+rng.IntN(9), 1+trial%2, 0.3, 0)
		want := bitset{bruteForce(p)}
		counts := func(set bitset) []int {
			out := []int{0, 0}
			for _, i := range set.members() {
				out[p.class[i]]++
			}
			return out
		}
		if got, _ := solve(p, limits{exactSize: 0, swapSteps: 1 << 20}); slices.Equal(counts(got), counts(want)) {
			best++
		}
		if got, _ := solve(p, limits{exactSize: 0, swapSteps: 0}); slices.Equal(counts(got), counts(want)) {
			withoutSwaps++
		}
	}
	if best < trials*95/100 || best <= withoutSwaps {
		t.Fatalf("the greedy set with swaps reached the best counts in %d of %d draws, and without swaps in %d", best, trials, withoutSwaps)
	}
}

func TestAFillInTheSwapSearchStopsAtItsStepBudget(t *testing.T) {
	t.Parallel()
	l := &local{m: 4, adj: make([]bitset, 4), anc: make([]bitset, 4)}
	for i := range l.m {
		l.adj[i], l.anc[i] = newBitset(l.m), newBitset(l.m)
	}
	chosen := newBitset(4)
	steps := 1
	l.fill(chosen, -1, &steps)
	if checks := 1 - steps; checks != 1 || !slices.Equal(chosen.members(), []int{0}) {
		t.Fatalf("made %d checks and chose %v, want exactly one check and candidate 0", checks, chosen.members())
	}
}
