package mergewindow

import (
	"fmt"
	"slices"
	"testing"
)

// TestAReplayedStackMovesTheChainsAboveItAsAFreshReadDoes replays the stack of #2 in main <- #1 <-
// #2 <- #3, whose stack was not read, and compares each world the replay makes with a fresh window
// of the same completed facts. #3, read in no GitHub stack and under the rules of #2's head branch,
// lands nowhere the window knows until #2's stack reads; in each world its chain made by hand moves
// to main, and the world judges it again under main's rules, as the fresh window does, rather than
// keep the readiness it had under the rules of #2's head branch.
func TestAReplayedStackMovesTheChainsAboveItAsAFreshReadDoes(t *testing.T) {
	t.Parallel()
	layer := func(n int, base, below, rules string) PullRequest {
		p := observedPull(n, fmt.Sprintf("h%d", n))
		p.HeadRef, p.BaseRef = fmt.Sprintf("b%d", n), base
		o := *p.GitHubReadiness
		read := *o.Rules
		read.Ref = rules
		o.BaseRef, o.Base, o.Rules = base, below, &read
		p.GitHubReadiness = &o
		return p
	}
	two := layer(2, "b1", "h1", "main")
	two.Unread = []string{UnreadStack}
	s := Snapshot{Repo: "acme/widgets", DefaultBranch: "main", BaseSHA: "base", QueueCap: 3,
		PullRequests: []PullRequest{layer(1, "main", "base", "main"), two, layer(3, "b2", "h2", "b2")}}
	w := newWindow(s)
	if w.trunkKnown[2] || w.handWait[2] != 1 || !w.readiness[2].Ready {
		t.Fatalf("UNKNOWN: before the replay #3 lands on %q (known %t, waits on %d), judged %+v; want a wait on #2's stack and ready", w.trunk[2], w.trunkKnown[2], w.handWait[2], w.readiness[2])
	}
	facts := []replayFact{{key: replayKey{kind: replayStack, name: "the stack of #2"}, pull: 2, members: []int{1}}}
	stacks := []StackPlace{{Number: 9, Trunk: "main"}}
	moved := 0
	for value := range 1 + len(stacks) {
		v, _ := w.world(facts, []int{value}, nil, nil, stacks, nil)
		completed := s
		completed.PullRequests = slices.Clone(s.PullRequests)
		p := &completed.PullRequests[1]
		p.Unread, p.Stack = nil, nil
		if value > 0 {
			p.Stack = &stacks[value-1]
		}
		fresh := newWindow(completed)
		for i := range fresh.prs {
			n := fresh.prs[i].Number
			got := fmt.Sprintf("trunk %q by hand, %q (known %t, waits on %d), chain %v, run %v", v.prs[i].HandTrunk, v.trunk[i], v.trunkKnown[i], v.handWait[i], v.chain[i], v.stackRun(i))
			want := fmt.Sprintf("trunk %q by hand, %q (known %t, waits on %d), chain %v, run %v", fresh.prs[i].HandTrunk, fresh.trunk[i], fresh.trunkKnown[i], fresh.handWait[i], fresh.chain[i], fresh.stackRun(i))
			if got != want {
				t.Errorf("world %d: #%d lands with %s; a fresh read of its facts gives %s", value, n, got, want)
			}
			if v.readiness[i] != fresh.readiness[i] {
				t.Errorf("world %d: #%d is judged %+v; a fresh read of its facts judges it %+v", value, n, v.readiness[i], fresh.readiness[i])
			}
		}
		if v.prs[2].HandTrunk != w.prs[2].HandTrunk {
			moved++
		}
	}
	if moved == 0 {
		t.Fatal("UNKNOWN: no world moved #3's trunk, so this cannot see the rule")
	}
}
