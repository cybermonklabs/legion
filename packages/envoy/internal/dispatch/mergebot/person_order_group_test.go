package mergebot_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// heldAt is the window's hold of pull request number at its head, held by holder, as the window
// records it: a verdict of the head (Evaluation.Heads), with no admission.
func heldAt(number, holder int) mergewindow.HeadVerdict {
	return mergewindow.HeadVerdict{Head: botHead(number), Conclusion: "failure",
		PullRequests: []mergewindow.PullRequestVerdict{{Number: number, Kind: mergewindow.Held, Holders: []mergewindow.Holder{{Number: holder}}}}}
}

// withoutAdmission is in with number's admission removed, as the window lists no held head.
func withoutAdmission(in mergebot.Input, number int) mergebot.Input {
	in.Evaluation.Admissions = slices.DeleteFunc(slices.Clone(in.Evaluation.Admissions), func(a mergewindow.Admission) bool { return a.Number == number })
	return in
}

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
			in := withoutAdmission(botInput([]mergewindow.PullRequest{readyPull(1, 1), readyPull(2, 1), readyPull(3, 1)}, 4), 3)
			in.Mode = tc.mode
			in.Evaluation.Heads = []mergewindow.HeadVerdict{heldAt(3, 1)}
			in.PersonOrders = map[int]mergebot.PersonOrderPlacement{3: {Head: botHead(3), Next: tc.next}}
			got := botMembers(mergebot.Build(in))
			if !slices.Equal(got, tc.want) {
				t.Fatalf("members = %v, want %v", got, tc.want)
			}
		})
	}
}

// The window records a hold only as the held head's verdict and lists no admission for it, so an
// order lifts exactly that verdict: one at the head the order covers. A hold recorded at another
// head of the pull request, or an order of another head, lifts nothing, and the held pull request
// stays out of the group.
func TestPersonOrderLiftsOnlyTheHoldTheWindowRecordsAtTheCoveredHead(t *testing.T) {
	for _, tc := range []struct {
		name      string
		heldHead  string
		orderHead string
		want      []int
	}{
		{"the hold at the covered head", botHead(3), botHead(3), []int{3, 1, 2}},
		{"a hold at another head", botHead(9), botHead(3), []int{1, 2}},
		{"an order of another head", botHead(3), botHead(9), []int{1, 2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := withoutAdmission(botInput([]mergewindow.PullRequest{readyPull(1, 1), readyPull(2, 1), readyPull(3, 1)}, 4), 3)
			in.Mode = mergebot.ModeLand
			hold := heldAt(3, 1)
			hold.Head = tc.heldHead
			in.Evaluation.Heads = []mergewindow.HeadVerdict{hold}
			in.PersonOrders = map[int]mergebot.PersonOrderPlacement{3: {Head: tc.orderHead, Next: true}}
			if got := botMembers(mergebot.Build(in)); !slices.Equal(got, tc.want) {
				t.Fatalf("members = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestPersonOrderAtRankKeepsUnrelatedHigherRankAhead(t *testing.T) {
	in := withoutAdmission(botInput([]mergewindow.PullRequest{readyPull(1, 1), readyPull(2, 1), readyPull(3, 1)}, 4), 3)
	in.Mode = mergebot.ModeLand
	in.Evaluation.Heads = []mergewindow.HeadVerdict{heldAt(3, 2)}
	in.PersonOrders = map[int]mergebot.PersonOrderPlacement{3: {Head: botHead(3)}}
	if got := botMembers(mergebot.Build(in)); !slices.Equal(got, []int{1, 3, 2}) {
		t.Fatalf("members = %v, want [1 3 2]", got)
	}
}

// "At its rank" places the lifted pull request where its own delivery rank puts it among the free
// ones, also when its holder is not on the admission list (the window holds the holder too), so
// it never sits behind lower-ranked pull requests or falls beyond the group's size for them.
func TestPersonOrderAtRankRanksByItsOwnRankWhenItsHolderIsNotListed(t *testing.T) {
	for _, tc := range []struct {
		name     string
		priority int
		size     int
		want     []int
	}{
		{"above the free ones", 0, 2, []int{3, 1}},
		{"below the free ones", 3, 4, []int{1, 2, 3}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := withoutAdmission(botInput([]mergewindow.PullRequest{readyPull(1, 1), readyPull(2, 1), readyPull(3, tc.priority)}, tc.size), 3)
			in.Mode = mergebot.ModeLand
			in.Evaluation.Heads = []mergewindow.HeadVerdict{heldAt(3, 9)}
			in.PersonOrders = map[int]mergebot.PersonOrderPlacement{3: {Head: botHead(3)}}
			if got := botMembers(mergebot.Build(in)); !slices.Equal(got, tc.want) {
				t.Fatalf("members = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestPersonOrderDoesNotLiftOtherReadiness(t *testing.T) {
	p := readyPull(3, 1)
	p.SuccessfulChecks = []string{mergebot.CIOKCheck, "private-names", "legion-verdict"}
	in := withoutAdmission(botInput([]mergewindow.PullRequest{p}, 4), 3)
	in.Mode = mergebot.ModeLand
	in.Evaluation.Heads = []mergewindow.HeadVerdict{heldAt(3, 1)}
	in.PersonOrders = map[int]mergebot.PersonOrderPlacement{3: {Head: p.Head, Next: true}}
	g := mergebot.Build(in)
	if len(g.Members) != 0 || len(g.LeftOut) != 1 || g.LeftOut[0].Reason != mergebot.LeftOutCheckNotPassed || g.LeftOut[0].Check != "pr-title" {
		t.Fatalf("group = %+v, want pr-title refusal", g)
	}
}
