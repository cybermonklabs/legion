package mergebot_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

func TestMergeBotGroupSizeRecordsEachReadyHeadPastFour(t *testing.T) {
	t.Parallel()
	var prs []mergewindow.PullRequest
	for number := 1; number <= 7; number++ {
		prs = append(prs, readyPull(number, 1))
	}
	g := mergebot.Build(botInput(prs, 4))
	if g.Size != 4 || !slices.Equal(botMembers(g), []int{1, 2, 3, 4}) {
		t.Fatalf("group size=%d members=%v; want N=4 and [1 2 3 4]", g.Size, botMembers(g))
	}
	want := []mergebot.LeftOut{
		{Number: 5, Head: prs[4].Head, Rank: prs[4].Rank, Reason: mergebot.LeftOutBeyondSize},
		{Number: 6, Head: prs[5].Head, Rank: prs[5].Rank, Reason: mergebot.LeftOutBeyondSize},
		{Number: 7, Head: prs[6].Head, Rank: prs[6].Rank, Reason: mergebot.LeftOutBeyondSize},
	}
	if !leftOutEqual(g.LeftOut, want) {
		t.Fatalf("left out:\n%s\nwant:\n%s", leftOutText(g.LeftOut), leftOutText(want))
	}
}
