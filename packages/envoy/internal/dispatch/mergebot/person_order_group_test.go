package mergebot_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

func TestPersonOrderGroupPlacement(t *testing.T) {
	for _, tc := range []struct {
		name string
		mode string
		next bool
		want []int
	}{
		{"next", mergebot.ModeLand, true, []int{3, 1, 2}},
		{"rank before holder", mergebot.ModeLand, false, []int{3, 1, 2}},
		{"stage never follows", mergebot.ModeStage, true, []int{1, 2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := botInput([]mergewindow.PullRequest{readyPull(1, 1), readyPull(2, 1), readyPull(3, 1)}, 4)
			in.Mode = tc.mode
			in.Evaluation.Admissions[2].Kind = mergewindow.Held
			in.Evaluation.Heads = []mergewindow.HeadVerdict{{PullRequests: []mergewindow.PullRequestVerdict{{Number: 3, Kind: mergewindow.Held, Holders: []mergewindow.Holder{{Number: 1}}}}}}
			in.PersonOrders = map[int]mergebot.PersonOrderPlacement{3: {Head: botHead(3), Next: tc.next}}
			got := botMembers(mergebot.Build(in))
			if !slices.Equal(got, tc.want) {
				t.Fatalf("members = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestPersonOrderAtRankKeepsUnrelatedHigherRankAhead(t *testing.T) {
	in := botInput([]mergewindow.PullRequest{readyPull(1, 1), readyPull(2, 1), readyPull(3, 1)}, 4)
	in.Mode = mergebot.ModeLand
	in.Evaluation.Admissions[2].Kind = mergewindow.Held
	in.Evaluation.Heads = []mergewindow.HeadVerdict{{PullRequests: []mergewindow.PullRequestVerdict{{Number: 3, Kind: mergewindow.Held, Holders: []mergewindow.Holder{{Number: 2}}}}}}
	in.PersonOrders = map[int]mergebot.PersonOrderPlacement{3: {Head: botHead(3)}}
	if got := botMembers(mergebot.Build(in)); !slices.Equal(got, []int{1, 3, 2}) {
		t.Fatalf("members = %v, want [1 3 2]", got)
	}
}

func TestPersonOrderDoesNotLiftOtherReadiness(t *testing.T) {
	p := readyPull(3, 1)
	p.SuccessfulChecks = []string{mergebot.CIOKCheck, "private-names", "legion-verdict"}
	in := botInput([]mergewindow.PullRequest{p}, 4)
	in.Mode = mergebot.ModeLand
	in.Evaluation.Admissions[0].Kind = mergewindow.Held
	in.PersonOrders = map[int]mergebot.PersonOrderPlacement{3: {Head: p.Head, Next: true}}
	g := mergebot.Build(in)
	if len(g.Members) != 0 || len(g.LeftOut) != 1 || g.LeftOut[0].Reason != mergebot.LeftOutCheckNotPassed || g.LeftOut[0].Check != "pr-title" {
		t.Fatalf("group = %+v, want pr-title refusal", g)
	}
}
