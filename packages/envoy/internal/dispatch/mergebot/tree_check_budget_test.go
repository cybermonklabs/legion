package mergebot_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func TestMergeBotTreeStepUsesTheSharedDatabaseClaim(t *testing.T) {
	s := &modeStepStore{}
	for range 2 {
		bot := &mergebot.Bot{Modes: mergebot.Modes{botRepo: mergebot.ModeLand}, Store: s, Stagings: s, TreeChecks: s, GitHub: newFakeReads(t), TreeGitHub: &treeGitHub{}, Writes: &modeWritePaths{}, Now: func() time.Time { return botPassAt }}
		bot.OnPass(t.Context(), botRepo)
		bot.Step(t.Context())
	}
	if s.treeClaims != 2 || s.treeReads != 1 {
		t.Fatalf("two pods made claims=%d tree passes=%d, want 2 claims and one pass", s.treeClaims, s.treeReads)
	}
}

type countingTreeReads struct {
	mergebot.TreeCheckReads
	reads int
}

func (g *countingTreeReads) PullRequest(ctx context.Context, repo string, number int) (mergebot.PullRequestState, error) {
	g.reads++
	return g.TreeCheckReads.PullRequest(ctx, repo, number)
}
func (g *countingTreeReads) TreeCheckRuns(ctx context.Context, repo, head, name, external string) ([]githubapp.CheckRun, error) {
	g.reads++
	return g.TreeCheckReads.TreeCheckRuns(ctx, repo, head, name, external)
}
func (g *countingTreeReads) IntentRuns(ctx context.Context, repo, head, intent string) ([]mergebot.StagingRun, error) {
	g.reads++
	return g.TreeCheckReads.IntentRuns(ctx, repo, head, intent)
}

func TestMergeBotGroupCheckReconciliationReadBudgetRotates(t *testing.T) {
	h := newTreeHarness(t)
	for n := range 6 {
		id := uuid.Must(uuid.NewV7())
		head := fmt.Sprintf("current-head-%d", n)
		run := int64(1000 + n)
		h.gh.heads[n+1] = head
		if _, err := h.st.StartTreeCheck(t.Context(), mergebot.TreeCheck{Repo: treeRepo, ID: id, Kind: "head", Number: n + 1, HeadSHA: head, State: mergebot.TreeDone, Verdict: "head_tested", Conclusion: "success", CheckRun: run}); err != nil {
			t.Fatal(err)
		}
		h.gh.checkRuns[run] = githubapp.CheckRun{ID: run, Name: "merge-bot", HeadSHA: head, ExternalID: id.String(), Status: "in_progress"}
	}
	counted := &countingTreeReads{TreeCheckReads: h.gh}
	h.bot.TreeGitHub = counted
	for pass := range 3 {
		before := counted.reads
		h.step()
		used := counted.reads - before
		if used == 0 || used > 8 {
			t.Fatalf("reconciliation pass %d used %d reads, want 1..8", pass, used)
		}
	}
	for n := range 6 {
		if run := h.gh.checkRuns[int64(1000+n)]; run.Status != "completed" || run.Conclusion != "success" {
			t.Fatalf("reconciliation starved current run %+v", run)
		}
	}
}

type refusedCheckWrites struct {
	mergebot.LandWrites
	post, complete bool
}

func (w *refusedCheckWrites) PostCheck(ctx context.Context, repo string, p githubapp.CheckRunPost) (int64, error) {
	if w.post {
		return 0, mergebot.ErrCheckWriteBudget
	}
	return w.LandWrites.PostCheck(ctx, repo, p)
}
func (w *refusedCheckWrites) CompleteCheck(ctx context.Context, repo string, id int64, c, title, summary string) error {
	if w.complete {
		return mergebot.ErrCheckWriteBudget
	}
	return w.LandWrites.CompleteCheck(ctx, repo, id, c, title, summary)
}
func TestMergeBotGroupCheckRefusedWriteBudgetStaysPending(t *testing.T) {
	for _, operation := range []string{"post", "completion"} {
		t.Run(operation, func(t *testing.T) {
			h := newTreeHarness(t)
			h.group(treeQueue())
			writes := &refusedCheckWrites{LandWrites: h.w, post: operation == "post", complete: operation == "completion"}
			h.bot.Writes = writes
			h.step()
			expected := mergebot.TreePostIntended
			if operation == "completion" {
				expected = mergebot.TreeCompleteIntended
			}
			if h.row().State != expected || len(h.w.completions) != 0 {
				t.Fatalf("refused %s row=%+v completions=%v", operation, h.row(), h.w.completions)
			}
			if operation == "post" && (len(h.w.posts) != 0 || len(h.w.dispatches) != 0) {
				t.Fatal("refused post sent a request")
			}
			writes.post, writes.complete = false, false
			h.step()
			if h.row().State != mergebot.TreeDone {
				t.Fatalf("next pass did not retry the unsent write: %+v", h.row())
			}
		})
	}
}

func TestMergeBotGroupCheckClosedStageBacklogPostsNothing(t *testing.T) {
	for _, oneOpen := range []bool{false, true} {
		t.Run(fmt.Sprint(oneOpen), func(t *testing.T) {
			h := newTreeHarness(t)
			h.bot.Modes[treeRepo] = mergebot.ModeStage
			for n := range 50 {
				members := make([]mergebot.Member, 4)
				for i := range members {
					number := 1000 + n*4 + i
					members[i] = mergebot.Member{Number: number, Head: fmt.Sprint(number)}
					h.gh.closed[number] = true
				}
				h.staging(members, "stage-tree", "passed")
			}
			if oneOpen {
				h.gh.closed[1000] = false
			}
			h.bot.Modes[treeRepo] = mergebot.ModeLand
			for range 4 {
				h.step()
			}
			want := 0
			if oneOpen {
				want = 1
			}
			if len(h.w.posts) != want {
				t.Fatalf("200 stage-backlog heads posted %d checks, want %d", len(h.w.posts), want)
			}
		})
	}
}
