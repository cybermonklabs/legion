package mergebot_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

func readyPulls(n int) []mergewindow.PullRequest {
	prs := make([]mergewindow.PullRequest, n)
	for i := range prs {
		prs[i] = readyPull(i+1, 1)
	}
	return prs
}

func beyondSize(prs []mergewindow.PullRequest, n int) []mergebot.LeftOut {
	var rows []mergebot.LeftOut
	for _, p := range prs[n:] {
		rows = append(rows, mergebot.LeftOut{Number: p.Number, Head: p.Head, Rank: p.Rank, Reason: mergebot.LeftOutBeyondSize})
	}
	return rows
}

// N is the only cap on a group: a ruleset that still holds a merge_queue rule changes no group,
// since the bot reads no queue parameter (spec R4).
func TestMergeBotGroupSizeHoldsTheFirstNReadyHeads(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		n, heads int
	}{
		{"N 4 of 7 heads", 4, 7},
		{"N 8 of 11 heads", 8, 11},
		{"N 12 of 13 heads", 12, 13},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			prs := readyPulls(row.heads)
			in := botInput(prs, row.n)
			in.Snapshot.Rules = mergewindow.BranchRules{Read: true, MergeQueue: true}
			g := mergebot.Build(in)
			want := make([]int, row.n)
			for i := range want {
				want[i] = i + 1
			}
			if g.Size != row.n || !slices.Equal(botMembers(g), want) {
				t.Fatalf("group size=%d members=%v; want N=%d and %v", g.Size, botMembers(g), row.n, want)
			}
			if rows := beyondSize(prs, row.n); !leftOutEqual(g.LeftOut, rows) {
				t.Fatalf("left out:\n%s\nwant:\n%s", leftOutText(g.LeftOut), leftOutText(rows))
			}
		})
	}
}
