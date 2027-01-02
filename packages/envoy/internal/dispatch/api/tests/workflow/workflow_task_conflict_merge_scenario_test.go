//go:build testhooks

package workflow_test

import (
	"errors"
	"fmt"
	"net/http"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	dispatchdelivery "github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
)

const (
	conflictMergeBaseA     = "package a\n\nconst Base = true\n"
	conflictMergeOwnA      = "package a\n\nconst Mine = true\n"
	conflictMergeMainA     = "package a\n\nconst Main = true\n"
	conflictMergeResolvedA = "package a\n\nconst Mine = true\n\nconst Main = true\n"
	conflictMergeBaseB     = "package b\n\nconst Changed = false\n"
	conflictMergeChangedB  = "package b\n\nconst Changed = true\n"
	conflictMergeBaseC     = "package c\n\nconst Main = false\n"
	conflictMergeMainC     = "package c\n\nconst Main = true\n"
)

// TestAConflictedMergeOfMainKeepsThePlannedPassesAndHoldsTheMergeForTheMergersDecisions follows one
// delivery through a merge of main that conflicts with it, on the task-form scheduler with
// DISPATCH_FORWARD_MERGE_MANUAL_RESULTS on and the real conflict worker. Task join delivers the pull
// request at H, whose only change is to a.go; review and test (a tester whose check set is the
// manual checks proof and rerun) attest join, and accept, the owner's acceptance, needs both. The
// three pass at H and the merger launches there. Main then changes a.go, so that it conflicts with
// H, and c.go. Each subtest starts again from H, resolves a.go by hand, and differs from git's own
// merge of the two parents (git merge-tree --write-tree) as its name says: in nothing else, also in
// b.go, or by leaving out main's change to c.go. In each, Dispatch keeps every planned pass and
// starts nothing new at the merge; the gate at the merge, and so the merge bot, holds the pull
// request until the merger records why proof's pass at H still holds and runs rerun, which reads
// a.go, with its negative control at the merge. The protected merge of that head is then written
// through the production head writer, and Dispatch records the pull request as merged at the
// squash and join's work as delivered.
//
// Controls: the gate counting a pass of H at the merge by itself (carryManualChecks) opens the merge
// before the merger decides anything; the conflict worker requiring each file outside the conflict
// to equal git's merge ends the planned passes in the b.go and c.go subtests.
func TestAConflictedMergeOfMainKeepsThePlannedPassesAndHoldsTheMergeForTheMergersDecisions(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name           string
		changeB, keepC bool
		differs        []string
	}{
		{name: "case1_resolved", differs: []string{"a.go"}},
		{name: "case2_b_go_changed", changeB: true, differs: []string{"a.go", "b.go"}},
		{name: "case3_c_go_left_out", keepC: true, differs: []string{"a.go", "c.go"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newConflictMergeRig(t)
			f := r.f
			if changed := strings.Fields(r.git(t, "diff", "--name-only", r.base+"..."+r.reported)); !slices.Equal(changed, []string{"a.go"}) {
				t.Fatalf("H %s changes %q against main %s; want a.go alone", r.reported, changed, r.base)
			}
			_, merger, launchReady := r.mergerLaunchesAtTheReportedHead(t)
			launches := conflictMergeLaunches(t, r)

			from := r.base
			main := r.h.Origin.Commit(t, r.worktree, r.base, "main changes a.go and c.go", map[string]string{"a.go": conflictMergeMainA, "c.go": conflictMergeMainC})
			r.h.Exec(`update merge_window_repositories set base_sha = $1 where repo = $2`, main, mergewindowtest.Repo)
			r.base = main
			gitMerge, conflicted := conflictMergeOfParents(t, r, r.reported, main)
			if !slices.Equal(conflicted, []string{"a.go"}) {
				t.Fatalf("git's merge of H %s and main %s conflicts in %q; want a.go alone", r.reported, main, conflicted)
			}
			tree := r.tree(t, gitMerge, "a.go", conflictMergeResolvedA)
			if row.keepC {
				tree = r.tree(t, tree, "c.go", conflictMergeBaseC)
			}
			if row.changeB {
				tree = r.tree(t, tree, "b.go", conflictMergeChangedB)
			}
			merge := r.git(t, "commit-tree", tree, "-p", r.reported, "-p", main, "-m", "Merge main, resolving a.go")
			if differs := strings.Fields(r.git(t, "diff", "--name-only", gitMerge, merge)); !slices.Equal(differs, row.differs) {
				t.Fatalf("the merge %s differs from git's merge of its parents in %q; want %q", merge, differs, row.differs)
			}
			if first := r.git(t, "rev-parse", merge+"^1"); first != r.reported || r.git(t, "rev-parse", main+"^1") != from {
				t.Fatalf("the merge %s does not merge main %s into H %s", merge, main, r.reported)
			}
			r.h.Origin.Push(t, r.worktree, merge)
			r.readHead(t, merge, "main")
			r.Settle(t)

			conflictMergeStands(t, r, merge, launches)
			r.requireDecisions(t, "both manual results withheld at the merge", merge, "proof", "rerun")
			if stored := apitest.CountRows(t, f.Database, `select count(*) from check_results where commit_sha = $1`, merge); stored != 0 {
				t.Fatalf("Dispatch holds %d check results at the merge %s before the merger recorded any", stored, merge)
			}
			if !launchReady() {
				t.Fatalf("the merger cannot launch at the merge %s to decide", merge)
			}

			reason := "proof reads t.txt alone, and the merge changed " + strings.Join(row.differs, " and ") + " against main."
			carried := apitest.WantStatus(t, "the merger records why proof's pass at H holds", f.Call(t, http.MethodPost, "/result-carries", merger, map[string]any{
				"check": "proof", "commit": merge, "carried_from": r.reported, "reason": reason,
			}), http.StatusCreated)
			if recorded := apitest.DecodeBody[apitest.RecordedResult](t, carried).Result; recorded.CommitSHA != merge || recorded.Verdict != "pass" ||
				recorded.Session != merger.Token || !strings.Contains(carried.Body.String(), `"carried_from":"`+r.reported+`"`) {
				t.Fatalf("the merger's carry of proof is %+v (%s); want a pass at %s from %s by %s", recorded, carried.Body, merge, r.reported, merger.Token)
			}
			read := apitest.DecodeBody[apitest.IssueResults](t, apitest.WantStatus(t, "read proof's results back",
				apitest.DispatchRequest(t, f.Handler, http.MethodGet, "/api/v1/issues/"+f.Issue.Key+"/results", nil, "alice"), http.StatusOK))
			var atMerge []string
			for _, result := range apitest.CheckOf(t, read, "proof").Results {
				if result.CommitSHA == merge {
					atMerge = append(atMerge, result.Observed)
				}
			}
			if want := "carried from " + r.reported + ": " + reason; !slices.Equal(atMerge, []string{want}) {
				t.Fatalf("proof's results at the merge %s read back observed as %q; want the carry observed as %q", merge, atMerge, want)
			}
			r.Settle(t)
			r.requireDecisions(t, "rerun withheld after the carry of proof", merge, "rerun")
			held, err := r.gate.ResultsAt(t.Context(), f.Issue.Key, merge, mergewindowtest.Repo, r.base, apitest.SettlementPull)
			if readiness := r.botReadiness(merge, held); err != nil || readiness.Ready || readiness.Reason != mergebot.LeftOutIssueResultsNotPassed ||
				!slices.Equal(held.Failing, []string{"rerun"}) {
				t.Fatalf("the bot reads pull request #%d at the merge %s as %+v on results failing %q (%v); want it left out on rerun alone",
					apitest.SettlementPull, merge, readiness, held.Failing, err)
			}

			passed, observed := conflictMergeRerun(t, r, merge)
			control := r.git(t, "commit-tree", r.tree(t, merge+"^{tree}", "a.go", conflictMergeMainA), "-p", r.reported, "-p", main, "-m", "The merge with main's a.go")
			failed, controlled := conflictMergeRerun(t, r, control)
			if !passed || failed {
				t.Fatalf("rerun passed=%t at the merge (%s) and passed=%t at its control %s (%s); want a pass and a fail", passed, observed, failed, control, controlled)
			}
			rerun := apitest.DecodeBody[apitest.RecordedResult](t, apitest.WantStatus(t, "the merger records rerun's pass at the merge", f.Call(t, http.MethodPost, "/results", merger,
				apitest.ResultBody("rerun", "pass", merge, map[string]any{"observed": observed, "negative_control": controlled})), http.StatusCreated)).Result
			if rerun.CommitSHA != merge || rerun.Verdict != "pass" || rerun.Session != merger.Token || rerun.NegativeControl != controlled {
				t.Fatalf("rerun's result is %+v; want a pass at %s with its control, by %s", rerun, merge, merger.Token)
			}
			r.Settle(t)
			r.requireDecisions(t, "after the merger's two decisions", merge)
			conflictMergeStands(t, r, merge, launches)

			squash := r.git(t, "commit-tree", merge+"^{tree}", "-p", main, "-m", "Squash the pull request")
			r.h.Origin.Push(t, r.worktree, squash)
			conflictMergeFinalize(t, r, merge, squash)
			r.Settle(t)
			w := f.Workflow(t)
			pull := w.Pull(mergewindowtest.Repo, apitest.SettlementPull)
			if pull == nil || pull.State != "merged" || pull.Head != merge || pull.Merge != squash {
				t.Fatalf("Dispatch's record of the pull request is %+v; want it merged at %s as %s", pull, merge, squash)
			}
			if join := apitest.TaskAttemptIn(t, w, r.join); !join.Delivered || join.Report == nil || join.Report.Commit != r.reported {
				t.Fatalf("the merge at %s did not deliver join's work reported at %s: %+v", merge, r.reported, join)
			}
		})
	}
}

func newConflictMergeRig(t *testing.T) *approvalCommitRig {
	t.Helper()
	rig := testserver.NewTaskWorkflowRig(t)
	r := &approvalCommitRig{f: testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Team: uuid.NewString()}, checks: []string{"proof", "rerun"}}
	f := r.f
	r.h = mergewindowtest.NewHarness(t, f.Database)
	repo := mergewindowtest.Repo
	rig.ServeTaskPullIdentity(repo, apitest.SettlementPull)
	testserver.SetDefaultRepository(t, f.Handler, core.LegionProjectOfForTest(f.Issue.Key), repo)
	r.worktree = r.h.Origin.Clone(t)
	r.base = r.h.Origin.Commit(t, r.worktree, r.h.Origin.SHA("main"), "main holds a.go b.go and c.go",
		map[string]string{"a.go": conflictMergeBaseA, "b.go": conflictMergeBaseB, "c.go": conflictMergeBaseC})
	r.reported = r.h.Origin.Commit(t, r.worktree, r.base, "A changes a.go", map[string]string{"a.go": conflictMergeOwnA})
	r.h.Exec(`update merge_window_repositories set base_sha = $1 where repo = $2`, r.base, repo)
	f.SetPlan(t, apitest.JoinedTask(), apitest.ReviewOfJoin("review"),
		map[string]any{"id": "test", "role": "tester", "attests": []string{"join"}},
		map[string]any{"id": "accept", "role": "acceptance", "needs": []string{"review", "test"}})
	r.readHead(t, r.reported, "main")

	transport := &apitest.JoinedContentGitTransport{Dir: r.worktree, Env: r.h.Origin.Environment(), Compared: make(map[[2]string]int)}
	deps := (*api.ServerDepsForTest(f.Served))
	branches := approvalBranchTransport{next: transport, tip: func(branch string) (string, bool) {
		if branch != "main" {
			return "", false
		}
		return r.base, true
	}}
	deps.GitHub = r.h.GitHubClient(githubapp.WithHTTPClient(&http.Client{Transport: branches}))
	deps.ConflictWorker = r.h.Evaluator.Worker
	owner, name, _ := strings.Cut(repo, "/")
	token, _, err := deps.GitHub.RepositoryContentsToken(t.Context(), owner, name)
	if err != nil {
		t.Fatal(err)
	}
	transport.ContentsToken = token
	r.deps = deps
	r.setManualResults(true)
	if (*delivery.CheckStatesSettlerTaskGateForTest(r.settler)) == nil {
		t.Fatal("the settler has no task gate")
	}
	var blocks []string
	for _, check := range r.checks {
		blocks = append(blocks, apitest.CheckStatesBlock(check, apitest.CiCheckOrdinary+` branches="`+approvalBranch+`"`, "Exercise the delivered work at the pull request head."))
	}
	verification := apitest.UploadDocument(t, f.Handler, "/api/v1/issues/"+f.Issue.Key, "verification.md", strings.Join(blocks, "\n"))
	testserver.AwaitSettled(t, f.Database, verification.Artifact.ID)
	r.prove(t, r.reported)
	r.Settle(t)

	r.owner = f.Worker(t, "session-conflict-architect")
	apitest.WantStatus(t, "the daemon names the architect", f.Call(t, http.MethodPut, "/role-holder-session-set", f.Daemon,
		map[string]any{"holders": []legionkit.IssueRoleHolderSetEntryForTest{{Role: "architect", Session: r.owner.Token}}}), http.StatusOK)
	r.join = f.Take(t, "join", f.Team)
	r.receipt = r.Run(t, r.join, f.Worker(t, "session-conflict-joiner"), r.reported, true, "").ID
	r.review = f.Take(t, "review", f.Team)
	r.reviewer = f.Worker(t, "session-conflict-reviewer")
	r.reviewBinding = r.launch(t, r.review, r.reviewer, r.reported, true)
	r.reviewReceipt = f.ReportFor(t, r.review, r.reviewBinding, r.reviewer,
		report.Facts{Summary: "Pass", Verdict: "pass", Commit: r.reported, Body: "{}"}).ID
	r.test = f.Take(t, "test", f.Team)
	r.testReceipt = r.Run(t, r.test, f.Worker(t, "session-conflict-tester"), r.reported, true, "{}").ID
	r.Settle(t)
	r.accept = f.Take(t, "accept", f.Team)
	r.Run(t, r.accept, r.owner, r.reported, false, "")
	r.Settle(t)
	w := f.Workflow(t)
	for _, id := range []string{r.join, r.review, r.test, r.accept} {
		if a := apitest.TaskAttemptIn(t, w, id); !a.PassStands || a.Report == nil || a.Report.Commit != r.reported {
			t.Fatalf("attempt %s of %s did not pass at H %s: %+v", id, a.TaskKey, r.reported, a)
		}
	}
	return r
}

func conflictMergeOfParents(t *testing.T, r *approvalCommitRig, ours, theirs string) (string, []string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "git", "merge-tree", "--write-tree", "--name-only", ours, theirs)
	cmd.Dir = r.worktree
	cmd.Env = r.h.Origin.Environment()
	out, err := cmd.Output()
	var exit *exec.ExitError
	if err != nil && (!errors.As(err, &exit) || exit.ExitCode() != 1) {
		t.Fatalf("git merge-tree --write-tree %s %s: %v\n%s", ours, theirs, err, out)
	}
	tree, rest, _ := strings.Cut(string(out), "\n")
	names, _, _ := strings.Cut(rest, "\n\n")
	return strings.TrimSpace(tree), strings.Fields(names)
}

func conflictMergeRerun(t *testing.T, r *approvalCommitRig, commit string) (bool, string) {
	t.Helper()
	content := r.git(t, "show", commit+":a.go")
	mine, main := strings.Contains(content, "const Mine = true"), strings.Contains(content, "const Main = true")
	return mine && main, fmt.Sprintf("git show %s:a.go declares Mine=%t and Main=%t", commit, mine, main)
}

func conflictMergeLaunches(t *testing.T, r *approvalCommitRig) map[string]int {
	t.Helper()
	w := r.f.Workflow(t)
	launches := make(map[string]int)
	for _, id := range []string{r.join, r.review, r.test, r.accept} {
		a := apitest.TaskAttemptIn(t, w, id)
		launches[id] = len(a.Launches)
	}
	return launches
}

func conflictMergeStands(t *testing.T, r *approvalCommitRig, merge string, launches map[string]int) {
	t.Helper()
	w := r.f.Workflow(t)
	_, decision := r.reportRow(t, r.receipt)
	state, tested := r.reportRow(t, r.testReceipt)
	var moved []string
	for task, id := range map[string]string{"join": r.join, "review": r.review, "test": r.test, "accept": r.accept} {
		a := apitest.TaskAttemptIn(t, w, id)
		if !a.PassStands || !slices.Equal(approvalAttempts(w, task), []string{id}) || len(a.Launches) != launches[id] {
			moved = append(moved, fmt.Sprintf("%s (stands=%t attempts=%q launches=%d of %d)", task, a.PassStands, approvalAttempts(w, task), len(a.Launches), launches[id]))
		}
	}
	slices.Sort(moved)
	pull := w.Pull(mergewindowtest.Repo, apitest.SettlementPull)
	if decision != "pass" || state != report.Accepted || tested != "pass" || len(moved) != 0 || len(approvalReady(w)) != 0 || pull == nil || pull.Head != merge {
		t.Fatalf("at the merge %s the planned work did not stand: join's receipt is %q, the tester's is %s %q, changed %q, ready %q, pull %+v",
			merge, decision, state, tested, moved, approvalReady(w), pull)
	}
}

func conflictMergeFinalize(t *testing.T, r *approvalCommitRig, merge, squash string) {
	t.Helper()
	repositoryID, pullID := apitest.TestPullIDs(mergewindowtest.Repo, apitest.SettlementPull)
	issue := r.f.Issue.Key
	now := time.Now()
	if err := dispatchdelivery.UpsertPullRequestHead(t.Context(), r.f.Database.Pool, nil, dispatchdelivery.PullRequestHead{
		Repo: mergewindowtest.Repo, Number: apitest.SettlementPull, HeadSHA: merge, HeadRef: approvalBranch, BaseRef: "main",
		PullRepositoryID: repositoryID, PullRequestID: pullID, State: "merged", IssueKey: &issue,
		AttributionSource: "title", AttributionComplete: true, Title: "A change",
		URL:     fmt.Sprintf("https://github.com/%s/pull/%d", mergewindowtest.Repo, apitest.SettlementPull),
		EventAt: &now, CheckedAt: &now, MergedAt: &now, MergeCommitSHA: squash,
	}); err != nil {
		t.Fatalf("write the merge of the pull request at %s as %s: %v", merge, squash, err)
	}
	apitest.VerifyFixturePullRepository(t, r.f.Database, mergewindowtest.Repo, apitest.SettlementPull)
}
