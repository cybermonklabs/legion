//go:build testhooks

package workflow_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	apidelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/githubapptest"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type joinedCases int

const (
	joinedReviews joinedCases = iota
	changedJoins
	mergesOfMain
	planChangesAcrossMergesOfMain
	mergesRecordedLate
)

func TestTaskMergeGateKeepsJoinedComponentReviews(t *testing.T) {
	t.Parallel()
	testJoinedComponentContent(t, joinedReviews, false, false)
}

func TestTaskMergeGateRefusesAJoinThatChanged(t *testing.T) {
	t.Parallel()
	testJoinedComponentContent(t, changedJoins, false, false)
}

func TestTaskMergeGateKeepsAJoinAcrossMergesOfMain(t *testing.T) {
	t.Parallel()
	testJoinedComponentContent(t, mergesOfMain, false, false)
}

func TestTaskMergeGateEndsAJoinsKeptCarryAtAPlanChange(t *testing.T) {
	t.Parallel()
	testJoinedComponentContent(t, planChangesAcrossMergesOfMain, false, false)
}

func TestTaskMergeGateJudgesAMergeRecordedLateByTheApprovalThatHeldAtIt(t *testing.T) {
	t.Parallel()
	testJoinedComponentContent(t, mergesRecordedLate, false, false)
}

func TestNativeJoinedTaskProofWithoutMergeBot(t *testing.T) {
	t.Parallel()
	testJoinedComponentContent(t, joinedReviews, true, false)
}

func TestNativeJoinedDeliveryUsesVerificationAtProtectedWrite(t *testing.T) {
	t.Parallel()
	testJoinedComponentContent(t, joinedReviews, true, true)
}

func testJoinedComponentContent(t *testing.T, group joinedCases, settleWithoutBot, verificationTiming bool) {
	t.Helper()
	cases := []struct {
		name                        string
		joinRunner                  bool
		changeRunner                bool
		advanceBase                 bool
		pendingTester               bool
		relaunch                    string
		stalePlan                   bool
		promotedMerge               bool
		group                       joinedCases
		headChange                  string
		editVerification            string
		editBeforeWrite             bool
		legacyApproval              bool
		ciVerification              bool
		liveVerification            bool
		concurrentReview            string
		wantDelivered               bool
		wantFailing                 []string
		wantCarries                 int
		intermediate                bool
		reuse                       bool
		land                        string
		mainMovesBeforeMerge        bool
		mergeLacksWork              bool
		mergeKeepsHead              bool
		landHeld                    string
		approveAtMovedBase          bool
		reviewAddedBeforeMerge      string
		recordedLate                bool
		mergedAfterRetraction       bool
		mergeMovedBase              bool
		mergedInTheRetractionSecond bool
		attestingInputs             bool
		runnerByAttestsAlone        bool
		taskAddedUnderApproval      map[string]any
		outsideWindow               bool
	}{
		{name: "land_after_an_approval_at_the_first_base_alone_retracted_and_a_new_review", joinRunner: true, group: planChangesAcrossMergesOfMain, headChange: "plain", land: "after base moved and carry retracted", reviewAddedBeforeMerge: "review-late", mergeKeepsHead: true, landHeld: "a plan added a review of the join that never ran", wantCarries: 5},
		{name: "land_recorded_late_after_carry_retracted", joinRunner: true, group: mergesRecordedLate, headChange: "plain", land: "after carry retracted", recordedLate: true, reviewAddedBeforeMerge: "review-late", mergeKeepsHead: true, wantCarries: 5},
		{name: "land_recorded_late_after_approvals_at_two_bases_retracted", joinRunner: true, group: mergesRecordedLate, headChange: "plain", land: "after base moved and carry retracted", approveAtMovedBase: true, recordedLate: true, reviewAddedBeforeMerge: "review-late", mergeKeepsHead: true, wantCarries: 5},
		{name: "land_recorded_late_after_approvals_at_two_bases_retracted_merging_the_moved_base", joinRunner: true, group: mergesRecordedLate, headChange: "plain", land: "after base moved and carry retracted", approveAtMovedBase: true, recordedLate: true, reviewAddedBeforeMerge: "review-late", mergeKeepsHead: true, mergeMovedBase: true, wantCarries: 5},
		{name: "land_recorded_late_after_a_retraction_before_the_merge", joinRunner: true, group: mergesRecordedLate, headChange: "plain", land: "after carry retracted", mergedAfterRetraction: true, mergeKeepsHead: true, wantCarries: 5},
		{name: "land_recorded_late_after_a_retraction_in_the_merge_second_merging_another_tree", joinRunner: true, group: mergesRecordedLate, headChange: "plain", land: "after carry retracted", mergedInTheRetractionSecond: true, mainMovesBeforeMerge: true, mergeKeepsHead: true, landHeld: "a Verification result was retracted in the merge's recorded second, so the order is not known, and the merge holds another tree than the approved one", wantCarries: 5},
		{name: "land_recorded_late_after_carry_retracted_merging_another_tree", joinRunner: true, group: mergesRecordedLate, headChange: "plain", land: "after carry retracted", recordedLate: true, reviewAddedBeforeMerge: "review-late", mainMovesBeforeMerge: true, mergeKeepsHead: true, landHeld: "the merge holds another tree than the approved one", wantCarries: 5},
		{name: "land_recorded_late_after_a_retraction_in_the_merge_second", joinRunner: true, group: mergesRecordedLate, headChange: "plain", land: "after carry retracted", mergedInTheRetractionSecond: true, mergeKeepsHead: true, landHeld: "a Verification result was retracted in the merge's recorded second, so the order is not known", wantCarries: 5},
		{name: "land_after_reuse", joinRunner: true, group: mergesOfMain, headChange: "extra edit", reuse: true, land: "after reuse", wantCarries: 5},
		{name: "land_waiting", joinRunner: true, group: mergesOfMain, headChange: "plain", land: "waiting", mergeKeepsHead: true, wantCarries: 5},
		{name: "land_waiting_squashed", joinRunner: true, group: mergesOfMain, headChange: "plain", land: "waiting", landHeld: "a squash merge holds no commit of the joined inputs, so no read of the merge commit proves them", wantCarries: 5},
		{name: "land_waiting_and_a_new_review", joinRunner: true, group: planChangesAcrossMergesOfMain, headChange: "plain", land: "waiting", reviewAddedBeforeMerge: "review-while-waiting", mergeKeepsHead: true, landHeld: "a plan added a review of the join that never ran", wantCarries: 5},
		{name: "land_waiting_after_an_input_edit", joinRunner: true, group: mergesOfMain, headChange: "extra edit", land: "waiting", mergeKeepsHead: true, landHeld: "the merge of main edited the runner after its review, and the merge commit holds that edit", wantCarries: 5},
		{name: "land_after_carry", joinRunner: true, group: mergesOfMain, headChange: "extra edit", land: "after carry", wantCarries: 5},
		{name: "land_after_switch_on", joinRunner: true, group: mergesOfMain, headChange: "plain", reuse: true, land: "after switch on", mergeKeepsHead: true, wantCarries: 5},
		{name: "land_after_carry_retracted", joinRunner: true, group: mergesOfMain, headChange: "plain", land: "after carry retracted", mergeKeepsHead: true, wantCarries: 5},
		{name: "land_after_base_moved_and_carry_retracted", joinRunner: true, group: mergesOfMain, headChange: "plain", land: "after base moved and carry retracted", mergeKeepsHead: true, wantCarries: 5},
		{name: "land_waiting_after_main_moved", joinRunner: true, group: mergesOfMain, headChange: "plain", land: "waiting", mainMovesBeforeMerge: true, mergeKeepsHead: true, wantCarries: 5},
		{name: "land_waiting_after_main_moved_merging_none_of_the_work", joinRunner: true, group: mergesOfMain, headChange: "extra edit", land: "waiting", mainMovesBeforeMerge: true, mergeLacksWork: true, landHeld: "the merge holds none of the joined work", wantCarries: 5},
		{name: "land_waiting_with_every_stored_input_attesting", joinRunner: true, group: mergesOfMain, headChange: "plain", land: "waiting", mergeKeepsHead: true, attestingInputs: true, wantCarries: 5},
		{name: "land_after_switch_off_while_waiting", joinRunner: true, group: mergesOfMain, headChange: "plain", land: "after switch off", mergeKeepsHead: true, wantCarries: 5},
		{name: "land_after_approvals_at_two_bases_retracted_and_a_new_review", joinRunner: true, group: planChangesAcrossMergesOfMain, headChange: "plain", land: "after base moved and carry retracted", approveAtMovedBase: true, reviewAddedBeforeMerge: "review-after-the-retraction", mergeKeepsHead: true, landHeld: "a plan added a review of the join that never ran", wantCarries: 5},
		{name: "land_after_reuse_and_a_review_of_an_input_the_join_attests_alone", joinRunner: true, runnerByAttestsAlone: true, group: planChangesAcrossMergesOfMain, headChange: "plain", reuse: true, land: "after reuse", taskAddedUnderApproval: map[string]any{"id": "runner-review-late", "role": "reviewer", "attests": []string{"runner"}}, mergeKeepsHead: true, landHeld: "a plan added a review of the runner that never ran", wantCarries: 5},
		{name: "land_after_reuse_and_an_acceptance_that_needs_the_review_of_an_input_the_join_attests_alone", joinRunner: true, runnerByAttestsAlone: true, group: planChangesAcrossMergesOfMain, headChange: "plain", reuse: true, land: "after reuse", taskAddedUnderApproval: map[string]any{"id": "runner-accept", "role": "acceptance", "needs": []string{"runner-review"}}, mergeKeepsHead: true, landHeld: "a plan added an acceptance of the runner's review that never ran", wantCarries: 5},
		{name: "missing_runner", group: changedJoins, wantFailing: []string{"task_check:runner-review", "independent_pass:runner"}},
		{name: "changed_runner", joinRunner: true, changeRunner: true, wantFailing: []string{"task_check:runner-review", "independent_pass:runner"}},
		{name: "advanced_base", joinRunner: true, changeRunner: true, advanceBase: true, group: changedJoins, wantFailing: []string{"task_check:runner-review", "independent_pass:runner"}},
		{name: "complete_join", joinRunner: true, wantCarries: 5},
		{name: "complete_join_outside_the_merge_window", joinRunner: true, outsideWindow: true, wantCarries: 5},
		{name: "completed_join_promoted_to_merge", joinRunner: true, promotedMerge: true, wantCarries: 5},
		{name: "pending_runner_tester", joinRunner: true, pendingTester: true, wantCarries: 5},
		{name: "stale_plan_version", joinRunner: true, stalePlan: true, group: changedJoins},
		{name: "retargeted_base_ref", joinRunner: true, group: changedJoins},
		{name: "retracted_verification_result", joinRunner: true, group: changedJoins, wantCarries: 5},
		{name: "wrong_preview_parents", joinRunner: true, group: changedJoins},
		{name: "forward_merge_extra_edit", joinRunner: true, group: mergesOfMain, headChange: "extra edit", wantCarries: 5},
		{name: "forward_merge_counts_no_intermediate_verification_result", joinRunner: true, group: mergesOfMain, headChange: "extra edit", intermediate: true, wantCarries: 5},
		{name: "forward_merge_extra_edit_setting_off", joinRunner: true, group: mergesOfMain, headChange: "extra edit", reuse: true, wantCarries: 5},
		{name: "forward_merge_keeps_intermediate_verification_failure_setting_off", joinRunner: true, group: mergesOfMain, headChange: "extra edit", intermediate: true, reuse: true, wantCarries: 5},
		{name: "forward_merge_relaunches_its_merger", joinRunner: true, group: mergesOfMain, headChange: "ours", relaunch: "merger", wantCarries: 5},
		{name: "forward_merge_relaunches_its_merger_setting_off", joinRunner: true, group: mergesOfMain, headChange: "ours", relaunch: "merger", reuse: true, wantCarries: 5},
		{name: "forward_merge_relaunches_its_retro", joinRunner: true, group: mergesOfMain, headChange: "ours", relaunch: "retro", wantCarries: 5},
		{name: "forward_merge_relaunches_its_retro_setting_off", joinRunner: true, group: mergesOfMain, headChange: "ours", relaunch: "retro", reuse: true, wantCarries: 5},
		{name: "ordinary_commit_after_approval", joinRunner: true, group: changedJoins, headChange: "ordinary commit", wantCarries: 5},
		{name: "forward_merge_with_replaced_runner_input", joinRunner: true, group: changedJoins, wantCarries: 5},
		{name: "changed_before_write", joinRunner: true, editVerification: "check", editBeforeWrite: true, wantCarries: 5},
		{name: "changed_after_write", joinRunner: true, editVerification: "check", wantDelivered: true, wantCarries: 5},
		{name: "unchanged_check_before_write", joinRunner: true, editVerification: "prose", editBeforeWrite: true, wantDelivered: true, wantCarries: 5},
		{name: "legacy_changed_before_write", joinRunner: true, editVerification: "check", editBeforeWrite: true, legacyApproval: true, wantCarries: 5},
		{name: "legacy_changed_after_write", joinRunner: true, editVerification: "check", legacyApproval: true, wantDelivered: true, wantCarries: 5},
		{name: "legacy_ci_only_prose_before_write", joinRunner: true, editVerification: "prose", editBeforeWrite: true, legacyApproval: true, ciVerification: true, wantDelivered: true, wantCarries: 5},
		{name: "legacy_words_restored_before_joined_approval", joinRunner: true, editVerification: "restore", editBeforeWrite: true, legacyApproval: true, wantDelivered: true, wantCarries: 5},
		{name: "live_changed_before_write_restored_after", joinRunner: true, editVerification: "check", editBeforeWrite: true, liveVerification: true, wantCarries: 5},
		{name: "live_changed_after_write", joinRunner: true, editVerification: "check", liveVerification: true, wantDelivered: true, wantCarries: 5},
		{name: "review_transaction_started_before_write", joinRunner: true, editVerification: "check", concurrentReview: "append after", wantDelivered: true, wantCarries: 5},
		{name: "review_commit_overlaps_write", joinRunner: true, editVerification: "check", concurrentReview: "append before", wantCarries: 5},
	}
	contract := testserver.NewTourContract(t)
	lands := []string{"", "after reuse", "waiting", "after carry", "after switch on", "after switch off", "after carry retracted", "after base moved and carry retracted"}
	for _, tc := range cases {
		if !slices.Contains(lands, tc.land) {
			t.Fatalf("case %s names the land path %q, which is none of %q", tc.name, tc.land, lands[1:])
		}
		if verificationTiming != (tc.editVerification != "") {
			continue
		}
		if (tc.pendingTester || tc.promotedMerge || tc.outsideWindow) && !settleWithoutBot || tc.group != group {
			continue
		}
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := testserver.TaskSettlementFixture{TaskWorkflowRig: testserver.NewTaskWorkflowRig(t), Team: uuid.NewString()}
			f.KeepStatementPlans(t)
			h := mergewindowtest.NewHarness(t, f.Database, mergewindowtest.CountGitHub())
			const (
				repo          = mergewindowtest.Repo
				joinPull      = apitest.SettlementPull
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
			for _, pull := range []int{joinPull, apiPull, runnerPull} {
				f.ServeTaskPullIdentity(repo, pull)
			}
			testserver.SetDefaultRepository(t, f.Handler, core.LegionProjectOfForTest(f.Issue.Key), repo)
			work := h.Origin.Clone(t)
			git := func(args ...string) string { return h.Origin.Git(t, work, args...) }
			base := h.Origin.SHA("main")
			currentBase := base
			fork := git("rev-parse", base+"^1")
			apiHead := h.Origin.Commit(t, work, fork, "Implement API component", map[string]string{apiPath: "api\n"})
			completeJoin := tc.name == "complete_join" || tc.outsideWindow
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
				if err := f.Database.Pool.QueryRow(t.Context(), `select base_sha from merge_window_repositories where repo = $1 and default_branch = 'main'`, repo).Scan(&observed); err != nil || observed != head {
					t.Fatalf("protected main observation: got %s, err=%v, want %s", observed, err, head)
				}
				currentBase = head
			}
			openPull := func(number int, branch, head, observedBase string) {
				t.Helper()
				push(branch, head)
				h.Open(number, f.Issue.Key, head, branch, "main")
				apitest.VerifyFixturePullRepository(t, f.Database, repo, number)
				h.Exec(`update pull_request_heads
					set base_sha = $3, base_sha_head = head_sha, base_sha_ref = base_ref, base_sha_event_at = event_at
					where repo = $1 and number = $2`, repo, number, observedBase)
			}
			pushJoined := func(head string) {
				t.Helper()
				h.Exec(`insert into pull_request_former_heads (repo, number, head_sha, event_at)
					select h.repo, h.number, h.head_sha, now() from pull_request_heads h
					where h.repo = $1 and h.number = $2 and h.state = 'open' and h.head_sha <> $3
					on conflict (repo, number, head_sha) do update set event_at = excluded.event_at`, repo, joinPull, head)
				h.Push(joinPull, head)
			}
			runnerReviewBase := base
			if tc.advanceBase {
				runnerReviewBase = fork
			}
			openPull(apiPull, "joined-gate-api", apiHead, base)
			openPull(runnerPull, runnerBranch, runnerHead, runnerReviewBase)
			openPull(joinPull, sinkBranch, joinHead, base)
			t.Logf("%s %s#%d base=%s head=%s API=%s runner=%s", f.Issue.Key, repo, joinPull, base, joinHead, apiHead, runnerHead)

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
				apitest.WithFields(apitest.JoinedTask(), map[string]any{"needs": []string{"api", "runner"}}),
				apitest.ReviewOfJoin("final-review"),
				{"id": "accept", "role": "acceptance", "needs": []string{"final-review"}},
			}
			if tc.promotedMerge {
				tasks[4]["merges"] = false
			}
			if tc.runnerByAttestsAlone {
				tasks[4] = apitest.WithFields(apitest.JoinedTask(), map[string]any{"needs": []string{"api"}, "attests": []string{"runner"}})
			}
			const extraReview = "new-review"
			var planMarkdown, planID, planArtifact string
			currentWorkflow := func() workflowstore.TaskWorkflow {
				t.Helper()
				return f.HeldWorkflow(t, contract)
			}
			planWrite := f.RequireMounted(t, http.MethodPut, "/issues/{key}/plans/{id}")
			launchConfirm := f.RequireMounted(t, http.MethodPut, "/issues/{key}/runs/{run}/launches/{number}")
			selectPlan := func(version int, selectedTasks []map[string]any) model.PlanRecord {
				t.Helper()
				testserver.AwaitSettled(t, f.Database, planArtifact)
				response := apitest.WantStatus(t, "select the joined task plan",
					f.Call(t, http.MethodPut, "/plans/"+planID, f.Daemon, map[string]any{
						"source": "owner", "generation": 1, "artifact_id": planArtifact, "version": version, "tasks": selectedTasks,
					}), http.StatusOK)
				contract.Hold(t, planWrite, response)
				selected := apitest.DecodeBody[model.PlanRecord](t, response)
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
				planArtifact = testserver.CreateIssueDocument(t, f.Handler, f.Issue.Key, "plan.md", planMarkdown).ID
				firstPlan = selectPlan(1, tasks)
			} else {
				f.SetPlan(t, tasks...)
			}
			run := func(task string, worker testserver.TourCaller, head string, pull int, body string) report.Receipt {
				t.Helper()
				attempt := testserver.TakeGeneratedRolesTask(t, f, apitest.TaskSlotIn(t, currentWorkflow(), task))
				binding := uuid.NewString()
				path := "/runs/" + attempt + "/launches/1" + apitest.DurableReportBind
				input := report.Binding{
					TeamRun: f.Team, Session: worker.Token, AgentKey: worker.Token, BindingID: binding,
					Repository: repo, PullRequest: pull, Revision: head, ReadinessRevision: f.LaunchRevision(t, attempt),
				}
				confirm := func() report.Confirmation {
					t.Helper()
					response := apitest.WantStatus(t, "confirm "+task+" at its exact head",
						f.Call(t, http.MethodPut, path, f.Daemon, input), http.StatusOK)
					contract.Hold(t, launchConfirm, response)
					return apitest.DecodeBody[report.Confirmation](t, response)
				}
				got := confirm()
				if got.ReportWriteRoute != report.DurableWriteRoute {
					t.Fatalf("%s's confirmation has report route %q, want %q", task, got.ReportWriteRoute, report.DurableWriteRoute)
				}
				if tc.advanceBase && task == runnerCheckTask {
					if got.ReviewBase != runnerReviewBase {
						t.Fatalf("runner review froze %s, want its observed pull base %s", got.ReviewBase, runnerReviewBase)
					}
					h.Exec(`update pull_request_heads set base_sha = $3 where repo = $1 and number = $2`, repo, pull, base)
					if replay := confirm(); replay.Placement == nil || got.Placement == nil ||
						*replay.Placement != *got.Placement || replay.ReviewBase != runnerReviewBase {
						t.Fatalf("runner review replay returned %+v, want the same placement and %s", replay, runnerReviewBase)
					}
				}
				return f.ReportFor(t, attempt, binding, worker, report.Facts{Summary: "Finished " + task, Verdict: "pass", Commit: head, Body: body})
			}
			apiWork := run("api", f.Worker(t, "session-joined-api"), apiHead, apiPull, "{}")
			runnerWork := run("runner", f.Worker(t, "session-joined-runner"), runnerHead, runnerPull, "{}")
			apiReview := run("api-review", f.Worker(t, "session-joined-api-review"), apiHead, apiPull, "{}")
			var runnerCheck report.Receipt
			if !tc.pendingTester {
				runnerCheck = run(runnerCheckTask, f.Worker(t, runnerCheckSession), runnerHead, runnerPull, "{}")
			}
			join := run("join", f.Worker(t, "session-joined-joiner"), joinHead, joinPull, "")
			source := apitest.TaskAttemptIn(t, currentWorkflow(), join.Run)
			assertMergers := func(stage string, want int) {
				t.Helper()
				var count int
				for _, slot := range currentWorkflow().Tasks {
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

			transport := &apitest.JoinedContentGitTransport{
				Dir: work, Env: h.Origin.Environment(), Compared: make(map[[2]string]int),
				PreviewPath: fmt.Sprintf("commits/refs/pull/%d/merge", joinPull),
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
				transport.PreviewCommit = preview
				return preview
			}
			deps := (*api.ServerDepsForTest(f.Served))
			deps.GitHub = h.GitHubClient(githubapp.WithHTTPClient(&http.Client{Transport: transport}),
				githubapptest.WithRequestDeadline(githubtest.RequestDeadlineAtTheGiveUp(t)))
			deps.ConflictWorker = h.Evaluator.Worker
			deps.ForwardMergeManualResults = !tc.reuse
			api.ServerDepsForTest(f.Served).ForwardMergeManualResults = !tc.reuse
			ownerName, repositoryName, _ := strings.Cut(repo, "/")
			token, _, err := deps.GitHub.RepositoryContentsToken(t.Context(), ownerName, repositoryName)
			if err != nil {
				t.Fatal(err)
			}
			transport.ContentsToken = token
			for _, control := range []struct {
				left, right string
				contains    bool
			}{{apiHead, joinHead, false}, {joinHead, apiHead, true}} {
				held, err := deps.GitHub.CommitOnBranch(t.Context(), token, ownerName, repositoryName, control.left, control.right)
				calls := transport.Comparisons(control.left, control.right)
				if err != nil || held != control.contains || calls != 1 {
					t.Fatalf("compare control %s...%s: contains=%t calls=%d err=%v, want %t and one local read",
						control.left, control.right, held, calls, err, control.contains)
				}
			}

			gate := apidelivery.NewGateReader(deps, deps.ConflictWorker)
			settler := apidelivery.NewCheckStatesSettlerForTest(deps, nil, testserver.CheckStatesTestSchedule, core.CheckStatesHooksForTest{})
			settle := func(stage string) bool {
				t.Helper()
				more, err := apidelivery.CheckStatesSettlerSettleRoundForTest(settler, t.Context(), f.Issue.Key)
				if err != nil {
					t.Fatalf("%s: settle the joined pull without a merge bot: %v", stage, err)
				}
				return more
			}
			dueMarks := func() []int64 {
				t.Helper()
				marks, _, err := apidelivery.DueMarksOfForTest(t.Context(), f.Database.Pool, f.Issue.Key)
				if err != nil {
					t.Fatal(err)
				}
				return marks
			}
			clearMarks := func(stage string) {
				t.Helper()
				h.Exec(`delete from check_states_owed where issue_key = $1`, f.Issue.Key)
				if marks := dueMarks(); len(marks) != 0 {
					t.Fatalf("%s: fixture still owes check settlement for marks %v", stage, marks)
				}
			}
			requireRunnerCI := func(state, ciCase string) {
				t.Helper()
				row, held := apitest.PublishedRow(t, f.Database, f.Issue.Key, repo, runnerHead, runnerCICheck)
				if !held || row.State != state || row.CiCase != ciCase {
					t.Fatalf("runner check at %s: %+v (published=%t), want %s/%s", runnerHead, row, held, state, ciCase)
				}
			}
			var ci *apitest.CiRecordRig
			if tc.pendingTester || tc.name == "forward_merge_with_replaced_runner_input" {
				doc := apitest.UploadDocument(t, f.Handler, "/api/v1/issues/"+f.Issue.Key, "verification.md",
					apitest.CheckStatesBlock(runnerCICheck, apitest.CiCheckOrdinary+` ci_check="`+runnerCIJob+`" branches="`+runnerBranch+`"`,
						"CI tests the runner component at its pull request head."))
				testserver.AwaitSettled(t, f.Database, doc.Artifact.ID)
				ci = apitest.NewCIRecordRig(t)
				ci.Attach(f.Database.Pool)
			}
			if tc.pendingTester {
				ci.Webhook(repo, runnerHead, runnerCIJob, runnerCIRun, "in_progress", "", "")
				settle("publish the pending runner check")
				requireRunnerCI("no", checkkit.CiCaseNotCompletedForTest)
				runnerCheck = run(runnerCheckTask, f.Worker(t, runnerCheckSession), runnerHead, runnerPull, "{}")
				f.RequireStoredDecision(t, runnerCheck.ID, "pass")
			} else if ci != nil {
				ci.Webhook(repo, runnerHead, runnerCIJob, runnerCIRun, "completed", "success", apitest.CiRunCompletedAt)
				settle("publish the original runner's successful CI")
				requireRunnerCI("yes", "success")
			}
			if !settleWithoutBot {
				before, err := gate.ResultsAt(t.Context(), f.Issue.Key, joinHead, repo, base, joinPull)
				if err != nil || !before.Read || !before.AcceptanceRequired || before.AcceptancePassed || !slices.Contains(before.Failing, "task_check:final-review") {
					t.Fatalf("before final review and owner acceptance: %+v, err=%v", before, err)
				}
			}
			finalReviewer := f.Worker(t, "session-joined-final-review")
			finalReview := run("final-review", finalReviewer, joinHead, joinPull, "{}")
			owner := f.Worker(t, "session-joined-architect")
			apitest.WantStatus(t, "the daemon names the architect", f.Call(t, http.MethodPut, "/role-holder-session-set", f.Daemon,
				map[string]any{"holders": []legionkit.IssueRoleHolderSetEntryForTest{{Role: "architect", Session: owner.Token}}}), http.StatusOK)
			assertMergers("after final review but before owner acceptance", 0)
			if settleWithoutBot {
				clearMarks("before owner acceptance")
			}
			accept := run("accept", owner, joinHead, joinPull, "")
			if tc.promotedMerge {
				before := apitest.TaskAttemptIn(t, currentWorkflow(), join.Run)
				if before.Definition.Merges == nil || *before.Definition.Merges || before.Report == nil || before.Report.ID != join.ID ||
					!before.PassStands {
					t.Fatalf("first plan did not keep the original nonmerging completed join: %+v", before)
				}
				apitest.EditToVersion(t, f.Handler, planArtifact, 2, map[string]any{"op": "replace", "find": "Complete join.", "with": "Deliver the completed join."})
				tasks[4] = apitest.WithFields(tasks[4], map[string]any{"merges": true})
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
				if err != nil || !preserved || transport.Comparisons(currentBase, runnerHead) != 1 {
					t.Fatalf("advanced-base control: using current main for the runner gave preserved=%t err=%v, want one compare and a pass", preserved, err)
				}
				t.Logf("main advanced from %s to %s; its runner merge-base is now %s", base, currentBase, runnerParent)
			}

			assertStanding := func(stage, currentHead string, standing workflowstore.TaskWorkflow) {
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
					a := apitest.TaskAttemptIn(t, standing, check.receipt.Run)
					input := apitest.TaskAttemptIn(t, standing, check.input.Run)
					launch := a.LatestLaunch()
					var independent []string
					if check.attests {
						independent = []string{input.TaskKey}
					}
					if !a.PassStands || a.Decision != report.TaskPass || a.Report == nil || a.Report.ID != check.receipt.ID || a.Report.Commit != check.head ||
						launch == nil || launch.Session != check.session || launch.Placement == nil || launch.Placement.Revision != check.head ||
						launch.Placement.Repository != repo || launch.Placement.PullRequest != check.pull ||
						!slices.Equal(a.Inputs, []workflowstore.AttemptInput{{Attempt: input.ID, Attests: check.attests}}) ||
						!slices.Equal(a.Independent, independent) {
						t.Fatalf("%s: %s receipt %s must pass on %s#%d at %s for input %s: %+v",
							stage, a.Task, check.receipt.ID, repo, check.pull, check.head, input.Task, a)
					}
				}
				for _, work := range []struct {
					receipt report.Receipt
					head    string
					pull    int
				}{{apiWork, apiHead, apiPull}, {runnerWork, runnerHead, runnerPull}, {join, joinHead, joinPull}} {
					producer := apitest.TaskAttemptIn(t, standing, work.receipt.Run)
					target := workflowstore.ResultPullRequest(&producer)
					if !producer.PassStands || producer.Report == nil || producer.Report.ID != work.receipt.ID ||
						producer.Report.Commit != work.head || target == nil || target.Repository != repo || target.Number != work.pull {
						t.Fatalf("%s: work receipt %s did not stand for %s#%d at %s: %+v",
							stage, work.receipt.ID, repo, work.pull, work.head, producer)
					}
				}
			}
			standing := currentWorkflow()
			assertStanding("before joined verification", joinHead, standing)
			sink := apitest.TaskAttemptIn(t, standing, join.Run)
			wantInputs := []string{apiWork.Run, runnerWork.Run}
			slices.Sort(wantInputs)
			var gotInputs []string
			for _, input := range sink.Inputs {
				if input.Attests != (tc.runnerByAttestsAlone && input.Attempt == runnerWork.Run) {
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
				if err := f.Database.Pool.QueryRow(t.Context(), `
					select count(*), coalesce(array_agg(receipt_id::text order by receipt_id) filter (
						where repository = $2 and pull_request = $3 and base_ref = 'main' and base_sha = $4 and head_sha = $5
						  and (not joined_withdrawn or carry_kept)
					), '{}'::text[])
					from workflow_task_carried_heads where issue_key = $1`, f.Issue.Key, repo, joinPull, currentBase, head).Scan(&total, &got); err != nil {
					t.Fatalf("%s: read report carries for %s: %v", stage, f.Issue.Key, err)
				}
				if total != wantTotal || !slices.Equal(got, want) {
					t.Fatalf("%s: got %d carries with active receipts %v at %s#%d base=%s head=%s, want %d total and active receipts %v there",
						stage, total, got, repo, joinPull, currentBase, head, wantTotal, want)
				}
			}
			joinedApprovals := func(head string) int64 {
				t.Helper()
				return apitest.CountRows(t, f.Database, `select count(*) from workflow_task_carried_heads
					where issue_key = $1 and head_sha = $2 and joined_scopes is not null`, f.Issue.Key, head)
			}
			liveApprovals := func(head string) int64 {
				t.Helper()
				return apitest.CountRows(t, f.Database, `select count(*) from workflow_task_carried_heads
					where issue_key = $1 and head_sha = $2 and joined_scopes is not null and not joined_withdrawn`, f.Issue.Key, head)
			}
			readSink := func(stage string, wantFailing []string) {
				t.Helper()
				result, err := gate.ResultsAt(t.Context(), f.Issue.Key, joinHead, repo, currentBase, joinPull)
				if err != nil || !result.Read || !result.AcceptanceRequired || !result.AcceptancePassed || !slices.Equal(result.Failing, wantFailing) {
					t.Fatalf("%s: got %+v, err=%v, want standing acceptance and failing=%v", stage, result, err, wantFailing)
				}
				t.Logf("%s: acceptance=%t failing=%v", stage, result.AcceptancePassed, result.Failing)
			}
			assertUnbound := func(number int, head string) {
				t.Helper()
				result, err := gate.ResultsAt(t.Context(), f.Issue.Key, head, repo, currentBase, number)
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
			const (
				forwardManual     = "sink-verification"
				originalWords     = "Verify the joined components at the pull request head."
				revisedWords      = "Verify the joined components and record the runner receipt."
				originalNote      = "This document records Verification for the joined components."
				verificationCIJob = "joined-sink-unit"
				verificationCIRun = 902
			)
			var originalManual, originalResult, verificationArtifact string
			var verificationDocument model.Artifact
			ctx, pool := t.Context(), f.Database.Pool
			assertVerification := func(version, checkVersion int, wantPass bool) {
				t.Helper()
				selected, required, err := checkkit.ReadVerificationApprovalForTest(ctx, pool, verificationArtifact)
				if err != nil || required == tc.liveVerification || selected != version {
					t.Fatalf("selected Verification approval version %d required=%t err=%v, want version %d required=%t",
						selected, required, err, version, !tc.liveVerification)
				}
				results := apitest.DecodeBody[checkkit.IssueCheckResultsForTest](t, apitest.WantStatus(t, "read the check results",
					apitest.DispatchRequest(t, f.Handler, http.MethodGet, "/api/v1/issues/"+f.Issue.Key+"/results", nil, "alice"), http.StatusOK))
				check := apitest.CheckOf(t, apitest.IssueResults{Checks: results.Checks}, forwardManual)
				wantAnswer, resultVersion := model.PassStandsNo, 1
				if wantPass {
					wantAnswer = model.PassStandsYes
				}
				if tc.ciVerification {
					resultVersion = checkVersion
					if check.CI == nil || check.CI.State != model.CIStatePass || check.CI.Commit != joinHead || check.CI.Result != originalResult {
						t.Fatalf("Verification must be proved by the original CI job at %s: %+v", joinHead, check.CI)
					}
				}
				if check.Version != checkVersion || check.PassStands.Answer != wantAnswer ||
					len(check.Results) != 1 || check.Results[0].ID != originalResult || check.Results[0].CheckVersion != resultVersion ||
					check.Results[0].CommitSHA != joinHead || check.Results[0].Verdict != "pass" || check.Results[0].Retracted != nil {
					t.Fatalf("selected document v%d, want check v%d with answer %s and original result %s at %s, got %+v",
						version, checkVersion, wantAnswer, originalResult, joinHead, check)
				}
				if len(check.PassStands.Subjects) != 1 || check.PassStands.Subjects[0].Basis.Commit != joinHead {
					t.Fatalf("want only the joined pull's exact head %s as the Verification basis: %+v", joinHead, check.PassStands)
				}
				subject := check.PassStands.Subjects[0]
				if wantPass && !slices.Equal(subject.Results, []string{originalResult}) ||
					!wantPass && (subject.Reason != model.PassSubjectReasonNoResult || len(subject.Results) != 0) {
					t.Fatalf("Verification at the same head has the wrong effective result: %+v", subject)
				}
				t.Logf("Verification selected approval version %d (required=%t), check version %d, result %s, standing=%s",
					selected, required, check.Version, originalResult, subject.Answer)
			}
			editVerification := func(version int, find, replace string) {
				t.Helper()
				apitest.EditToVersion(t, f.Handler, verificationArtifact, version, map[string]any{"op": "replace", "find": find, "with": replace})
				testserver.AwaitSettled(t, f.Database, verificationArtifact)
			}
			approveVerification := func(version int) time.Time {
				t.Helper()
				review := apitest.ReviewDocument(t, f.Handler, verificationArtifact, "alice", "approved", "")
				if review.Version != version || review.Actor.ID != "alice" || review.CarriesVersion != nil {
					t.Fatalf("want Alice's own approval of Verification v%d, got %+v", version, review)
				}
				var at time.Time
				if err := pool.QueryRow(ctx, `
					select e.created_at from artifact_reviews r
					join events e on e.issue_key = $1 and e.seq = r.event_seq
					where r.id = $2 and e.type = 'artifact.approved'`, f.Issue.Key, review.ID).Scan(&at); err != nil {
					t.Fatalf("read the event of the Verification v%d approval: %v", version, err)
				}
				return at
			}
			var beforeJoinChange, beforeJoinRestore time.Time
			if tc.headChange == "extra edit" || tc.headChange == "plain" || verificationTiming {
				attrs := apitest.CiCheckOrdinary + ` branches="` + sinkBranch + `"`
				if tc.ciVerification {
					attrs += ` ci_check="` + verificationCIJob + `"`
				}
				content := apitest.CheckStatesBlock(forwardManual, attrs, originalWords)
				if verificationTiming {
					project := core.LegionProjectOfForTest(f.Issue.Key)
					steps := []string{model.GatedStepSpec}
					if tc.liveVerification {
						steps = []string{}
					}
					apitest.WantStatus(t, "set the project's Verification approval authority", apitest.DispatchRequest(t, f.Handler, http.MethodPut,
						"/api/v1/projects/"+project+"/gated-steps", map[string]any{"steps": steps}, "alice"), http.StatusOK)
					content += "\n" + originalNote + "\n"
				}
				doc := apitest.UploadDocument(t, f.Handler, "/api/v1/issues/"+f.Issue.Key, "verification.md", content)
				verificationArtifact = doc.Artifact.ID
				verificationDocument = doc.Artifact
				testserver.AwaitSettled(t, f.Database, doc.Artifact.ID)
				if !tc.liveVerification {
					apitest.ApproveVersion(t, f.Handler, verificationArtifact, "alice", doc.Version.Number)
				}
				if tc.ciVerification {
					proofCI := apitest.NewCIRecordRig(t)
					proofCI.Attach(pool)
					proofCI.Webhook(repo, joinHead, verificationCIJob, verificationCIRun, "completed", "success", apitest.CiRunCompletedAt)
					originalResult = fmt.Sprintf("ci-run:%d", verificationCIRun)
					if n := apitest.CountRows(t, f.Database, `select count(*) from check_results where check_artifact_id = $1`,
						verificationArtifact); n != 0 {
						t.Fatalf("want verification from CI alone, found %d stored manual results", n)
					}
				} else {
					readSink("before recording the required Verification pass", []string{forwardManual})
					originalManual = recordJoinedVerification(t, f, forwardManual, joinHead, "pass", "The joined components passed verification.")
					originalResult = originalManual
				}
				if tc.editVerification == "restore" {
					assertVerification(1, 1, true)
					editVerification(2, originalWords, revisedWords)
					beforeJoinChange = approveVerification(2)
					assertVerification(2, 2, false)
					editVerification(3, revisedWords, originalWords)
					beforeJoinRestore = approveVerification(3)
					assertVerification(3, 3, true)
				}
			}

			assertCarries("before joined verification", joinHead, 0, nil)
			assertMergers("before joined verification", 0)
			switch tc.name {
			case "retargeted_base_ref":
				const newBaseRef = "joined-gate-renamed-main"
				push(newBaseRef, base)
				runnerTree := git("rev-parse", runnerHead+"^{tree}")
				retargeted := false
				transport.AfterTree = func(_ context.Context, tree string) error {
					if tree != runnerTree || retargeted {
						return nil
					}
					retargeted = true
					if changed := h.Exec(`update merge_window_repositories set default_branch = $2
						where repo = $1 and default_branch = 'main' and base_sha = $3`, repo, newBaseRef, base); changed.RowsAffected() != 1 {
						t.Fatalf("rename the protected ref at %s: changed %d repository rows, want one", base, changed.RowsAffected())
					}
					h.Retarget(joinPull, newBaseRef)
					apitest.VerifyFixturePullRepository(t, f.Database, repo, joinPull)
					after := currentWorkflow()
					if after.Revision != standing.Revision {
						t.Fatalf("retargeting changed issue revision from %d to %d", standing.Revision, after.Revision)
					}
					if pull := after.Pull(repo, joinPull); pull == nil || pull.Base != newBaseRef ||
						pull.Head != joinHead || pull.State != "open" || pull.HeadRepository != repo {
						t.Fatalf("retargeted sink should still be open at %s in %s and now target %s, got %+v", joinHead, repo, newBaseRef, pull)
					}
					return nil
				}
				result, err := gate.ResultsAt(t.Context(), f.Issue.Key, joinHead, repo, base, joinPull)
				if !retargeted || !errors.Is(err, core.ErrReportStaleForTest) || result.Read || result.AcceptancePassed {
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
				doc := apitest.UploadDocument(t, f.Handler, "/api/v1/issues/"+f.Issue.Key, "verification.md",
					apitest.CheckStatesBlock(manual, apitest.CiCheckOrdinary+branch, "Verify the joined components at the pull request head.")+
						"\n"+apitest.CheckStatesBlock(ciCheck, apitest.CiCheckOrdinary+branch+` ci_check="`+ciJob+`"`, "CI tests the joined pull request."))
				testserver.AwaitSettled(t, f.Database, doc.Artifact.ID)
				apitest.ApproveVersion(t, f.Handler, doc.Artifact.ID, "alice", doc.Version.Number)
				ci := apitest.NewCIRecordRig(t)
				ci.Attach(f.Database.Pool)
				ci.Webhook(repo, joinHead, ciJob, runnerCIRun, "completed", "success", apitest.CiRunCompletedAt)
				recordPass := func(observed string) string {
					t.Helper()
					return recordJoinedVerification(t, f, manual, joinHead, "pass", observed)
				}
				retract := func(id string) {
					t.Helper()
					apitest.WantStatus(t, "retract the Verification pass",
						apitest.RetractAsPerson(t, f.Handler, id, "The result did not establish the required behavior."), http.StatusCreated)
				}
				first := recordPass("The first run passed.")
				beforeRetraction := currentWorkflow().Revision
				raceDeps := deps
				evidence := core.DepsCiEvidenceForTest(deps)
				retracted := false
				raceDeps.CIEvidence = joinedGateCIReader(func(ctx context.Context, repository, head string) (cievents.Head, error) {
					record, err := evidence.Read(ctx, repository, head)
					if err == nil && repository == repo && head == joinHead && !retracted {
						retracted = true
						retract(first)
						if got := currentWorkflow().Revision; got <= beforeRetraction {
							t.Fatalf("retracting the result left the issue revision at %d, started at %d", got, beforeRetraction)
						}
					}
					return record, err
				})
				racingGate := apidelivery.NewGateReader(raceDeps, h.Evaluator.Worker)
				result, err := racingGate.ResultsAt(t.Context(), f.Issue.Key, joinHead, repo, base, joinPull)
				if !retracted || !errors.Is(err, core.ErrReportStaleForTest) || result.Read || result.AcceptancePassed {
					t.Errorf("gate interrupted by Verification retraction: retracted=%t result=%+v err=%v, want a stale refusal", retracted, result, err)
				}
				assertCarries("after the interrupted gate", joinHead, 0, nil)
				assertMergers("after the interrupted gate", 0)
				readSink("fresh gate after the first retraction", []string{manual})
				assertCarries("after reading the retracted result", joinHead, 0, nil)

				second := recordPass("An independent rerun passed.")
				readSink("with the replacement Verification pass", nil)
				assertCarries("with the replacement Verification pass", joinHead, tc.wantCarries, wantReceipts)
				settle("publish the replacement Verification pass")
				assertMergers("with the replacement Verification pass", 1)
				clearMarks("before retracting the replacement pass")
				retract(second)
				if marks := dueMarks(); len(marks) == 0 {
					t.Fatal("the retraction did not wake the check settler")
				}
				settle("withdraw joined approval after the Verification retraction")
				assertCarries("after the settler withdrew the prior approval", joinHead, tc.wantCarries, nil)
				assertMergers("after the settler withdrew the prior approval", 0)
				assertStanding("after the Verification retraction", joinHead, currentWorkflow())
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
				transport.PreviewCommit = wrongPreview
				result, err := gate.ResultsAt(t.Context(), f.Issue.Key, joinHead, repo, currentBase, joinPull)
				if err == nil || !strings.Contains(err.Error(), "does not match protected base") || result.Read || result.AcceptancePassed {
					t.Errorf("gate with reversed test-merge parents: %+v, err=%v, want the protected-base refusal", result, err)
				}
				assertCarries("after reading the test-merge with reversed parents", joinHead, 0, nil)
				assertMergers("after reading the test-merge with reversed parents", 0)
				return
			}
			if tc.stalePlan {
				ctx := testwait.Context(t)
				runnerTree := git("rev-parse", runnerHead+"^{tree}")
				paused, resume := make(chan struct{}), make(chan struct{})
				var pauseOnce sync.Once
				transport.AfterTree = func(ctx context.Context, tree string) error {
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
					result, err := gate.ResultsAt(ctx, f.Issue.Key, joinHead, repo, base, joinPull)
					answer <- gateAnswer{result, err}
				}()
				select {
				case <-paused:
				case got := <-answer:
					t.Fatalf("gate answered before reading the runner tree after the API comparison: %+v, err=%v", got.result, got.err)
				case <-ctx.Done():
					t.Fatalf("gate never reached the runner tree after the API comparison: %v", ctx.Err())
				}
				draft := apitest.UploadDocument(t, f.Handler, "/api/v1/issues/"+f.Issue.Key, "plan.md",
					planMarkdown+":::plan_task{#"+extraReview+"}\nReview the joined pull request again.\n:::\n")
				if draft.Artifact.ID != planArtifact || draft.Version.Number != 2 {
					t.Fatalf("revision did not write version 2 of plan document %s: %+v", planArtifact, draft)
				}
				secondPlan := selectPlan(2, append(slices.Clone(tasks), apitest.ReviewOfJoin(extraReview)))
				for i, original := range firstPlan.Tasks {
					if revised := secondPlan.Tasks[i]; revised.ID != original.ID || revised.BlockID != original.BlockID || revised.BlockID == "" {
						t.Fatalf("plan version 2 changed the identity of task %s: before %+v, after %+v", original.ID, original, revised)
					}
				}
				if selected := secondPlan.Tasks[len(tasks)]; selected.ID != extraReview || selected.Role != "reviewer" ||
					!slices.Equal(selected.Attests, []string{"join"}) {
					t.Fatalf("plan version 2 must require %s to review the join: %+v", extraReview, selected)
				}
				revised := currentWorkflow()
				assertStanding("after selecting version 2", joinHead, revised)
				if reviewer := apitest.TaskSlotIn(t, revised, extraReview); reviewer.Attempt != "" ||
					slices.ContainsFunc(revised.Attempts, func(a workflowstore.TaskAttempt) bool { return a.TaskKey == reviewer.Key }) {
					t.Fatalf("the reviewer added in plan version 2 must have no attempt or result: %+v", reviewer)
				}
				assertCarries("while the version 1 gate is paused", joinHead, 0, nil)
				close(resume)
				select {
				case got := <-answer:
					if !errors.Is(got.err, core.ErrReportStaleForTest) || got.result.Read || got.result.AcceptancePassed {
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
			learnBranch := func(stage string, wantOwed int) {
				t.Helper()
				if err := delivery.RecordRepositoryBranchForTest(ctx, pool, nil, repo, "main", time.Now()); err != nil {
					t.Fatalf("%s: %v", stage, err)
				}
				if marks := dueMarks(); len(marks) != wantOwed {
					t.Errorf("%s: the issue owes check settlement for marks %v, want %d", stage, marks, wantOwed)
				}
			}
			if tc.outsideWindow {
				h.Exec(`delete from merge_window_repositories where repo = $1`, repo)
				h.Exec(`delete from repository_default_branches where repo = $1`, repo)
				clearMarks("before Dispatch learns the default branch outside the merge window")
				learnBranch("learn the default branch of a repository outside the merge window", 1)
			}
			apiComparisons := transport.Comparisons(joinHead, apiHead)
			runnerComparisons := transport.Comparisons(joinHead, runnerHead)
			apiBaseComparisons := transport.Comparisons(base, apiHead)
			runnerBaseComparisons := transport.Comparisons(base, runnerHead)
			runnerReviewBaseComparisons := transport.Comparisons(runnerReviewBase, runnerHead)
			currentRunnerBaseComparisons := transport.Comparisons(currentBase, runnerHead)
			switch {
			case tc.pendingTester:
				clearMarks("before the runner CI completion")
				ci.Webhook(repo, runnerHead, runnerCIJob, runnerCIRun, "completed", "success", apitest.CiRunCompletedAt)
				if before := dueMarks(); len(before) != 1 {
					t.Fatalf("runner CI completion left marks %v, want one due mark", before)
				}
				f.RequireStoredDecision(t, runnerCheck.ID, "pass")
				for round := 1; settle("publish the successful runner check and verify the joined sink"); round++ {
					if round == 3 {
						t.Fatalf("the settler still owed the issue after %d rounds of the runner CI completion", round)
					}
				}
				requireRunnerCI("yes", "success")
				f.RequireStoredDecision(t, runnerCheck.ID, "pass")
				assertStanding("after the runner CI completed", joinHead, currentWorkflow())
				if marks := dueMarks(); len(marks) != 0 {
					t.Fatalf("joined verification left unexpected due marks %v", marks)
				}
			case settleWithoutBot:
				settle("verify joined component receipts")
			default:
				readSink("direct gate", tc.wantFailing)
			}
			apiSinkReads := transport.Comparisons(joinHead, apiHead) - apiComparisons
			runnerSinkReads := transport.Comparisons(joinHead, runnerHead) - runnerComparisons
			apiBaseReads := transport.Comparisons(base, apiHead) - apiBaseComparisons
			runnerBaseReads := transport.Comparisons(base, runnerHead) - runnerBaseComparisons
			if apiSinkReads == 0 || runnerSinkReads == 0 || apiBaseReads == 0 || (runnerBaseReads > 0) != tc.joinRunner {
				t.Fatalf("exact comparisons made by verification: sink/API=%d sink/runner=%d base/API=%d base/runner=%d (runner ancestor=%t)",
					apiSinkReads, runnerSinkReads, apiBaseReads, runnerBaseReads, tc.joinRunner)
			}
			if tc.advanceBase {
				if transport.Comparisons(runnerReviewBase, runnerHead) == runnerReviewBaseComparisons {
					t.Fatalf("the gate never compared the runner head %s against its frozen review base %s", runnerHead, runnerReviewBase)
				}
				if transport.Comparisons(currentBase, runnerHead) != currentRunnerBaseComparisons {
					t.Fatal("the gate used the advanced main commit as the basis for the earlier runner report")
				}
			}
			if !settleWithoutBot && verificationArtifact != "" {
				assertMergers("before the check settler publishes the Verification pass", 0)
				settle("publish the Verification pass of the joined sink")
			}
			assertCarries("after joined verification", joinHead, tc.wantCarries, wantReceipts)
			assertMergers("after joined verification", wantMergers)
			t.Logf("joined verification left %d exact carries and %d ready mergers", tc.wantCarries, wantMergers)
			if settleWithoutBot {
				readSink("read after native settlement", tc.wantFailing)
			}
			if tc.outsideWindow {
				settleOutside := func(stage string) {
					t.Helper()
					if err := apidelivery.GateReaderSettleJoinedTaskMergesForTest(gate, ctx, f.Issue.Key); err != nil {
						t.Fatalf("%s: settle the joined pull outside the merge window: %v", stage, err)
					}
				}
				recordedTip := func(stage, want string) {
					t.Helper()
					var tip string
					if err := pool.QueryRow(ctx, `select coalesce(sha, '') from workflow_task_readiness_base_tips
						where repo = $1 and base_ref = 'main'`, repo).Scan(&tip); err != nil || tip != want {
						t.Fatalf("%s: the recorded head of main is %q, err=%v, want GitHub's %s", stage, tip, err, want)
					}
				}
				moveMain := func(head string) {
					t.Helper()
					push("main", head)
					h.MoveMain(head)
					currentBase = head
				}
				recordedTip("after the settle outside the merge window", base)
				clearMarks("after the settle outside the merge window")
				learnBranch("read the same default branch again", 0)
				moveMain(h.Origin.Commit(t, work, currentBase, "Advance main outside the merge window", map[string]string{"main-only-content.txt": "main\n"}))
				setPreview(joinHead)
				assertCarries("after main moved on GitHub alone", joinHead, tc.wantCarries, nil)
				assertMergers("after main moved on GitHub alone", 1)
				clearMarks("before another issue's settle reads the moved main")
				readByAnotherIssue := func(stage string, wantOwed int) {
					t.Helper()
					held, err := apidelivery.GateReaderReadJoinedBaseTipForTest(gate, ctx, "OTHER-1", repo, "main")
					if err != nil || held != currentBase {
						t.Fatalf("%s: the read answered %q, err=%v, want GitHub's %s", stage, held, err, currentBase)
					}
					if marks := dueMarks(); len(marks) != wantOwed {
						t.Errorf("%s: the issue owes check settlement for marks %v, want %d", stage, marks, wantOwed)
					}
				}
				readByAnotherIssue("another issue's settle reads the moved main", 1)
				recordedTip("after another issue's settle read the moved main", currentBase)
				assertMergers("after another issue's settle read the moved main", 0)
				clearMarks("after another issue's settle read the moved main")
				readByAnotherIssue("another issue's settle reads the same main again", 0)
				settleOutside("read the moved main")
				recordedTip("after the settle read the moved main", currentBase)
				assertCarries("after the settle read the moved main", joinHead, 2*tc.wantCarries, wantReceipts)
				assertMergers("after the settle read the moved main", 1)

				git("checkout", "--quiet", "--detach", currentBase)
				git("merge", "--quiet", "--no-ff", "-m", "Merge the first runner commit into main", runnerParent)
				moveMain(h.Origin.Commit(t, work, git("rev-parse", "HEAD"), "Change the reviewed runner file on main",
					map[string]string{firstPath: "runner file changed on main\n"}))
				setPreview(joinHead)
				settleOutside("read main with a runner edit")
				recordedTip("after the settle read main with a runner edit", currentBase)
				assertCarries("after the settle read main with a runner edit", joinHead, 2*tc.wantCarries, nil)
				assertMergers("after the settle read main with a runner edit", 0)
				return
			}
			if verificationTiming {
				selected, checkVersion := 1, 1
				switch {
				case tc.liveVerification:
					selected = 0
				case tc.editVerification == "restore":
					selected, checkVersion = 3, 3
				}
				assertVerification(selected, checkVersion, true)
				requireJoinedProtectedReadiness(t, h, joinPull, currentBase, joinHead)
				assertStanding("before changing Verification", joinHead, currentWorkflow())

				tree := git("merge-tree", "--write-tree", currentBase, joinHead)
				merge := git("commit-tree", tree, "-p", currentBase, "-p", joinHead, "-m", "Merge the joined pull into protected main")
				if parents := git("show", "-s", "--format=%P", merge); parents != currentBase+" "+joinHead || tree != git("rev-parse", joinHead+"^{tree}") {
					t.Fatalf("protected merge %s has parents %q and tree %s, want base %s and the reviewed head %s with its exact tree",
						merge, parents, tree, currentBase, joinHead)
				}
				var confirmedAt time.Time
				var approvedTree string
				var heldResults []string
				var firstJoinedApproval time.Time
				var approvalCount int
				var wantHeldResults []string
				if originalManual != "" {
					wantHeldResults = []string{originalManual}
				}
				if err := pool.QueryRow(ctx, `
					select (joined_approvals -> -1 ->> 'confirmed_at')::timestamptz,
					       joined_approvals -> -1 ->> 'tree',
					       array(select jsonb_array_elements_text(joined_approvals -> -1 -> 'verification')),
					       (joined_approvals -> 0 ->> 'approved_at')::timestamptz, jsonb_array_length(joined_approvals)
					from workflow_task_carried_heads
					where issue_key = $1 and receipt_id = $2 and repository = $3 and pull_request = $4
					  and base_ref = 'main' and base_sha = $5 and head_sha = $6
					  and not joined_withdrawn and landed_sha is null
					  and joined_approvals -> -1 ->> 'ended_at' is null`,
					f.Issue.Key, join.ID, repo, joinPull, currentBase, joinHead).Scan(&confirmedAt, &approvedTree, &heldResults, &firstJoinedApproval, &approvalCount); err != nil ||
					confirmedAt.IsZero() || approvedTree != tree || !slices.Equal(heldResults, wantHeldResults) {
					t.Fatalf("the original joined approval must hold the reviewed tree %s and manual results %v: confirmed=%v tree=%s results=%v err=%v",
						tree, wantHeldResults, confirmedAt, approvedTree, heldResults, err)
				}
				if tc.editVerification == "restore" &&
					(approvalCount != 1 || !beforeJoinChange.Before(beforeJoinRestore) || !beforeJoinRestore.Before(firstJoinedApproval)) {
					t.Fatalf("want both approved wording transitions before the sole joined approval: changed=%v restored=%v first joined=%v count=%d",
						beforeJoinChange, beforeJoinRestore, firstJoinedApproval, approvalCount)
				}
				if tc.legacyApproval {
					changed, err := pool.Exec(ctx, `
						update workflow_task_carried_heads
						set joined_approvals = (
							select jsonb_agg(approval - 'verification_basis' order by position)
							from jsonb_array_elements(joined_approvals) with ordinality as proofs(approval, position))
						where issue_key = $1 and receipt_id = $2 and repository = $3 and pull_request = $4
						  and base_sha = $5 and head_sha = $6
						  and (joined_approvals -> -1) ? 'verification_basis'`,
						f.Issue.Key, join.ID, repo, joinPull, currentBase, joinHead)
					if err != nil || changed.RowsAffected() != 1 {
						t.Fatalf("retain the original approval in the earlier draft's format: %v, %v", changed, err)
					}
				}
				clock := func() time.Time {
					t.Helper()
					var at time.Time
					if err := pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&at); err != nil {
						t.Fatal(err)
					}
					return at
				}
				liveVersionAt := func(version int) time.Time {
					t.Helper()
					var at time.Time
					if err := pool.QueryRow(ctx, `
						select created_at from events
						where issue_key = $1 and type = 'artifact.version'
						  and payload->>'artifact_id' = $2 and payload->'version'->>'number' = $3`,
						f.Issue.Key, verificationArtifact, fmt.Sprint(version)).Scan(&at); err != nil {
						t.Fatalf("read the published live Verification v%d event: %v", version, err)
					}
					return at
				}
				selectV2 := func() time.Time {
					t.Helper()
					find, replace, version := originalWords, revisedWords, 2
					if tc.editVerification == "prose" {
						find, replace, version = originalNote, "This document describes the joined pull request's Verification.", 1
					}
					editVerification(2, find, replace)
					if tc.liveVerification {
						assertVerification(0, 2, false)
						return liveVersionAt(2)
					}
					assertVerification(1, 1, true)
					at := approveVerification(2)
					assertVerification(2, version, version == 1)
					return at
				}
				var reviewTx pgx.Tx
				var appended model.Event
				var reviewAppendedAt time.Time
				appendReview := func() {
					t.Helper()
					if err := store.LockOwners(ctx, reviewTx, store.IssueOwner(f.Issue.Key)); err != nil {
						t.Fatal(err)
					}
					var err error
					_, appended, err = apitest.WriteReviewInTx(ctx, reviewTx, api.ServerDepsForTest(f.Served).Events, verificationDocument, 2,
						"approved", docs.ReviewKindPerson, model.Actor{Kind: "user", ID: "alice"}, nil, nil)
					if err != nil {
						t.Fatal(err)
					}
					reviewAppendedAt = clock()
				}
				if tc.concurrentReview != "" {
					editVerification(2, originalWords, revisedWords)
					assertVerification(1, 1, true)
					var err error
					reviewTx, err = pool.Begin(ctx)
					if err != nil {
						t.Fatal(err)
					}
					defer reviewTx.Rollback(ctx)
					if _, err := reviewTx.Exec(ctx, `select transaction_timestamp()`); err != nil {
						t.Fatal(err)
					}
					if tc.concurrentReview == "append before" {
						appendReview()
					}
				}
				effectiveAt := beforeJoinRestore
				if tc.editVerification != "restore" && tc.editBeforeWrite {
					effectiveAt = selectV2()
				}
				writeStarted := clock()
				push("main", merge)
				mergedAt := clock()
				if reviewTx != nil {
					if appended.ID == 0 {
						appendReview()
					}
					if err := reviewTx.Commit(ctx); err != nil {
						t.Fatal(err)
					}
					effectiveAt = clock()
					if !appended.CreatedAt.Before(writeStarted) ||
						(tc.concurrentReview == "append before" && !reviewAppendedAt.Before(writeStarted)) ||
						(tc.concurrentReview == "append after" && !mergedAt.Before(reviewAppendedAt)) {
						t.Fatalf("review transaction started %v and appended by %v, Git write [%v,%v]",
							appended.CreatedAt, reviewAppendedAt, writeStarted, mergedAt)
					}
					assertVerification(2, 2, false)
				} else if !tc.editBeforeWrite {
					effectiveAt = selectV2()
				}
				var liveRestoreAt time.Time
				if tc.liveVerification && tc.editBeforeWrite {
					editVerification(3, revisedWords, originalWords)
					assertVerification(0, 3, true)
					liveRestoreAt = liveVersionAt(3)
					if !mergedAt.Before(liveRestoreAt) {
						t.Fatalf("live words were restored at %v, want strictly after protected write %v", liveRestoreAt, mergedAt)
					}
				}
				if tc.editVerification != "restore" && !confirmedAt.Before(effectiveAt) ||
					!confirmedAt.Before(writeStarted) || !writeStarted.Before(mergedAt) ||
					tc.editBeforeWrite && !effectiveAt.Before(writeStarted) || !tc.editBeforeWrite && !mergedAt.Before(effectiveAt) {
					t.Fatalf("wrong order (edit before write=%t): joined approval=%v Verification selection=%v Git write=[%v,%v]",
						tc.editBeforeWrite, confirmedAt, effectiveAt, writeStarted, mergedAt)
				}
				assertStanding("after the Git write and Verification edits, while finalization is delayed", joinHead, currentWorkflow())
				if count := apitest.CountRows(t, f.Database, `select count(*) from events where issue_key = $1 and type = $2`,
					f.Issue.Key, delivery.FinalizedEventType); count != 0 {
					t.Fatalf("protected finalization was supposed to be delayed, found %d finalization events", count)
				}
				h.PushMain(currentBase, merge)
				checkedAt := clock()
				repositoryID, pullID := apitest.TestPullIDs(repo, joinPull)
				if err := delivery.UpsertPullRequestHead(ctx, pool, api.ServerDepsForTest(f.Served).Events, delivery.PullRequestHead{
					Repo: repo, Number: joinPull, HeadSHA: joinHead, HeadRef: sinkBranch, BaseRef: "main",
					IssueKey: &f.Issue.Key, AttributionSource: "title", AttributionComplete: true, VerifiedHeadRepository: repo,
					PullRepositoryID: repositoryID, PullRequestID: pullID,
					State: "merged", MergeCommitSHA: merge, MergedAt: &mergedAt, EventAt: &mergedAt, CheckedAt: &checkedAt,
				}); err != nil {
					t.Fatalf("record the exact protected merge: %v", err)
				}
				recordedHead, err := workflowstore.ReadTaskPullHead(ctx, pool, repo, joinPull)
				if err != nil || recordedHead.RepositoryID != repositoryID || recordedHead.PullRequestID != pullID {
					t.Fatalf("protected finalization lost the original pull identity %d/%d: head=%+v err=%v", repositoryID, pullID, recordedHead, err)
				}
				var final model.PullRequestFinalizedEventPayload
				var finalizedAt, storedMergeAt time.Time
				wantFinal := model.PullRequestFinalizedEventPayload{
					Repository: repo, Number: joinPull, Head: joinHead, Merge: merge, State: "merged", Base: "main", Protected: true,
				}
				if err := pool.QueryRow(ctx, `
					select e.payload, e.created_at, h.merged_at
					from events e join pull_request_heads h on h.repo = $3 and h.number = $4
					where e.issue_key = $1 and e.type = $2`, f.Issue.Key, delivery.FinalizedEventType, repo, joinPull).
					Scan(&final, &finalizedAt, &storedMergeAt); err != nil || final != wantFinal || !storedMergeAt.Equal(mergedAt) ||
					!effectiveAt.Before(finalizedAt) || !mergedAt.Before(finalizedAt) ||
					!liveRestoreAt.IsZero() && !liveRestoreAt.Before(finalizedAt) {
					t.Fatalf("delayed finalization %+v at %v, stored merge time %v, err=%v; want %+v after Verification selection %v, protected write %v and any live restore %v",
						final, finalizedAt, storedMergeAt, err, wantFinal, effectiveAt, mergedAt, liveRestoreAt)
				}
				t.Logf("Verification result %s at %s; first joined approval %v confirmed %v; earlier B approval %v; effective edit or approval %v; live restore %v; protected ref write [%v,%v] to %s; finalization event %v",
					originalResult, joinHead, firstJoinedApproval, confirmedAt, beforeJoinChange, effectiveAt, liveRestoreAt, writeStarted, mergedAt, merge, finalizedAt)
				before, err := workflowstore.ReadTaskWorkflow(ctx, pool, f.Issue.Key)
				if err != nil {
					t.Fatalf("read the persisted joined delivery evidence: %v", err)
				}
				held := apitest.TaskAttemptIn(t, *before, join.Run)
				if pull := before.Pull(repo, joinPull); held.Delivered || held.Report == nil || held.Report.ID != join.ID ||
					pull == nil || !before.JoinedDeliveryOwed(pull, held.Report) {
					t.Fatalf("the finalized pull must still owe delivery of source receipt %s: delivered=%t pull=%+v", join.ID, held.Delivered, pull)
				}
				if due := dueMarks(); len(due) == 0 {
					t.Fatal("the protected merge and Verification approval left no due work for native settlement")
				}
				if err := apidelivery.GateReaderSettleJoinedTaskMergesForTest(gate, ctx, f.Issue.Key); err != nil {
					t.Fatalf("settle the finalized protected merge: %v", err)
				}
				if got := apitest.TaskAttemptIn(t, currentWorkflow(), join.Run); got.Delivered != tc.wantDelivered {
					t.Fatalf("native delivery=%t, want %t for source receipt %s with Verification result %s at protected merge %s",
						got.Delivered, tc.wantDelivered, join.ID, originalResult, merge)
				}
				return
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
				apitest.VerifyFixturePullRepository(t, f.Database, repo, joinPull)
				result, err := gate.ResultsAt(t.Context(), f.Issue.Key, forward, repo, currentBase, joinPull)
				if err != nil || !result.Read || !result.AcceptancePassed || len(result.Failing) != 0 {
					t.Fatalf("gate at the forward merge with the original runner still current: %+v, err=%v", result, err)
				}
				settle("publish the checks of the forward merge")
				assertMergers("before the runner is replaced", 1)

				ci.Webhook(repo, runnerHead, runnerCIJob, runnerCIRun+1, "completed", "failure", apitest.CiRunCompletedAt)
				settle("publish the runner's required CI failure")
				requireRunnerCI("no", "failure")
				f.TaskWorkflowRig.TakeReturned(t, "runner", owner.Token, runnerWork, nil, runnerCICheck)
				failures := currentWorkflow().CIFailures
				if len(failures) != 1 || failures[0].Source != runnerWork.Run || failures[0].Head != runnerHead {
					t.Fatalf("runner CI did not reopen the original component work: %+v", failures)
				}
				fix := failures[0].Fix
				worker := f.Worker(t, "session-joined-runner-fix")
				binding := uuid.NewString()
				apitest.WantStatus(t, "confirm the runner fix at its failing head", f.Call(t, http.MethodPut,
					"/runs/"+fix+"/launches/1"+apitest.DurableReportBind, f.Daemon, report.Binding{
						TeamRun: f.Team, Session: worker.Token, AgentKey: worker.Token, BindingID: binding,
						Repository: repo, PullRequest: runnerPull, Revision: runnerHead, ReadinessRevision: f.LaunchRevision(t, fix),
					}), http.StatusOK)
				replacement := h.Origin.Commit(t, work, runnerHead, "Fix the runner component",
					map[string]string{runnerPath: "fixed runner\n"})
				fixReceipt := f.ReportFor(t, fix, binding, worker, report.Facts{
					Summary: "Fixed the runner component", Verdict: "pass", Commit: replacement, Body: "{}",
				})
				push(runnerBranch, replacement)
				h.Push(runnerPull, replacement)
				apitest.VerifyFixturePullRepository(t, f.Database, repo, runnerPull)
				review := run(runnerCheckTask, f.Worker(t, "session-joined-replacement-review"), replacement, runnerPull, "{}")
				ci.Webhook(repo, replacement, runnerCIJob, runnerCIRun+2, "completed", "success", apitest.CiRunCompletedAt)
				settle("publish the replacement runner's successful CI")
				if row, held := apitest.PublishedRow(t, f.Database, f.Issue.Key, repo, replacement, runnerCICheck); !held || row.State != "yes" || row.CiCase != "success" {
					t.Fatalf("the replacement runner's check must pass at %s: %+v (published=%t)", replacement, row, held)
				}

				after := currentWorkflow()
				fixed, reviewed := apitest.TaskAttemptIn(t, after, fixReceipt.Run), apitest.TaskAttemptIn(t, after, review.Run)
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
					stale := apitest.TaskAttemptIn(t, after, receipt.Run)
					if stale.PassStands || stale.Report == nil || stale.Report.ID != receipt.ID || stale.Report.Commit != joinHead {
						t.Fatalf("replacing the runner must make the original sink receipt %s stale: %+v", receipt.ID, stale)
					}
				}
				assertMergers("after the runner is replaced", 0)
				result, err = gate.ResultsAt(t.Context(), f.Issue.Key, forward, repo, currentBase, joinPull)
				if err != nil || !result.Read || result.AcceptancePassed || !slices.Equal(result.Failing, []string{"task_pull_request_binding"}) {
					t.Fatalf("gate at the same forward merge with the newer runner omitted: %+v, err=%v, want task_pull_request_binding", result, err)
				}
				return
			}

			if tc.headChange != "" {
				reports := func() int64 {
					t.Helper()
					return apitest.CountRows(t, f.Database, `select count(*) from workflow_run_reports where issue_key = $1`, f.Issue.Key)
				}
				originalReports := reports()
				wantForward := tc.headChange != "ordinary commit"
				var relaunched *joinedRelaunch
				if tc.relaunch != "" {
					relaunched = takeJoinedRole(t, f, currentWorkflow, contract, launchConfirm, tc.relaunch, repo, joinPull, joinHead)
				}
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
				pushJoined(next)
				apitest.VerifyFixturePullRepository(t, f.Database, repo, joinPull)
				assertStanding("after observing the new sink head", next, currentWorkflow())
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

				result, err := gate.ResultsAt(t.Context(), f.Issue.Key, next, repo, currentBase, joinPull)
				var wantFailing []string
				if !wantForward {
					wantFailing = []string{"task_delivery_head"}
				} else if originalManual != "" && !tc.reuse {
					wantFailing = []string{forwardManual}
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
					if originalManual != "" {
						if n := joinedApprovals(next); n != 0 && !tc.reuse {
							t.Fatalf("the gate recorded %d joined approvals at %s while the Verification check holds no result there", n, next)
						}
						assertMergers("at the forward merge before its checks are published", 0)
						settle("publish the checks of the forward merge")
					}
					if relaunched != nil {
						relaunched.againAfterHandoff(t, settle, joinPull, apiPull, joinHead, next)
						return
					}
					assertMergers("after verifying the forward merge", 1)
				} else {
					assertCarries("after refusing the ordinary commit", next, tc.wantCarries, nil)
					assertMergers("after refusing the ordinary commit", 0)
				}
				assertStanding("after deciding the current gate", next, currentWorkflow())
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
							if o := pull.GitHubReadiness; pull.Head != next || pull.ChecksHead != next || o == nil || o.Head != next || o.Review != "APPROVED" {
								t.Fatalf("checks for #%d at %s and GitHub's approval from %s: %+v", joinPull, next, joinHead, pull)
							}
							return mergebot.Ready(pull, mergewindow.Admission{Number: joinPull, Head: next, Kind: mergewindow.Free},
								result, snapshot.DefaultBranch, mergewindow.BaseHeads(snapshot)[pull.BaseRef], snapshot.Producer.DispatchApp)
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
				wantReady := wantForward && (originalManual == "" || tc.reuse)
				if checked := checkReadiness(result); checked.Ready != wantReady ||
					!wantForward && checked.Reason != mergebot.LeftOutIssueAcceptanceNotPassed ||
					wantForward && !wantReady && checked.Reason != mergebot.LeftOutIssueResultsNotPassed {
					t.Fatalf("current head %s after its required check passed: %+v, want ready=%t", next, checked, wantReady)
				}
				if originalManual != "" {
					assertVerification := func(stage string, failing, active []string, mergers int, ready bool) {
						t.Helper()
						current, err := gate.ResultsAt(t.Context(), f.Issue.Key, next, repo, currentBase, joinPull)
						if err != nil || !current.Read || !current.AcceptancePassed || !slices.Equal(current.Failing, failing) {
							t.Fatalf("%s: gate at %s returned %+v, err=%v, want original acceptance and failing=%v", stage, next, current, err, failing)
						}
						assertCarries(stage, next, wantTotal, active)
						settle(stage)
						assertMergers(stage, mergers)
						if readiness := checkReadiness(current); readiness.Ready != ready ||
							!ready && readiness.Reason != mergebot.LeftOutIssueResultsNotPassed {
							t.Fatalf("%s: protected readiness at %s was %+v, want ready=%t", stage, next, readiness, ready)
						}
					}
					retract := func(id string) {
						t.Helper()
						apitest.WantStatus(t, "retract the exact Verification result", apitest.RetractAsPerson(t, f.Handler, id, "Withdraw this Verification result."), http.StatusCreated)
					}
					var mergedAt time.Time
					land := func(gate *apidelivery.GateReader) {
						t.Helper()
						current, err := gate.ResultsAt(ctx, f.Issue.Key, next, repo, currentBase, joinPull)
						if err != nil {
							t.Fatal(err)
						}
						readiness := checkReadiness(current)
						t.Logf("%s, before the merge: failing %v, waived %v, bot %+v, joined approvals %d of which live %d", tc.land,
							current.Failing, current.NoBranchNoResult, readiness, joinedApprovals(next), liveApprovals(next))
						if tc.attestingInputs {
							h.Exec(`update workflow_task_attempt_inputs set attests = true where issue_key = $1`, f.Issue.Key)
							if n := apitest.CountRows(t, f.Database, `select count(*) from workflow_task_attempt_inputs where issue_key = $1 and not attests`, f.Issue.Key); n != 0 {
								t.Fatalf("%d stored inputs of %s still do not attest, so the row measures nothing", n, f.Issue.Key)
							}
							if n := apitest.CountRows(t, f.Database, `select count(*) from workflow_task_attempt_inputs where issue_key = $1 and attempt = $2::uuid and input_attempt = any($3::uuid[])`,
								f.Issue.Key, join.Run, []string{apiWork.Run, runnerWork.Run}); n != 2 {
								t.Fatalf("the join's attempt %s holds %d stored inputs of api and runner, want 2", join.Run, n)
							}
							clearMarks("before a new plan version with every stored input attesting")
							f.SetPlan(t, tasks...)
							if marks := dueMarks(); len(marks) == 0 {
								t.Errorf("a new plan version of %s, whose stored inputs all attest, left no due mark, so no settler reads the join after it", f.Issue.Key)
							}
						}
						tree := git("rev-parse", next+"^{tree}")
						if tc.mainMovesBeforeMerge {
							advanceMain(h.Origin.Commit(t, work, currentBase, "Advance protected main while the check waits",
								map[string]string{"main-while-the-check-waits.txt": "main moved while the check waited\n"}))
							tree = git("merge-tree", "--write-tree", currentBase, next)
						}
						if tc.mergeLacksWork {
							tree = git("rev-parse", currentBase+"^{tree}")
						}
						if tc.mergeMovedBase {
							tree = git("merge-tree", "--write-tree", currentBase, next)
						}
						merge := git("commit-tree", tree, "-p", currentBase, "-m", "Squash the joined pull request")
						if tc.mergeKeepsHead {
							merge = git("commit-tree", tree, "-p", currentBase, "-p", next, "-m", "Merge the joined pull request by hand")
						}
						push("main", merge)
						var at time.Time
						if err := pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&at); err != nil {
							t.Fatal(err)
						}
						if !mergedAt.IsZero() {
							at = mergedAt
						}
						h.PushMain(currentBase, merge)
						repositoryID, pullID := apitest.TestPullIDs(repo, joinPull)
						if err := delivery.UpsertPullRequestHead(ctx, pool, api.ServerDepsForTest(f.Served).Events, delivery.PullRequestHead{
							Repo: repo, Number: joinPull, HeadSHA: next, HeadRef: sinkBranch, BaseRef: "main",
							IssueKey: &f.Issue.Key, AttributionSource: "title", AttributionComplete: true, VerifiedHeadRepository: repo,
							PullRepositoryID: repositoryID, PullRequestID: pullID,
							State: "merged", MergeCommitSHA: merge, MergedAt: &at, EventAt: &at, CheckedAt: &at,
						}); err != nil {
							t.Fatalf("record the protected merge: %v", err)
						}
						settleMerges := func(stage string) bool {
							t.Helper()
							if err := apidelivery.GateReaderSettleJoinedTaskMergesForTest(gate, ctx, f.Issue.Key); err != nil {
								t.Fatalf("%s: %v", stage, err)
							}
							w := currentWorkflow()
							pull := w.Pull(repo, joinPull)
							got := apitest.TaskAttemptIn(t, w, join.Run)
							var rows string
							var read int
							if err := pool.QueryRow(ctx, `select coalesce(string_agg(format('withdrawn %s kept %s scopes %s landed %s approvals %s',
								joined_withdrawn, carry_kept, joined_scopes is not null, coalesce(landed_sha, 'none'), joined_approvals), E'\n'), 'no row'),
								(select count(*) from workflow_task_carried_heads where issue_key = $1 and head_sha = $3 and base_sha = $4)
								from workflow_task_carried_heads where issue_key = $1 and receipt_id = $2::uuid and head_sha = $3`,
								f.Issue.Key, join.ID, next, merge).Scan(&rows, &read); err != nil {
								t.Fatal(err)
							}
							t.Logf("%s, %s: pull state %s merge %s protected %t, delivered %t, carries the read of the merge commit recorded %d, join's carry at the merged head: %s",
								tc.land, stage, pull.State, pull.Merge, pull.Protected, got.Delivered, read, rows)
							return got.Delivered
						}
						if tc.landHeld != "" {
							if settleMerges("after the merge") {
								t.Errorf("%s: the merge delivers the joined work, though %s", tc.land, tc.landHeld)
								return
							}
							recordJoinedVerification(t, f, forwardManual, next, "pass", "The check passed after the merge.")
							if settleMerges("after a new pass at the merged head") {
								t.Errorf("%s: a new pass at the merged head delivers the joined work, though %s", tc.land, tc.landHeld)
							}
							return
						}
						if settleMerges("after the merge") {
							f.SetPlan(t, append(slices.Clone(tasks), apitest.ReviewOfJoin("later-review"))...)
							if !settleMerges("after a later plan adds a review of the merged join") {
								t.Errorf("%s: a plan version after the merge takes the delivery away", tc.land)
							}
							return
						}
						recordJoinedVerification(t, f, forwardManual, next, "pass", "The check passed after the merge.")
						if settleMerges("after a new pass at the merged head") {
							t.Errorf("%s: the merge delivers the joined work only after a new pass at the merged head", tc.land)
							return
						}
						t.Errorf("%s: the merge at %s never delivers the joined work", tc.land, next)
					}
					if tc.land == "after reuse" || tc.land == "waiting" {
						if tc.reviewAddedBeforeMerge != "" {
							f.SetPlan(t, append(slices.Clone(tasks), apitest.ReviewOfJoin(tc.reviewAddedBeforeMerge))...)
						}
						if tc.taskAddedUnderApproval != nil {
							if n := liveApprovals(next); n != 1 {
								t.Fatalf("with the setting off, %d joined approvals are live at %s before the plan change, want 1, so the row measures nothing", n, next)
							}
							f.SetPlan(t, append(slices.Clone(tasks), tc.taskAddedUnderApproval)...)
							if n := liveApprovals(next); n != 0 {
								t.Errorf("with the setting off, a plan version that adds %v, a step that checks the runner, which the join reaches by attests alone, left %d joined approvals live at %s before any read of the gate, want none",
									tc.taskAddedUnderApproval, n, next)
							}
						}
						land(gate)
						return
					}
					if tc.land == "after switch on" {
						resultRows := func(head string) int64 {
							t.Helper()
							return apitest.CountRows(t, f.Database, `select count(*) from check_results
								where issue_key = $1 and check_artifact_id = $2 and check_block_id = $3 and commit_sha = $4`,
								f.Issue.Key, verificationArtifact, forwardManual, head)
						}
						requireCheckState := func(stage, wantState, wantReason string) {
							t.Helper()
							var state, reason string
							err := pool.QueryRow(ctx, `select state, reason from check_states where issue_key = $1
								and repo = $2 and head_sha = $3 and check_block_id = $4 and event_seq > 0`,
								f.Issue.Key, repo, next, forwardManual).Scan(&state, &reason)
							if err != nil || state != wantState || reason != wantReason {
								t.Fatalf("%s: settled check %s at %s is %q (%q), err=%v, want %q (%q)",
									stage, forwardManual, next, state, reason, err, wantState, wantReason)
							}
						}
						requireApproval := func(stage string, wantLive, wantKept, wantEnded bool, wantResults ...string) {
							t.Helper()
							var live, kept, ended, confirmed bool
							var results []string
							err := pool.QueryRow(ctx, `select joined_scopes is not null and not joined_withdrawn,
								carry_kept, joined_approvals -> 0 ->> 'ended_at' is not null,
								joined_approvals -> -1 ->> 'confirmed_at' is not null and joined_approvals -> -1 ->> 'ended_at' is null,
								array(select jsonb_array_elements_text(joined_approvals -> -1 -> 'verification'))
								from workflow_task_carried_heads where issue_key = $1 and receipt_id = $2::uuid and repository = $3
								  and pull_request = $4 and base_ref = 'main' and base_sha = $5 and head_sha = $6 and landed_sha is null`,
								f.Issue.Key, join.ID, repo, joinPull, currentBase, next).Scan(&live, &kept, &ended, &confirmed, &results)
							if err != nil || live != wantLive || kept != wantKept || ended != wantEnded || confirmed != wantLive ||
								!slices.Equal(results, wantResults) {
								t.Fatalf("%s: approval for receipt %s at %s: live=%t kept=%t first ended=%t confirmed=%t results=%v err=%v; want live=%t kept=%t first ended=%t results=%v",
									stage, join.ID, next, live, kept, ended, confirmed, results, err, wantLive, wantKept, wantEnded, wantResults)
							}
						}
						if n := resultRows(next); n != 0 {
							t.Fatalf("the reader with the manual-results setting off stored %d results at %s, want zero", n, next)
						}
						requireCheckState("manual-results setting off", "no", "no_result")
						requireApproval("manual-results setting off", true, false, false, originalManual)

						on := deps
						on.ForwardMergeManualResults = true
						api.ServerDepsForTest(f.Served).ForwardMergeManualResults = true
						strict := apidelivery.NewGateReader(on, on.ConflictWorker)
						strictSettler := apidelivery.NewCheckStatesSettlerForTest(on, nil, testserver.CheckStatesTestSchedule, core.CheckStatesHooksForTest{})
						requireStrictRead := func(stage string, ready bool, failing ...string) {
							t.Helper()
							got, err := strict.ResultsAt(ctx, f.Issue.Key, next, repo, currentBase, joinPull)
							if err != nil || !got.Read || !got.AcceptanceRequired || !got.AcceptancePassed ||
								len(got.NoBranchNoResult) != 0 || !slices.Equal(got.Failing, failing) {
								t.Fatalf("%s: strict read at %s = %+v, err=%v, want standing acceptance and failing=%v", stage, next, got, err, failing)
							}
							if readiness := checkReadiness(got); readiness.Ready != ready ||
								!ready && readiness.Reason != mergebot.LeftOutIssueResultsNotPassed {
								t.Fatalf("%s: strict readiness at %s = %+v, want ready=%t", stage, next, readiness, ready)
							}
						}
						requireStrictRead("first strict read of the same database", false, forwardManual)
						requireApproval("strict reader withdrew the approval", false, true, true, originalManual)
						requireStrictRead("repeat strict read before a result or merge", false, forwardManual)
						requireApproval("repeat strict read", false, true, true, originalManual)
						assertCarries("strict reader kept the original receipts", next, wantTotal, forwardedReceipts)
						assertStanding("strict reader kept the original join and attestations", next, currentWorkflow())
						assertMergers("the merger can resume while Verification is missing", 1)
						requireCheckState("after both strict reads", "no", "no_result")
						if n := resultRows(next); n != 0 {
							t.Fatalf("the strict reads stored %d results at %s before the reviewer recorded one, want zero", n, next)
						}

						apitest.WantStatus(t, "name the architect and assigned reviewer", f.Call(t, http.MethodPut, "/role-holder-session-set", f.Daemon,
							map[string]any{"holders": []legionkit.IssueRoleHolderSetEntryForTest{
								{Role: "architect", Session: owner.Token},
								{Role: "reviewer", Session: finalReviewer.Token},
							}}), http.StatusOK)
						const control = "Removed the runner component from the joined tree and Verification failed."
						response := f.Call(t, http.MethodPost, "/results", finalReviewer, apitest.ResultBody(forwardManual, "pass", next,
							map[string]any{"observed": "Both joined components passed at " + next, "negative_control": control, "ran": true}))
						pass := apitest.DecodeBody[apitest.RecordedResult](t, apitest.WantStatus(t, "the reviewer records a new pass",
							response, http.StatusCreated)).Result
						if pass.ID == "" || pass.ID == originalManual || pass.CommitSHA != next || pass.Verdict != "pass" ||
							pass.CarriedFrom != nil || pass.NegativeControl != control || pass.Session != finalReviewer.Token ||
							pass.Role != "reviewer" || pass.Ran == nil || !*pass.Ran {
							t.Fatalf("the reviewer's fresh pass at %s has the wrong evidence: %+v", next, pass)
						}
						settleRounds(t, strictSettler, f.Issue.Key)
						requireStrictRead("after the reviewer's new pass", true)
						requireApproval("approval of the same receipt after the new pass", true, false, true, pass.ID)
						requireCheckState("after the new pass settled", "yes", "")
						if old, current := resultRows(joinHead), resultRows(next); old != 1 || current != 1 || reports() != originalReports {
							t.Fatalf("after the new pass: results at original/current head = %d/%d, task reports = %d; want 1/1 results and the original %d reports",
								old, current, reports(), originalReports)
						}
						if n := apitest.CountRows(t, f.Database, `select count(*) from check_results r
							where r.id = $1::uuid and r.commit_sha = $2 and r.verdict = 'pass'
							  and not exists (select from check_result_retractions x where x.result_id = r.id)`, originalManual, joinHead); n != 1 {
							t.Fatalf("the original pass %s at %s no longer stands after the switch", originalManual, joinHead)
						}
						land(strict)
						return
					}
					if tc.land == "after switch off" {
						off := deps
						off.ForwardMergeManualResults = false
						api.ServerDepsForTest(f.Served).ForwardMergeManualResults = false
						if n := liveApprovals(next); n != 0 {
							t.Fatalf("with the setting on, %d joined approvals are live at %s while the Verification check holds no result there", n, next)
						}
						assertMergers("once the setting is off, before any read of the gate", 0)
						offSettler := apidelivery.NewCheckStatesSettlerForTest(off, nil, testserver.CheckStatesTestSchedule, core.CheckStatesHooksForTest{})
						h.Exec(`select check_states_owe($1)`, f.Issue.Key)
						if _, err := apidelivery.CheckStatesSettlerSettleRoundForTest(offSettler, ctx, f.Issue.Key); err != nil {
							t.Fatalf("settle with the setting off: %v", err)
						}
						if n := liveApprovals(next); n != 1 {
							t.Errorf("with the setting off and no merge bot, the settler left %d joined approvals at %s, want 1: it reads the gate for the carry kept there, and the gate counts the pass at %s",
								n, next, joinHead)
							return
						}
						assertMergers("after the settler read the gate with the setting off", 1)
						land(apidelivery.NewGateReader(off, off.ConflictWorker))
						return
					}
					secondMergeOfMain := func(currentFailure string) string {
						t.Helper()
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
						pushJoined(next)
						apitest.VerifyFixturePullRepository(t, f.Database, repo, joinPull)
						assertStanding("after observing the second forward head", next, currentWorkflow())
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

						checks, _, err := api.ServerReadIssueChecksForTest(api.GateReaderSForTest(gate), t.Context(), f.Issue.Key, next, apidelivery.NewCIGateForTest(repo, joinPull))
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
						return intermediate
					}
					if tc.reuse {
						currentFailure := recordJoinedVerification(t, f, forwardManual, next, "fail", "The check found a failure at the forward merge.")
						assertVerification("with a failure at the current head and an earlier pass", []string{forwardManual}, nil, 0, false)
						if tc.intermediate {
							intermediate := secondMergeOfMain(currentFailure)
							start := len(h.Counter.Requests())
							const stage = "second forward merge after an unretracted intermediate Verification failure"
							assertVerification(stage, []string{forwardManual}, nil, 0, false)
							if !slices.ContainsFunc(h.Counter.Requests()[start:], func(r githubtest.Request) bool {
								return r.Method == http.MethodGet && r.Path == "/repos/"+repo+"/git/ref/heads/main"
							}) {
								t.Fatalf("%s: check settlement did not read the protected main tip", stage)
							}
							if retries := apitest.CountRows(t, f.Database, `select count(*) from check_states_owed where issue_key = $1 and failures > 0`, f.Issue.Key); retries != 0 {
								t.Fatalf("%s: settlement left %d retry marks after reading protected main at %s", stage, retries, currentBase)
							}
							assertStanding(stage, next, currentWorkflow())

							retract(currentFailure)
							wantTotal += len(forwardedReceipts)
							assertVerification("after retracting the intermediate failure with the original pass still recorded", nil, forwardedReceipts, 1, true)

							intermediatePass := recordJoinedVerification(t, f, forwardManual, intermediate, "pass", "A new Verification run passed at the first forward merge.")
							retract(originalManual)
							assertVerification("with only the intermediate pass standing", nil, forwardedReceipts, 1, true)
							assertStanding("after carrying the intermediate pass", next, currentWorkflow())
							if got := reports(); got != originalReports {
								t.Fatalf("carrying the Verification pass wrote task report receipts: before %d, after %d", originalReports, got)
							}
							retract(intermediatePass)
							assertVerification("after retracting the sole intermediate pass", []string{forwardManual}, nil, 0, false)
							return
						}
						retract(currentFailure)
						assertVerification("after retracting the current failure", nil, forwardedReceipts, 1, true)
						retract(originalManual)
						assertVerification("after retracting the original pass", []string{forwardManual}, nil, 0, false)
						return
					}
					if tc.intermediate {
						currentFailure := recordJoinedVerification(t, f, forwardManual, next, "fail", "The check found a failure at the forward merge.")
						assertVerification("with a failure at the first merge of main", []string{forwardManual}, forwardedReceipts, 0, false)
						intermediate := secondMergeOfMain(currentFailure)
						const stage = "second forward merge after an unretracted intermediate Verification failure"
						settle(stage + ", decided by the settler")
						wantTotal += len(forwardedReceipts)
						assertCarries(stage+", decided by the settler", next, wantTotal, forwardedReceipts)
						if n := joinedApprovals(next); n != 0 {
							t.Fatalf("%s: the settler recorded %d joined approvals at %s while the Verification check holds no result there", stage, n, next)
						}
						if retries := apitest.CountRows(t, f.Database, `select count(*) from check_states_owed where issue_key = $1 and failures > 0`, f.Issue.Key); retries != 0 {
							t.Fatalf("%s: settlement left %d retry marks at %s", stage, retries, currentBase)
						}
						assertVerification(stage, []string{forwardManual}, forwardedReceipts, 1, false)
						assertStanding(stage, next, currentWorkflow())

						retract(currentFailure)
						assertVerification("after retracting the intermediate failure, with the original pass recorded at the reviewed head",
							[]string{forwardManual}, forwardedReceipts, 1, false)
						recordJoinedVerification(t, f, forwardManual, intermediate, "pass", "A new Verification run passed at the first forward merge.")
						assertVerification("with a new pass at the first merge of main and no result at the second",
							[]string{forwardManual}, forwardedReceipts, 1, false)
						carried := carryJoinedVerification(t, f, forwardManual, intermediate, next)
						assertVerification("after the merger carries the pass from the first merge of main", nil, forwardedReceipts, 1, true)
						assertStanding("after carrying the intermediate pass", next, currentWorkflow())
						if got := reports(); got != originalReports {
							t.Fatalf("carrying the Verification pass wrote task report receipts: before %d, after %d", originalReports, got)
						}
						retract(carried)
						assertVerification("after retracting the sole carry", []string{forwardManual}, forwardedReceipts, 1, false)
						if n := liveApprovals(next); n != 0 {
							t.Fatalf("after retracting the sole carry at %s, %d joined approvals stand, want none", next, n)
						}
						keptCarries := func() int64 {
							t.Helper()
							return apitest.CountRows(t, f.Database, `select count(*) from workflow_task_carried_heads
								where issue_key = $1 and head_sha = $2 and carry_kept`, f.Issue.Key, next)
						}
						if kept := keptCarries(); kept == 0 {
							t.Fatalf("after retracting the sole carry, no carry at %s is kept, so the plan change below would prove nothing", next)
						}
						f.SetPlan(t, append(slices.Clone(tasks), apitest.ReviewOfJoin(extraReview))...)
						const changedPlan = "after a plan change while the carry is only kept"
						assertCarries(changedPlan, next, wantTotal, nil)
						if kept := keptCarries(); kept != 0 {
							t.Fatalf("%s: %d carries at %s stay kept, want none", changedPlan, kept, next)
						}
						if n := liveApprovals(next); n != 0 {
							t.Fatalf("%s: %d joined approvals stand at %s, want none", changedPlan, n, next)
						}
						return
					}
					carried := carryJoinedVerification(t, f, forwardManual, joinHead, next)
					settle("the settler records the joined approval after the carry")
					if n := joinedApprovals(next); n != 1 {
						t.Fatalf("after the carry at %s the settler recorded %d joined approvals, want 1", next, n)
					}
					if tc.land != "" {
						if tc.land == "after base moved and carry retracted" {
							advanceMain(h.Origin.Commit(t, work, currentBase, "Advance protected main under the approved head",
								map[string]string{"main-under-approved-head.txt": "main moved under the approved head\n"}))
							setPreview(next)
							if tc.approveAtMovedBase {
								if _, err := gate.ResultsAt(ctx, f.Issue.Key, next, repo, currentBase, joinPull); err != nil {
									t.Fatal(err)
								}
								if n := joinedApprovals(next); n != 2 {
									t.Fatalf("after the gate read %s at the moved base %s, %d joined approvals stand there and at the first base, want 2", next, currentBase, n)
								}
							}
						}
						if tc.land == "after carry retracted" || tc.land == "after base moved and carry retracted" {
							databaseNow := func() time.Time {
								t.Helper()
								var now time.Time
								if err := pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&now); err != nil {
									t.Fatal(err)
								}
								return now
							}
							if tc.recordedLate {
								// A whole second would make the merge's recorded interval a second long, and a
								// retraction in it would hold the delivery for a reason the case does not name.
								mergedAt = databaseNow()
								for mergedAt.Nanosecond() == 0 {
									mergedAt = databaseNow()
								}
							}
							if tc.mergedInTheRetractionSecond {
								second := databaseNow().Truncate(time.Second).Add(time.Second)
								for databaseNow().Before(second) {
									time.Sleep(10 * time.Millisecond)
								}
							}
							retract(carried)
							if tc.mergedAfterRetraction {
								mergedAt = databaseNow()
							}
							if tc.mergedInTheRetractionSecond {
								var retractedAt time.Time
								if err := pool.QueryRow(ctx, `select created_at from check_result_retractions where result_id = $1::uuid`, carried).Scan(&retractedAt); err != nil {
									t.Fatal(err)
								}
								mergedAt = retractedAt.Truncate(time.Second)
								for databaseNow().Before(mergedAt.Add(time.Second)) {
									time.Sleep(10 * time.Millisecond)
								}
							}
						}
						if tc.reviewAddedBeforeMerge != "" {
							if _, err := gate.ResultsAt(ctx, f.Issue.Key, next, repo, currentBase, joinPull); err != nil {
								t.Fatal(err)
							}
							if n := liveApprovals(next); n != 0 {
								t.Fatalf("after the retraction at %s, %d joined approvals stand, want none", next, n)
							}
							f.SetPlan(t, append(slices.Clone(tasks), apitest.ReviewOfJoin(tc.reviewAddedBeforeMerge))...)
						}
						land(gate)
						return
					}
					assertVerification("after the merger's carry", nil, forwardedReceipts, 1, true)
					currentFailure := recordJoinedVerification(t, f, forwardManual, next, "fail", "The check found a failure at the forward merge.")
					assertVerification("with a failure at the current head after the carry", []string{forwardManual}, nil, 0, false)
					retract(currentFailure)
					assertVerification("after retracting the current failure", nil, forwardedReceipts, 1, true)
					retract(carried)
					assertVerification("after retracting the carry", []string{forwardManual}, forwardedReceipts, 1, false)
					if n := liveApprovals(next); n != 0 {
						t.Fatalf("after retracting the carry at %s, %d joined approvals stand, want none", next, n)
					}
					laterFailure := recordJoinedVerification(t, f, forwardManual, next, "fail", "The check found a failure after the carry was retracted.")
					assertVerification("with a failure after the carry was retracted", []string{forwardManual}, forwardedReceipts, 0, false)
					retract(laterFailure)
					assertVerification("after retracting that failure", []string{forwardManual}, forwardedReceipts, 1, false)
					carryJoinedVerification(t, f, forwardManual, joinHead, next)
					settle("the settler records the joined approval after the second carry")
					assertVerification("after the merger carries the pass again", nil, forwardedReceipts, 1, true)
					if n := liveApprovals(next); n != 1 {
						t.Fatalf("after the second carry at %s, %d joined approvals stand, want 1", next, n)
					}
				}
				return
			}

			openPull(wrongPull, "joined-gate-wrong-target", joinHead, base)
			events := func() int64 {
				t.Helper()
				return apitest.CountRows(t, f.Database, `select count(*) from events where issue_key = $1`, f.Issue.Key)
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
			assertStanding("after main advanced with a runner edit", joinHead, currentWorkflow())
			assertCarries("before verification on dirty main", joinHead, 2*tc.wantCarries, nil)
			assertMergers("before verification on dirty main", 0)
			result, err := gate.ResultsAt(t.Context(), f.Issue.Key, joinHead, repo, currentBase, joinPull)
			if err != nil || !result.Read || !result.AcceptanceRequired || !result.AcceptancePassed ||
				!slices.Equal(result.Failing, []string{"joined_merge_content"}) {
				t.Errorf("gate at the unchanged sink with a changed runner file in the test-merge: %+v, err=%v, want joined_merge_content", result, err)
			}
			assertCarries("after verification on dirty main", joinHead, 2*tc.wantCarries, nil)
			assertMergers("after verification on dirty main", 0)
			if transport.Comparisons(dirtyPreview, runnerHead) == 0 {
				t.Fatalf("gate never compared the dirty test-merge %s to the reviewed runner %s", dirtyPreview, runnerHead)
			}

			moved := h.Origin.Commit(t, work, joinHead, "Move the sink with a new runner edit", map[string]string{runnerPath: "new sink head\n"})
			push(sinkBranch, moved)
			h.Push(joinPull, moved)
			apitest.VerifyFixturePullRepository(t, f.Database, repo, joinPull)
			afterPush := currentWorkflow()
			if pull := afterPush.Pull(repo, joinPull); pull == nil || pull.Head != moved || pull.State != "open" || pull.Base != "main" {
				t.Fatalf("native workflow did not observe %s#%d move to %s: %+v", repo, joinPull, moved, pull)
			}
			assertMergers("after the observed sink head moved", 0)
			result, err = gate.ResultsAt(t.Context(), f.Issue.Key, moved, repo, currentBase, joinPull)
			if err != nil || !result.Read || result.AcceptancePassed || !slices.Equal(result.Failing, []string{"task_delivery_head"}) {
				t.Fatalf("gate at the moved sink: got %+v, err=%v, want task_delivery_head", result, err)
			}
			assertCarries("after reading the moved sink", moved, 2*tc.wantCarries, nil)
			assertMergers("after reading the moved sink", 0)
		})
	}
}

func requireJoinedProtectedReadiness(t *testing.T, h *mergewindowtest.Harness, number int, base, head string) {
	t.Helper()
	h.RequireCodeOwnerReview()
	h.GitHub.Edit(number, func(p *mergewindowtest.Pull) { p.Mergeable = mergewindow.MergeableYes })
	h.Settle(number, head)
	h.Approve(number, head)
	h.Reconcile()
	snapshot, err := h.Evaluator.Load(t.Context(), mergewindowtest.Repo, h.Clock.Now())
	if err != nil || snapshot.DefaultBranch != "main" || snapshot.BaseSHA != base ||
		!slices.Contains(snapshot.RequiredChecks, mergebot.CIOKCheck) {
		t.Fatalf("protected branch readiness has base %s and checks %v, err=%v, want main at %s requiring ci-ok",
			snapshot.BaseSHA, snapshot.RequiredChecks, err, base)
	}
	for _, pull := range snapshot.PullRequests {
		if pull.Number != number {
			continue
		}
		o := pull.GitHubReadiness
		if pull.Head != head || pull.ChecksHead != head || o == nil || o.Head != head || o.Conflict != mergewindow.MergeableYes ||
			o.Review != "APPROVED" || o.Rules == nil || !o.Rules.Reviews.CodeOwners {
			t.Fatalf("want required checks and GitHub's code-owner approval at the exact head %s: %+v", head, pull)
		}
		if r := mergewindow.GitHubAdmission(pull, mergewindow.BaseHeads(snapshot)[pull.BaseRef], snapshot.Producer, snapshot.Admission); !r.Ready {
			t.Fatalf("the protected repository's reviews and checks should stand at %s: %+v", head, r)
		}
		return
	}
	t.Fatalf("the protection snapshot has no pull #%d at %s", number, head)
}

func recordJoinedVerification(t *testing.T, f testserver.TaskSettlementFixture, check, head, verdict, observed string) string {
	t.Helper()
	response := testserver.RecordResultAsRole(t, f.Handler, f.Issue.Key, "", apitest.ResultBody(check, verdict, head,
		map[string]any{"observed": observed}))
	result := apitest.DecodeBody[apitest.RecordedResult](t, apitest.WantStatus(t, "record the exact Verification result", response, http.StatusCreated)).Result
	if result.ID == "" || result.CommitSHA != head || result.Verdict != verdict {
		t.Fatalf("recorded Verification result at %s: %+v", head, result)
	}
	return result.ID
}

func carryJoinedVerification(t *testing.T, f testserver.TaskSettlementFixture, check, from, head string) string {
	t.Helper()
	response := apitest.WantStatus(t, "record the carry of the Verification pass", apitest.DispatchRequest(t, f.Handler, http.MethodPost,
		"/api/v1/issues/"+f.Issue.Key+"/result-carries", map[string]any{
			"check": check, "commit": head, "carried_from": from,
			"reason": "The merge of main changed nothing that the check exercises.",
		}, "alice"), http.StatusCreated)
	result := apitest.DecodeBody[apitest.RecordedResult](t, response).Result
	if result.ID == "" || result.CommitSHA != head || result.Verdict != "pass" ||
		!strings.Contains(response.Body.String(), `"carried_from":"`+from+`"`) {
		t.Fatalf("carried Verification result at %s from %s: %+v (%s)", head, from, result, response.Body)
	}
	return result.ID
}

func mergeJoinedFixtureMain(t *testing.T, h *mergewindowtest.Harness, work, joined, base, runnerPath, change string, advanceMain func(string)) string {
	t.Helper()
	git := func(args ...string) string { return h.Origin.Git(t, work, args...) }
	files := map[string]string{"main-only-content.txt": "main\n"}
	conflict := change == "ours"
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
	} else {
		first, second = main, joined
		git("checkout", "--quiet", "--detach", first)
		git("merge", "--quiet", "--no-ff", "--no-commit", second)
		if got := git("show", ":"+runnerPath); got != wantRunner {
			t.Fatalf("clean merge stages %q for %s, want %q before the extra edit", got, runnerPath, wantRunner)
		}
		if change == "extra edit" {
			wantRunner = "runner edited in the merge"
			if err := os.WriteFile(filepath.Join(work, runnerPath), []byte(wantRunner+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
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

func (read joinedGateCIReader) ReadHeads(ctx context.Context, refs []cievents.HeadRef) ([]cievents.Head, error) {
	heads := make([]cievents.Head, len(refs))
	for i, ref := range refs {
		head, err := read(ctx, ref.Repo, ref.SHA)
		if err != nil {
			return nil, err
		}
		heads[i] = head
	}
	return heads, nil
}

type joinedRelaunch struct {
	f        testserver.TaskSettlementFixture
	read     func() workflowstore.TaskWorkflow
	contract *testserver.TourContract
	confirm  core.ApiRouteForTest
	role     string
	repo     string
	slot     string
	attempt  string
}

func takeJoinedRole(t *testing.T, f testserver.TaskSettlementFixture, read func() workflowstore.TaskWorkflow,
	contract *testserver.TourContract, confirm core.ApiRouteForTest, role, repo string, pull int, head string) *joinedRelaunch {
	t.Helper()
	slots := read().Tasks
	at := slices.IndexFunc(slots, func(slot workflowstore.TaskSlot) bool { return slot.Role == role && slot.Ready })
	if at < 0 {
		t.Fatalf("the joined sink at %s has no ready %s: %+v", head, role, slots)
	}
	r := &joinedRelaunch{f: f, read: read, contract: contract, confirm: confirm, role: role, repo: repo, slot: slots[at].ID,
		attempt: testserver.TakeGeneratedRolesTask(t, f, slots[at])}
	r.launch(t, 1, pull, head, http.StatusOK)
	return r
}

func (r *joinedRelaunch) launch(t *testing.T, number, pull int, head string, want int) {
	t.Helper()
	worker := r.f.Worker(t, fmt.Sprintf("session-joined-%s-%d-%d-%s", r.role, number, pull, head[:12]))
	response := apitest.WantStatus(t, fmt.Sprintf("launch %d of the %s on #%d at %s", number, r.role, pull, head),
		r.f.Call(t, http.MethodPut, fmt.Sprintf("/runs/%s/launches/%d", r.attempt, number)+apitest.DurableReportBind, r.f.Daemon, report.Binding{
			TeamRun: r.f.Team, Session: worker.Token, AgentKey: worker.Token, BindingID: uuid.NewString(),
			Repository: r.repo, PullRequest: pull, Revision: head, ReadinessRevision: r.f.LaunchRevision(t, r.attempt),
		}), want)
	if want != http.StatusOK {
		return
	}
	r.contract.Hold(t, r.confirm, response)
	if confirmed := apitest.DecodeBody[report.Confirmation](t, response); confirmed.Placement == nil ||
		confirmed.Placement.Revision != head || confirmed.Placement.PullRequest != pull {
		t.Fatalf("the %s's launch %d has placement %+v, want #%d at %s", r.role, number, confirmed.Placement, pull, head)
	}
}

func (r *joinedRelaunch) againAfterHandoff(t *testing.T, settle func(string) bool, pull, otherPull int, before, next string) {
	t.Helper()
	settle("publish the checks of the forward merge for the " + r.role)
	if !apitest.TaskSlotIn(t, r.read(), r.slot).LaunchReady {
		t.Fatalf("the %s cannot launch at the forward merge %s on the joined approval", r.role, next)
	}
	apitest.WantStatus(t, "the daemon retires the "+r.role+"'s launch 1 at a handoff", r.f.Call(t, http.MethodDelete,
		"/runs/"+r.attempt+"/launches/1", r.f.Daemon, nil), http.StatusOK)
	settle("retire the " + r.role + "'s launch 1")
	if !apitest.TaskSlotIn(t, r.read(), r.slot).LaunchReady {
		t.Fatalf("the %s cannot launch at the forward merge %s after its launch 1 retired", r.role, next)
	}
	r.launch(t, 2, pull, before, http.StatusConflict)
	r.launch(t, 2, otherPull, next, http.StatusConflict)
	r.launch(t, 2, pull, next, http.StatusOK)
}
