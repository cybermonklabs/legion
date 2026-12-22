package cleangroups

import (
	"fmt"
	"math/bits"
	"math/rand/v2"
	"slices"
	"testing"
)

var testLimits = limits{exactNodes: 1 << 20, swapSteps: 1 << 20}

func testProblem(n int) problem {
	p := problem{adj: make([]bitset, n), anc: make([]bitset, n), required: newBitset(n)}
	for i := range n {
		p.adj[i], p.anc[i] = newBitset(n), newBitset(n)
	}
	return p
}

func (p problem) conflict(i, j int) {
	p.adj[i].set(j)
	p.adj[j].set(i)
}

// Draw the dependency order separately from rank: a candidate can outrank its prerequisite.
func randomProblem(rng *rand.Rand, n int, edges, after float64) problem {
	p := testProblem(n)
	for i := range n {
		for j := i + 1; j < n; j++ {
			if rng.Float64() < edges {
				p.conflict(i, j)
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
	for _, i := range order {
		for _, j := range p.anc[i].members() {
			p.anc[i].or(p.anc[j])
		}
	}
	return p
}

// Try every subset, checking required members, dependency closure and conflicts independently.
func bruteForce(p problem) uint64 {
	n := len(p.adj)
	var best uint64
	for set := uint64(0); set < 1<<n; set++ {
		if set&p.required[0] != p.required[0] {
			continue
		}
		ok := true
		for i := range n {
			if set&(1<<i) != 0 && (p.adj[i][0]&set != 0 || p.anc[i][0]&^set != 0) {
				ok = false
				break
			}
		}
		if !ok {
			continue
		}
		size, bestSize := bits.OnesCount64(set), bits.OnesCount64(best)
		differ := set ^ best
		if size > bestSize || size == bestSize && set&(differ&-differ) != 0 {
			best = set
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
	return fmt.Sprintf("n=%d required=%v edges=%v after=%v", len(p.adj), p.required.members(), edges, after)
}

func valid(p problem, set bitset) string {
	if !p.required.subsetOf(set) {
		return "missing a required member"
	}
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

func TestTheExactSearchMatchesBruteForce(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewPCG(9486, 1))
	for trial := range 6000 {
		n := 1 + rng.IntN(13)
		edges := []float64{0, 0.1, 0.3, 0.6, 0.9}[trial%5]
		after := []float64{0, 0, 0.1, 0.3}[trial%4]
		p := randomProblem(rng, n, edges, after)
		if trial%2 == 0 {
			reserve := newBitset(n)
			for range 1 + rng.IntN(3) {
				i := rng.IntN(n)
				try := reserve.clone()
				try.set(i)
				try.or(p.anc[i])
				if valid(p, try) == "" {
					reserve = try
					p.required.set(i)
				}
			}
		}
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

func TestACandidateInConflictWithWhatItMustLandAfterIsNeverChosen(t *testing.T) {
	t.Parallel()
	p := testProblem(4)
	p.conflict(0, 1)
	p.conflict(0, 3)
	p.anc[1].set(0)
	p.anc[2].set(1)
	p.anc[2].set(0)
	got, _ := solve(p, testLimits)
	if !slices.Equal(got.members(), []int{0}) {
		t.Fatalf("solve chose %v, want [0]: 0 and 3 tie, 0 ranks better, and 1 and 2 cannot land", got.members())
	}
}

func TestTheLargestSetBeatsAHigherRankedSingleton(t *testing.T) {
	t.Parallel()
	p := testProblem(5)
	for i := range 4 {
		p.conflict(0, i+1)
	}
	got, _ := solve(p, testLimits)
	if !slices.Equal(got.members(), []int{1, 2, 3, 4}) {
		t.Fatalf("solve chose %v, want the four compatible candidates [1 2 3 4]", got.members())
	}
	p.required.set(0)
	got, _ = solve(p, testLimits)
	if !slices.Equal(got.members(), []int{0}) {
		t.Fatalf("solve chose %v, want only required [0]", got.members())
	}
}

func TestALargePartUsesItsExactBudgetAndIsNeverWorseThanTheSeed(t *testing.T) {
	t.Parallel()
	const n = 120
	p := testProblem(n)
	for i := range n - 1 {
		p.conflict(0, i+1)
	}
	seed, _ := solve(p, limits{swapSteps: 32})
	got, parts := solve(p, limits{exactNodes: 1, swapSteps: 32})
	if !slices.Equal(parts, []Part{{Candidates: n, Chosen: n - 1, Method: MethodApproximate}}) || got.count() < seed.count() {
		t.Fatalf("limited result %v with %+v, want approximate and at least %d", got.members(), parts, seed.count())
	}
	got, parts = solve(p, testLimits)
	if !slices.Equal(parts, []Part{{Candidates: n, Chosen: n - 1, Method: MethodExact}}) || got.count() != n-1 {
		t.Fatalf("normal budget result %v with %+v, want proven %d", got.members(), parts, n-1)
	}
}

func TestBudgetedSetsAreValidMaximalAndRepeatable(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewPCG(9486, 2))
	for trial := range 600 {
		n := 1 + rng.IntN(90)
		p := randomProblem(rng, n, []float64{0.02, 0.1, 0.4}[trial%3], []float64{0, 0.05}[trial%2])
		lim := limits{exactNodes: 3, swapSteps: trial % 2 * (1 << 20)}
		got, parts := solve(p, lim)
		if why := valid(p, got); why != "" {
			t.Fatalf("trial %d, %s, %+v: %s", trial, describe(p), lim, why)
		}
		for i := range n {
			if !got.has(i) && !p.adj[i].intersects(got) && p.anc[i].subsetOf(got) {
				t.Fatalf("trial %d, %s: %d still fits beside %v", trial, describe(p), i, got.members())
			}
		}
		again, againParts := solve(p, lim)
		if !slices.Equal(got, again) || !slices.Equal(parts, againParts) {
			t.Fatalf("trial %d, %s: two runs chose %v and %v", trial, describe(p), got.members(), again.members())
		}
	}
}

func TestGreedySwapsReachTheLargestSizeOnMostSmallParts(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewPCG(9486, 3))
	const trials = 2000
	best, withoutSwaps := 0, 0
	for range trials {
		p := randomProblem(rng, 4+rng.IntN(9), 0.3, 0)
		want := bits.OnesCount64(bruteForce(p))
		with, _ := solve(p, limits{swapSteps: 1 << 20})
		without, _ := solve(p, limits{})
		if with.count() == want {
			best++
		}
		if without.count() == want {
			withoutSwaps++
		}
	}
	if best < trials*95/100 || best <= withoutSwaps {
		t.Fatalf("greedy with swaps reached the largest size in %d of %d draws, and without swaps in %d", best, trials, withoutSwaps)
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
