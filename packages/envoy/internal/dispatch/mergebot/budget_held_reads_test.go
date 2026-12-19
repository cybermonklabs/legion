package mergebot_test

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// budgetHeld is the error the GitHub client answers a bot call its budget held.
var budgetHeld = &githubapp.CallerBudgetError{Caller: mergebot.GitHubCaller, Scope: "installation:1"}

// A readiness read at a staging's conclusion that the bot's GitHub budget held judges nothing: the
// concluded staging waits, and passes once a read goes through, rather than ending not ready on
// facts the bot never read.
func TestABudgetHeldReadinessReadAtConclusionWaitsAndResumes(t *testing.T) {
	t.Parallel()
	r := newStagingRig(t)
	r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
	pr := &r.readiness.Snapshot.PullRequests[0]
	pr.Rank.HasIssue, pr.Rank.IssueKey = true, "TEST-1"
	held, reads := true, 0
	r.b.Results = func(context.Context, string, string, string, string, int, mergebot.SnapshotChecks) (mergebot.IssueResults, error) {
		reads++
		if held {
			return mergebot.IssueResults{}, budgetHeld
		}
		return mergebot.IssueResults{Read: true}, nil
	}
	r.step(t)
	r.g.jobs[100] = greenStagingJobs()
	r.step(t)
	if st := r.first(t); st.Verdict != "" || !st.EndedAt.IsZero() || reads == 0 {
		t.Fatalf("a readiness read the bot's GitHub budget held (%d reads) ended the staging: %+v", reads, st)
	}
	held = false
	r.step(t)
	if st := r.first(t); st.Verdict != mergebot.StagingPassed {
		t.Fatalf("the staging did not pass once its readiness read went through: %+v", st)
	}
}

// A merge-base read the bot's GitHub budget held is no answer from GitHub: it spends no CI send,
// so the bot's budget never counts toward the check's CISendLimit.
func TestABudgetHeldMergeBaseSpendsNoCISend(t *testing.T) {
	t.Parallel()
	h := newTreeHarness(t)
	h.group(treeQueue())
	h.bot.CIMode = "dispatch"
	h.bot.TreeGitHub = &mergeBaseReads{TreeCheckReads: h.gh, err: budgetHeld}
	d := &captureBaseDispatch{}
	h.bot.StagingDispatch = d
	c := mergebot.TreeCheck{Repo: treeRepo, ID: uuid.Must(uuid.NewV7()), Kind: mergebot.TreeKindMergeGroup, HeadSHA: groupCommit,
		HeadRef: groupRef, BaseSHA: "parent-group", Verdict: mergebot.TreeRunsCI, State: mergebot.TreeCIIntended, CheckRun: 501}
	if ok, err := h.st.StartTreeCheck(t.Context(), c); err != nil || !ok {
		t.Fatalf("insert: %t %v", ok, err)
	}
	h.step()
	if got := h.row(); len(d.bases) != 0 || got.State != mergebot.TreeCIIntended || got.CISends != 0 {
		t.Fatalf("a merge-base read the budget held spent a send: row=%+v bases=%v", got, d.bases)
	}
}
