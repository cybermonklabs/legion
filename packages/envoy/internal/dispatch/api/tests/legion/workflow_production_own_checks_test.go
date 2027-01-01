//go:build testhooks

package legion_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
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

func TestVerifiedTaskCloseRequiresTheArchitectsPassAtTheDeliveredMerge(t *testing.T) {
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
					f.Call(t, http.MethodPost, "/results", architect, apitest.ResultBody(tc.check, "pass", commit, map[string]any{"role": ""})), http.StatusCreated))
			}
			later := strings.Repeat("c", 40)
			apitest.SeedExec(t, f.Database, "record which commits contain the delivered merge", `insert into commit_holds
				(repo, commit_sha, merge_sha, holds, checked_at) values ($1, $2, $4, false, now()), ($1, $3, $4, true, now())`,
				apitest.SettlementRepo, head, later, merge)
			record(head)
			requirePending()
			record(later)
			if standing := apitest.CheckOf(t, apitest.ReadResults(t, f.Handler, f.Issue.Key), tc.check).PassStands; standing.Answer != model.PassStandsYes || standing.Commit != later {
				t.Fatalf("the branch's current pass = %+v, want the later commit %s", standing, later)
			}
			requirePending()

			result := record(merge).Result
			if result.ID == "" || result.CommitSHA != merge || result.Session != architect.Token {
				t.Fatalf("the merge result lacks the architect's evidence: %+v", result)
			}
			requireVerifiedCloseOnce(t, close)
		})
	}
}

func TestVerifiedCloseKeepsOneCheckPerDelivery(t *testing.T) {
	t.Parallel()
	for _, when := range []string{"after_merge", "default_branch"} {
		t.Run(when, func(t *testing.T) {
			t.Parallel()
			f := deliverProductionInput(t, "", map[string]any{"id": "second", "role": "implementer", "merges": true})
			close := testserver.CloseRig{RouteTour: f.RouteTour, Project: core.LegionProjectOfForTest(f.Issue.Key), Issue: f.Issue.Key, Daemon: f.Daemon}
			close.ApproveVerification(t, ":::check{#k1 when=\""+when+"\"}\nThe delivery works at its merge.\n:::\n")
			const firstPull, secondPull = apitest.SettlementPull, apitest.SettlementPull + 1
			first := strings.Repeat("a", 40)
			second := strings.Repeat("c", 40)
			apitest.WriteKnownMergeOnBase(t, f.Database, apitest.SettlementRepo, firstPull, apitest.TaskWorkflowHead, f.Issue.Key, "main", first)
			apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, firstPull)

			f.ServeTaskPullIdentity(apitest.SettlementRepo, secondPull)
			apitest.WriteHead(t, f.Database, apitest.SettlementRepo, secondPull, apitest.LifecycleNextHead, "open", f.Issue.Key)
			apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, secondPull)
			apitest.SeedExec(t, f.Database, "complete the second pull request's attribution", `update pull_request_heads
				set attribution_complete = true where repo = $1 and number = $2`, apitest.SettlementRepo, secondPull)
			worker := f.Worker(t, "session-second-delivery")
			attempt := f.Take(t, "second", f.Team)
			f.ReportFor(t, attempt, f.Confirm(t, attempt, f.Team, worker), worker, report.Facts{
				Summary: "Published the second delivery", Body: "{}", Commit: apitest.LifecycleNextHead,
				PullRequest: &report.ResultPullRequest{Repository: apitest.SettlementRepo, Number: secondPull},
			})
			apitest.WriteKnownMergeOnBase(t, f.Database, apitest.SettlementRepo, secondPull, apitest.LifecycleNextHead, f.Issue.Key, "main", second)
			apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, secondPull)
			for _, task := range []string{"input", "second"} {
				snapshot := f.Workflow(t)
				slot := apitest.TaskSlotIn(t, snapshot, task)
				if !apitest.TaskAttemptIn(t, snapshot, slot.Attempt).Delivered {
					t.Fatalf("fixture did not deliver %s", task)
				}
			}

			passAfterMerge(t, f, "k1", second)
			testserver.WantCloseRefused(t, close.Close(t, close.Daemon, uuid.NewString(), close.Revision(t)), apicode.CloseCheckPending, "k1")

			type checkDelivery struct {
				Check       string `json:"check"`
				Repository  string `json:"repository"`
				PullRequest int    `json:"pull_request"`
				MergeCommit string `json:"merge_commit"`
			}
			type closeState struct {
				Blockers []struct {
					Rule   string          `json:"rule"`
					Checks []checkDelivery `json:"checks"`
				} `json:"blockers"`
			}
			response := apitest.WantStatus(t, "read which delivery the check still blocks", f.Call(t, http.MethodGet, "/close", f.Daemon, nil), http.StatusOK)
			state := apitest.DecodeBody[closeState](t, response)
			want := []checkDelivery{{"k1", apitest.SettlementRepo, firstPull, first}}
			if len(state.Blockers) != 1 || state.Blockers[0].Rule != apicode.CloseCheckPending.Name() || !slices.Equal(state.Blockers[0].Checks, want) {
				t.Fatalf("the close blockers name %+v, want only the unchecked first delivery %+v", state.Blockers, want)
			}

			recordPassAt(t, f, "k1", first, func(w http.ResponseWriter, _ *http.Request) {
				core.WriteJSON(w, http.StatusOK, map[string]any{"status": "behind"})
			})
			requireVerifiedCloseOnce(t, close)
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
