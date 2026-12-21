package mergebot_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

// In a bot repository the window judges every open pull request (mergebot.View, the evaluator's
// LoadEveryWindowSnapshot), and the bot's group holds the ones the window judged before alone: an
// unapproved #2 gets a verdict, and the print-mode group records #1 and leaves nothing out for #2.
// A bot that builds its group from every admission records #2 left out as not approved.
func TestMergeBotRecordsNoLeftOutEntryForAnUnapprovedPullRequest(t *testing.T) {
	t.Parallel()
	requireDatabaseInCI(t)
	w := newBotWindow(t, mergebot.ModePrint)
	w.h.Evaluator.Bot = mergebot.View{Bot: w.bot, Store: w.store}
	attributor := delivery.NewAttributor()
	w.h.Evaluator.Load = func(ctx context.Context, repo string, now time.Time) (mergewindow.Snapshot, error) {
		return attributor.LoadEveryWindowSnapshot(ctx, w.h.Store.Pool, repo, now)
	}
	head := w.h.Commit(w.h.Origin.SHA("main"), "q edits q", map[string]string{"q.txt": "q\n"})
	w.h.Issue("ACME-2", "ACME", 3, "N")
	w.h.OpenLinked(2, "ACME-2", head, "b2", "main")
	w.h.GitHub.Edit(2, func(p *mergewindowtest.Pull) { p.Mergeable = "MERGEABLE" })
	w.h.Settle(2, head)
	w.h.Reconcile()

	var judged []int
	w.h.Evaluator.OnEvaluation = func(ctx context.Context, repo string, s mergewindow.Snapshot, e mergewindow.Evaluation) {
		judged = judged[:0]
		for _, h := range e.Heads {
			for _, v := range h.PullRequests {
				judged = append(judged, v.Number)
			}
		}
		w.hooked.Add(1)
		w.bot.OnEvaluation(ctx, repo, s, e)
	}
	w.h.Pass()
	w.bot.Step(t.Context())

	w.requireHooked(t, "the pass", 1)
	if slices.Sort(judged); !slices.Equal(judged, []int{1, 2}) {
		t.Fatalf("the window judged %v; want #1 and the unapproved #2", judged)
	}
	groups := w.groups(t)
	if len(groups) != 1 || !slices.Equal(botMembers(groups[0]), []int{1}) || len(groups[0].LeftOut) != 0 {
		t.Fatalf("the bot recorded %+v; want one group of #1 with nothing left out", groups)
	}
}
