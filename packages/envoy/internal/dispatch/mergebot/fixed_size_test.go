package mergebot_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// readyPulls is #1 to #n, each ready by readyPull at one priority, so their board ranks order
// them by number.
func readyPulls(n int) []mergewindow.PullRequest {
	prs := make([]mergewindow.PullRequest, n)
	for i := range prs {
		prs[i] = readyPull(i+1, 1)
	}
	return prs
}

// beyondSize is a beyond_size row for each of prs from the n-th on.
func beyondSize(prs []mergewindow.PullRequest, n int) []mergebot.LeftOut {
	var rows []mergebot.LeftOut
	for _, p := range prs[n:] {
		rows = append(rows, mergebot.LeftOut{Number: p.Number, Head: p.Head, Rank: p.Rank, Reason: mergebot.LeftOutBeyondSize})
	}
	return rows
}

// A group holds the first N ready heads, N the bot's own setting: with N = 4, seven ready heads
// make a group of 4; with N = 8, eleven make a group of 8; with N = 12, thirteen make a group of
// 12. Every ready head past N has a beyond_size row, and the group records N as its size. A size
// fixed at 4, 8 or 10, and a head left out with no beyond_size row, each fail a case.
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
			g := mergebot.Build(botInput(prs, row.n))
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
