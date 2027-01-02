package mergebot_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

func TestTheBotTakesNoPullRequestWhoseRepositoryIsNotKnown(t *testing.T) {
	t.Parallel()
	w := newBotWindow(t, mergebot.ModePrint, mergewindowtest.ReadsHeads(false))
	w.h.GitHub.ServePullReads()
	step := func() mergebot.Group {
		t.Helper()
		w.h.Pass()
		w.bot.Step(t.Context())
		groups := w.groups(t)
		if len(groups) == 0 {
			t.Fatal("the bot recorded no group")
		}
		return groups[len(groups)-1]
	}

	w.h.Exec(`update pull_request_heads set verified_head_repository = null, verified_repository_head_sha = null, verified_repository_event_at = null,
		verified_repository_pull_repository_id = null, verified_repository_pull_request_id = null where repo = $1 and number = 1`, mergewindowtest.Repo)
	unread := step()
	if len(unread.Members) != 0 || len(unread.LeftOut) != 1 || unread.LeftOut[0].Reason != mergebot.LeftOutFactNotRead ||
		unread.LeftOut[0].Fact != mergebot.LeftOutFactHeadRepository {
		t.Fatalf("while nobody knows the repository of #1's branch, the bot takes %v and leaves out %+v; want #1 left out for the repository of its branch",
			botMembers(unread), unread.LeftOut)
	}

	w.h.Reconcile()
	if read := step(); !slices.Equal(botMembers(read), []int{1}) {
		t.Fatalf("once a read has told the repository of #1's branch, the bot takes %v and leaves out %+v; want #1 taken", botMembers(read), read.LeftOut)
	}
}
