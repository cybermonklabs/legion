//go:build testhooks

package workflow_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	apidelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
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
			wantInputs := []string{implemented}
			if group == "default" {
				wantInputs = append(wantInputs, finish("reviewer", f.Worker(t, "session-reviewer"),
					report.Facts{Summary: "Independent review", Verdict: "pass", Commit: work.head, Body: "{}"}))
			}
			wantInputs = append(wantInputs, finish("acceptance", architect,
				report.Facts{Summary: "Accepted the change", Verdict: "pass", Commit: work.head}))
			settleRounds(t, f.Settler, f.Issue.Key)
			merger := nextChangeMergerOf(t, f.Workflow(t), "implementer")
			mergeAttempt := testserver.TakeGeneratedRolesTask(t, f, merger)
			workflow := f.Workflow(t)
			merge := apitest.TaskAttemptIn(t, workflow, mergeAttempt)
			var inputs []string
			for _, input := range merge.Inputs {
				attempt := apitest.TaskAttemptIn(t, workflow, input.Attempt)
				if attempt.Report == nil || attempt.Report.Commit != work.head {
					t.Fatalf("merger input %s has report %+v, want evidence at accepted revision %s", attempt.ID, attempt.Report, work.head)
				}
				inputs = append(inputs, attempt.ID)
			}
			slices.Sort(inputs)
			slices.Sort(wantInputs)
			if !slices.Equal(inputs, wantInputs) {
				t.Fatalf("merger took inputs %v, want %v", inputs, wantInputs)
			}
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
	close.RequireVerifiedCloseOnce(t)
}

func TestAMergingAttesterDeliversItsOutputThroughVerifiedClose(t *testing.T) {
	apitest.UseQualifiedPlanWriter(t)
	for _, row := range []struct {
		name, role, roleType         string
		input, merges, joins, prunes bool
	}{
		{name: "joiner", role: "joiner", input: true, merges: true, joins: true},
		{name: "implementer", role: "implementer", input: true, merges: true, joins: true},
		{name: "repository implementation", role: "repo-implementation", roleType: "implementation", input: true, merges: true, joins: true},
		{name: "tester retains the joined output after pruning", role: "joiner", input: true, merges: true, joins: true, prunes: true},
		{name: "reviewer on existing pull", role: "reviewer", merges: true},
		{name: "check without merge duty", role: "joiner", input: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			const head = apitest.TaskWorkflowHead
			out := nextChangeWork{head: head, merge: apitest.MergeCommit, pull: apitest.SettlementPull}
			input := out
			pulls := []nextChangeWork{out}
			if row.joins {
				input.pull++
				pulls = append(pulls, input)
			}
			f := testserver.NewTaskSettlementFixture(t)
			apitest.ActivateQualifiedNeedFixture(t, f.Database)
			openNextChangePulls(t, f, pulls...)
			check := map[string]any{"id": "join", "role": row.role, "merges": row.merges}
			if row.roleType != "" {
				check["type"] = row.roleType
			}
			if row.merges {
				check["repository"], check["pull_request"] = apitest.SettlementRepo, out.pull
			}
			tasks := []map[string]any{check}
			if row.input {
				check["attests"] = []string{"input"}
				tasks = append(tasks, map[string]any{"id": "input", "role": "implementer", "merges": !row.joins})
			}
			if row.joins {
				tasks = append(tasks, map[string]any{"id": "follow", "role": "reviewer", "attests": []string{"join"}})
			}
			if row.prunes {
				tasks = append(tasks, map[string]any{"id": "test", "role": "tester", "attests": []string{"join"}})
			}
			var marked strings.Builder
			for _, task := range tasks {
				id := task["id"].(string)
				marked.WriteString(":::plan_task{#" + id + "}\nRun " + id + ".\n:::\n\n")
			}
			doc := testserver.CreateIssueDocument(t, f.Handler, f.Issue.Key, "plan.md", marked.String())
			testserver.AwaitSettled(t, f.Database, doc.ID)
			apitest.WantStatus(t, "select the plan", f.Call(t, http.MethodPut, "/plans/"+uuid.NewString(), f.Daemon, map[string]any{
				"source": "owner", "generation": 1, "artifact_id": doc.ID, "version": 1, "tasks": tasks,
			}), http.StatusOK)
			source := "join"
			if !row.merges {
				source = "input"
			}
			waiter := testserver.NewDependencyPlanIssue(t, f.RouteTour, "consume")
			ref := "dispatch://" + f.Issue.Key + "/artifact/" + doc.Slug + "#b-" + source
			apitest.WantStatus(t, "select a task in another issue that needs this output",
				f.Serve(waiter.Selection(t, uuid.NewString(), 2,
					map[string]any{"id": "consume", "role": "design", "needs": []string{ref}})), http.StatusOK)
			waiterView := testserver.TaskSettlementFixture{TaskWorkflowRig: waiter.TaskWorkflowRig}
			waiting := func() workflowstore.TaskSlot {
				return apitest.TaskSlotIn(t, waiterView.Workflow(t), "consume")
			}
			var inputRun string
			if row.input {
				inputRun = testserver.TakeGeneratedRolesTask(t, f, apitest.TaskSlotIn(t, f.Workflow(t), "input"))
				writer := f.Worker(t, "session-source")
				f.ReportFor(t, inputRun, input.confirm(t, f, inputRun, writer, input.head), writer, input.published("Published the input"))
				t.Log("input report accepted")
			}
			review := func(task string, facts report.Facts) (string, report.Receipt) {
				t.Helper()
				run := testserver.TakeGeneratedRolesTask(t, f, apitest.TaskSlotIn(t, f.Workflow(t), task))
				worker, binding := f.Worker(t, "session-"+task), uuid.NewString()
				launch := apitest.WantStatus(t, "confirm "+task+" as review of its assigned commit",
					f.Call(t, http.MethodPut, "/runs/"+run+"/launches/1"+apitest.DurableReportBind, f.Daemon, report.Binding{
						TeamRun: f.Team, BindingID: binding, Session: worker.Token, AgentKey: worker.Token, RoleType: "review",
						Repository: apitest.SettlementRepo, PullRequest: out.pull, Revision: out.head, ReadinessRevision: f.LaunchRevision(t, run),
					}), http.StatusOK)
				got := apitest.DecodeBody[report.Confirmation](t, launch)
				if got.Placement == nil || got.Placement.PullRequest != out.pull || got.Placement.Revision != out.head {
					t.Fatalf("%s confirmed the wrong pull or commit: %+v", task, got.Placement)
				}
				t.Logf("%s launched as review of pull %d", task, got.Placement.PullRequest)
				return run, f.ReportFor(t, run, binding, worker, facts)
			}
			facts := report.Facts{Summary: "Checked the assigned work", Commit: head, Verdict: "pass", Body: "{}"}
			if row.roleType != "" {
				facts.Body = ""
			}
			repositoryID, pullID := apitest.TestPullIDs(apitest.SettlementRepo, out.pull)
			pull := report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: out.pull, RepositoryID: repositoryID, PullID: pullID}
			if row.joins {
				facts.PullRequest = &pull
			}
			if row.merges {
				observeSignedFixturePull(t, f.TaskWorkflowRig, apitest.SettlementRepo, out.pull)
			}
			join, receipt := review("join", facts)
			joined := apitest.TaskAttemptIn(t, f.Workflow(t), join)
			if !joined.PassStands || joined.Delivered || joined.RoleType != "review" ||
				inputRun != "" && !slices.Contains(joined.Independent, apitest.TaskAttemptIn(t, f.Workflow(t), inputRun).TaskKey) {
				t.Fatalf("the bound review did not stand independently before merge: %+v", joined)
			}
			t.Logf("join report accepted at %s with result pull %+v", receipt.Commit, receipt.PullRequest)
			if row.joins {
				follow, _ := review("follow", report.Facts{Summary: "Independently reviewed the output", Commit: head, Verdict: "pass", Body: "{}"})
				if checked := apitest.TaskAttemptIn(t, f.Workflow(t), follow); !checked.PassStands || !slices.Contains(checked.Independent, joined.TaskKey) {
					t.Fatalf("the check of the output did not stand independently: %+v", checked)
				}
			}
			var tested report.Receipt
			if row.prunes {
				test := testserver.TakeGeneratedRolesTask(t, f, apitest.TaskSlotIn(t, f.Workflow(t), "test"))
				tester := f.Worker(t, "session-pruning-tester")
				binding := f.ConfirmRevision(t, test, tester, head)
				f.PublishAt(t, head, nil)
				tested = f.ReportFor(t, test, binding, tester, report.Facts{Summary: "Tested the joined output", Commit: head, Verdict: "pass", Body: "{}"})
				if kept := apitest.TaskAttemptIn(t, f.Workflow(t), test); !kept.PassStands || kept.CheckSerial == 0 ||
					!slices.Contains(kept.Independent, joined.TaskKey) {
					t.Fatalf("the test at the joined revision did not use its output pull's passing check set: %+v", kept)
				}
			}
			if slot := waiting(); slot.Ready {
				t.Fatalf("the other issue can take the output before protected merge: %+v", slot)
			}
			before := f.Workflow(t)
			sourceKey := apitest.TaskSlotIn(t, before, source).Key
			duty := func(workflow workflowstore.TaskWorkflow, role string) workflowstore.TaskSlot {
				t.Helper()
				var slots []workflowstore.TaskSlot
				for _, slot := range workflow.Tasks {
					if slot.Role == role && slot.Serves != nil && *slot.Serves == sourceKey && !slot.Cancelled {
						slots = append(slots, slot)
					}
				}
				if len(slots) != 1 || !slots[0].Ready {
					t.Fatalf("want one ready %s for %s, got %+v", role, sourceKey, slots)
				}
				return slots[0]
			}
			mergeSlot := duty(before, "merger")
			retroSlot := duty(before, "retro")
			merger := testserver.TakeGeneratedRolesTask(t, f, mergeSlot)
			mergeWorker := f.Worker(t, "session-merger")
			mergeBinding := out.confirm(t, f, merger, mergeWorker, out.head)
			mergedPull := pull
			mergedPull.MergeCommit = out.merge
			mergeFacts := report.Facts{Summary: "Merged the checked output", Commit: out.head, PullRequest: &mergedPull}
			apitest.RequireRefused(t, f.Submit(t, merger, mergeBinding, mergeWorker, mergeFacts), http.StatusConflict, "RUN_REPORT_CONFLICT")
			t.Log("generated merger confirmed and refused credit before the protected observation")
			if row.joins {
				apitest.WriteHead(t, f.Database, apitest.SettlementRepo, input.pull, input.head, "closed", f.Issue.Key)
				apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, input.pull)
			}
			out.merged(t, f)
			t.Log("protected merge observed")
			if row.prunes {
				computed, err := apidelivery.CheckStatesSettlerComputeForTest(f.Settler, t.Context(), f.Issue.Key)
				if err != nil || len(apidelivery.CheckStatesComputedHeadsForTest(&computed)) != 0 {
					t.Fatalf("compute the post-merge check scope: %v", err)
				}
				if _, err := apidelivery.CheckStatesSettlerPublishForTest(f.Settler, t.Context(), f.Issue.Key, nil, 0, computed); err != nil {
					t.Fatal(err)
				}
				pruned := f.Workflow(t)
				test := apitest.TaskAttemptIn(t, pruned, tested.Run)
				if len(pruned.Checks) != 0 || test.Report == nil || test.Report.ID != tested.ID || !test.PassStands ||
					!slices.Contains(test.Independent, joined.TaskKey) {
					t.Fatalf("pruning the protected output's exact check set discarded the test report's standing: %+v, checks %+v", test, pruned.Checks)
				}
			}
			mergedReport := f.ReportFor(t, merger, mergeBinding, mergeWorker, mergeFacts)
			after := f.Workflow(t)
			sourceRun := join
			if !row.merges {
				sourceRun = inputRun
			}
			if got := apitest.TaskAttemptIn(t, after, sourceRun); !got.Delivered {
				t.Fatalf("protected merge did not deliver the task with merge duty: %+v", got)
			}
			if got := apitest.TaskAttemptIn(t, after, join); got.Delivered != row.merges {
				t.Fatalf("check delivery = %t, want %t for the assigned merge duty", got.Delivered, row.merges)
			}
			if got := apitest.TaskAttemptIn(t, after, merger); got.Delivered || got.Report == nil || got.Report.ID != mergedReport.ID {
				t.Fatalf("generated merger did not retain its report independently of delivery: %+v", got)
			}
			slot := waiting()
			if len(slot.DependencyInputs) != 1 || slot.DependencyInputs[0].Attempt != sourceRun ||
				slot.DependencyInputs[0].Revision != out.merge || !slot.Ready {
				t.Fatalf("the other issue did not receive the exact protected output: %+v", slot)
			}
			apitest.WantStatus(t, "take the released task in the other issue", waiter.Call(t, http.MethodPost,
				"/tasks/"+url.PathEscape(slot.Key)+"/take", waiter.Daemon, map[string]any{
					"team_run": uuid.NewString(), "request_id": uuid.NewString(),
					"readiness_revision": slot.ReadinessRevision, "dependency_inputs": slot.DependencyInputs,
				}), http.StatusOK)
			t.Log("the other issue took the task needing the protected merge")
			offered := duty(after, "retro")
			if offered.Key != retroSlot.Key {
				t.Fatalf("the protected merge replaced its retrospective: %q to %q", retroSlot.Key, offered.Key)
			}
			retro := testserver.TakeGeneratedRolesTask(t, f, offered)
			retroWorker := f.Worker(t, "session-retro")
			retroBinding := out.confirm(t, f, retro, retroWorker, out.head)
			f.ReportFor(t, retro, retroBinding, retroWorker, report.Facts{Summary: "Reviewed the completed workflow"})
			if finished := apitest.TaskAttemptIn(t, f.Workflow(t), retro); !finished.PassStands || finished.Delivered || len(finished.Launches) != 1 {
				t.Fatalf("the one retrospective did not finish as its own task: %+v", finished)
			}
			close := testserver.CloseRig{RouteTour: f.RouteTour, Project: core.LegionProjectOfForTest(f.Issue.Key), Issue: f.Issue.Key, Daemon: f.Daemon}
			requireVerifiedCloseOnce(t, close)
			t.Log("verified close accepted and replayed once")
		})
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
