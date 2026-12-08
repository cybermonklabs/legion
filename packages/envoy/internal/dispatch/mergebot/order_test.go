package mergebot_test

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

// Check c-order. The bot takes ready pull requests in the window's admission order (R2):
// delivery rank, then earliest readiness, then number. Readiness does not move a lower rank
// ahead of a higher one.
func TestMergeBotOrderTakesThemByDeliveryRank(t *testing.T) {
	t.Parallel()
	// #11 is P3, #12 P1 and #13 P2, and the window lists them in number order, which is the
	// order they became ready in.
	in := botInput([]mergewindow.PullRequest{readyPull(11, 3), readyPull(12, 1), readyPull(13, 2)}, landedOutcomes(100))
	g := mergebot.Build(in)
	if want := []int{12, 13, 11}; !slices.Equal(botMembers(g), want) {
		t.Fatalf("the group applies %v, want %v: the highest delivery rank first", botMembers(g), want)
	}
	for i, m := range g.Members {
		if m.Head != botHead(m.Number) || m.Rank.IssueKey != fmt.Sprintf("INFRA-%d", m.Number) {
			t.Fatalf("member %d is %+v, want #%d at its head with its issue's rank", i, m, m.Number)
		}
	}
}

// Board rank orders two pull requests of one project at one priority before readiness does.
// Equal ranks and readiness times leave the lower pull-request number first.
func TestMergeBotOrderBreaksTiesByBoardRankThenNumber(t *testing.T) {
	t.Parallel()
	high, low := readyPull(21, 1), readyPull(22, 1)
	high.Rank.BoardRank, low.Rank.BoardRank = "m", "a"
	equalOne, equalTwo := readyPull(23, 1), readyPull(24, 1)
	equalOne.Rank.Project, equalTwo.Rank.Project = "OTHER", "OTHER"
	equalOne.Rank.BoardRank, equalTwo.Rank.BoardRank = "z", "z"
	in := botInput([]mergewindow.PullRequest{equalTwo, high, low, equalOne}, landedOutcomes(100))
	g := mergebot.Build(in)
	members := botMembers(g)
	if want := []int{22, 21}; !slices.Equal(members[:2], want) {
		t.Fatalf("the group applies %v, want the board ranks %v first", members, want)
	}
	if want := []int{23, 24}; !slices.Equal(members[2:], want) {
		t.Fatalf("the group applies %v, want the equal ranks in number order %v", members, want)
	}
}

func TestMergeBotOrderBreaksEqualRanksByEarliestReadiness(t *testing.T) {
	t.Parallel()
	early := botPassAt.Add(-time.Hour)
	late := botPassAt.Add(-time.Minute)
	for _, tc := range []struct {
		name          string
		first, second time.Time
		want          []int
	}{
		{"older higher number", late, early, []int{2, 1}},
		{"older lower number", early, late, []int{1, 2}},
		{"same time", early, early, []int{1, 2}},
		{"unrecorded lower number", time.Time{}, early, []int{2, 1}},
		{"unrecorded higher number", early, time.Time{}, []int{1, 2}},
		{"neither recorded", time.Time{}, time.Time{}, []int{1, 2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			one, two := readyPull(1, 1), readyPull(2, 1)
			one.Rank.BoardRank, two.Rank.BoardRank = "a", "a"
			in := botInput([]mergewindow.PullRequest{two, one}, landedOutcomes(100))
			for i := range in.Evaluation.Admissions {
				if in.Evaluation.Admissions[i].Number == 1 {
					in.Evaluation.Admissions[i].Since = tc.first
				} else {
					in.Evaluation.Admissions[i].Since = tc.second
				}
			}
			if got := botMembers(mergebot.Build(in)); !slices.Equal(got, tc.want) {
				t.Fatalf("equal-rank group order = %v, want %v", got, tc.want)
			}
		})
	}
}

// A pull request the window holds is in no group, whatever its rank, and the group's record says
// why by its code, beside its rank (R2; R8's words on the issue come later).
func TestMergeBotOrderLeavesOutWhatTheWindowHolds(t *testing.T) {
	t.Parallel()
	in := botInput([]mergewindow.PullRequest{readyPull(31, 1), readyPull(32, 2)}, landedOutcomes(100))
	in.Evaluation.Admissions[0].Kind = mergewindow.Held
	in.Evaluation.Admissions[0].Reason = "its merge would add a conflict to #30"
	g := mergebot.Build(in)
	if want := []int{32}; !slices.Equal(botMembers(g), want) {
		t.Fatalf("the group applies %v, want %v: the window holds #31", botMembers(g), want)
	}
	want := []mergebot.LeftOut{{Number: 31, Rank: in.Snapshot.PullRequests[0].Rank, Reason: mergebot.LeftOutHeld}}
	if !leftOutEqual(g.LeftOut, want) {
		t.Fatalf("the group leaves out\n%v\nwant\n%v", leftOutText(g.LeftOut), leftOutText(want))
	}
}

// stackedOn makes p a layer of stack 7, based on the head branch of lower, with trunk main, as
// GitHub's stack read gives it (mergewindow.PullRequest.Stack).
func stackedOn(p mergewindow.PullRequest, lower mergewindow.PullRequest) mergewindow.PullRequest {
	p.BaseRef, p.Stack, p.StackKnown = lower.HeadRef, &mergewindow.StackPlace{Number: 7, Trunk: botBranch}, true
	return p
}

// stackBottom makes p the bottom layer of stack 7, based on main.
func stackBottom(p mergewindow.PullRequest) mergewindow.PullRequest {
	p.Stack, p.StackKnown = &mergewindow.StackPlace{Number: 7, Trunk: botBranch}, true
	return p
}

// A layer of a stack goes into a group only after the layer below it, which the group must hold:
// the group applies one squash commit for each pull request on main, and an upper layer's change
// is made on its lower layer's. A group that holds the upper layer alone tests a tree that no
// merge makes. So an upper layer whose lower layer the group does not hold is left out waiting
// for it (waits_for_layer, the lower pull request in Behind), whether the window's queue cap made
// it wait or the bot's own readiness left the lower layer out, and a ready upper layer of higher
// rank takes its lower layer into the group first, at its own place, as the window's rank order
// lends the upper layer's rank to the layers under it (mergewindow, lend).
func TestMergeBotOrderTakesALayerOnlyAfterTheLayerBelowIt(t *testing.T) {
	t.Parallel()
	bottom := stackBottom(readyPull(30, 2))
	top := stackedOn(readyPull(31, 1), bottom)
	other := readyPull(40, 1)
	other.Rank.BoardRank = "r999"

	t.Run("the window's queue cap makes the top wait for a bottom it cannot free", func(t *testing.T) {
		t.Parallel()
		unapproved := bottom
		unapproved.Approvals = nil
		s := mergewindow.Snapshot{Repo: botRepo, DefaultBranch: botBranch, BaseSHA: botBaseSHA, RequiredChecks: botRequired,
			QueueCap: 5, PullRequests: []mergewindow.PullRequest{unapproved, top, other}}
		// The conflict worker answers every question the verdict asks clean, so only the cap and
		// the stack decide.
		answers := mergewindow.Answers{}
		for _, q := range mergewindow.Needed(s) {
			answers[mergewindow.ConflictKey{Base: s.BaseSHA, Below: q.Below, Head: q.Head, Protected: q.Protected}] = conflicts.Answer{
				Question: q, Verdict: conflicts.VerdictClean, Method: conflicts.MethodVersion}
		}
		in := mergebot.Input{Repo: botRepo, Now: botPassAt, Mode: mergebot.ModePrint, Snapshot: s, Evaluation: mergewindow.Evaluate(s, answers),
			Results: map[int]mergebot.IssueResults{30: {Read: true}, 31: {Read: true}, 40: {Read: true}}, Outcomes: landedOutcomes(100)}
		g := mergebot.Build(in)
		if want := []int{40}; !slices.Equal(botMembers(g), want) {
			t.Fatalf("the group applies %v, want %v", botMembers(g), want)
		}
		want := []mergebot.LeftOut{{Number: 31, Rank: top.Rank, Reason: mergebot.LeftOutWaitsForLayer, Behind: 30}}
		if !leftOutEqual(g.LeftOut, want) {
			t.Fatalf("the group leaves out\n%v\nwant\n%v", leftOutText(g.LeftOut), leftOutText(want))
		}
	})

	t.Run("the bot's readiness leaves out a bottom the window frees", func(t *testing.T) {
		t.Parallel()
		running := bottom
		running.SuccessfulChecks = []string{"pr-title", "legion-verdict"}
		g := mergebot.Build(botInput([]mergewindow.PullRequest{running, top, other}, landedOutcomes(100)))
		if want := []int{40}; !slices.Equal(botMembers(g), want) {
			t.Fatalf("the group applies %v, want %v: the top has no bottom to stand on", botMembers(g), want)
		}
		want := []mergebot.LeftOut{
			{Number: 30, Rank: bottom.Rank, Reason: mergebot.LeftOutCIOKNotPassed},
			{Number: 31, Rank: top.Rank, Reason: mergebot.LeftOutWaitsForLayer, Behind: 30},
		}
		if !leftOutEqual(g.LeftOut, want) {
			t.Fatalf("the group leaves out\n%v\nwant\n%v", leftOutText(g.LeftOut), leftOutText(want))
		}
	})

	t.Run("a ready top takes its bottom in at its own rank", func(t *testing.T) {
		t.Parallel()
		g := mergebot.Build(botInput([]mergewindow.PullRequest{bottom, top, other}, landedOutcomes(100)))
		// The top is P1 at the board rank of #31, above #40's; the bottom is P2 and comes in
		// right before the top.
		if want := []int{30, 31, 40}; !slices.Equal(botMembers(g), want) || len(g.LeftOut) != 0 {
			t.Fatalf("the group applies %v and leaves out\n%v\nwant %v and nothing left out", botMembers(g), leftOutText(g.LeftOut), want)
		}
	})

	t.Run("a top whose bottom fills the group", func(t *testing.T) {
		t.Parallel()
		var prs []mergewindow.PullRequest
		for number := 1; number <= 9; number++ {
			prs = append(prs, readyPull(number, 0))
		}
		g := mergebot.Build(botInput(append(prs, bottom, top), landedOutcomes(50)))
		if want := []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 30}; !slices.Equal(botMembers(g), want) {
			t.Fatalf("the group applies %v, want %v", botMembers(g), want)
		}
		want := []mergebot.LeftOut{{Number: 31, Rank: top.Rank, Reason: mergebot.LeftOutBeyondSize}}
		if !leftOutEqual(g.LeftOut, want) {
			t.Fatalf("the group leaves out\n%v\nwant\n%v", leftOutText(g.LeftOut), leftOutText(want))
		}
	})

	t.Run("a layer whose base branch no open pull request heads", func(t *testing.T) {
		t.Parallel()
		lost := top
		lost.BaseRef = "branch-gone"
		g := mergebot.Build(botInput([]mergewindow.PullRequest{lost, other}, landedOutcomes(100)))
		if want := []int{40}; !slices.Equal(botMembers(g), want) {
			t.Fatalf("the group applies %v, want %v", botMembers(g), want)
		}
		want := []mergebot.LeftOut{{Number: 31, Rank: top.Rank, Reason: mergebot.LeftOutFactNotRead, Fact: mergebot.LeftOutFactStack}}
		if !leftOutEqual(g.LeftOut, want) {
			t.Fatalf("the group leaves out\n%v\nwant\n%v", leftOutText(g.LeftOut), leftOutText(want))
		}
	})
}
