//go:build testhooks

package workflow_test

import (
	"errors"
	"net/http"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	pulldelivery "github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// TestOneEventBeforeTheMergeReturnsOrKeepsTheAttestedWork follows one pull request per case from
// the planned passes at its head to its recorded merge. Task join delivers the pull request at H;
// review and test attest join, and the architect's accept needs both; the merger serves join.
// Each case makes one change after those passes and before the merge: a push by the implementer
// followed by GitHub approvals of the new head, a force-push of the same tree, a rebase, a new base
// branch, a dismissed review, a request for changes, a push by the reviewing agent, a merge of main
// whose parents conflict, the same merge with an extra edit of b.go, and a push by a person.
//
// A pushed head ends the passes: the engine returns join, the gate lists the missing checks, join,
// review, test and accept each run once more at the new head, and the merger merges that head. The
// other changes keep every original receipt: nothing runs again and the merger merges. The two
// merges of main still hold the merge until the merger records its carry of proof and its new run
// of rerun at the merge.
func TestOneEventBeforeTheMergeReturnsOrKeepsTheAttestedWork(t *testing.T) {
	t.Parallel()
	for _, c := range []approvalScenarioCase{
		{name: "case1_implementer_push_then_app_and_person_approve", change: "an implementer push and two GitHub approvals",
			pushed: true, approvers: []string{"dispatch-review[bot]", "alice"}, event: func(t *testing.T, s *approvalScenario) string {
				return s.pushAs(t, approvalScenarioImplementer, "Add the rest of the work\n\nLegion-Role: implementer", "own.txt")
			}},
		{name: "case2_same_tree_force_push", change: "a force-push of the same tree", pushed: true, event: func(t *testing.T, s *approvalScenario) string {
			same := s.git(t, "commit-tree", s.reported+"^{tree}", "-p", s.base, "-m", "The same work, pushed again")
			if same == s.reported || s.git(t, "rev-parse", same+"^{tree}") != s.git(t, "rev-parse", s.reported+"^{tree}") {
				t.Fatalf("the force-pushed commit %s is not a new commit with the tree of %s", same, s.reported)
			}
			s.h.Origin.Push(t, s.worktree, same)
			return same
		}},
		{name: "case3_rebase_onto_moved_main", change: "a rebase onto a moved main", pushed: true, event: func(t *testing.T, s *approvalScenario) string {
			s.mainMoves(t, map[string]string{"main_moved.txt": "moved\n"})
			rebased := s.git(t, "commit-tree", s.git(t, "merge-tree", "--write-tree", s.base, s.reported), "-p", s.base, "-m", "The work, rebased onto main")
			if s.git(t, "rev-parse", rebased+"^") != s.base || s.isAncestor(t, s.reported, rebased) {
				t.Fatalf("the rebased commit %s does not sit on main %s apart from %s", rebased, s.base, s.reported)
			}
			s.h.Origin.Push(t, s.worktree, rebased)
			return rebased
		}},
		{name: "case4_base_moves_to_release", change: "a move of the base to release", base: "release", event: func(t *testing.T, s *approvalScenario) string {
			s.release = s.base
			s.writeHead(t, s.reported, "release", "open", "")
			return s.reported
		}},
		{name: "case5_review_dismissed", change: "a dismissal of a review", reviewed: "DISMISSED", setup: func(t *testing.T, s *approvalScenario) {
			s.h.ApproveAs(apitest.SettlementPull, "carol", s.reported)
		}, event: func(t *testing.T, s *approvalScenario) string {
			s.h.Dismiss(apitest.SettlementPull)
			return s.reported
		}},
		{name: "case6_other_reviewer_requests_changes", change: "a request for changes", reviewed: "CHANGES_REQUESTED", event: func(t *testing.T, s *approvalScenario) string {
			s.h.RequestChanges(apitest.SettlementPull, "dave", s.reported)
			return s.reported
		}},
		{name: "case7_reviewing_agent_push", change: "a push by the reviewing agent", pushed: true, event: func(t *testing.T, s *approvalScenario) string {
			return s.pushAs(t, approvalScenarioReviewer, "Tighten a name the review pointed at\n\nLegion-Role: reviewer", "review_fix.txt")
		}},
		{name: "case8_merge_of_main_with_conflicting_parents", change: "a merge of main resolved by hand", manual: true, event: func(t *testing.T, s *approvalScenario) string {
			return s.mergeMain(t, false)
		}},
		{name: "case9_merge_of_main_with_b_go_edit", change: "a merge of main with an edit of b.go", manual: true, event: func(t *testing.T, s *approvalScenario) string {
			return s.mergeMain(t, true)
		}},
		{name: "case10_person_push", change: "a person's push", pushed: true, event: func(t *testing.T, s *approvalScenario) string {
			return s.pushAs(t, approvalScenarioPerson, "A change made by hand on the branch", "person.txt")
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := newApprovalScenario(t)
			if c.setup != nil {
				c.setup(t, s)
				s.Settle(t)
				s.requireOriginalsStand(t, "the set-up", s.reported)
			}
			if c.manual {
				s.launchMerger(t, s.reported)
			}
			moved := c.event(t, s)
			if moved != s.reported {
				s.readHead(t, moved, "main")
			}
			if len(c.approvers) != 0 {
				s.h.OpenOnGitHub(apitest.SettlementPull, s.f.Issue.Key, moved, approvalBranch, "main", mergewindowtest.Repo)
				for _, approver := range c.approvers {
					s.h.ApproveAs(apitest.SettlementPull, approver, moved)
				}
				s.requireReviews(t, moved, "APPROVED", len(c.approvers))
			}
			if c.reviewed != "" {
				s.requireReviews(t, moved, c.reviewed, 1)
			}
			s.Settle(t)
			switch {
			case c.pushed:
				s.requireOriginalsEnded(t, c.change, moved)
				s.requireReturned(t, moved)
				s.requireRerun(t, moved, s.requireRejoin(t, moved))
				s.requireRerunReceipts(t, moved)
				s.mergeAt(t, moved, "main", 2)
			case c.manual:
				s.requireOriginalsStand(t, c.change, moved)
				s.requireStanding(t, moved, false)
				s.requireManualDecisions(t, moved)
				s.mergeAt(t, moved, "main", 1)
			default:
				s.requireOriginalsStand(t, c.change, moved)
				s.requireStanding(t, moved, true)
				s.requireDeliveryKept(t, moved)
				base := "main"
				if c.base != "" {
					base = c.base
				}
				s.mergeAt(t, moved, base, 1)
			}
		})
	}
}

type approvalScenarioCase struct {
	name, change, reviewed, base string
	pushed, manual               bool
	approvers                    []string
	setup                        func(t *testing.T, s *approvalScenario)
	event                        func(t *testing.T, s *approvalScenario) string
}

type approvalScenarioAuthor struct{ name, email string }

var (
	approvalScenarioImplementer = approvalScenarioAuthor{"Implementer agent", "implementer@agents.example.com"}
	approvalScenarioReviewer    = approvalScenarioAuthor{"Reviewer agent", "reviewer@agents.example.com"}
	approvalScenarioPerson      = approvalScenarioAuthor{"A person", "person@example.com"}
)

type approvalScenario struct {
	*approvalCommitRig
	receipts              map[string]string
	merger, mergerBinding string
	mergerWorker          testserver.TourCaller
	mergerLaunchReady     func() bool
}

const approvalScenarioMain = "package c\n\nconst Main = true\n"

func newApprovalScenario(t *testing.T) *approvalScenario {
	t.Helper()
	s := &approvalScenario{approvalCommitRig: newApprovalCommitRigOf(t, true, approvalBranch, "proof", "rerun"), receipts: map[string]string{}}
	w := s.f.Workflow(t)
	join := apitest.TaskSlotIn(t, w, "join").Key
	for _, step := range []struct {
		task, id string
		onPull   bool
		needs    []string
	}{
		{"join", s.join, true, nil},
		{"review", s.review, true, []string{s.join}},
		{"test", s.test, true, []string{s.join}},
		{"accept", s.accept, false, []string{s.review, s.test}},
	} {
		a := apitest.TaskAttemptIn(t, w, step.id)
		launch := a.LatestLaunch()
		if len(a.Launches) != 1 || launch.Placement == nil || launch.Placement.Revision != s.reported ||
			step.onPull && launch.Placement.PullRequest != apitest.SettlementPull ||
			a.Report == nil || a.Report.Commit != s.reported || !a.PassStands || a.Decision != report.TaskPass {
			t.Fatalf("before the change, %s's attempt %s is %+v; want one launch and a standing pass at %s", step.task, step.id, a, s.reported)
		}
		for _, input := range step.needs {
			at := slices.IndexFunc(a.Inputs, func(in workflowstore.AttemptInput) bool { return in.Attempt == input })
			if at < 0 || step.task != "accept" && !a.Inputs[at].Attests {
				t.Fatalf("before the change, %s's attempt %s has inputs %+v; want %s", step.task, step.id, a.Inputs, input)
			}
		}
		if step.task != "join" && step.task != "accept" && !slices.Contains(a.Independent, join) {
			t.Fatalf("before the change, %s's attempt %s is independent for %q; want %s", step.task, step.id, a.Independent, join)
		}
		s.receipts[step.task] = a.Report.ID
	}
	if merger := s.mergerSlot(t); !merger.Ready || merger.Attempt != "" {
		t.Fatalf("before the change, the merger is %+v; want it ready with no attempt", merger)
	}
	s.h.OpenOnGitHub(apitest.SettlementPull, s.f.Issue.Key, s.reported, approvalBranch, "main", mergewindowtest.Repo)
	return s
}

func (s *approvalScenario) originals() map[string]string {
	return map[string]string{"join": s.join, "review": s.review, "test": s.test, "accept": s.accept}
}

func (s *approvalScenario) requireOriginalsStand(t *testing.T, change, head string) {
	t.Helper()
	w := s.f.Workflow(t)
	var ended []string
	for task, id := range s.originals() {
		if a := apitest.TaskAttemptIn(t, w, id); !a.PassStands || a.Report == nil || a.Report.ID != s.receipts[task] {
			ended = append(ended, task+":"+s.receipts[task])
		}
	}
	slices.Sort(ended)
	if len(ended) != 0 {
		t.Fatalf("after %s at %s the original receipts %q no longer stand; want every planned pass kept", change, head, ended)
	}
}

func (s *approvalScenario) requireOriginalsEnded(t *testing.T, change, moved string) {
	t.Helper()
	w := s.f.Workflow(t)
	var standing []string
	for task, id := range s.originals() {
		if apitest.TaskAttemptIn(t, w, id).PassStands {
			standing = append(standing, task+":"+s.receipts[task])
		}
	}
	slices.Sort(standing)
	if len(standing) != 0 {
		t.Fatalf("after %s the head is %s and the original receipts %q still stand; want each stale", change, moved, standing)
	}
}

func (s *approvalScenario) requireRerunReceipts(t *testing.T, moved string) {
	t.Helper()
	if decision := s.Decision(t); decision != "stale" {
		t.Fatalf("join's receipt %s at %s is %q after the rerun; want stale", s.receipt, s.reported, decision)
	}
	w := s.f.Workflow(t)
	for task := range s.originals() {
		a := apitest.TaskAttemptIn(t, w, apitest.TaskSlotIn(t, w, task).Attempt)
		if a.Report == nil || a.Report.ID == s.receipts[task] || a.Report.Commit != moved || !a.PassStands {
			t.Fatalf("%s's current attempt after the rerun is %+v; want a standing new receipt at %s", task, a, moved)
		}
	}
}

func (s *approvalScenario) requireReviews(t *testing.T, commit, state string, count int) {
	t.Helper()
	if got := apitest.CountRows(t, s.f.Database, `select count(*) from pull_request_reviews where repo = $1 and number = $2 and commit_sha = $3 and state = $4`,
		mergewindowtest.Repo, apitest.SettlementPull, commit, state); got != int64(count) {
		t.Fatalf("Dispatch stored %d reviews of %s in state %s from the GitHub stand-in; want %d", got, commit, state, count)
	}
}

func (s *approvalScenario) pushAs(t *testing.T, author approvalScenarioAuthor, message, path string) string {
	t.Helper()
	tree := s.tree(t, s.reported+"^{tree}", path, author.name+"\n")
	commit := s.h.Origin.GitWithEnv(t, s.worktree, []string{"GIT_AUTHOR_NAME=" + author.name, "GIT_AUTHOR_EMAIL=" + author.email},
		"commit-tree", tree, "-p", s.reported, "-m", message)
	s.h.Origin.Push(t, s.worktree, commit)
	role := s.git(t, "log", "-1", "--format=%(trailers:key=Legion-Role,valueonly)", commit)
	if got := s.git(t, "log", "-1", "--format=%an", commit); got != author.name || s.git(t, "rev-parse", commit+"^") != s.reported ||
		strings.Contains(message, "Legion-Role:") == (role == "") {
		t.Fatalf("the push %s has author %q and role %q; want %q on %s", commit, got, role, author.name, s.reported)
	}
	return commit
}

func (s *approvalScenario) mainMoves(t *testing.T, files map[string]string) {
	t.Helper()
	main := s.h.Origin.Commit(t, s.worktree, s.base, "main moves", files)
	s.h.Exec(`update merge_window_repositories set base_sha = $1 where repo = $2`, main, mergewindowtest.Repo)
	s.base = main
}

func (s *approvalScenario) isAncestor(t *testing.T, ancestor, commit string) bool {
	t.Helper()
	err := exec.CommandContext(t.Context(), "git", "-C", s.worktree, "merge-base", "--is-ancestor", ancestor, commit).Run()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		t.Fatal(err)
	}
	return err == nil
}

func (s *approvalScenario) gitMerge(t *testing.T, a, b string) (tree string, conflicted []string) {
	t.Helper()
	command := exec.CommandContext(t.Context(), "git", "merge-tree", "--write-tree", "--name-only", "--no-messages", a, b)
	command.Dir, command.Env = s.worktree, s.h.Origin.Environment()
	out, err := command.Output()
	var exit *exec.ExitError
	if err != nil && (!errors.As(err, &exit) || exit.ExitCode() != 1) {
		t.Fatalf("git merge-tree %s %s: %v", a, b, err)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	for _, line := range lines[1:] {
		if line = strings.TrimSpace(line); line != "" && !slices.Contains(conflicted, line) {
			conflicted = append(conflicted, line)
		}
	}
	return lines[0], conflicted
}

func (s *approvalScenario) mergeMain(t *testing.T, editB bool) string {
	t.Helper()
	if changed := strings.Fields(s.git(t, "diff", "--name-only", s.base+"..."+s.reported)); !slices.Equal(changed, []string{"t.txt"}) {
		t.Fatalf("the reported commit %s changes %q against main %s; want t.txt alone", s.reported, changed, s.base)
	}
	s.mainMoves(t, map[string]string{"t.txt": "main's version\n", "c.go": approvalScenarioMain})
	tree := s.tree(t, s.tree(t, s.reported+"^{tree}", "t.txt", "resolved by hand\n"), "c.go", approvalScenarioMain)
	want := []string{}
	if editB {
		tree = s.tree(t, tree, "b.go", "package b\n\nconst Changed = true\n")
		want = []string{"b.go"}
	}
	merge := s.git(t, "commit-tree", tree, "-p", s.reported, "-p", s.base, "-m", "Merge main")
	automatic, conflicted := s.gitMerge(t, s.reported, s.base)
	if !slices.Equal(conflicted, []string{"t.txt"}) {
		t.Fatalf("git's merge of %s and main %s conflicts on %q; want t.txt alone", s.reported, s.base, conflicted)
	}
	outside := slices.DeleteFunc(strings.Fields(s.git(t, "diff", "--name-only", automatic, tree)), func(path string) bool {
		return slices.Contains(conflicted, path)
	})
	if !slices.Equal(outside, want) {
		t.Fatalf("the merge %s differs from git's merge of its parents outside the conflict in %q; want %q", merge, outside, want)
	}
	s.h.Origin.Push(t, s.worktree, merge)
	return merge
}

func (s *approvalScenario) launchMerger(t *testing.T, head string) {
	t.Helper()
	merger := s.mergerSlot(t)
	if !merger.Ready {
		t.Fatalf("the merger at %s is not ready: %+v", head, merger)
	}
	s.merger = testserver.TakeGeneratedRolesTask(t, s.f, merger)
	s.mergerWorker = s.f.Worker(t, "session-approval-merger")
	s.mergerBinding = s.launch(t, s.merger, s.mergerWorker, head, true)
	s.mergerLaunchReady = func() bool {
		t.Helper()
		return apitest.TaskSlotIn(t, s.f.Workflow(t), merger.ID).LaunchReady
	}
}

func (s *approvalScenario) requireManualDecisions(t *testing.T, merge string) {
	t.Helper()
	f := s.f
	s.requireDecisions(t, "before any decision at the merge", merge, "proof", "rerun")
	if stored := apitest.CountRows(t, f.Database, `select count(*) from check_results where commit_sha = $1`, merge); stored != 0 {
		t.Fatalf("Dispatch stored %d check results at the merge %s before the merger recorded any", stored, merge)
	}
	if !s.mergerLaunchReady() {
		t.Fatalf("the merger cannot launch at the merge %s to record its decisions", merge)
	}
	apitest.WantStatus(t, "the merger carries proof's pass from "+s.reported, f.Call(t, http.MethodPost, "/result-carries", s.mergerWorker, map[string]any{
		"check": "proof", "commit": merge, "carried_from": s.reported,
		"reason": "The merge changed t.txt, c.go and b.go, and proof reads none of them.",
	}), http.StatusCreated)
	s.Settle(t)
	s.requireDecisions(t, "with one decision recorded", merge, "rerun")
	s.requireOriginalsStand(t, "the carry of proof", merge)
	rerun := apitest.DecodeBody[apitest.RecordedResult](t, apitest.WantStatus(t, "the merger records rerun's pass at the merge", f.Call(t, http.MethodPost, "/results", s.mergerWorker,
		apitest.ResultBody("rerun", "pass", merge, map[string]any{"observed": "rerun passed at the merge " + merge + ".",
			"negative_control": "Restored main's t.txt in the merge, and rerun failed."})), http.StatusCreated)).Result
	if rerun.CommitSHA != merge || rerun.Verdict != "pass" || rerun.Session != s.mergerWorker.Token || rerun.NegativeControl == "" {
		t.Fatalf("rerun's result is %+v; want a pass at %s with its negative control, by the merger %s", rerun, merge, s.mergerWorker.Token)
	}
	s.Settle(t)
	s.requireDecisions(t, "after both decisions", merge)
	s.requireOriginalsStand(t, "both decisions", merge)
}

func (s *approvalScenario) writeHead(t *testing.T, head, base, state, merge string) {
	t.Helper()
	now := time.Now()
	row := pulldelivery.PullRequestHead{Repo: mergewindowtest.Repo, Number: apitest.SettlementPull, HeadSHA: head, HeadRef: approvalBranch,
		BaseRef: base, IssueKey: &s.f.Issue.Key, AttributionSource: "branch", AttributionComplete: true, State: state,
		EventAt: &now, CheckedAt: &now, VerifiedHeadRepository: mergewindowtest.Repo}
	if merge != "" {
		row.MergeCommitSHA, row.MergedAt = merge, &now
	}
	if err := pulldelivery.UpsertPullRequestHead(t.Context(), s.f.Database.Pool, api.ServerDepsForTest(s.f.Served).Events, apitest.WithTestPullIDs(row)); err != nil {
		t.Fatal(err)
	}
	apitest.VerifyFixturePullRepository(t, s.f.Database, mergewindowtest.Repo, apitest.SettlementPull)
}

func (s *approvalScenario) mergeAt(t *testing.T, head, base string, attempts int) {
	t.Helper()
	if s.merger == "" {
		s.launchMerger(t, head)
	}
	squash := s.git(t, "commit-tree", head+"^{tree}", "-p", s.base, "-m", "Squash the pull request")
	s.h.Origin.Push(t, s.worktree, squash)
	s.writeHead(t, head, base, "merged", squash)
	s.Settle(t)
	w := s.f.Workflow(t)
	pull := w.Pull(mergewindowtest.Repo, apitest.SettlementPull)
	protected := base == "main"
	if pull == nil || pull.State != "merged" || pull.Head != head || pull.Merge != squash || pull.Base != base || pull.Protected != protected {
		t.Fatalf("the pull request's recorded merge is %+v; want %s merged at %s into %s, protected=%t", pull, squash, head, base, protected)
	}
	for task := range s.originals() {
		if got := approvalAttempts(w, task); len(got) != attempts {
			t.Fatalf("%s has attempts %q at the merge; want %d", task, got, attempts)
		}
	}
	if !protected {
		return
	}
	receipt := s.f.ReportFor(t, s.merger, s.mergerBinding, s.mergerWorker, report.Facts{Summary: "GitHub merged the pull request.", Commit: head,
		PullRequest: &report.ResultPullRequest{Repository: mergewindowtest.Repo, Number: apitest.SettlementPull, MergeCommit: squash}})
	w = s.f.Workflow(t)
	join := apitest.TaskAttemptIn(t, w, apitest.TaskSlotIn(t, w, "join").Attempt)
	reported := head
	if attempts == 1 {
		reported = s.reported
	}
	if receipt.PullRequest == nil || receipt.PullRequest.MergeCommit != squash || !join.Delivered || join.Report == nil || join.Report.Commit != reported {
		t.Fatalf("after the merger's report %+v, join's attempt is %+v; want its work at %s delivered by %s", receipt, join, reported, squash)
	}
}
