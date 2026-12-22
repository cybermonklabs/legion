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

func TestMergeBotGroupUsesTheClaimedIssueAndNotAMention(t *testing.T) {
	t.Parallel()
	w := newBotWindow(t, mergebot.ModePrint)
	w.h.Issue("INFRA-9400", "INFRA", 1, "A")
	w.h.Issue("ACME-2", "ACME", 1, "Z")
	head := w.h.Commit(w.h.Origin.SHA("main"), "clarify title help", map[string]string{"help.txt": "help\n"})
	w.h.Open(11444, "INFRA-9400", head, "help", "main")
	w.h.Exec(`update pull_request_heads set title = 'fix(dispatch): clarify issue title help (INFRA-9400)'
		where repo = $1 and number = 11444`, mergewindowtest.Repo)
	w.h.Exec(`insert into merge_bot_pull_request_claims (repo, number, head_sha, updated_at, body_issue_key, head_in_repo)
		select repo, number, head_sha, event_at, '', true from pull_request_heads where repo = $1 and number = 11444`, mergewindowtest.Repo)
	w.h.GitHub.Edit(11444, func(p *mergewindowtest.Pull) { p.Mergeable = mergewindow.MergeableYes })
	w.h.Settle(11444, head)
	w.h.Approve(11444, head)
	// #1's broad issue and exact linked issue have different ranks and results.
	w.h.Exec(`update pull_request_heads set issue_key = 'ACME-2' where repo = $1 and number = 1`, mergewindowtest.Repo)
	attributor := delivery.NewAttributor()
	w.h.Evaluator.Load = func(ctx context.Context, repo string, now time.Time) (mergewindow.Snapshot, error) {
		return attributor.LoadEveryWindowSnapshot(ctx, w.h.Store.Pool, repo, now)
	}
	var asked []string
	w.bot.Results = func(_ context.Context, issue, _, _, _ string, _ int, _ mergebot.SnapshotChecks) (mergebot.IssueResults, error) {
		asked = append(asked, issue)
		out := mergebot.IssueResults{Read: true}
		if issue != "ACME-1" {
			out.Failing = []string{"before_merge"}
		}
		return out, nil
	}
	w.h.Reconcile()
	w.h.Pass()
	w.bot.Step(t.Context())
	groups := w.groups(t)
	if len(groups) != 1 || !slices.Equal(botMembers(groups[0]), []int{1, 11444}) || len(groups[0].LeftOut) != 0 {
		t.Fatalf("groups = %+v, want both pull requests admitted", groups)
	}
	if !slices.Equal(asked, []string{"ACME-1"}) {
		t.Fatalf("the bot asked for %v, want only the linked issue ACME-1", asked)
	}
}
