//go:build testhooks

package legion_test

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/legionkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
)

const ownCheckAfterMerge = ":::check{#k1 when=\"after_merge\"}\nProduction answers at the merged commit.\n:::\n"

func TestProtectedDeliveryDoesNotOfferAnAutomaticTester(t *testing.T) {
	t.Parallel()
	f := deliverProductionInput(t, apitest.CloseDocumentCheck)
	merge := strings.Repeat("a", 40)
	apitest.WriteKnownMergeOnBase(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, f.Issue.Key, "main", merge)
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)

	workflow := f.Workflow(t)
	input := apitest.TaskSlotIn(t, workflow, "input")
	if attempt := apitest.TaskAttemptIn(t, workflow, input.Attempt); !attempt.Delivered {
		t.Fatalf("input has no protected delivery: %+v", attempt)
	}
	key := "generated/production/1/" + input.Key
	for _, slot := range workflow.Tasks {
		if slot.Key == key {
			t.Fatalf("the delivered workflow exposed an automatic tester: %+v", slot)
		}
	}
}

func TestPlanWritesIgnoreTheRetiredProductionCheckRole(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewTaskWorkflowRig(t)
			plan := uuid.NewString()
			route := *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{
				Method: http.MethodPut, Pattern: "/api/" + version + "/issues/" + rig.Issue.Key + "/plans/" + plan,
			}})
			body := map[string]any{
				"source": "default", "generation": 1, "production_check_role": "tester",
				"tasks": []map[string]any{{"id": "work", "role": "implementer"}},
			}
			key := uuid.NewString()
			for _, action := range []string{"write the older client's plan", "replay the older client's write"} {
				response := apitest.WantStatus(t, action, rig.Send(t, route, testserver.TourRequest{As: rig.Daemon, Body: body}, key), http.StatusOK)
				selected := apitest.DecodeBody[model.PlanRecord](t, response)
				if strings.Contains(response.Body.String(), "production_check_role") ||
					selected.ID != plan || len(selected.Tasks) != 1 || selected.Tasks[0].ID != "work" {
					t.Fatalf("%s did not return the selected plan without its retired member: %s", action, response.Body)
				}
			}
			var role *string
			if err := rig.Database.Pool.QueryRow(t.Context(), `select attributes->>'production_check_role'
				from workflow_nodes where kind = $1 and id = $2`, workflowstore.KindPlan, plan).Scan(&role); err != nil || role != nil {
				t.Fatalf("the selected plan stored its retired member: %v, %v", role, err)
			}
		})
	}
}

func TestVerifiedTaskCloseRequiresTheArchitectsPassOnABuildContainingTheMerge(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ phase, check, verification string }{
		{"after_merge", "k1", ownCheckAfterMerge},
		{"default_branch", "d1", apitest.CloseDocumentCheck},
	} {
		t.Run(tc.phase, func(t *testing.T) {
			t.Parallel()
			f := deliverProductionInput(t, "")
			close := testserver.CloseRig{RouteTour: f.RouteTour, Project: core.LegionProjectOfForTest(f.Issue.Key), Issue: f.Issue.Key, Daemon: f.Daemon}
			apitest.PublishGatedSteps(t, f.Handler, close.Project, []string{model.GatedStepCriteria})
			close.ApproveVerification(t, tc.verification)
			merge := strings.Repeat("a", 40)
			head := apitest.TaskWorkflowHead
			apitest.WriteKnownMergeOnBase(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, head, f.Issue.Key, "main", merge)
			apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)

			requirePending := func() {
				t.Helper()
				testserver.WantCloseRefused(t, close.Close(t, close.Daemon, uuid.NewString(), close.Revision(t)), apicode.CloseCheckPending, tc.check)
				state := close.CloseState(t, close.Daemon)
				if state.State != "open" || len(state.Blockers) != 1 || !slices.Equal(state.Blockers[0].Keys, []string{tc.check}) ||
					close.Events(t, "issue.closed") != 0 {
					t.Fatalf("verified close is not waiting solely for %s: %+v", tc.check, state)
				}
			}
			requirePending()

			architect := f.Worker(t, "session-architect")
			testserver.HoldRole(t, f.Handler, f.Issue.Key, "architect", architect.Token)
			record := func(commit string) apitest.RecordedResult {
				t.Helper()
				serveVerificationCommit(f, commit, func(w http.ResponseWriter, _ *http.Request) {
					core.WriteJSON(w, http.StatusOK, map[string]any{"status": "behind"})
				})
				return apitest.DecodeBody[apitest.RecordedResult](t, apitest.WantStatus(t, "record the architect's check",
					f.Call(t, http.MethodPost, "/results", architect, apitest.ResultBody(tc.check, "pass", commit, nil)), http.StatusCreated))
			}
			later := strings.Repeat("c", 40)
			apitest.SeedExec(t, f.Database, "record which commits contain the delivered merge", `insert into commit_holds
				(repo, commit_sha, merge_sha, holds, checked_at) values ($1, $2, $4, false, now()), ($1, $3, $4, true, now())`,
				apitest.SettlementRepo, head, later, merge)
			record(head)
			requirePending()
			result := record(later).Result
			if result.ID == "" || result.CommitSHA != later || result.Session != architect.Token {
				t.Fatalf("the result on the build containing the merge lacks the architect's evidence: %+v", result)
			}
			requireVerifiedCloseOnce(t, close)
		})
	}
}

func TestFixedExperimentGroupsCloseAfterTheArchitectChecksTheDelivery(t *testing.T) {
	t.Parallel()
	for _, group := range []string{"default", "owner-alone"} {
		t.Run(group, func(t *testing.T) {
			t.Parallel()
			f := testserver.NewTaskSettlementFixture(t)
			work := nextChangeWork{head: apitest.TaskWorkflowHead, merge: apitest.MergeCommit, pull: apitest.SettlementPull}
			openNextChangePulls(t, f, work)
			closing := testserver.CloseRig{RouteTour: f.RouteTour, Project: core.LegionProjectOfForTest(f.Issue.Key), Issue: f.Issue.Key, Daemon: f.Daemon}
			apitest.PublishGatedSteps(t, f.Handler, closing.Project, []string{model.GatedStepCriteria})
			const verification = ":::check{#k1 when=\"after_merge\"}\nThe deployed build answers GET /healthz with HTTP 200.\n:::\n"
			closing.ApproveVerification(t, verification)
			architect := f.Worker(t, "session-architect")
			apitest.WantStatus(t, "register the issue architect", f.Call(t, http.MethodPut, "/role-holder-session-set", f.Daemon,
				map[string]any{"holders": []legionkit.IssueRoleHolderSetEntryForTest{{Role: "architect", Session: architect.Token}}}), http.StatusOK)
			implement := map[string]any{"id": "implementer", "role": "implementer", "type": "implementation"}
			tasks := []map[string]any{implement}
			accepts := "implementer"
			implementer := architect
			if group == "default" {
				implementer = f.Worker(t, "session-implementer")
				tasks = append(tasks, map[string]any{"id": "reviewer", "role": "reviewer", "type": "review", "needs": []string{"implementer"}, "attests": []string{"implementer"}})
				accepts = "reviewer"
			} else {
				implement["agent"] = "owner"
			}
			tasks = append(tasks, map[string]any{"id": "acceptance", "role": "acceptance", "agent": "owner", "needs": []string{accepts}})
			planPath := "/plans/" + uuid.NewString()
			put := func(definitions []map[string]any) *httptest.ResponseRecorder {
				t.Helper()
				return f.Call(t, http.MethodPut, planPath, f.Daemon, map[string]any{
					"source": "default", "generation": 1, "plan_group": group, "tasks": definitions,
				})
			}
			selected := apitest.DecodeBody[model.PlanRecord](t, apitest.WantStatus(t, "select the fixed experiment plan", put(tasks), http.StatusOK))
			if selected.PlanGroup != group || len(selected.Tasks) != len(tasks) {
				t.Fatalf("Dispatch selected the wrong fixed plan: %+v", selected)
			}
			finish := func(task string, worker testserver.TourCaller, facts report.Facts) string {
				t.Helper()
				attempt := f.Take(t, task, f.Team)
				f.ReportFor(t, attempt, work.confirm(t, f, attempt, worker, work.head), worker, facts)
				return attempt
			}
			implemented := finish("implementer", implementer, work.published("The change is ready"))
			if group == "default" {
				finish("reviewer", f.Worker(t, "session-reviewer"), report.Facts{Summary: "Independent review", Verdict: "pass", Commit: work.head, Body: "{}"})
			}
			finish("acceptance", architect, report.Facts{Summary: "Accepted the change", Verdict: "pass", Commit: work.head})
			settleRounds(t, f.Settler, f.Issue.Key)
			merger := nextChangeMergerOf(t, f.Workflow(t), "implementer")
			mergeAttempt := testserver.TakeGeneratedRolesTask(t, f, merger)
			mergeWorker := f.Worker(t, "session-merger")
			mergeBinding := work.confirm(t, f, mergeAttempt, mergeWorker, work.head)
			work.merged(t, f)
			f.ReportFor(t, mergeAttempt, mergeBinding, mergeWorker, report.Facts{Summary: "Merged the accepted change", Commit: work.head,
				PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: work.pull, MergeCommit: work.merge}})
			merged, err := workflowstore.ReadTaskWorkflow(t.Context(), f.Database.Pool, f.Issue.Key)
			if err != nil {
				t.Fatal(err)
			}
			if attempt := apitest.TaskAttemptIn(t, *merged, implemented); !attempt.Delivered || merged.AttemptDeliveryMerge(&attempt) != work.merge {
				t.Fatalf("the fixed plan did not deliver its accepted work at %s: %+v", work.merge, attempt)
			}
			for _, slot := range merged.VisibleTaskSlots(false) {
				if slot.Role == "tester" || strings.HasPrefix(slot.Key, "generated/production/") {
					t.Fatalf("the fixed plan offered a tester at its protected merge: %+v", slot)
				}
				if slot.Serves != nil && slot.Ready && slot.Role == "retro" {
					attempt := testserver.TakeGeneratedRolesTask(t, f, slot)
					worker := f.Worker(t, "session-after-merge-retro")
					binding := work.confirm(t, f, attempt, worker, work.head)
					f.ReportFor(t, attempt, binding, worker, report.Facts{Summary: "Reviewed how the plan ran"})
				}
			}
			read := func() string {
				t.Helper()
				now := apitest.DecodeBody[legionkit.IssueWorkflowSnapshotForTest](t, apitest.WantStatus(t, "read the fixed plan and launches",
					f.Call(t, http.MethodGet, "/workflow", closing.Daemon, nil), http.StatusOK))
				if now.TaskWorkflow == nil || !reflect.DeepEqual(now.Plan, &selected) {
					t.Fatalf("the selected fixed plan changed: got %+v, want %+v", now.Plan, selected)
				}
				for _, attempt := range now.Attempts {
					for _, launch := range attempt.Launches {
						if attempt.Definition.Role == "tester" || strings.HasPrefix(attempt.TaskKey, "generated/production/") {
							t.Fatalf("the fixed plan launched a tester after merge: task %s, attempt %s, launch %d", attempt.TaskKey, attempt.ID, launch.Number)
						}
					}
				}
				var count int
				var launches string
				if err := f.Database.Pool.QueryRow(t.Context(), `select count(*),
					coalesce(jsonb_agg(to_jsonb(l) order by l.run_id, l.launch), '[]')::text
					from workflow_run_launches l where l.issue_key = $1`, f.Issue.Key).Scan(&count, &launches); err != nil {
					t.Fatal(err)
				}
				if count != len(tasks)+2 {
					t.Fatalf("want the fixed plan's %d launches and its merger and retro, got %d", len(tasks), count)
				}
				for _, slot := range now.Tasks {
					if slot.Role == "tester" || strings.HasPrefix(slot.Key, "generated/production/") {
						t.Fatalf("the fixed plan exposed a tester after merge: %+v", slot)
					}
				}
				return launches
			}
			before := read()
			requireSameLaunches := func(stage string) {
				t.Helper()
				if after := read(); before != after {
					t.Fatalf("%s changed launches from %v to %v", stage, before, after)
				}
			}
			added := append(slices.Clone(tasks), map[string]any{"id": "check-delivery", "role": "tester", "needs": []string{"acceptance"},
				"text": "Run the deployed health check."})
			apitest.RequireRefused(t, put(added), http.StatusBadRequest, apicode.PlanInput.Name(), "allows only the default work task's text to change")
			requireSameLaunches("refusing the check task")
			testserver.WantCloseRefused(t, closing.Close(t, closing.Daemon, uuid.NewString(), closing.Revision(t)), apicode.CloseCheckPending, "k1")

			deployed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/healthz" {
					http.NotFound(w, r)
					return
				}
				w.Header().Set("X-Build-Revision", apitest.IntegrationCommit)
				w.WriteHeader(http.StatusOK)
			}))
			t.Cleanup(deployed.Close)
			health, err := deployed.Client().Get(deployed.URL + "/healthz")
			if err != nil {
				t.Fatal(err)
			}
			if err := health.Body.Close(); err != nil {
				t.Fatal(err)
			}
			revision := health.Header.Get("X-Build-Revision")
			if health.StatusCode != http.StatusOK || revision == "" {
				t.Fatalf("the deployed health check did not pass at a known revision: status %s, revision %q", health.Status, revision)
			}
			apitest.SeedExec(t, f.Database, "the deployed build contains the protected merge", `insert into commit_holds
				(repo, commit_sha, merge_sha, holds, checked_at) values ($1, $2, $3, true, now())`,
				apitest.SettlementRepo, apitest.IntegrationCommit, work.merge)
			serveVerificationCommit(f, revision, func(w http.ResponseWriter, _ *http.Request) {
				core.WriteJSON(w, http.StatusOK, map[string]any{"status": "behind"})
			})
			result := apitest.DecodeBody[apitest.RecordedResult](t, apitest.WantStatus(t, "record the architect's direct pass",
				f.Call(t, http.MethodPost, "/results", architect, apitest.ResultBody("k1", "pass", revision,
					map[string]any{"run": "GET /healthz", "observed": health.Status})), http.StatusCreated)).Result
			if result.ID == "" || result.Role != "architect" || result.Session != architect.Token || result.Verdict != "pass" ||
				result.CheckBlockID != "k1" || result.CheckVersion != 1 || result.CommitSHA != apitest.IntegrationCommit {
				t.Fatalf("Dispatch lost the architect's direct result on the deployed build: %+v", result)
			}
			requireSameLaunches("recording the direct pass")
			requireVerifiedCloseOnce(t, closing)
			if mark := closing.ClosedMark(t); mark == nil || mark.Disposition != model.IssueCloseVerified {
				t.Fatalf("Dispatch did not persist a verified close: %+v", mark)
			}
			requireSameLaunches("verified close")
		})
	}
}

func requireVerifiedCloseOnce(t *testing.T, close testserver.CloseRig) {
	t.Helper()
	request, revision := uuid.NewString(), close.Revision(t)
	first := close.Close(t, close.Daemon, request, revision)
	testserver.WantClosed(t, first, core.CloseOutcomeClosedForTest)
	again := close.Close(t, close.Daemon, request, revision)
	if again.Code != first.Code || again.Body.String() != first.Body.String() || close.Events(t, "issue.closed") != 1 {
		t.Fatalf("the close did not replay its single transition: first %d %s, replay %d %s", first.Code, first.Body, again.Code, again.Body)
	}
}

func TestAGatedStepsWriteDuringAVerifiedCloseMakesTheLiveCheckRequired(t *testing.T) {
	t.Parallel()
	f := deliverProductionInput(t, "")
	close := testserver.CloseRig{RouteTour: f.RouteTour, Project: core.LegionProjectOfForTest(f.Issue.Key), Issue: f.Issue.Key, Daemon: f.Daemon}
	apitest.PublishGatedSteps(t, f.Handler, close.Project, []string{model.GatedStepCriteria})
	listAfterMergeCheck(t, f)
	apitest.WriteKnownMergeOnBase(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, f.Issue.Key, "main", strings.Repeat("a", 40))
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
	if state := close.CloseState(t, close.Daemon); len(state.Blockers) != 0 {
		t.Fatalf("with the gate on and no approved Verification the close has blockers %+v, want none", state.Blockers)
	}
	response := close.CloseAcrossGatedStepsWrite(t, close.Daemon, uuid.NewString(), close.Revision(t), []string{})
	testserver.WantCloseRefused(t, response, apicode.CloseCheckPending, "d1")
	if closed, status := close.Events(t, "issue.closed"), close.Status(t); closed != 0 || status == "done" {
		t.Fatalf("the close across the gated steps write left %d issue.closed events and status %s, want none and the issue open", closed, status)
	}
}

func TestAnUnapprovedEditCannotRemoveTheRequiredPostMergeCheck(t *testing.T) {
	t.Parallel()
	f := deliverProductionInput(t, "")
	close := testserver.CloseRig{RouteTour: f.RouteTour, Project: core.LegionProjectOfForTest(f.Issue.Key), Issue: f.Issue.Key, Daemon: f.Daemon}
	apitest.PublishGatedSteps(t, f.Handler, close.Project, []string{model.GatedStepCriteria})
	verification := close.Verification(t, ownCheckAfterMerge)
	apitest.ApproveVersion(t, f.Handler, verification, "alice", 1)
	apitest.WriteKnownMergeOnBase(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, f.Issue.Key, "main", apitest.MergeCommit)
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
	testserver.WantCloseRefused(t, close.Close(t, close.Daemon, uuid.NewString(), close.Revision(t)), apicode.CloseCheckPending, "k1")

	close.Verification(t, "The approved delivery requires no post-merge check.\n")
	testserver.WantCloseRefused(t, close.Close(t, close.Daemon, uuid.NewString(), close.Revision(t)), apicode.CloseCheckPending, "k1")
	apitest.ApproveVersion(t, f.Handler, verification, "alice", 2)
	requireVerifiedCloseOnce(t, close)
}

func TestProtectedDeliveryWithoutVerificationCloses(t *testing.T) {
	t.Parallel()
	f := deliverProductionInput(t, "")
	apitest.WriteKnownMergeOnBase(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, f.Issue.Key, "main", strings.Repeat("a", 40))
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
	var generated int
	if err := f.Database.Pool.QueryRow(t.Context(), `select count(*) from workflow_task_slots
		where issue_key = $1 and task_key like 'generated/production/%'`, f.Issue.Key).Scan(&generated); err != nil || generated != 0 {
		t.Fatalf("the protected delivery left %d automatic tester slots: %v", generated, err)
	}
	for _, slot := range f.Workflow(t).Tasks {
		if strings.HasPrefix(slot.Key, "generated/production/") {
			t.Fatalf("the delivery left an automatic tester slot: %+v", slot)
		}
	}
	close := testserver.CloseRig{RouteTour: f.RouteTour, Project: core.LegionProjectOfForTest(f.Issue.Key), Issue: f.Issue.Key, Daemon: f.Daemon}
	testserver.WantClosed(t, close.Close(t, close.Daemon, uuid.NewString(), close.Revision(t)), core.CloseOutcomeClosedForTest)
}

func deliverProductionInput(t *testing.T, verification string, additionalTasks ...map[string]any) testserver.TaskSettlementFixture {
	t.Helper()
	rig := testserver.NewTaskWorkflowRig(t)
	f := testserver.TaskSettlementFixture{TaskWorkflowRig: rig, Team: uuid.NewString()}
	rig.HoldSettlementRepository(t)
	tasks := append([]map[string]any{{"id": "input", "role": "implementer", "merges": true}}, additionalTasks...)
	apitest.WantStatus(t, "register the merging plan task",
		f.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), f.Daemon, map[string]any{
			"source": "default", "generation": 1, "production_check_role": "tester",
			"tasks": tasks,
		}), http.StatusOK)
	apitest.SeedExec(t, f.Database, "record the default branch", `insert into merge_window_repositories
		(repo, default_branch, base_sha, required_checks, read_at) values ($1, 'main', $2, '{}', now())`,
		apitest.SettlementRepo, strings.Repeat("b", 40))
	apitest.WriteHead(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, "open", f.Issue.Key)
	apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
	apitest.SeedExec(t, f.Database, "complete the pull request's attribution", `update pull_request_heads
		set attribution_complete = true where repo = $1 and number = $2`, apitest.SettlementRepo, apitest.SettlementPull)
	implementer := f.Worker(t, "session-production-own-checks")
	input := f.Take(t, "input", f.Team)
	f.ReportFor(t, input, f.Confirm(t, input, f.Team, implementer), implementer, report.Facts{
		Summary: "Work published", Body: "{}", Commit: apitest.TaskWorkflowHead,
		PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: apitest.SettlementPull},
	})
	if verification != "" {
		apitest.UploadDocument(t, f.Handler, "/api/v1/issues/"+f.Issue.Key, "verification.md", verification)
	}
	return f
}

func passAfterMerge(t *testing.T, f testserver.TaskSettlementFixture, check, commit string) {
	t.Helper()
	recordPassAt(t, f, check, commit, func(w http.ResponseWriter, _ *http.Request) {
		core.WriteJSON(w, http.StatusOK, map[string]any{"status": "behind"})
	})
	if read := apitest.CheckOf(t, apitest.ReadResults(t, f.Handler, f.Issue.Key), check); read.PassStands.Answer != model.PassStandsYes {
		t.Fatalf("the pass of %s at %s does not stand: %+v", check, commit, read.PassStands)
	}
}

func recordPassAt(t *testing.T, f testserver.TaskSettlementFixture, check, commit string, compare http.HandlerFunc) {
	t.Helper()
	serveVerificationCommit(f, commit, compare)
	recorded := testserver.RecordResult(t, f.Handler, f.Issue.Key, apitest.ResultBody(check, "pass", commit, map[string]any{"role": ""}))
	apitest.WantStatus(t, "record the pass of "+check, recorded, http.StatusCreated)
}

func serveVerificationCommit(f testserver.TaskSettlementFixture, commit string, compare http.HandlerFunc) {
	repository := "/repos/" + apitest.SettlementRepo
	answer := func(path string, body any) {
		f.Github.Answer(http.MethodGet, repository+path, func(w http.ResponseWriter, _ *http.Request) {
			core.WriteJSON(w, http.StatusOK, body)
		})
	}
	answer("/commits/"+commit, map[string]any{"sha": commit})
	answer("/commits/"+commit+"/pulls", []any{})
	f.Github.Answer(http.MethodGet, repository+"/compare/main..."+commit, compare)
}

func listAfterMergeCheck(t *testing.T, f testserver.TaskSettlementFixture) {
	t.Helper()
	apitest.UploadDocument(t, f.Handler, "/api/v1/issues/"+f.Issue.Key, "verification.md", apitest.CloseDocumentCheck)
}
