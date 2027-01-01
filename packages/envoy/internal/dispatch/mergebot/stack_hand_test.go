//go:build testhooks

package mergebot_test

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

func handChain(first, n int) []mergewindow.PullRequest {
	prs := make([]mergewindow.PullRequest, n)
	for i := range prs {
		p := readyPull(first+i, 1)
		p.StackKnown = true
		if i > 0 {
			p.BaseRef = prs[i-1].HeadRef
			setStagingGitHubInputs(&p, prs[i-1].Head)
			underHandTrunk(&p, mergewindow.ReviewRules{})
		}
		prs[i] = p
	}
	return prs
}

func newHandStackLandRig(t *testing.T) (*stagingRig, *landingGitHub, *stackGitHub) {
	t.Helper()
	r, g := newHandLandingRig(t)
	return r, g, wireStackStandIn(t, r, g)
}

func newHandLandingRig(t *testing.T) (*stagingRig, *landingGitHub) {
	t.Helper()
	r := newStagingRig(t)
	if len(r.group.Members) != 4 {
		r.group.Members = r.group.Members[:4]
		r.group.Size = 4
		r.recordGroup(t)
	}
	return chainLandingRig(t, r, false, 2, 3)
}

func landHandStack(t *testing.T, r *stagingRig, g *landingGitHub) {
	t.Helper()
	g.pending = 1
	r.landSteps(t, g, 8)
}

func addHandLayer(r *stagingRig, g *landingGitHub, number, lower int, head string) {
	base := fmt.Sprintf("branch-%d", lower)
	p := readyPull(number, 1)
	p.Head, p.StackKnown, p.BaseRef = fmt.Sprintf("head-%d", number), true, base
	setStagingGitHubInputs(&p, fmt.Sprintf("head-%d", lower))
	underHandTrunk(&p, mergewindow.ReviewRules{})
	r.readiness.Snapshot.PullRequests = append(r.readiness.Snapshot.PullRequests, p)
	g.pulls[number] = &landingPull{head: head, base: base}
}

// TestMergeBotStackMadeByHand is c-stack's chain made by hand (Verification v164): the bot takes
// a chain of pull requests, each based on the head branch of the one below, as one unit, and right
// before the merge makes it a GitHub stack, posts merge-bot on each layer, and makes one squash
// merge call on the highest layer at its tested head. A pull request based on a branch outside
// such a chain is not taken.
func TestMergeBotStackMadeByHand(t *testing.T) {
	t.Parallel()
	t.Run("chain_is_one_unit", func(t *testing.T) {
		t.Parallel()
		prs := append(plainPulls(1, 1), handChain(2, 3)...)
		g := mergebot.Build(windowPass(t, prs))
		requireGroup(t, g, numbers(1, 4), nil)
		lowers := map[int]int{}
		for _, m := range g.Members {
			lowers[m.Number] = m.Lower
		}
		if want := map[int]int{1: 0, 2: 0, 3: 2, 4: 3}; !maps.Equal(lowers, want) {
			t.Fatalf("the group's members sit on the layers %v, want %v", lowers, want)
		}
	})
	t.Run("unbroken_ready_run_only", func(t *testing.T) {
		t.Parallel()
		prs := append(handChain(1, 5), plainPulls(6, 1)...)
		in := windowPass(t, prs)
		removeObservedCheck(&in.Snapshot.PullRequests[2], mergebot.CIOKCheck)
		want := slices.Concat(rows(prs, mergebot.LeftOutCIOKNotPassed, 3), rows(prs, mergebot.LeftOutWaitsForLayer, 4, 5))
		want[1].Behind, want[2].Behind = 3, 4
		requireGroup(t, mergebot.Build(in), []int{1, 2, 6}, want)
	})
	t.Run("made_a_github_stack_before_merge", func(t *testing.T) {
		t.Parallel()
		r, g, h := newHandStackLandRig(t)
		landHandStack(t, r, g)
		writes, _, _ := h.record()
		want := []string{"POST /repos/" + stagingRepo + "/stacks", "PUT /repos/" + stagingRepo + "/pulls/3/merge-async"}
		if !slices.Equal(writes, want) || !landed(t, r) {
			t.Fatalf("the landing wrote %v, want %v; staging=%+v failure=%q", writes, want, r.first(t), landingFailure(t, r))
		}
		if bodies := h.stackRequests(); len(bodies) != 1 || fmt.Sprint(bodies[0]["pull_requests"]) != "[2 3]" {
			t.Fatalf("the stack calls sent %v, want one stack of [2 3]", bodies)
		}
	})
	t.Run("one_call_on_top_layer", func(t *testing.T) {
		t.Parallel()
		r, g, _ := newHandStackLandRig(t)
		landHandStack(t, r, g)
		if got, want := g.merges(), []string{"merge #1 head-1", "merge-async #3 head-3", "merge #4 head-4"}; !slices.Equal(got, want) || !landed(t, r) {
			t.Fatalf("merges = %v, want %v; staging=%+v failure=%q", got, want, r.first(t), landingFailure(t, r))
		}
		want := []string{
			"success_posted confirmed=true #1@head-1=squash-1-of-1",
			"success_posted confirmed=true #2@head-2=squash-2-of-2,#3@head-3=squash-3-of-3",
			"success_posted confirmed=true #4@head-4=squash-4-of-4",
		}
		if got := journal(t, r); !slices.Equal(got, want) {
			t.Fatalf("journal =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	})
	t.Run("each_layer_at_its_tested_head", func(t *testing.T) {
		t.Parallel()
		r, g, h := newHandStackLandRig(t)
		landHandStack(t, r, g)
		if sha := oneBody(t, h)["sha"]; sha != "head-3" || !landed(t, r) {
			t.Fatalf("sha %v, want head-3; staging=%+v failure=%q", sha, r.first(t), landingFailure(t, r))
		}
		_, _, atCall := h.record()
		if want := map[string]string{"head-2": "success", "head-3": "success"}; fmt.Sprint(atCall[0]) != fmt.Sprint(want) {
			t.Fatalf("merge-bot at the call = %v, want %v", atCall[0], want)
		}
	})
	t.Run("branch_outside_chain_not_taken", func(t *testing.T) {
		t.Parallel()
		prs := slices.Concat(plainPulls(1, 1), handChain(2, 2), plainPulls(4, 1))
		requireGroup(t, mergebot.Build(windowRead(prs)), []int{1, 2, 3, 4}, nil)
		for i, branch := range map[int]string{1: "feature-x", 3: "release-x"} {
			prs[i].BaseRef = branch
			setStagingGitHubInputs(&prs[i], branch+"-head")
		}
		in := windowRead(prs)
		trunks := mergewindow.Trunks(mergewindow.HandChains(in.Snapshot))
		for n, branch := range map[int]string{2: "feature-x", 4: "release-x"} {
			if trunks[n].Branch != branch {
				t.Fatalf("#%d's trunk = %+v, want %q", n, trunks[n], branch)
			}
		}
		if !trunks[3].Known || trunks[3].Branch == botBranch {
			t.Fatalf("#3, above #2 on feature-x, reads the trunk %+v; want a known trunk outside %s", trunks[3], botBranch)
		}
		requireGroup(t, mergebot.Build(in), []int{1}, nil)
	})
}

// TestMergeBotStackMakesTheGitHubStackOfAChainOnce makes a chain made by hand a GitHub stack in a
// landing step of its own, from a read of the stack that holds the chain's lowest layer: a stack
// where none holds it, the layers above added to the stack of the lower ones, and no call where
// the chain already is a stack, as after a restart. The unit merges once the window reads the
// stack. A stack that holds other layers or GitHub's refusal ends the landing before any merge of
// the chain, a lost answer counts as the stack made, and a read that fails is read again.
func TestMergeBotStackMakesTheGitHubStackOfAChainOnce(t *testing.T) {
	t.Parallel()
	merged := []string{"merge #1 head-1", "merge-async #3 head-3", "merge #4 head-4"}
	for _, row := range []struct {
		name    string
		before  func(*stagingRig, *landingGitHub)
		calls   []string
		merges  []string
		failure string
	}{
		{"in no stack", func(*stagingRig, *landingGitHub) {}, []string{"read stack #2", "create stack [2 3]", "read stack #2", "read stack #2"}, merged, ""},
		{"the lower layer in a stack", func(_ *stagingRig, g *landingGitHub) { g.stacks[2] = []int{2} },
			[]string{"read stack #2", "add to stack 1002 [3]", "read stack #2", "read stack #2"}, merged, ""},
		{"already a stack, made before a restart", func(_ *stagingRig, g *landingGitHub) { g.stacks[3] = []int{2, 3} },
			[]string{"read stack #2", "read stack #2", "read stack #2"}, merged, ""},
		{"a lost answer to the stack it made", func(_ *stagingRig, g *landingGitHub) { g.loseCreate = true },
			[]string{"read stack #2", "create stack [2 3]", "read stack #2", "read stack #2", "read stack #2"}, merged, ""},
		{"with the layer made by hand above it", func(r *stagingRig, g *landingGitHub) { addHandLayer(r, g, 5, 3, "head-5") },
			[]string{"read stack #2", "create stack [2 3 5]", "read stack #2", "read stack #2"}, merged, ""},
		{"with a layer above whose head moved on GitHub", func(r *stagingRig, g *landingGitHub) { addHandLayer(r, g, 5, 3, "head-5-new") },
			[]string{"read stack #2", "create stack [2 3 5]", "read stack #2", "read stack #2", "read stack #2"}, merged, ""},
		{"without either branch of a fork above the unit", func(r *stagingRig, g *landingGitHub) {
			addHandLayer(r, g, 5, 3, "head-5")
			addHandLayer(r, g, 6, 3, "head-6")
		}, []string{"read stack #2", "create stack [2 3]", "read stack #2", "read stack #2"}, merged, ""},
		{"a stack of the unit, with a layer above GitHub does not add", func(r *stagingRig, g *landingGitHub) {
			g.stacks[3] = []int{2, 3}
			addHandLayer(r, g, 5, 3, "head-5")
			g.refuseStack = "Validation Failed"
		}, []string{"read stack #2", "add to stack 1002 [5]", "read stack #2", "read stack #2", "read stack #2"}, merged, ""},
		{"create is refused for an optional layer already in another stack", func(r *stagingRig, g *landingGitHub) {
			addHandLayer(r, g, 5, 3, "head-5")
			g.stacks[5] = []int{5}
		}, []string{"read stack #2", "create stack [2 3 5]", "read stack #2", "create stack [2 3]", "read stack #2", "read stack #2"}, merged, ""},
		{"add is refused for an optional layer above the unit", func(r *stagingRig, g *landingGitHub) {
			addHandLayer(r, g, 5, 3, "head-5")
			g.stacks[2] = []int{2}
			g.stacks[5] = []int{5}
		}, []string{"read stack #2", "add to stack 1002 [3 5]", "read stack #2", "add to stack 1002 [3]", "read stack #2", "read stack #2"}, merged, ""},
		{"a stack that holds another upper layer", func(_ *stagingRig, g *landingGitHub) {
			g.pulls[9] = &landingPull{head: "head-9", base: "branch-2"}
			g.stacks[9] = []int{2, 9}
		}, []string{"read stack #2"}, []string{"merge #1 head-1"}, "holds [2 9], not the chain [2 3]"},
		{"a stack that forks from the chain above the unit", func(r *stagingRig, g *landingGitHub) {
			addHandLayer(r, g, 5, 3, "head-5")
			g.pulls[9] = &landingPull{head: "head-9", base: "branch-3"}
			g.stacks[9] = []int{2, 3, 9}
		}, []string{"read stack #2", "read stack #2", "read stack #2", "read stack #2"}, merged, ""},
		{"a stack whose trunk is another stack branch", func(_ *stagingRig, g *landingGitHub) {
			g.stacks[2] = []int{2}
			g.stackTrunks = map[int]string{1002: "branch-9"}
		}, []string{"read stack #2"}, []string{"merge #1 head-1"}, `targets "branch-9" instead of `},
		{"without an upper pull request from another repository", func(r *stagingRig, g *landingGitHub) {
			addHandLayer(r, g, 5, 3, "head-5")
			r.readiness.Snapshot.PullRequests[len(r.readiness.Snapshot.PullRequests)-1].CrossRepository = true
		}, []string{"read stack #2", "create stack [2 3]", "read stack #2", "read stack #2"}, merged, ""},
		{"a stack GitHub refuses to make", func(_ *stagingRig, g *landingGitHub) { g.refuseStack = "Validation Failed" },
			[]string{"read stack #2", "create stack [2 3]", "read stack #2"}, []string{"merge #1 head-1"},
			"GitHub refused to make a stack of [2 3]: Validation Failed"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, g := newHandLandingRig(t)
			g.mu.Lock()
			row.before(r, g)
			g.mu.Unlock()
			landHandStack(t, r, g)
			if got := g.stackCalls(); !slices.Equal(got, row.calls) {
				t.Fatalf("the stack calls = %v, want %v", got, row.calls)
			}
			if got := g.merges(); !slices.Equal(got, row.merges) {
				t.Fatalf("merges = %v, want %v; failure=%q", got, row.merges, landingFailure(t, r))
			}
			if row.failure == "" {
				if !landed(t, r) {
					t.Fatalf("the group did not land: staging=%+v failure=%q", r.first(t), landingFailure(t, r))
				}
				return
			}
			if failure := landingFailure(t, r); landed(t, r) || !strings.Contains(failure, row.failure) {
				t.Fatalf("the landing's failure = %q, want one naming %q", failure, row.failure)
			}
		})
	}
	t.Run("a stack read that fails", func(t *testing.T) {
		t.Parallel()
		r, g := newHandLandingRig(t)
		g.mu.Lock()
		g.failStackRead = true
		g.mu.Unlock()
		landHandStack(t, r, g)
		if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1"}) || landed(t, r) || landingFailure(t, r) != "" {
			t.Fatalf("with the stack unread the landing merged %v, landed=%v, failure=%q; want #1 alone and the landing waiting", got, landed(t, r), landingFailure(t, r))
		}
		reads := g.stackCalls()
		if len(reads) < 2 || slices.ContainsFunc(reads, func(c string) bool { return c != "read stack #2" }) {
			t.Fatalf("with the stack unread the stack calls = %v, want reads of #2's stack alone, read again", reads)
		}
		g.mu.Lock()
		g.failStackRead = false
		g.mu.Unlock()
		r.landSteps(t, g, 8)
		calls := g.stackCalls()
		if got, want := calls[len(reads):], []string{"read stack #2", "create stack [2 3]", "read stack #2", "read stack #2"}; !slices.Equal(got, want) || !slices.Equal(g.merges(), merged) || !landed(t, r) {
			t.Fatalf("once read the stack calls = %v and merges = %v, want %v and %v; failure=%q", got, g.merges(), want, merged, landingFailure(t, r))
		}
	})
	t.Run("the member head moves during the live stack read", func(t *testing.T) {
		t.Parallel()
		r, g := newHandLandingRig(t)
		r.b.Writes = stackReadHook{LandWrites: g, afterRead: func() {
			g.mu.Lock()
			defer g.mu.Unlock()
			g.pulls[3].head = "head-3-new"
		}}
		r.landSteps(t, g, 2)
		if got := g.stackCalls(); !slices.Equal(got, []string{"read stack #2"}) {
			t.Fatalf("stack calls after a member push = %v, want only the stack read", got)
		}
		if failure := landingFailure(t, r); !strings.Contains(failure, "member head, state or base changed") {
			t.Fatalf("landing failure = %q, want a changed member", failure)
		}
	})
	t.Run("the lease ends during the live stack read", func(t *testing.T) {
		t.Parallel()
		r, g := newHandLandingRig(t)
		r.landSteps(t, g, 1)
		lease := r.b.WindowLease
		var loseLease context.CancelFunc
		r.b.Writes = stackReadHook{LandWrites: g, afterRead: func() { loseLease() }}
		r.b.WindowLease = func(ctx context.Context, run func(context.Context) error) (bool, error) {
			return lease(ctx, func(ctx context.Context) error {
				ctx, cancel := context.WithCancel(ctx)
				defer cancel()
				loseLease = cancel
				return run(ctx)
			})
		}
		r.landSteps(t, g, 1)
		if got := g.stackCalls(); !slices.Equal(got, []string{"read stack #2"}) {
			t.Fatalf("stack calls after lease loss = %v, want only the stack read", got)
		}
		r.b.WindowLease, r.b.Writes = lease, g
		landHandStack(t, r, g)
		if got := g.merges(); !slices.Equal(got, merged) || !landed(t, r) {
			t.Fatalf("merges after reacquiring the lease = %v, want %v; failure=%q", got, merged, landingFailure(t, r))
		}
	})
	t.Run("the window reads the tested layers before the optional upper layer", func(t *testing.T) {
		t.Parallel()
		r, g := newHandLandingRig(t)
		addHandLayer(r, g, 5, 3, "head-5")
		g.stacks[5] = []int{2, 3, 5}
		for i := range r.readiness.Snapshot.PullRequests {
			p := &r.readiness.Snapshot.PullRequests[i]
			if p.Number == 2 || p.Number == 3 {
				p.Stack = &mergewindow.StackPlace{Number: 1002, Trunk: botBranch}
			}
		}
		r.landSteps(t, g, 2)
		if got := g.merges(); !slices.Equal(got, merged[:2]) {
			t.Fatalf("merges with only the tested layers read by the window = %v, want %v", got, merged[:2])
		}
		if got, want := g.stackCalls(), []string{"read stack #2", "read stack #2", "read stack #2"}; !slices.Equal(got, want) {
			t.Fatalf("stack calls after the window read the tested layers = %v, want the read of the whole chain's stack, then the reads before the successes and before the merge, %v", got, want)
		}
	})
	t.Run("a singleton bottom already stacked below a moved upper layer", func(t *testing.T) {
		t.Parallel()
		r, g := newLandingRig(t)
		addHandLayer(r, g, 5, 1, "head-5-new")
		g.stacks[5] = []int{1, 5}
		r.landSteps(t, g, 1)
		if got := g.merges(); len(got) != 0 {
			t.Fatalf("merges before the window reads the stack = %v, want none", got)
		}
		landHandStack(t, r, g)
		want := []string{"merge-async #1 head-1", "merge #2 head-2", "merge #3 head-3", "merge #4 head-4"}
		if got := g.merges(); !slices.Equal(got, want) || !landed(t, r) {
			t.Fatalf("merges after the window reads the stack = %v, want %v; failure=%q", got, want, landingFailure(t, r))
		}
	})
	t.Run("an upper layer moved before the singleton bottom joined a stack", func(t *testing.T) {
		t.Parallel()
		r, g := newLandingRig(t)
		addHandLayer(r, g, 5, 1, "head-5-new")
		r.landSteps(t, g, 1)
		if got := g.merges(); len(got) != 0 {
			t.Fatalf("merges before the window reads the stack = %v, want none", got)
		}
		if got, want := g.stackCalls(), []string{"read stack #1", "create stack [1 5]"}; !slices.Equal(got, want) {
			t.Fatalf("stack calls with no live stack = %v, want %v", got, want)
		}
		landHandStack(t, r, g)
		want := []string{"merge-async #1 head-1", "merge #2 head-2", "merge #3 head-3", "merge #4 head-4"}
		if got := g.merges(); !slices.Equal(got, want) || !landed(t, r) {
			t.Fatalf("merges after the window reads the stack = %v, want %v; failure=%q", got, want, landingFailure(t, r))
		}
	})
	t.Run("a GitHub stack of the unit below a layer made by hand", func(t *testing.T) {
		t.Parallel()
		r, g := newLandingRig(t, 2, 3)
		addHandLayer(r, g, 5, 3, "head-5")
		landHandStack(t, r, g)
		added, merged := callIndex(g, "add to stack 1002 [5]"), callIndex(g, "merge-async #3 head-3")
		if added < 0 || merged < added || !landed(t, r) {
			t.Fatalf("the layer made by hand above a GitHub stack: added at call %d, merge call at %d, landed=%t failure=%q; want #5 added to the stack before the merge call; calls=%v",
				added, merged, landed(t, r), landingFailure(t, r), g.calls)
		}
	})
	t.Run("a pull request GitHub put in a stack after the window read it", func(t *testing.T) {
		t.Parallel()
		r, g := newLandingRig(t)
		g.mu.Lock()
		g.pulls[5] = &landingPull{head: "head-5", base: "branch-1"}
		g.stacks[5] = []int{1, 5}
		g.mu.Unlock()
		r.landSteps(t, g, 1)
		if got := g.merges(); len(got) != 0 {
			t.Fatalf("merges before the window reads #1's stack = %v, want none: GitHub refuses a direct merge of a stacked pull request", got)
		}
		landHandStack(t, r, g)
		want := []string{"merge-async #1 head-1", "merge #2 head-2", "merge #3 head-3", "merge #4 head-4"}
		if got := g.merges(); !slices.Equal(got, want) || !landed(t, r) {
			t.Fatalf("merges after the window reads #1's stack = %v, want %v; failure=%q", got, want, landingFailure(t, r))
		}
	})
	t.Run("a chain of 31 layers made by hand", func(t *testing.T) {
		t.Parallel()
		s := mergewindow.HandChains(mergewindow.Snapshot{DefaultBranch: botBranch, BaseSHA: botBaseSHA, PullRequests: handChain(1, 31)})
		prs := make(map[int]mergewindow.PullRequest, len(s.PullRequests))
		for _, p := range s.PullRequests {
			prs[p.Number] = p
		}
		unit := make([]mergebot.Member, 30)
		for i := range unit {
			unit[i] = mergebot.Member{Number: i + 1, Head: prs[i+1].Head}
		}
		if chain := mergebot.HandChainOfForTest(unit, prs); !slices.Equal(chain, numbers(1, 31)) {
			t.Fatalf("the chain above a unit of the 30 lowest layers = %v, want the 31 layers", chain)
		}
	})
	t.Run("a refused optional extension is not repeated while preparing the merge", func(t *testing.T) {
		t.Parallel()
		r, g := newHandLandingRig(t)
		addHandLayer(r, g, 5, 3, "head-5")
		g.stacks[3] = []int{2, 3}
		g.refuseStack = "Validation Failed"
		g.onAddToStack = func() { g.failPrepare = true }
		r.landSteps(t, g, 4)
		if got := g.merges(); !slices.Equal(got, merged[:1]) {
			t.Fatalf("merges before the unit's grant recovers = %v, want %v", got, merged[:1])
		}
		g.failPrepare = false
		r.landSteps(t, g, 4)
		if got := g.merges(); !slices.Equal(got, merged) || !landed(t, r) {
			t.Fatalf("merges after the unit's grant recovers = %v, want %v; failure=%q", got, merged, landingFailure(t, r))
		}
		calls := slices.DeleteFunc(g.stackCalls(), func(s string) bool { return strings.HasPrefix(s, "read stack ") })
		if want := []string{"add to stack 1002 [5]"}; !slices.Equal(calls, want) {
			t.Fatalf("stack writes = %v, want %v", calls, want)
		}
	})
}

// TestMergeBotLandingStopsWhereAPersonUnstacksTheGitHubStackItMade: where a person unstacks the
// GitHub stack that a landing made of a chain made by hand while that landing runs, the landing
// makes no stack of the chain again: it merges none of the chain and stops, also where the landing
// made the stack before a restart and lost its record of it. A stack the window read at the
// staging, gone before the unit starts, the landing makes again
// (TestMergeBotStackLandsOnlyAGitHubStackThatStillHoldsTheUnit).
func TestMergeBotLandingStopsWhereAPersonUnstacksTheGitHubStackItMade(t *testing.T) {
	t.Parallel()
	dropAfterSuccesses := func(g *landingGitHub) {
		g.onPost = func(post githubapp.CheckRunPost) {
			if post.HeadSHA == "head-3" && post.Conclusion == "success" {
				dropStackOf(g, 2)
			}
		}
	}
	for _, row := range []struct {
		name    string
		unstack func(*landingGitHub)
		made    []string
	}{
		{"before the window reads the stack", func(g *landingGitHub) { g.onCreateStack = func() { dropStackOf(g, 2) } },
			[]string{"create stack [2 3]"}},
		{"after the successes, before the merge call", dropAfterSuccesses, []string{"create stack [2 3]"}},
		{"made before a restart, its record lost", func(g *landingGitHub) {
			g.stacks[3] = []int{2, 3}
			dropAfterSuccesses(g)
		}, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, g := newHandLandingRig(t)
			g.mu.Lock()
			row.unstack(g)
			g.mu.Unlock()
			g.pending = 1
			r.landSteps(t, g, 10)
			made := slices.DeleteFunc(g.stackCalls(), func(c string) bool { return !strings.HasPrefix(c, "create stack ") })
			if failure := landingFailure(t, r); landed(t, r) || !strings.Contains(failure, "a person unstacked [2 3]") ||
				!slices.Equal(made, row.made) || !slices.Equal(g.merges(), []string{"merge #1 head-1"}) {
				t.Fatalf("after a person unstacked the stack the landing made: landed=%t failure=%q stacks made %v merges %v; want the landing stopped for that, the stacks made %v and none of the chain merged; calls=%v",
					landed(t, r), failure, made, g.merges(), row.made, g.calls)
			}
		})
	}
}
