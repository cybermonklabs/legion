package mergebot_test

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
)

func TestMergeBotOrderDelegatesEveryPairToCompareRank(t *testing.T) {
	t.Parallel()
	prs := []mergewindow.PullRequest{readyPull(1, 1), readyPull(2, 1), readyPull(3, 0), readyPull(4, 2), readyPull(5, 1), readyPull(6, 1)}
	setBoardRank(&prs[0], "INFRA", "z")
	setBoardRank(&prs[1], "OTHER", "a")
	setBoardRank(&prs[2], "INFRA", "z")
	setBoardRank(&prs[3], "INFRA", "a")
	setBoardRank(&prs[4], "INFRA", "b")
	prs[0].Rank.Ranked.Effective = prs[1].Rank.Ranked.Own
	p0, p3 := 0, 3
	prs[2].Rank.Priority, prs[3].Rank.Priority = &p0, &p3
	prs[5].Rank = mergewindow.DeliveryRank{Known: true}
	for i, a := range prs {
		for j, b := range prs {
			if i == j {
				continue
			}
			t.Run(fmt.Sprintf("%d_against_%d", a.Number, b.Number), func(t *testing.T) {
				in := botInput([]mergewindow.PullRequest{a, b}, 4)
				for k := range in.Evaluation.Admissions {
					in.Evaluation.Admissions[k].Since = botPassAt.Add(time.Duration(in.Evaluation.Admissions[k].Number) * time.Minute)
				}
				want := []int{a.Number, b.Number}
				order := mergewindow.CompareRank(a.Rank, b.Rank)
				if order == mergewindow.Below || order == mergewindow.Equal && mergewindow.CompareAdmissionReadiness(in.Evaluation.Admissions[0], in.Evaluation.Admissions[1]) > 0 {
					slices.Reverse(want)
				}
				got := mergebot.Order(in.Evaluation.Admissions, in.Snapshot.PullRequests)
				if len(got) != 2 || got[0].Number != want[0] || got[1].Number != want[1] {
					t.Fatalf("Order(%d,%d) = %v; CompareRank=%v wants %v", a.Number, b.Number, got, order, want)
				}
			})
		}
	}
}

func TestMergeBotOrderDoesNotJumpForUrgencyText(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, display, branch string }{
		{name: "P0 display", display: "P0"},
		{name: "numeric level display", display: "0"},
		{name: "P0 branch", branch: "P0-labelled"},
		{name: "main fix display", display: "fix of main"},
		{name: "main fix branch", branch: "fix/main"},
	} {
		t.Run(row.name, func(t *testing.T) {
			higher, lower := readyPull(20, 1), readyPull(10, 2)
			if row.branch != "" {
				lower.HeadRef = row.branch
			}
			in := botInput([]mergewindow.PullRequest{lower, higher}, 4)
			if row.display != "" {
				in.Evaluation.Admissions[0].Rank = row.display
			}
			if mergewindow.CompareRank(higher.Rank, lower.Rank) != mergewindow.Above {
				t.Fatal("fixture does not put the other ready pull request above the marked one")
			}
			if got := botMembers(mergebot.Build(in)); !slices.Equal(got, []int{20, 10}) {
				t.Fatalf("group order=%v; want [20 10], without a jump for %s", got, row.name)
			}
		})
	}
}
