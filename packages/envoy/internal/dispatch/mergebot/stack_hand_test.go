//go:build testhooks

package mergebot_test

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// handChain is n pull requests from first, each based on the head branch of the one below and the
// lowest on the default branch: a chain made by hand, in no GitHub stack, whose stacks were read.
func handChain(first, n int) []mergewindow.PullRequest {
	prs := make([]mergewindow.PullRequest, n)
	for i := range prs {
		p := readyPull(first+i, 1)
		p.StackKnown = true
		if i > 0 {
			p.BaseRef = prs[i-1].HeadRef
			setStagingGitHubInputs(&p, prs[i-1].Head)
			p.GitHubReadiness.Rules.Ref = botBranch
		}
		prs[i] = p
	}
	return prs
}

// newHandStackLandRig is a landing of #1 to #4 in which #2 and #3 are a chain made by hand, #3
// based on #2's head branch and neither in a GitHub stack, whose writes go through
// mergebotgithub.LandWrites to a stand-in of GitHub's stack and merge endpoints.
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
		landStack(t, r, g)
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
		landStack(t, r, g)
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
		landStack(t, r, g)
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
		prs[1].BaseRef = "feature-x"
		prs[3].BaseRef = "release-x"
		requireGroup(t, mergebot.Build(windowRead(prs)), []int{1}, nil)
	})
}

// TestMergeBotStackMakesTheGitHubStackOfAChainOnce reads the stack that holds a chain's lowest
// layer right before the merge: it makes a stack where none holds it, adds the layers above to the
// stack of the lower ones, makes no call where the chain already is a stack, as after a restart,
// and sends no merge call where the stack holds other layers or its read fails.
func TestMergeBotStackMakesTheGitHubStackOfAChainOnce(t *testing.T) {
	t.Parallel()
	merged := []string{"merge #1 head-1", "merge-async #3 head-3", "merge #4 head-4"}
	for _, row := range []struct {
		name    string
		before  func(*landingGitHub)
		calls   []string
		merges  []string
		failure string
	}{
		{"in no stack", func(*landingGitHub) {}, []string{"read stack #2", "create stack [2 3]"}, merged, ""},
		{"the lower layer in a stack", func(g *landingGitHub) { g.stacks[2] = []int{2} },
			[]string{"read stack #2", "add to stack 1002 [3]"}, merged, ""},
		{"already a stack, made before a restart", func(g *landingGitHub) { g.stacks[3] = []int{2, 3} },
			[]string{"read stack #2"}, merged, ""},
		{"a stack that holds another upper layer", func(g *landingGitHub) {
			g.pulls[9] = &landingPull{head: "head-9", base: "branch-2"}
			g.stacks[9] = []int{2, 9}
		}, []string{"read stack #2"}, []string{"merge #1 head-1"}, "holds [2 9], not the unit [2 3]"},
		{"a stack read that fails", func(g *landingGitHub) { g.failStackRead = true },
			[]string{"read stack #2"}, []string{"merge #1 head-1"}, "could not read the GitHub stack of #2"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r, g := newHandLandingRig(t)
			g.mu.Lock()
			row.before(g)
			g.mu.Unlock()
			landStack(t, r, g)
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
}
