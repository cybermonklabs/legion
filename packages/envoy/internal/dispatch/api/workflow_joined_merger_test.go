package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/githubtest"
)

func TestTaskMergeGateKeepsJoinedComponentReviews(t *testing.T) {
	testJoinedComponentContent(t, false)
}

func TestNativeJoinedTaskProofWithoutMergeBot(t *testing.T) {
	testJoinedComponentContent(t, true)
}

func testJoinedComponentContent(t *testing.T, settleWithoutBot bool) {
	t.Helper()
	cases := []struct {
		name          string
		joinRunner    bool
		changeRunner  bool
		advanceBase   bool
		pendingTester bool
		stalePlan     bool
		promotedMerge bool
		directOnly    bool
		headChange    string
		wantFailing   []string
		wantCarries   int
	}{
		{name: "missing_runner", wantFailing: []string{"task_check:runner-review", "independent_pass:runner"}},
		{name: "changed_runner", joinRunner: true, changeRunner: true, wantFailing: []string{"task_check:runner-review", "independent_pass:runner"}},
		{name: "advanced_base", joinRunner: true, changeRunner: true, advanceBase: true, wantFailing: []string{"task_check:runner-review", "independent_pass:runner"}},
		{name: "complete_join", joinRunner: true, wantCarries: 5},
		{name: "completed_join_promoted_to_merge", joinRunner: true, promotedMerge: true, wantCarries: 5},
		{name: "pending_runner_tester", joinRunner: true, pendingTester: true, wantCarries: 5},
		{name: "stale_plan_version", joinRunner: true, stalePlan: true, directOnly: true},
		{name: "retargeted_base_ref", joinRunner: true, directOnly: true},
		{name: "retracted_verification_result", joinRunner: true, directOnly: true, wantCarries: 5},
		{name: "wrong_preview_parents", joinRunner: true, directOnly: true},
		{name: "forward_merge_ours", joinRunner: true, directOnly: true, headChange: "ours", wantCarries: 5},
		{name: "forward_merge_theirs", joinRunner: true, directOnly: true, headChange: "theirs", wantCarries: 5},
		{name: "forward_merge_extra_edit", joinRunner: true, directOnly: true, headChange: "extra edit", wantCarries: 5},
		{name: "forward_merge_keeps_intermediate_verification_failure", joinRunner: true, directOnly: true, headChange: "extra edit", wantCarries: 5},
		{name: "ordinary_commit_after_approval", joinRunner: true, directOnly: true, headChange: "ordinary commit", wantCarries: 5},
		{name: "forward_merge_with_replaced_runner_input", joinRunner: true, directOnly: true, wantCarries: 5},
	}
	for _, tc := range cases {
		if (tc.pendingTester || tc.promotedMerge) && !settleWithoutBot || tc.directOnly && settleWithoutBot {
			continue
		}
		t.Run(tc.name, func(t *testing.T) {
			f := taskSettlementFixture{taskWorkflowRig: newTaskWorkflowRig(t), team: uuid.NewString()}
			h := mergewindowtest.NewHarness(t, f.database)
			const (
				repo          = mergewindowtest.Repo
				joinPull      = settlementPull
				apiPull       = joinPull + 1
				runnerPull    = joinPull + 2
				wrongPull     = joinPull + 3
				runnerBranch  = "joined-gate-runner"
				sinkBranch    = "joined-gate-sink"
				apiPath       = "api-component.txt"
				runnerPath    = "runner-component.txt"
				firstPath     = "runner-first.txt"
				runnerCICheck = "runner-ci"
				runnerCIJob   = "runner-unit"
				runnerCIRun   = 901
			)
			setDefaultRepository(t, f.handler, legionProjectOf(f.issue.Key), repo)
			work := h.Origin.Clone(t)
			git := func(args ...string) string { return h.Origin.Git(t, work, args...) }
			base := h.Origin.SHA("main")
			currentBase := base
			fork := git("rev-parse", base+"^1")
			apiHead := h.Origin.Commit(t, work, fork, "Implement API component", map[string]string{apiPath: "api\n"})
			completeJoin := tc.name == "complete_join"
			runnerParent := fork
			changedPath := runnerPath
			if tc.advanceBase || completeJoin {
				runnerParent = h.Origin.Commit(t, work, fork, "Implement first runner change", map[string]string{firstPath: "reviewed first change\n"})
			}
			if tc.advanceBase {
				changedPath = firstPath
			}
			runnerHead := h.Origin.Commit(t, work, runnerParent, "Implement runner component", map[string]string{runnerPath: "runner\n"})
			git("checkout", "--quiet", "--detach", apiHead)
			git("merge", "--quiet", "--no-ff", "-m", "Merge main into the API component", base)
			if tc.joinRunner {
				git("merge", "--quiet", "--no-ff", "-m", "Join runner and API components", runnerHead)
			}
			joined := git("rev-parse", "HEAD")
			joinHead := joined
			if tc.changeRunner {
				joinHead = h.Origin.Commit(t, work, joined, "Change runner after joining both reviewed components", map[string]string{changedPath: "changed runner\n"})
				if parent, changed := git("rev-parse", joinHead+"^1"), git("diff", "--name-only", joined, joinHead); parent != joined || changed != changedPath {
					t.Fatalf("the later commit has parent %s and changes %q, want %s and only %s", parent, changed, joined, changedPath)
				}
			}
			if apiHead == runnerHead || apiHead == joinHead || runnerHead == joinHead {
				t.Fatalf("fixture requires three distinct heads: API=%s runner=%s sink=%s", apiHead, runnerHead, joinHead)
			}
			if got := git("merge-base", apiHead, joinHead); got != apiHead {
				t.Fatalf("API commit %s is missing from sink %s; merge-base=%s", apiHead, joinHead, got)
			}
			if got := git("merge-base", runnerHead, joinHead); (got == runnerHead) != tc.joinRunner {
				t.Fatalf("runner commit %s under sink %s: merge-base=%s, want ancestor=%t", runnerHead, joinHead, got, tc.joinRunner)
			}
			if git("show", apiHead+":"+apiPath) != "api" || git("show", joinHead+":"+apiPath) != "api" ||
				git("show", runnerHead+":"+runnerPath) != "runner" {
				t.Fatal("the fixture did not preserve the original API content or store the reviewed runner content")
			}
			switch {
			case tc.changeRunner:
				if original := git("show", runnerHead+":"+changedPath); git("show", joined+":"+changedPath) != original ||
					git("show", joinHead+":"+changedPath) != "changed runner" || original == "changed runner" {
					t.Fatal("the fixture did not change the reviewed runner content in a later commit")
				}
			case tc.joinRunner:
				if git("show", joinHead+":"+runnerPath) != "runner" {
					t.Fatal("the fixture did not preserve the reviewed runner content")
				}
			default:
				if git("ls-tree", joinHead, "--", runnerPath) != "" {
					t.Fatal("the sink with the missing runner unexpectedly contains the runner path")
				}
			}

			push := func(branch, head string) {
				t.Helper()
				ref := "refs/heads/" + branch
				git("push", "--quiet", "origin", head+":"+ref)
				if observed := h.Origin.Git(t, h.Origin.Repository(), "rev-parse", ref); observed != head {
					t.Fatalf("observed %s at %s, want %s", ref, observed, head)
				}
			}
			advanceMain := func(head string) {
				t.Helper()
				push("main", head)
				h.PushMain(currentBase, head)
				var observed string
				if err := f.database.Pool.QueryRow(t.Context(), `select base_sha from merge_window_repositories where repo = $1 and default_branch = 'main'`, repo).Scan(&observed); err != nil || observed != head {
					t.Fatalf("protected main observation: got %s, err=%v, want %s", observed, err, head)
				}
				currentBase = head
			}
			openPull := func(number int, branch, head string) {
				t.Helper()
				push(branch, head)
				h.Open(number, f.issue.Key, head, branch, "main")
				verifyFixturePullRepository(t, f.database, repo, number)
			}
			openPull(apiPull, "joined-gate-api", apiHead)
			openPull(runnerPull, runnerBranch, runnerHead)
			openPull(joinPull, sinkBranch, joinHead)
			t.Logf("%s %s#%d base=%s head=%s API=%s runner=%s", f.issue.Key, repo, joinPull, base, joinHead, apiHead, runnerHead)

			runnerCheckTask, runnerCheckRole := "runner-review", "reviewer"
			if tc.pendingTester {
				runnerCheckTask, runnerCheckRole = "runner-test", "tester"
			}
			runnerCheckSession := "session-joined-" + runnerCheckTask
			tasks := []map[string]any{
				{"id": "api", "role": "implementer", "merges": false},
				{"id": "runner", "role": "implementer", "merges": false},
				{"id": "api-review", "role": "reviewer", "attests": []string{"api"}},
				{"id": runnerCheckTask, "role": runnerCheckRole, "attests": []string{"runner"}},
				withFields(joinedTask(), map[string]any{"needs": []string{"api", "runner"}}),
				reviewOfJoin("final-review"),
				{"id": "accept", "role": "acceptance", "needs": []string{"final-review"}},
			}
			if tc.promotedMerge {
				tasks[4]["merges"] = false
			}
			const extraReview = "new-review"
			var planMarkdown, planID, planArtifact string
			selectPlan := func(version int, selectedTasks []map[string]any) model.PlanRecord {
				t.Helper()
				awaitSettled(t, f.database, planArtifact)
				selected := decodeBody[model.PlanRecord](t, wantStatus(t, "select the joined task plan",
					f.call(t, http.MethodPut, "/plans/"+planID, f.daemon, map[string]any{
						"source": "owner", "generation": 1, "artifact_id": planArtifact, "version": version, "tasks": selectedTasks,
					}), http.StatusOK))
				if selected.ID != planID || selected.Generation != 1 || selected.ArtifactID == nil || *selected.ArtifactID != planArtifact ||
					selected.Version == nil || *selected.Version != version || len(selected.Tasks) != len(selectedTasks) {
					t.Fatalf("selected plan = %+v, want ID %s, document %s version %d, and %d tasks", selected, planID, planArtifact, version, len(selectedTasks))
				}
				return selected
			}
			var firstPlan model.PlanRecord
			if tc.stalePlan || tc.promotedMerge {
				for _, definition := range tasks {
					id := definition["id"].(string)
					planMarkdown += fmt.Sprintf(":::plan_task{#%s}\nComplete %s.\n:::\n\n", id, id)
				}
				planID = uuid.NewString()
				planArtifact = createIssueDocument(t, f.handler, f.issue.Key, "plan.md", planMarkdown).ID
				firstPlan = selectPlan(1, tasks)
			} else {
				f.setPlan(t, tasks...)
			}
			run := func(task string, worker tourCaller, head string, pull int, body string) report.Receipt {
				t.Helper()
				attempt := takeGeneratedRolesTask(t, f, taskSlotIn(t, f.workflow(t), task))
				binding := uuid.NewString()
				wantStatus(t, "confirm "+task+" at its exact head", f.call(t, http.MethodPut, "/runs/"+attempt+"/launches/1", f.daemon, report.Binding{
					TeamRun: f.team, Session: worker.Token, AgentKey: worker.Token, BindingID: binding,
					Repository: repo, PullRequest: pull, Revision: head, ReadinessRevision: f.launchRevision(t, attempt),
				}), http.StatusOK)
				return f.reportFor(t, attempt, binding, worker, report.Facts{Summary: "Finished " + task, Verdict: "pass", Commit: head, Body: body})
			}
			apiWork := run("api", f.worker(t, "session-joined-api"), apiHead, apiPull, "{}")
			runnerWork := run("runner", f.worker(t, "session-joined-runner"), runnerHead, runnerPull, "{}")
			apiReview := run("api-review", f.worker(t, "session-joined-api-review"), apiHead, apiPull, "{}")
			var runnerCheck report.Receipt
			if !tc.pendingTester {
				runnerCheck = run(runnerCheckTask, f.worker(t, runnerCheckSession), runnerHead, runnerPull, "{}")
			}
			join := run("join", f.worker(t, "session-joined-joiner"), joinHead, joinPull, "")
			source := taskAttemptIn(t, f.workflow(t), join.Run)
			assertMergers := func(stage string, want int) {
				t.Helper()
				var count int
				for _, slot := range f.workflow(t).Tasks {
					if slot.Role != "merger" || !slot.Ready {
						continue
					}
					if slot.Serves == nil || *slot.Serves != source.TaskKey {
						t.Fatalf("%s: unexpected ready merger %+v, the sink serves %s", stage, slot, source.TaskKey)
					}
					count++
				}
				if count != want {
					t.Fatalf("%s: ready mergers=%d, want %d", stage, count, want)
				}
			}
			assertMergers("before final review and owner acceptance", 0)

			transport := &joinedContentGitTransport{
				dir: work, env: h.Origin.Environment(), compared: make(map[[2]string]int),
				previewPath: fmt.Sprintf("commits/refs/pull/%d/merge", joinPull),
			}
			setPreview := func(head string) string {
				t.Helper()
				if git("merge-base", currentBase, head) == currentBase {
					t.Fatalf("pull head %s already contains protected main %s", head, currentBase)
				}
				tree := git("merge-tree", "--write-tree", currentBase, head)
				preview := git("commit-tree", tree, "-p", currentBase, "-p", head, "-m", "Test the pull request merge")
				if parents := git("show", "-s", "--format=%P", preview); parents != currentBase+" "+head {
					t.Fatalf("test-merge %s parents = %s, want %s then %s", preview, parents, currentBase, head)
				}
				transport.previewCommit = preview
				return preview
			}
			deps := f.served.deps
			deps.GitHub = h.GitHubClient(githubapp.WithHTTPClient(&http.Client{Transport: transport}))
			ownerName, repositoryName, _ := strings.Cut(repo, "/")
			token, _, err := deps.GitHub.RepositoryContentsToken(t.Context(), ownerName, repositoryName)
			if err != nil {
				t.Fatal(err)
			}
			transport.contentsToken = token
			for _, control := range []struct {
				left, right string
				contains    bool
			}{{apiHead, joinHead, false}, {joinHead, apiHead, true}} {
				held, err := deps.GitHub.CommitOnBranch(t.Context(), token, ownerName, repositoryName, control.left, control.right)
				calls := transport.comparisons(control.left, control.right)
				if err != nil || held != control.contains || calls != 1 {
					t.Fatalf("compare control %s...%s: contains=%t calls=%d err=%v, want %t and one local read",
						control.left, control.right, held, calls, err, control.contains)
				}
			}

			gate := NewGateReader(deps, h.Evaluator.Worker)
			settler := newCheckStatesSettler(deps, nil, checkStatesTestSchedule, checkStatesHooks{})
			settle := func(stage string) bool {
				t.Helper()
				more, err := settler.settleRound(t.Context(), f.issue.Key)
				if err != nil {
					t.Fatalf("%s: settle the joined pull without a merge bot: %v", stage, err)
				}
				return more
			}
			dueMarks := func() []int64 {
				t.Helper()
				marks, _, err := dueMarksOf(t.Context(), f.database.Pool, f.issue.Key)
				if err != nil {
					t.Fatal(err)
				}
				return marks
			}
			clearMarks := func(stage string) {
				t.Helper()
				h.Exec(`delete from check_states_owed where issue_key = $1`, f.issue.Key)
				if marks := dueMarks(); len(marks) != 0 {
					t.Fatalf("%s: fixture still owes check settlement for marks %v", stage, marks)
				}
			}
			requireRunnerCI := func(state, ciCase string) {
				t.Helper()
				row, held := publishedRow(t, f.database, f.issue.Key, repo, runnerHead, runnerCICheck)
				if !held || row.state != state || row.ciCase != ciCase {
					t.Fatalf("runner check at %s: %+v (published=%t), want %s/%s", runnerHead, row, held, state, ciCase)
				}
			}
			var ci *ciRecordRig
			if tc.pendingTester || tc.name == "forward_merge_with_replaced_runner_input" {
				doc := uploadDocument(t, f.handler, "/api/v1/issues/"+f.issue.Key, "verification.md",
					checkStatesBlock(runnerCICheck, ciCheckOrdinary+` ci_check="`+runnerCIJob+`" branches="`+runnerBranch+`"`,
						"CI tests the runner component at its pull request head."))
				awaitSettled(t, f.database, doc.Artifact.ID)
				ci = newCIRecordRig(t)
				ci.attach(f.database.Pool)
			}
			if tc.pendingTester {
				ci.webhook(repo, runnerHead, runnerCIJob, runnerCIRun, "in_progress", "", "")
				settle("publish the pending runner check")
				requireRunnerCI("no", ciCaseNotCompleted)
				runnerCheck = run(runnerCheckTask, f.worker(t, runnerCheckSession), runnerHead, runnerPull, "{}")
				f.requireStoredDecision(t, runnerCheck.ID, "waiting")
			} else if ci != nil {
				ci.webhook(repo, runnerHead, runnerCIJob, runnerCIRun, "completed", "success", ciRunCompletedAt)
				settle("publish the original runner's successful CI")
				requireRunnerCI("yes", "success")
			}
			if !settleWithoutBot {
				before, err := gate.ResultsAt(t.Context(), f.issue.Key, joinHead, repo, base, joinPull)
				if err != nil || !before.Read || !before.AcceptanceRequired || before.AcceptancePassed || !slices.Contains(before.Failing, "task_check:final-review") {
					t.Fatalf("before final review and owner acceptance: %+v, err=%v", before, err)
				}
			}
			finalReview := run("final-review", f.worker(t, "session-joined-final-review"), joinHead, joinPull, "{}")
			owner := f.worker(t, "session-joined-architect")
			wantStatus(t, "the daemon names the architect", f.call(t, http.MethodPut, "/role-holder-session-set", f.daemon,
				map[string]any{"holders": []issueRoleHolderSetEntry{{Role: "architect", Session: owner.Token}}}), http.StatusOK)
			assertMergers("after final review but before owner acceptance", 0)
			if settleWithoutBot {
				clearMarks("before owner acceptance")
			}
			accept := run("accept", owner, joinHead, joinPull, "")
			if tc.promotedMerge {
				before := taskAttemptIn(t, f.workflow(t), join.Run)
				if before.Definition.Merges == nil || *before.Definition.Merges || before.Report == nil || before.Report.ID != join.ID ||
					!before.PassStands {
					t.Fatalf("first plan did not keep the original nonmerging completed join: %+v", before)
				}
				editToVersion(t, f.handler, planArtifact, 2, map[string]any{"op": "replace", "find": "Complete join.", "with": "Deliver the completed join."})
				tasks[4] = withFields(tasks[4], map[string]any{"merges": true})
				selected := selectPlan(2, tasks)
				if selected.Tasks[4].BlockID != firstPlan.Tasks[4].BlockID || selected.Tasks[4].Merges == nil || !*selected.Tasks[4].Merges {
					t.Fatalf("the newly merging plan task must retain its original block: %+v", selected.Tasks[4])
				}
			}
			if settleWithoutBot {
				if marks := dueMarks(); len(marks) == 0 {
					t.Fatal("neither owner acceptance nor selection of the newly merging task woke the check settler")
				}
			}
			if tc.advanceBase {
				git("checkout", "--quiet", "--detach", base)
				git("merge", "--quiet", "--no-ff", "-m", "Merge the first runner commit into main", runnerParent)
				advanced := git("rev-parse", "HEAD")
				if original, later := git("merge-base", base, runnerHead), git("merge-base", advanced, runnerHead); original != fork || later != runnerParent {
					t.Fatalf("runner merge-base moved from %s to %s, want %s to %s", original, later, fork, runnerParent)
				}
				advanceMain(advanced)
				preserved, err := deps.GitHub.JoinedComponentPreserved(t.Context(), token, ownerName, repositoryName, currentBase, runnerHead, joinHead)
				if err != nil || !preserved || transport.comparisons(currentBase, runnerHead) != 1 {
					t.Fatalf("advanced-base control: using current main for the runner gave preserved=%t err=%v, want one compare and a pass", preserved, err)
				}
				t.Logf("main advanced from %s to %s; its runner merge-base is now %s", base, currentBase, runnerParent)
			}

			assertStanding := func(stage, currentHead string, standing workflowstore.TaskWorkflow, runnerWaiting bool) {
				t.Helper()
				if pull := standing.Pull(repo, joinPull); pull == nil || pull.Head != currentHead || pull.State != "open" || pull.Base != "main" {
					t.Fatalf("%s: native workflow did not observe the exact open sink targeting main: %+v", stage, pull)
				}
				for _, check := range []struct {
					receipt       report.Receipt
					input         report.Receipt
					head, session string
					pull          int
					attests       bool
				}{
					{apiReview, apiWork, apiHead, "session-joined-api-review", apiPull, true},
					{runnerCheck, runnerWork, runnerHead, runnerCheckSession, runnerPull, true},
					{finalReview, join, joinHead, "session-joined-final-review", joinPull, true},
					{accept, finalReview, joinHead, owner.Token, joinPull, false},
				} {
					a := taskAttemptIn(t, standing, check.receipt.Run)
					input := taskAttemptIn(t, standing, check.input.Run)
					launch := a.LatestLaunch()
					pass := !runnerWaiting || check.receipt.ID != runnerCheck.ID
					decision := "pass"
					var independent []string
					if !pass {
						decision = "waiting"
					} else if check.attests {
						independent = []string{input.TaskKey}
					}
					if a.PassStands != pass || a.Decision != decision || a.Report == nil || a.Report.ID != check.receipt.ID || a.Report.Commit != check.head ||
						launch == nil || launch.Session != check.session || launch.Placement == nil || launch.Placement.Revision != check.head ||
						launch.Placement.Repository != repo || launch.Placement.PullRequest != check.pull ||
						!slices.Equal(a.Inputs, []workflowstore.AttemptInput{{Attempt: input.ID, Attests: check.attests}}) ||
						!slices.Equal(a.Independent, independent) {
						t.Fatalf("%s: %s receipt %s must be %s on %s#%d at %s for input %s: %+v",
							stage, a.Task, check.receipt.ID, decision, repo, check.pull, check.head, input.Task, a)
					}
				}
				for _, work := range []struct {
					receipt report.Receipt
					head    string
					pull    int
				}{{apiWork, apiHead, apiPull}, {runnerWork, runnerHead, runnerPull}, {join, joinHead, joinPull}} {
					producer := taskAttemptIn(t, standing, work.receipt.Run)
					target := producer.ResultPullRequest()
					if !producer.PassStands || producer.Report == nil || producer.Report.ID != work.receipt.ID ||
						producer.Report.Commit != work.head || target == nil || target.Repository != repo || target.Number != work.pull {
						t.Fatalf("%s: work receipt %s did not stand for %s#%d at %s: %+v",
							stage, work.receipt.ID, repo, work.pull, work.head, producer)
					}
				}
			}
			standing := f.workflow(t)
			assertStanding("before joined verification", joinHead, standing, tc.pendingTester)
			sink := taskAttemptIn(t, standing, join.Run)
			wantInputs := []string{apiWork.Run, runnerWork.Run}
			slices.Sort(wantInputs)
			var gotInputs []string
			for _, input := range sink.Inputs {
				if input.Attests {
					t.Fatalf("the join misbound its work input: %+v", input)
				}
				gotInputs = append(gotInputs, input.Attempt)
			}
			slices.Sort(gotInputs)
			if !slices.Equal(gotInputs, wantInputs) {
				t.Fatalf("the join's component attempts are %v, want %v", gotInputs, wantInputs)
			}

			assertCarries := func(stage, head string, wantTotal int, want []string) {
				t.Helper()
				var total int
				var got []string
				if err := f.database.Pool.QueryRow(t.Context(), `
					select count(*), coalesce(array_agg(receipt_id::text order by receipt_id) filter (
						where repository = $2 and pull_request = $3 and base_ref = 'main' and base_sha = $4 and head_sha = $5
						  and not joined_withdrawn
					), '{}'::text[])
					from workflow_task_carried_heads where issue_key = $1`, f.issue.Key, repo, joinPull, currentBase, head).Scan(&total, &got); err != nil {
					t.Fatalf("%s: read report carries for %s: %v", stage, f.issue.Key, err)
				}
				if total != wantTotal || !slices.Equal(got, want) {
					t.Fatalf("%s: got %d carries with active receipts %v at %s#%d base=%s head=%s, want %d total and active receipts %v there",
						stage, total, got, repo, joinPull, currentBase, head, wantTotal, want)
				}
			}
			readSink := func(stage string, wantFailing []string) {
				t.Helper()
				result, err := gate.ResultsAt(t.Context(), f.issue.Key, joinHead, repo, currentBase, joinPull)
				if err != nil || !result.Read || !result.AcceptanceRequired || !result.AcceptancePassed || !slices.Equal(result.Failing, wantFailing) {
					t.Fatalf("%s: got %+v, err=%v, want standing acceptance and failing=%v", stage, result, err, wantFailing)
				}
				t.Logf("%s: acceptance=%t failing=%v", stage, result.AcceptancePassed, result.Failing)
			}
			assertUnbound := func(number int, head string) {
				t.Helper()
				result, err := gate.ResultsAt(t.Context(), f.issue.Key, head, repo, currentBase, number)
				if err != nil || !result.Read || result.AcceptancePassed || !slices.Equal(result.Failing, []string{"task_pull_request_binding"}) {
					t.Fatalf("unbound target %s#%d at %s: got %+v, err=%v, want task_pull_request_binding", repo, number, head, result, err)
				}
			}
			var wantReceipts []string
			var wantMergers int
			if tc.wantCarries > 0 {
				wantReceipts = []string{apiWork.ID, runnerWork.ID, apiReview.ID, runnerCheck.ID, join.ID}
				slices.Sort(wantReceipts)
				wantMergers = 1
			}

			if tc.headChange != "" {
				h.Approve(joinPull, joinHead)
				h.Settle(joinPull, joinHead)
			}
			const forwardManual = "sink-verification"
			var originalManual string
			if tc.headChange == "extra edit" {
				doc := uploadDocument(t, f.handler, "/api/v1/issues/"+f.issue.Key, "verification.md",
					checkStatesBlock(forwardManual, ciCheckOrdinary+` branches="`+sinkBranch+`"`, "Verify the joined components at the pull request head."))
				awaitSettled(t, f.database, doc.Artifact.ID)
				approveVersion(t, f.handler, doc.Artifact.ID, "alice", doc.Version.Number)
				readSink("before recording the required Verification pass", []string{forwardManual})
				originalManual = recordJoinedVerification(t, f, forwardManual, joinHead, "pass", "The joined components passed verification.")
			}

			assertCarries("before joined verification", joinHead, 0, nil)
			assertMergers("before joined verification", 0)
			switch tc.name {
			case "retargeted_base_ref":
				const newBaseRef = "joined-gate-renamed-main"
				push(newBaseRef, base)
				runnerTree := git("rev-parse", runnerHead+"^{tree}")
				retargeted := false
				transport.afterTree = func(_ context.Context, tree string) error {
					if tree != runnerTree || retargeted {
						return nil
					}
					retargeted = true
					if changed := h.Exec(`update merge_window_repositories set default_branch = $2
						where repo = $1 and default_branch = 'main' and base_sha = $3`, repo, newBaseRef, base); changed.RowsAffected() != 1 {
						t.Fatalf("rename the protected ref at %s: changed %d repository rows, want one", base, changed.RowsAffected())
					}
					h.Retarget(joinPull, newBaseRef)
					verifyFixturePullRepository(t, f.database, repo, joinPull)
					after := f.workflow(t)
					if after.Revision != standing.Revision {
						t.Fatalf("retargeting changed issue revision from %d to %d", standing.Revision, after.Revision)
					}
					if pull := after.Pull(repo, joinPull); pull == nil || pull.Base != newBaseRef ||
						pull.Head != joinHead || pull.State != "open" || pull.HeadRepository != repo {
						t.Fatalf("retargeted sink should still be open at %s in %s and now target %s, got %+v", joinHead, repo, newBaseRef, pull)
					}
					return nil
				}
				result, err := gate.ResultsAt(t.Context(), f.issue.Key, joinHead, repo, base, joinPull)
				if !retargeted || !errors.Is(err, errReportStale) || result.Read || result.AcceptancePassed {
					t.Errorf("gate after a same-commit retarget: retargeted=%t result=%+v err=%v, want a stale refusal", retargeted, result, err)
				}
				assertCarries("after the same-commit retarget", joinHead, 0, nil)
				assertMergers("after the same-commit retarget", 0)
				return
			case "retracted_verification_result":
				const (
					manual  = "sink-verification"
					ciCheck = "sink-ci"
					ciJob   = "joined-sink-unit"
				)
				branch := ` branches="` + sinkBranch + `"`
				doc := uploadDocument(t, f.handler, "/api/v1/issues/"+f.issue.Key, "verification.md",
					checkStatesBlock(manual, ciCheckOrdinary+branch, "Verify the joined components at the pull request head.")+
						"\n"+checkStatesBlock(ciCheck, ciCheckOrdinary+branch+` ci_check="`+ciJob+`"`, "CI tests the joined pull request."))
				awaitSettled(t, f.database, doc.Artifact.ID)
				approveVersion(t, f.handler, doc.Artifact.ID, "alice", doc.Version.Number)
				ci := newCIRecordRig(t)
				ci.attach(f.database.Pool)
				ci.webhook(repo, joinHead, ciJob, runnerCIRun, "completed", "success", ciRunCompletedAt)
				recordPass := func(observed string) string {
					t.Helper()
					return recordJoinedVerification(t, f, manual, joinHead, "pass", observed)
				}
				retract := func(id string) {
					t.Helper()
					wantStatus(t, "retract the Verification pass",
						retractAsPerson(t, f.handler, id, "The result did not establish the required behavior."), http.StatusCreated)
				}
				first := recordPass("The first run passed.")
				beforeRetraction := f.workflow(t).Revision
				raceDeps := deps
				evidence := deps.ciEvidence()
				retracted := false
				raceDeps.CIEvidence = joinedGateCIReader(func(ctx context.Context, repository, head string) (cievents.Head, error) {
					record, err := evidence.Read(ctx, repository, head)
					if err == nil && repository == repo && head == joinHead && !retracted {
						retracted = true
						retract(first)
						if got := f.workflow(t).Revision; got <= beforeRetraction {
							t.Fatalf("retracting the result left the issue revision at %d, started at %d", got, beforeRetraction)
						}
					}
					return record, err
				})
				racingGate := NewGateReader(raceDeps, h.Evaluator.Worker)
				result, err := racingGate.ResultsAt(t.Context(), f.issue.Key, joinHead, repo, base, joinPull)
				if !retracted || !errors.Is(err, errReportStale) || result.Read || result.AcceptancePassed {
					t.Errorf("gate interrupted by Verification retraction: retracted=%t result=%+v err=%v, want a stale refusal", retracted, result, err)
				}
				assertCarries("after the interrupted gate", joinHead, 0, nil)
				assertMergers("after the interrupted gate", 0)
				readSink("fresh gate after the first retraction", []string{manual})
				assertCarries("after reading the retracted result", joinHead, 0, nil)

				second := recordPass("An independent rerun passed.")
				readSink("with the replacement Verification pass", nil)
				assertCarries("with the replacement Verification pass", joinHead, tc.wantCarries, wantReceipts)
				assertMergers("with the replacement Verification pass", 1)
				clearMarks("before retracting the replacement pass")
				retract(second)
				if marks := dueMarks(); len(marks) == 0 {
					t.Fatal("the retraction did not wake the check settler")
				}
				settle("withdraw joined approval after the Verification retraction")
				assertCarries("after the settler withdrew the prior approval", joinHead, tc.wantCarries, nil)
				assertMergers("after the settler withdrew the prior approval", 0)
				assertStanding("after the Verification retraction", joinHead, f.workflow(t), false)
				readSink("after withdrawing the prior approval", []string{manual})
				return
			case "wrong_preview_parents":
				advanceMain(h.Origin.Commit(t, work, currentBase, "Advance main without changing either component",
					map[string]string{"main-only-content.txt": "main\n"}))
				cleanPreview := setPreview(joinHead)
				tree := git("rev-parse", cleanPreview+"^{tree}")
				wrongPreview := git("commit-tree", tree, "-p", joinHead, "-p", currentBase, "-m", "Reverse the test-merge parents")
				if parents := git("show", "-s", "--format=%P", wrongPreview); parents != joinHead+" "+currentBase {
					t.Fatalf("test-merge %s parents = %s, want %s then %s", wrongPreview, parents, joinHead, currentBase)
				}
				transport.previewCommit = wrongPreview
				result, err := gate.ResultsAt(t.Context(), f.issue.Key, joinHead, repo, currentBase, joinPull)
				if err == nil || !strings.Contains(err.Error(), "does not match protected base") || result.Read || result.AcceptancePassed {
					t.Errorf("gate with reversed test-merge parents: %+v, err=%v, want the protected-base refusal", result, err)
				}
				assertCarries("after reading the test-merge with reversed parents", joinHead, 0, nil)
				assertMergers("after reading the test-merge with reversed parents", 0)
				return
			}
			if tc.stalePlan {
				ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
				defer cancel()
				runnerTree := git("rev-parse", runnerHead+"^{tree}")
				paused, resume := make(chan struct{}), make(chan struct{})
				var pauseOnce sync.Once
				transport.afterTree = func(ctx context.Context, tree string) error {
					if tree != runnerTree {
						return nil
					}
					pauseOnce.Do(func() { close(paused) })
					select {
					case <-resume:
						return nil
					case <-ctx.Done():
						return ctx.Err()
					}
				}
				type gateAnswer struct {
					result mergebot.IssueResults
					err    error
				}
				answer := make(chan gateAnswer, 1)
				go func() {
					result, err := gate.ResultsAt(ctx, f.issue.Key, joinHead, repo, base, joinPull)
					answer <- gateAnswer{result, err}
				}()
				select {
				case <-paused:
				case got := <-answer:
					t.Fatalf("gate answered before reading the runner tree after the API comparison: %+v, err=%v", got.result, got.err)
				case <-ctx.Done():
					t.Fatalf("gate never reached the runner tree after the API comparison: %v", ctx.Err())
				}
				draft := uploadDocument(t, f.handler, "/api/v1/issues/"+f.issue.Key, "plan.md",
					planMarkdown+":::plan_task{#"+extraReview+"}\nReview the joined pull request again.\n:::\n")
				if draft.Artifact.ID != planArtifact || draft.Version.Number != 2 {
					t.Fatalf("revision did not write version 2 of plan document %s: %+v", planArtifact, draft)
				}
				secondPlan := selectPlan(2, append(slices.Clone(tasks), reviewOfJoin(extraReview)))
				for i, original := range firstPlan.Tasks {
					if revised := secondPlan.Tasks[i]; revised.ID != original.ID || revised.BlockID != original.BlockID || revised.BlockID == "" {
						t.Fatalf("plan version 2 changed the identity of task %s: before %+v, after %+v", original.ID, original, revised)
					}
				}
				if selected := secondPlan.Tasks[len(tasks)]; selected.ID != extraReview || selected.Role != "reviewer" ||
					!slices.Equal(selected.Attests, []string{"join"}) {
					t.Fatalf("plan version 2 must require %s to review the join: %+v", extraReview, selected)
				}
				revised := f.workflow(t)
				assertStanding("after selecting version 2", joinHead, revised, false)
				if reviewer := taskSlotIn(t, revised, extraReview); reviewer.Attempt != "" ||
					slices.ContainsFunc(revised.Attempts, func(a workflowstore.TaskAttempt) bool { return a.TaskKey == reviewer.Key }) {
					t.Fatalf("the reviewer added in plan version 2 must have no attempt or result: %+v", reviewer)
				}
				assertCarries("while the version 1 gate is paused", joinHead, 0, nil)
				close(resume)
				select {
				case got := <-answer:
					if !errors.Is(got.err, errReportStale) || got.result.Read || got.result.AcceptancePassed {
						t.Errorf("gate from plan version 1 answered %+v, err=%v, want a stale report refusal", got.result, got.err)
					}
				case <-ctx.Done():
					t.Fatalf("gate did not finish after plan version 2 was selected: %v", ctx.Err())
				}
				assertCarries("after resuming the version 1 gate", joinHead, 0, nil)
				assertMergers("after resuming the version 1 gate", 0)
				readSink("fresh gate on plan version 2", []string{"task_check:" + extraReview})
				assertCarries("after the fresh version 2 gate", joinHead, 0, nil)
				return
			}
			apiComparisons := transport.comparisons(joinHead, apiHead)
			runnerComparisons := transport.comparisons(joinHead, runnerHead)
			apiBaseComparisons := transport.comparisons(base, apiHead)
			runnerBaseComparisons := transport.comparisons(base, runnerHead)
			currentRunnerBaseComparisons := transport.comparisons(currentBase, runnerHead)
			switch {
			case tc.pendingTester:
				clearMarks("before the runner CI completion")
				ci.webhook(repo, runnerHead, runnerCIJob, runnerCIRun, "completed", "success", ciRunCompletedAt)
				before := dueMarks()
				if len(before) != 1 {
					t.Fatalf("runner CI completion left marks %v, want one due mark", before)
				}
				f.requireStoredDecision(t, runnerCheck.ID, "waiting")
				more := settle("publish the successful runner check")
				requireRunnerCI("yes", "success")
				f.requireStoredDecision(t, runnerCheck.ID, "pass")
				assertStanding("after the runner tester was promoted", joinHead, f.workflow(t), false)
				assertCarries("after the first settlement promoted the runner tester", joinHead, 0, nil)
				assertMergers("after the first settlement promoted the runner tester", 0)
				fresh := dueMarks()
				if !more || len(fresh) != 1 || slices.Contains(fresh, before[0]) {
					t.Fatalf("runner tester promotion left marks %v and more=%t, want one new due mark after %v", fresh, more, before)
				}
				settle("verify the joined sink after the runner tester was promoted")
				if marks := dueMarks(); len(marks) != 0 {
					t.Fatalf("joined verification left unexpected due marks %v", marks)
				}
			case settleWithoutBot:
				settle("verify joined component receipts")
			default:
				readSink("direct gate", tc.wantFailing)
			}
			apiSinkReads := transport.comparisons(joinHead, apiHead) - apiComparisons
			runnerSinkReads := transport.comparisons(joinHead, runnerHead) - runnerComparisons
			apiBaseReads := transport.comparisons(base, apiHead) - apiBaseComparisons
			runnerBaseReads := transport.comparisons(base, runnerHead) - runnerBaseComparisons
			if apiSinkReads == 0 || runnerSinkReads == 0 || apiBaseReads == 0 || (runnerBaseReads > 0) != tc.joinRunner {
				t.Fatalf("exact comparisons made by verification: sink/API=%d sink/runner=%d base/API=%d base/runner=%d (runner ancestor=%t)",
					apiSinkReads, runnerSinkReads, apiBaseReads, runnerBaseReads, tc.joinRunner)
			}
			if tc.advanceBase && transport.comparisons(currentBase, runnerHead) != currentRunnerBaseComparisons {
				t.Fatal("the gate used the advanced main commit as the basis for the earlier runner report")
			}
			assertCarries("after joined verification", joinHead, tc.wantCarries, wantReceipts)
			assertMergers("after joined verification", wantMergers)
			t.Logf("joined verification left %d exact carries and %d ready mergers", tc.wantCarries, wantMergers)
			if settleWithoutBot {
				readSink("read after native settlement", tc.wantFailing)
			}
			assertUnbound(apiPull, apiHead)
			assertUnbound(runnerPull, runnerHead)
			if tc.wantCarries == 0 {
				assertCarries("after refusal and pull-scope controls", joinHead, 0, nil)
				assertMergers("after refusal and pull-scope controls", 0)
				return
			}
			if tc.pendingTester {
				assertCarries("after the pending tester pull-scope controls", joinHead, tc.wantCarries, wantReceipts)
				assertMergers("after the pending tester pull-scope controls", 1)
				return
			}
			if tc.name == "forward_merge_with_replaced_runner_input" {
				advanceMain(h.Origin.Commit(t, work, base, "Advance main without changing the runner",
					map[string]string{"main-only-content.txt": "main\n"}))
				git("checkout", "--quiet", "--detach", joinHead)
				git("merge", "--quiet", "--no-ff", "-m", "Merge protected main into the joined task", currentBase)
				forward := git("rev-parse", "HEAD")
				if parents := git("show", "-s", "--format=%P", forward); parents != joinHead+" "+currentBase {
					t.Fatalf("forward merge %s has parents %s, want %s and %s", forward, parents, joinHead, currentBase)
				}
				push(sinkBranch, forward)
				h.Push(joinPull, forward)
				verifyFixturePullRepository(t, f.database, repo, joinPull)
				result, err := gate.ResultsAt(t.Context(), f.issue.Key, forward, repo, currentBase, joinPull)
				if err != nil || !result.Read || !result.AcceptancePassed || len(result.Failing) != 0 {
					t.Fatalf("gate at the forward merge with the original runner still current: %+v, err=%v", result, err)
				}
				assertMergers("before the runner is replaced", 1)

				ci.webhook(repo, runnerHead, runnerCIJob, runnerCIRun+1, "completed", "failure", ciRunCompletedAt)
				settle("publish the runner's required CI failure")
				requireRunnerCI("no", "failure")
				failures := f.workflow(t).CIFailures
				if len(failures) != 1 || failures[0].Source != runnerWork.Run || failures[0].Head != runnerHead {
					t.Fatalf("runner CI did not reopen the original component work: %+v", failures)
				}
				fix := failures[0].Fix
				worker := f.worker(t, "session-joined-runner-fix")
				binding := uuid.NewString()
				wantStatus(t, "confirm the runner fix at its failing head", f.call(t, http.MethodPut,
					"/runs/"+fix+"/launches/1", f.daemon, report.Binding{
						TeamRun: f.team, Session: worker.Token, AgentKey: worker.Token, BindingID: binding,
						Repository: repo, PullRequest: runnerPull, Revision: runnerHead, ReadinessRevision: f.launchRevision(t, fix),
					}), http.StatusOK)
				replacement := h.Origin.Commit(t, work, runnerHead, "Fix the runner component",
					map[string]string{runnerPath: "fixed runner\n"})
				fixReceipt := f.reportFor(t, fix, binding, worker, report.Facts{
					Summary: "Fixed the runner component", Verdict: "pass", Commit: replacement, Body: "{}",
				})
				push(runnerBranch, replacement)
				h.Push(runnerPull, replacement)
				verifyFixturePullRepository(t, f.database, repo, runnerPull)
				review := run(runnerCheckTask, f.worker(t, "session-joined-replacement-review"), replacement, runnerPull, "{}")
				ci.webhook(repo, replacement, runnerCIJob, runnerCIRun+2, "completed", "success", ciRunCompletedAt)
				settle("publish the replacement runner's successful CI")
				if row, held := publishedRow(t, f.database, f.issue.Key, repo, replacement, runnerCICheck); !held || row.state != "yes" || row.ciCase != "success" {
					t.Fatalf("the replacement runner's check must pass at %s: %+v (published=%t)", replacement, row, held)
				}

				after := f.workflow(t)
				fixed, reviewed := taskAttemptIn(t, after, fixReceipt.Run), taskAttemptIn(t, after, review.Run)
				if fixed.Previous != runnerWork.Run || !fixed.PassStands || fixed.Report.ID != fixReceipt.ID || fixed.Report.Commit != replacement ||
					!reviewed.PassStands || reviewed.Report.ID != review.ID || reviewed.Report.Commit != replacement ||
					!slices.Equal(reviewed.Inputs, []workflowstore.AttemptInput{{Attempt: fixed.ID, Attests: true}}) ||
					!slices.Equal(reviewed.Independent, []string{fixed.TaskKey}) {
					t.Fatalf("the replacement runner and its independent review must stand at %s: work=%+v review=%+v", replacement, fixed, reviewed)
				}
				if pull := after.Pull(repo, joinPull); pull == nil || pull.Head != forward || pull.Base != "main" {
					t.Fatalf("the sink changed while the runner was replaced: %+v", pull)
				}
				if ancestor := git("merge-base", forward, replacement); ancestor != runnerHead {
					t.Fatalf("forward sink has runner merge-base %s, want old runner %s without replacement %s", ancestor, runnerHead, replacement)
				}
				for _, receipt := range []report.Receipt{join, finalReview, accept} {
					stale := taskAttemptIn(t, after, receipt.Run)
					if stale.PassStands || stale.Report == nil || stale.Report.ID != receipt.ID || stale.Report.Commit != joinHead {
						t.Fatalf("replacing the runner must make the original sink receipt %s stale: %+v", receipt.ID, stale)
					}
				}
				assertMergers("after the runner is replaced", 0)
				result, err = gate.ResultsAt(t.Context(), f.issue.Key, forward, repo, currentBase, joinPull)
				if err != nil || !result.Read || result.AcceptancePassed || !slices.Equal(result.Failing, []string{"task_pull_request_binding"}) {
					t.Fatalf("gate at the same forward merge with the newer runner omitted: %+v, err=%v, want task_pull_request_binding", result, err)
				}
				return
			}

			if tc.headChange != "" {
				reports := func() int64 {
					t.Helper()
					return countRows(t, f.database, `select count(*) from workflow_run_reports where issue_key = $1`, f.issue.Key)
				}
				originalReports := reports()
				wantForward := tc.headChange != "ordinary commit"
				var next string
				if wantForward {
					next = mergeJoinedFixtureMain(t, h, work, joinHead, currentBase, runnerPath, tc.headChange, advanceMain)
				} else {
					const extraPath = "sink-only-content.txt"
					next = h.Origin.Commit(t, work, joinHead, "Add unreviewed sink work", map[string]string{extraPath: "new sink work\n"})
					if parents, paths := git("show", "-s", "--format=%P", next), git("diff", "--name-only", joinHead, next); parents != joinHead || paths != extraPath {
						t.Fatalf("ordinary commit %s has parents %s and changes %q, want sole parent %s and path %s", next, parents, paths, joinHead, extraPath)
					}
				}
				push(sinkBranch, next)
				h.Push(joinPull, next)
				verifyFixturePullRepository(t, f.database, repo, joinPull)
				assertStanding("after observing the new sink head", next, f.workflow(t), false)
				assertCarries("before verifying the new head", next, tc.wantCarries, nil)
				t.Logf("observed %s#%d at %s with protected main %s and original sink reports on %s", repo, joinPull, next, currentBase, joinHead)

				pair := conflicts.ForwardMergePair{From: joinHead, To: next}
				proof, err := h.Evaluator.Worker.ForwardMerges(t.Context(), conflicts.ForwardMergeRequest{
					Repo: repo, FetchToken: token, Base: currentBase, Pairs: []conflicts.ForwardMergePair{pair},
				})
				if err != nil || len(proof.Answers) != 1 || proof.Answers[0].Pair != pair ||
					proof.Answers[0].Error != "" || proof.Answers[0].BaseMergesOnly != wantForward {
					t.Fatalf("the real conflict worker on %s..%s: got %+v, err=%v, want base merges only=%t", joinHead, next, proof, err, wantForward)
				}

				result, err := gate.ResultsAt(t.Context(), f.issue.Key, next, repo, currentBase, joinPull)
				var wantFailing []string
				if !wantForward {
					wantFailing = []string{"task_delivery_head"}
				}
				if err != nil || !result.Read || !result.AcceptanceRequired || result.AcceptancePassed != wantForward ||
					!slices.Equal(result.Failing, wantFailing) {
					t.Fatalf("gate at observed sink %s: got %+v, err=%v, want original acceptance=%t and failing=%v", next, result, err, wantForward, wantFailing)
				}
				var forwardedReceipts []string
				wantTotal := tc.wantCarries
				if wantForward {
					forwardedReceipts = append(slices.Clone(wantReceipts), finalReview.ID, accept.ID)
					slices.Sort(forwardedReceipts)
					wantTotal += len(forwardedReceipts)
					assertCarries("after verifying the forward merge", next, wantTotal, forwardedReceipts)
					assertMergers("after verifying the forward merge", 1)
				} else {
					assertCarries("after refusing the ordinary commit", next, tc.wantCarries, nil)
					assertMergers("after refusing the ordinary commit", 0)
				}
				assertStanding("after deciding the current gate", next, f.workflow(t), false)
				if got := reports(); got != originalReports {
					t.Fatalf("deciding the current gate wrote report receipts: before %d, after %d", originalReports, got)
				}

				h.GitHub.Edit(joinPull, func(p *mergewindowtest.Pull) { p.Mergeable = "MERGEABLE" })
				checkReadiness := func(result mergebot.IssueResults) mergebot.Readiness {
					t.Helper()
					h.Reconcile()
					snapshot, err := h.Evaluator.Load(t.Context(), repo, h.Clock.Now())
					if err != nil || snapshot.DefaultBranch != "main" || snapshot.BaseSHA != currentBase ||
						!slices.Contains(snapshot.RequiredChecks, mergebot.CIOKCheck) {
						t.Fatalf("repository protection at %s: %+v, err=%v, want protected main and ci-ok", currentBase, snapshot, err)
					}
					for _, pull := range snapshot.PullRequests {
						if pull.Number == joinPull {
							if pull.Head != next || pull.ChecksHead != next || len(pull.Approvals) != 1 || pull.Approvals[0].Commit != joinHead {
								t.Fatalf("checks for #%d at %s and original GitHub approval at %s: %+v", joinPull, next, joinHead, pull)
							}
							return mergebot.Ready(pull, mergewindow.Admission{Number: joinPull, Head: next, Kind: mergewindow.Free},
								result, snapshot.RequiredChecks, snapshot.Rules.CheckApps, snapshot.DefaultBranch, snapshot.ApprovalCheck)
						}
					}
					t.Fatalf("the protection snapshot has no sink #%d at %s", joinPull, next)
					return mergebot.Readiness{}
				}
				h.CI.Running(next, mergebot.CIOKCheck)
				h.SettleAsRecorded(joinPull, next)
				if pending := checkReadiness(result); pending.Ready || pending.Reason != mergebot.LeftOutCIOKNotPassed {
					t.Fatalf("current head %s with its required check still running: %+v, want ci-ok hold", next, pending)
				}
				h.Settle(joinPull, next)
				if checked := checkReadiness(result); checked.Ready != wantForward || !wantForward && checked.Reason != mergebot.LeftOutIssueAcceptanceNotPassed {
					t.Fatalf("current head %s after its required check passed: %+v, want ready=%t", next, checked, wantForward)
				}
				if originalManual != "" {
					assertVerification := func(stage string, failing []string, active []string, mergers int) {
						t.Helper()
						current, err := gate.ResultsAt(t.Context(), f.issue.Key, next, repo, currentBase, joinPull)
						if err != nil || !current.Read || !current.AcceptancePassed || !slices.Equal(current.Failing, failing) {
							t.Fatalf("%s: gate at %s returned %+v, err=%v, want original acceptance and failing=%v", stage, next, current, err, failing)
						}
						assertCarries(stage, next, wantTotal, active)
						assertMergers(stage, mergers)
						if readiness := checkReadiness(current); readiness.Ready != (mergers == 1) ||
							mergers == 0 && readiness.Reason != mergebot.LeftOutIssueResultsNotPassed {
							t.Fatalf("%s: protected readiness at %s was %+v, want %d ready mergers", stage, next, readiness, mergers)
						}
					}
					retract := func(id string) {
						t.Helper()
						wantStatus(t, "retract the exact Verification result", retractAsPerson(t, f.handler, id, "Withdraw this Verification result."), http.StatusCreated)
					}
					currentFailure := recordJoinedVerification(t, f, forwardManual, next, "fail", "The check found a failure at the forward merge.")
					assertVerification("with a failure at the current head and an earlier pass", []string{forwardManual}, nil, 0)
					if tc.name == "forward_merge_keeps_intermediate_verification_failure" {
						intermediate := next
						const secondMainPath = "second-main-only-content.txt"
						advanceMain(h.Origin.Commit(t, work, currentBase, "Advance protected main again",
							map[string]string{secondMainPath: "second main advance\n"}))
						git("checkout", "--quiet", "--detach", intermediate)
						git("merge", "--quiet", "--no-ff", "-m", "Merge the second protected main head", currentBase)
						next = git("rev-parse", "HEAD")
						if parents, paths := git("show", "-s", "--format=%P", next), git("diff", "--name-only", intermediate, next); parents != intermediate+" "+currentBase || paths != secondMainPath {
							t.Fatalf("second merge %s has parents %s and changes %q, want %s and %s and only %s changed", next, parents, paths, intermediate, currentBase, secondMainPath)
						}
						push(sinkBranch, next)
						h.Push(joinPull, next)
						verifyFixturePullRepository(t, f.database, repo, joinPull)
						assertStanding("after observing the second forward head", next, f.workflow(t), false)
						assertCarries("before checking the second forward head", next, wantTotal, nil)

						pairs := []conflicts.ForwardMergePair{{From: joinHead, To: next}, {From: intermediate, To: next}}
						proof, err := h.Evaluator.Worker.ForwardMerges(t.Context(), conflicts.ForwardMergeRequest{
							Repo: repo, FetchToken: token, Base: currentBase, Pairs: pairs,
						})
						if err != nil || len(proof.Answers) != len(pairs) {
							t.Fatalf("classify forward history through %s: %+v, err=%v", next, proof, err)
						}
						for i, answer := range proof.Answers {
							if answer.Pair != pairs[i] || answer.Error != "" || !answer.BaseMergesOnly {
								t.Fatalf("forward history for %+v must contain only protected base merges: %+v", pairs[i], answer)
							}
						}

						checks, _, err := gate.s.readIssueChecks(t.Context(), f.issue.Key, next, &ciGate{}, nil, &gateOpenHeads{repo: repo, number: joinPull})
						if err != nil {
							t.Fatal(err)
						}
						var oldPass, intermediateFail bool
						var observations int
						for _, check := range checks.Checks {
							if check.BlockID != forwardManual {
								continue
							}
							observations += len(check.Results)
							for _, observed := range check.Results {
								switch observed.ID {
								case originalManual:
									oldPass = observed.CommitSHA == joinHead && observed.Verdict == "pass" && observed.Retracted == nil
								case currentFailure:
									intermediateFail = observed.CommitSHA == intermediate && observed.Verdict == "fail" && observed.Retracted == nil
								}
							}
						}
						if observations != 2 || !oldPass || !intermediateFail {
							t.Fatalf("at %s want only the recorded pass %s at %s and failure %s at %s, got %d results (pass=%t failure=%t)",
								next, originalManual, joinHead, currentFailure, intermediate, observations, oldPass, intermediateFail)
						}
						t.Logf("original Verification pass %s at %s, later failure %s at %s, no result at %s", originalManual, joinHead, currentFailure, intermediate, next)
						h.Settle(joinPull, next)
						assertVerification("second forward merge after an unretracted intermediate Verification failure", []string{forwardManual}, nil, 0)

						retract(currentFailure)
						wantTotal += len(forwardedReceipts)
						assertVerification("after retracting the intermediate failure with the original pass still recorded", nil, forwardedReceipts, 1)

						intermediatePass := recordJoinedVerification(t, f, forwardManual, intermediate, "pass", "A new Verification run passed at the first forward merge.")
						retract(originalManual)
						assertVerification("with only the intermediate pass standing", nil, forwardedReceipts, 1)
						assertStanding("after carrying the intermediate pass", next, f.workflow(t), false)
						if got := reports(); got != originalReports {
							t.Fatalf("carrying the Verification pass wrote task report receipts: before %d, after %d", originalReports, got)
						}
						retract(intermediatePass)
						assertVerification("after retracting the sole intermediate pass", []string{forwardManual}, nil, 0)
						return
					}
					retract(currentFailure)
					assertVerification("after retracting the current failure", nil, forwardedReceipts, 1)
					retract(originalManual)
					assertVerification("after retracting the original pass", []string{forwardManual}, nil, 0)
				}
				return
			}

			openPull(wrongPull, "joined-gate-wrong-target", joinHead)
			events := func() int64 {
				t.Helper()
				return countRows(t, f.database, `select count(*) from events where issue_key = $1`, f.issue.Key)
			}
			beforeReplay := events()
			assertUnbound(wrongPull, joinHead)
			readSink("replay at the same sink, base, and head", nil)
			if got := events(); got != beforeReplay {
				t.Fatalf("wrong-target read and identical replay changed the issue event count from %d to %d", beforeReplay, got)
			}
			assertCarries("after replay", joinHead, tc.wantCarries, wantReceipts)
			assertMergers("after replay", 1)
			if tc.promotedMerge {
				return
			}

			if settleWithoutBot {
				clearMarks("before advancing main")
			}
			advanceMain(h.Origin.Commit(t, work, currentBase, "Advance main without changing either component", map[string]string{"main-only-content.txt": "main\n"}))
			cleanPreview := setPreview(joinHead)
			if clean := git("show", cleanPreview+":"+firstPath); clean != "reviewed first change" {
				t.Fatalf("the clean test-merge changed the first runner file to %q", clean)
			}
			assertCarries("after main advanced without moving the sink", joinHead, tc.wantCarries, nil)
			assertMergers("after main advanced without moving the sink", 0)
			if settleWithoutBot {
				if marks := dueMarks(); len(marks) == 0 {
					t.Fatal("advancing main did not leave a fresh due mark for the joined pull")
				}
				settle("verify the same sink against the new protected base")
			} else {
				readSink("verify the same sink against the new protected base", nil)
			}
			assertCarries("after verifying the new protected base", joinHead, 2*tc.wantCarries, wantReceipts)
			assertMergers("after verifying the new protected base", 1)

			git("checkout", "--quiet", "--detach", currentBase)
			git("merge", "--quiet", "--no-ff", "-m", "Merge the first runner commit into main", runnerParent)
			dirtyBase := h.Origin.Commit(t, work, git("rev-parse", "HEAD"), "Change the reviewed runner file on main",
				map[string]string{firstPath: "runner file changed on main\n"})
			advanceMain(dirtyBase)
			dirtyPreview := setPreview(joinHead)
			if got := git("merge-base", currentBase, runnerHead); got != runnerParent {
				t.Fatalf("dirty main has runner merge-base %s, want the first reviewed runner commit %s", got, runnerParent)
			}
			unchanged := git("show", joinHead+":"+firstPath)
			merged := git("show", dirtyPreview+":"+firstPath)
			if unchanged != "reviewed first change" || merged != "runner file changed on main" {
				t.Fatalf("dirty base control: unchanged sink kept %q and test-merge kept %q", unchanged, merged)
			}
			assertStanding("after main advanced with a runner edit", joinHead, f.workflow(t), false)
			assertCarries("before verification on dirty main", joinHead, 2*tc.wantCarries, nil)
			assertMergers("before verification on dirty main", 0)
			result, err := gate.ResultsAt(t.Context(), f.issue.Key, joinHead, repo, currentBase, joinPull)
			if err != nil || !result.Read || !result.AcceptanceRequired || !result.AcceptancePassed ||
				!slices.Equal(result.Failing, []string{"joined_merge_content"}) {
				t.Errorf("gate at the unchanged sink with a changed runner file in the test-merge: %+v, err=%v, want joined_merge_content", result, err)
			}
			assertCarries("after verification on dirty main", joinHead, 2*tc.wantCarries, nil)
			assertMergers("after verification on dirty main", 0)
			if transport.comparisons(dirtyPreview, runnerHead) == 0 {
				t.Fatalf("gate never compared the dirty test-merge %s to the reviewed runner %s", dirtyPreview, runnerHead)
			}

			moved := h.Origin.Commit(t, work, joinHead, "Move the sink with a new runner edit", map[string]string{runnerPath: "new sink head\n"})
			push(sinkBranch, moved)
			h.Push(joinPull, moved)
			verifyFixturePullRepository(t, f.database, repo, joinPull)
			afterPush := f.workflow(t)
			if pull := afterPush.Pull(repo, joinPull); pull == nil || pull.Head != moved || pull.State != "open" || pull.Base != "main" {
				t.Fatalf("native workflow did not observe %s#%d move to %s: %+v", repo, joinPull, moved, pull)
			}
			assertMergers("after the observed sink head moved", 0)
			result, err = gate.ResultsAt(t.Context(), f.issue.Key, moved, repo, currentBase, joinPull)
			if err != nil || !result.Read || result.AcceptancePassed || !slices.Equal(result.Failing, []string{"task_delivery_head"}) {
				t.Fatalf("gate at the moved sink: got %+v, err=%v, want task_delivery_head", result, err)
			}
			assertCarries("after reading the moved sink", moved, 2*tc.wantCarries, nil)
			assertMergers("after reading the moved sink", 0)
		})
	}
}

func recordJoinedVerification(t *testing.T, f taskSettlementFixture, check, head, verdict, observed string) string {
	t.Helper()
	response := recordResult(t, f.handler, f.issue.Key, resultBody(check, verdict, head,
		map[string]any{"role": "", "observed": observed}))
	result := decodeBody[recordedResult](t, wantStatus(t, "record the exact Verification result", response, http.StatusCreated)).Result
	if result.ID == "" || result.CommitSHA != head || result.Verdict != verdict {
		t.Fatalf("recorded Verification result at %s: %+v", head, result)
	}
	return result.ID
}

func mergeJoinedFixtureMain(t *testing.T, h *mergewindowtest.Harness, work, joined, base, runnerPath, change string, advanceMain func(string)) string {
	t.Helper()
	git := func(args ...string) string { return h.Origin.Git(t, work, args...) }
	files := map[string]string{"main-only-content.txt": "main\n"}
	conflict := change == "ours" || change == "theirs"
	if conflict {
		files[runnerPath] = "runner on main\n"
	}
	main := h.Origin.Commit(t, work, base, "Advance protected main", files)
	advanceMain(main)

	first, second := joined, main
	wantRunner := "runner"
	if conflict {
		git("checkout", "--quiet", "--detach", first)
		cmd := exec.CommandContext(t.Context(), "git", "-c", "user.name=CI test", "-c", "user.email=ci-test@example.com",
			"merge", "--no-ff", "--no-commit", second)
		cmd.Dir, cmd.Env = work, h.Origin.Environment()
		out, err := cmd.CombinedOutput()
		var status *exec.ExitError
		if !errors.As(err, &status) || status.ExitCode() != 1 ||
			git("diff", "--name-only", "--diff-filter=U") != runnerPath ||
			git("show", ":2:"+runnerPath) != "runner" || git("show", ":3:"+runnerPath) != "runner on main" {
			t.Fatalf("merge of %s into %s must conflict on the two runner versions: %v\n%s", second, first, err, out)
		}
		git("checkout", "--quiet", "--"+change, "--", runnerPath)
		if change == "theirs" {
			wantRunner = "runner on main"
		}
	} else {
		first, second = main, joined
		git("checkout", "--quiet", "--detach", first)
		git("merge", "--quiet", "--no-ff", "--no-commit", second)
		if got := git("show", ":"+runnerPath); got != wantRunner {
			t.Fatalf("clean merge stages %q for %s, want %q before the extra edit", got, runnerPath, wantRunner)
		}
		wantRunner = "runner edited in the merge"
		if err := os.WriteFile(filepath.Join(work, runnerPath), []byte(wantRunner+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git("add", "--", runnerPath)
	git("commit", "--quiet", "-m", "Merge the joined task and protected main")
	head := git("rev-parse", "HEAD")
	if parents := git("show", "-s", "--format=%P", head); parents != first+" "+second {
		t.Fatalf("forward merge %s has parents %s, want %s and %s", head, parents, first, second)
	}
	if runner, mainOnly := git("show", head+":"+runnerPath), git("show", head+":main-only-content.txt"); runner != wantRunner || mainOnly != "main" {
		t.Fatalf("forward merge %s has runner %q and main-only content %q, want %q and main", head, runner, mainOnly, wantRunner)
	}
	return head
}

type joinedGateCIReader func(context.Context, string, string) (cievents.Head, error)

func (read joinedGateCIReader) Read(ctx context.Context, repo, head string) (cievents.Head, error) {
	return read(ctx, repo, head)
}

type joinedContentGitTransport struct {
	dir           string
	env           []string
	contentsToken string
	previewPath   string
	previewCommit string
	afterTree     func(context.Context, string) error
	mu            sync.Mutex
	compared      map[[2]string]int
}

func (g *joinedContentGitTransport) comparisons(left, right string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.compared[[2]string{left, right}]
}

func (g *joinedContentGitTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	if !net.ParseIP(request.URL.Hostname()).IsLoopback() {
		return nil, fmt.Errorf("joined-content fixture requires a loopback GitHub endpoint")
	}
	path := githubtest.Path(request.URL.Path)
	endpoint, scoped := strings.CutPrefix(path, "/repos/"+mergewindowtest.Repo+"/")
	if request.Method != http.MethodGet || path == request.URL.Path || !scoped {
		return http.DefaultTransport.RoundTrip(request)
	}
	resource, id, _ := strings.Cut(endpoint, "/")
	if resource == "git" {
		kind, object, _ := strings.Cut(id, "/")
		resource, id = "git/"+kind, object
	}
	left, right, pair := strings.Cut(id, "...")
	switch resource {
	case "commits":
		if endpoint != g.previewPath {
			return http.DefaultTransport.RoundTrip(request)
		}
		if request.URL.RawQuery != "" || request.Header.Get("Accept") != "application/vnd.github.sha" || !commitid.Valid(g.previewCommit) {
			return nil, fmt.Errorf("joined-content fixture requires the exact test-merge ref with the SHA media type")
		}
	case "compare":
		if request.URL.RawQuery != "per_page=1&page=2" || !pair || !commitid.Valid(left) || !commitid.Valid(right) {
			return http.DefaultTransport.RoundTrip(request)
		}
	case "git/commits", "git/trees":
		if request.URL.RawQuery != "" || !commitid.Valid(id) {
			return http.DefaultTransport.RoundTrip(request)
		}
	default:
		return http.DefaultTransport.RoundTrip(request)
	}
	if g.contentsToken == "" || request.Header.Get("Authorization") != "Bearer "+g.contentsToken {
		return nil, fmt.Errorf("joined-content Git read requires the fixture contents token")
	}
	if resource == "commits" {
		answer := httptest.NewRecorder()
		answer.Header().Set("Content-Type", "application/vnd.github.sha")
		if _, err := fmt.Fprintln(answer, g.previewCommit); err != nil {
			return nil, err
		}
		return answer.Result(), nil
	}
	git := func(args ...string) (string, error) {
		cmd := exec.CommandContext(request.Context(), "git", args...)
		cmd.Dir, cmd.Env = g.dir, g.env
		out, err := cmd.Output()
		if err != nil {
			return "", fmt.Errorf("joined-content Git %s: %w", args[0], err)
		}
		return string(out), nil
	}
	var payload any
	switch resource {
	case "compare":
		rawBase, err := git("merge-base", left, right)
		if err != nil {
			return nil, err
		}
		counts, err := git("rev-list", "--left-right", "--count", left+"..."+right)
		if err != nil {
			return nil, err
		}
		sides := strings.Fields(counts)
		if len(sides) != 2 {
			return nil, fmt.Errorf("joined-content Git returned malformed compare counts")
		}
		status := "diverged"
		switch {
		case sides[0] == "0" && sides[1] == "0":
			status = "identical"
		case sides[0] == "0":
			status = "ahead"
		case sides[1] == "0":
			status = "behind"
		}
		g.mu.Lock()
		g.compared[[2]string{left, right}]++
		g.mu.Unlock()
		payload = map[string]any{"status": status, "merge_base_commit": map[string]string{"sha": strings.TrimSpace(rawBase)}}
	case "git/commits":
		raw, err := git("show", "-s", "--format=%H %T %P", id)
		if err != nil {
			return nil, err
		}
		ids := strings.Fields(raw)
		if len(ids) < 2 || ids[0] != id {
			return nil, fmt.Errorf("joined-content Git returned another commit or no tree")
		}
		parents := make([]map[string]string, 0, len(ids)-2)
		for _, sha := range ids[2:] {
			parents = append(parents, map[string]string{"sha": sha})
		}
		payload = map[string]any{"sha": ids[0], "tree": map[string]string{"sha": ids[1]}, "parents": parents}
	case "git/trees":
		raw, err := git("ls-tree", "-z", id)
		if err != nil {
			return nil, err
		}
		entries := make([]map[string]string, 0)
		for row := range strings.SplitSeq(raw, "\x00") {
			if row == "" {
				continue
			}
			metadata, name, ok := strings.Cut(row, "\t")
			fields := strings.Fields(metadata)
			if !ok || len(fields) != 3 {
				return nil, fmt.Errorf("joined-content Git returned a malformed tree entry")
			}
			entries = append(entries, map[string]string{"path": name, "mode": fields[0], "type": fields[1], "sha": fields[2]})
		}
		if g.afterTree != nil {
			if err := g.afterTree(request.Context(), id); err != nil {
				return nil, err
			}
		}
		payload = map[string]any{"sha": id, "truncated": false, "tree": entries}
	}
	answer := httptest.NewRecorder()
	answer.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(answer).Encode(payload); err != nil {
		return nil, err
	}
	return answer.Result(), nil
}
