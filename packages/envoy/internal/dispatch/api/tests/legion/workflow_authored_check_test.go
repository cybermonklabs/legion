//go:build testhooks

package legion_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	settler "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestSignedAuthoredCheckSelection(t *testing.T) {
	f, architect, custody := authoredCheckFixture(t)
	id := uuid.NewString()
	doc := uploadAuthoredCheckPlan(t, f, architect, authoredCheckPlan(f.Issue.Key, "protected", false, false))
	selectAuthoredCheckPlan(t, f, architect, custody, id, doc, true, false, false, http.StatusOK)
	if apitest.TaskSlotIn(t, f.Workflow(t), "verify").Ready {
		t.Fatal("authored check became ready before its named delivery")
	}
	draft := uploadAuthoredCheckPlan(t, f, architect, authoredCheckPlan(f.Issue.Key, "protected", true, false))
	refusal := selectAuthoredCheckPlan(t, f, architect, custody, id, draft, true, true, false, http.StatusBadRequest)
	if !strings.Contains(refusal, "cannot attest its implementation input work") {
		t.Fatalf("the post-merge check was refused for a different reason: %s", refusal)
	}
	requireAuthoredCheckSelection(t, f, id, doc.Version.Number, "protected")

	draft = uploadAuthoredCheckPlan(t, f, architect, authoredCheckPlan(f.Issue.Key, "protected", false, true))
	refusal = selectAuthoredCheckPlan(t, f, architect, custody, id, draft, true, false, true, http.StatusBadRequest)
	if !strings.Contains(refusal, "needs exactly one named merger") {
		t.Fatalf("the check with two direct named mergers was refused for a different reason: %s", refusal)
	}
	requireAuthoredCheckSelection(t, f, id, doc.Version.Number, "protected")
}

func TestSignedAuthoredCheckDefaultsOnlyTheOmittedRole(t *testing.T) {
	f, architect, custody := authoredCheckFixture(t)
	reference := "dispatch://" + f.Issue.Key + "/artifact/"
	md := authoredCheckPlan(f.Issue.Key, "protected", false, false)
	md = strings.Replace(md, `#verify role="verify"`, "#verify", 1)
	md += fmt.Sprintf("\n:::plan_task{#explicit role=\"implementer\" needs=%q check=%q}\nVerify with the role the architect selected.\n:::\n",
		reference+"plan-md#b-deliver", reference+"verification-md#b-other")
	doc := uploadAuthoredCheckPlan(t, f, architect, md)
	testserver.AwaitSettled(t, f.Database, doc.Artifact.ID)
	tasks := []map[string]any{
		{"id": "work", "role": "implementer"},
		{"id": "review", "role": "reviewer", "attests": []string{"work"}},
		{"id": "deliver", "role": "merger", "merge_of": "work", "needs": []string{"review"}},
		{"id": "verify", "needs": []string{"deliver", "review"}},
		{"id": "explicit", "role": "implementer", "needs": []string{"deliver"}},
	}
	id := uuid.NewString()
	apitest.WantStatus(t, "select both authored checks through the signed plan writer", f.Call(t, http.MethodPut, "/plans/"+id, architect, map[string]any{
		"source": "owner", "generation": 1, "merge_mode": "explicit", "artifact_id": doc.Artifact.ID, "version": doc.Version.Number,
		"plan_attempt": custody, "architect_session": architect.Token, "tasks": tasks,
	}), http.StatusOK)
	state := apitest.DecodeBody[report.IssueWorkflowSnapshot](t, apitest.WantStatus(t, "read the selected roles", f.Call(t, http.MethodGet, "/workflow", f.Daemon, nil), http.StatusOK))
	if state.Plan == nil || state.Plan.ID != id || len(state.Plan.Tasks) != 5 {
		t.Fatalf("selected plan = %+v, want all five authored tasks", state.Plan)
	}
	for _, want := range []struct{ id, check, role string }{{"verify", "protected", "reviewer"}, {"explicit", "other", "implementer"}} {
		matched := false
		for _, task := range state.Plan.Tasks {
			if task.ID == want.id && task.Role == want.role && task.Check != nil && task.Check.Block == want.check && task.Check.Merger == "deliver" {
				matched = true
			}
		}
		if !matched {
			t.Fatalf("selected plan lost %s on deliver with role %s: %+v", want.check, want.role, state.Plan.Tasks)
		}
	}
}

func TestSignedAuthoredCheckSettlesItsOriginalReceipt(t *testing.T) {
	for _, row := range []struct {
		name, role, afterLaunch, substitute     string
		amended, fail, earlyClose               bool
		rewrite, withdraw, ownAgent, beforeTake bool
		supersession                            string
	}{
		{name: "initial", role: "verify"},
		{name: "amendment", role: "verify", amended: true},
		{name: "omitted_role"},
		{name: "explicit_implementer", role: "implementer"},
		{name: "role_changed_before_the_report", role: "implementer", afterLaunch: "reviewer"},
		{name: "architect_result_on_the_assigned_revision", role: "verify", substitute: "architect"},
		{name: "unassigned_worker_result_on_the_assigned_revision", role: "verify", substitute: "worker"},
		{name: "assigned_result_fails", role: "verify", fail: true},
		{name: "close_waits_for_original_receipt", role: "verify", earlyClose: true},
		{name: "architect_pass_cannot_close_assigned_check", role: "verify", earlyClose: true, substitute: "architect"},
		{name: "unassigned_worker_pass_cannot_close_assigned_check", role: "verify", earlyClose: true, substitute: "worker"},
		{name: "withdrawn_assigned_pass_cannot_close_with_another_actor", role: "verify", earlyClose: true, withdraw: true},
		{name: "rewritten_check_keeps_the_taken_assignment", role: "verify", earlyClose: true, rewrite: true},
		{name: "contributing_agent_cannot_confirm_in_a_fresh_session", role: "verify", earlyClose: true, ownAgent: true},
		{name: "check_blocks_close_before_take_with_another_pending_need", role: "verify", beforeTake: true},
		{name: "superseded_pass_before_initial_settlement", role: "verify", earlyClose: true, supersession: "before_settlement"},
		{name: "superseded_settled_pass_refuses_verified_close", role: "verify", earlyClose: true, supersession: "verified"},
		{name: "superseded_settled_pass_refuses_dashboard_close", role: "verify", earlyClose: true, supersession: "dashboard"},
	} {
		t.Run(row.name, func(t *testing.T) {
			if row.supersession != "" {
				t.Parallel()
			}
			f, architect, custody := authoredCheckFixture(t)
			plan := uuid.NewString()
			check := "protected"
			if row.amended {
				check = ""
			}
			role := row.role
			if role == "" {
				role = "reviewer"
			}
			planFor := func(block, planRole string) apitest.UploadedArtifact {
				t.Helper()
				md := authoredCheckPlan(f.Issue.Key, block, false, false)
				attribute := "#verify"
				if planRole != "" {
					attribute += fmt.Sprintf(" role=%q", planRole)
				}
				if row.beforeTake {
					review := "dispatch://" + f.Issue.Key + "/artifact/plan-md#b-review"
					notes := "dispatch://" + f.Issue.Key + "/artifact/plan-md#b-notes"
					md = strings.Replace(md, review+`"`, review+" "+notes+`"`, 1)
					md += "\n:::plan_task{#notes}\nRecord the notes separately from delivery.\n:::\n"
				}
				return uploadAuthoredCheckPlan(t, f, architect, strings.Replace(md, `#verify role="verify"`, attribute, 1))
			}
			doc := planFor(check, row.role)
			roleAndNeeds := []string{row.role}
			if row.beforeTake {
				roleAndNeeds = append(roleAndNeeds, "notes")
			}
			selectAuthoredCheckPlan(t, f, architect, custody, plan, doc, !row.amended, false, false, http.StatusOK, roleAndNeeds...)
			const repo, number, head, merge = apitest.SettlementRepo, apitest.SettlementPull, apitest.TaskWorkflowHead, apitest.MergeCommit
			base := strings.Repeat("b", 40)
			apitest.SeedExec(t, f.Database, "record protected base", `insert into merge_window_repositories
				(repo, default_branch, base_sha, required_checks, read_at) values ($1, 'main', $2, '{}', now()) on conflict do nothing`, repo, base)
			observe := func(merged bool) delivery.PullRequestHead {
				t.Helper()
				at := testserver.DatabaseNow(t, f.Database.Pool)
				pull := apitest.WithTestPullIDs(delivery.PullRequestHead{Repo: repo, Number: number, HeadSHA: head, HeadRef: "legion/" + f.Issue.Key,
					BaseRef: "main", IssueKey: &f.Issue.Key, AttributionSource: "branch", AttributionComplete: true, State: "open",
					VerifiedHeadRepository: repo, EventAt: &at, CheckedAt: &at})
				if merged {
					pull.State, pull.MergeCommitSHA, pull.MergedAt = "merged", merge, &at
				}
				if err := delivery.UpsertPullRequestHead(t.Context(), f.Database.Pool, api.ServerDepsForTest(f.Served).Events, pull); err != nil {
					t.Fatalf("observe the pull: %v", err)
				}
				return pull
			}
			original := observe(false)
			pull := report.ResultPullRequest{Repository: repo, Number: number, RepositoryID: original.PullRepositoryID, PullID: original.PullRequestID}
			work := takeAuthoredCheckFixtureTask(t, f, "work")
			worker := f.Worker(t, "session-implementer")
			f.ReportFor(t, work, f.ConfirmAt(t, work, worker, head), worker, report.Facts{Summary: "Publish the implementation", Body: "{}", Commit: head, PullRequest: &pull})
			if apitest.TaskSlotIn(t, f.Workflow(t), "deliver").Ready {
				t.Fatal("merger bypassed the independent review")
			}
			review := takeAuthoredCheckFixtureTask(t, f, "review")
			reviewer := f.Worker(t, "session-reviewer")
			f.ReportReview(t, review, f.ConfirmAt(t, review, reviewer, head), reviewer, "pass")
			if row := apitest.TaskAttemptIn(t, f.Workflow(t), review); !row.PassStands || len(row.Independent) != 1 {
				t.Fatalf("the independent review did not stand: %+v", row)
			}
			if row.amended {
				doc = planFor("protected", row.role)
				selectAuthoredCheckPlan(t, f, architect, custody, plan, doc, true, false, false, http.StatusOK, row.role)
			}
			settleAuthoredCheckFixture(t, f)
			deliver := takeAuthoredCheckFixtureTask(t, f, "deliver")
			merger := f.Worker(t, "session-merger")
			binding := f.ConfirmAt(t, deliver, merger, head)
			if slot := apitest.TaskSlotIn(t, f.Workflow(t), "verify"); slot.Ready || len(slot.DependencyInputs) != 0 {
				t.Fatalf("checker could run before protected finalization: %+v", slot)
			}
			observe(true)
			pull.MergeCommit = merge
			f.ReportFor(t, deliver, binding, merger, report.Facts{Summary: "Deliver the reviewed change", Commit: head, PullRequest: &pull})
			if original := apitest.TaskAttemptIn(t, f.Workflow(t), work); !original.Delivered || original.Report == nil ||
				original.Report.Commit != head || original.Report.PullRequest == nil || original.Report.PullRequest.Number != number {
				t.Fatalf("the implementation did not deliver its own original pull and commit: %+v", original)
			}
			requireAuthoredCheckSelection(t, f, plan, doc.Version.Number, "protected", role)
			recordOnly := func(writer testserver.TourCaller, check, commit, expectedRepo, verdict string) apitest.RecordedResult {
				t.Helper()
				f.Github.Answer(http.MethodGet, "/repos/"+repo+"/commits/"+commit, func(w http.ResponseWriter, _ *http.Request) {
					core.WriteJSON(w, http.StatusOK, map[string]any{"sha": commit})
				})
				body := apitest.ResultBody(check, verdict, commit, map[string]any{"negative_control": "Remove the production marker and observe a failed check."})
				delete(body, "role")
				if row.supersession != "" {
					body["run_branch"] = "main"
				}
				result := apitest.DecodeBody[apitest.RecordedResult](t, apitest.WantStatus(t, "record the signed ordinary result", f.Call(t, http.MethodPost, "/results", writer, body), http.StatusCreated))
				if result.Result.Session != writer.Token || result.Result.CommitSHA != commit {
					t.Fatalf("result did not retain the signed actor and tested commit: %+v", result.Result)
				}
				stored := apitest.StoredCommitRepo(t, f.Database, result.Result)
				if expectedRepo != "" && (stored == nil || *stored != expectedRepo) || expectedRepo == "" && stored != nil {
					t.Fatalf("signed result %s at %s has repository %v, want %q", check, commit, stored, expectedRepo)
				}
				return result
			}
			recordAt := func(writer testserver.TourCaller, check, commit, expectedRepo, verdict string) apitest.RecordedResult {
				t.Helper()
				result := recordOnly(writer, check, commit, expectedRepo, verdict)
				settleAuthoredCheckFixture(t, f)
				return result
			}
			if row.beforeTake {
				for _, task := range []string{"notes", "verify"} {
					slot := apitest.TaskSlotIn(t, f.Workflow(t), task)
					if slot.Attempt != "" || task == "verify" && (slot.Ready || len(slot.DependencyInputs) != 0) {
						t.Fatalf("unexpected work before the plan's notes and assigned check are taken: %+v", slot)
					}
				}
				recordAt(architect, "other", merge, "", "pass")
				recordAt(architect, "protected", merge, "", "pass")
				close := testserver.CloseRig{RouteTour: f.RouteTour, Project: core.LegionProjectOfForTest(f.Issue.Key), Issue: f.Issue.Key, Daemon: f.Daemon}
				apitest.RequireRefused(t, close.Close(t, f.Daemon, uuid.NewString(), close.Revision(t)), http.StatusConflict, "CLOSE_CHECK_PENDING")
				return
			}
			attempt := takeAuthoredCheckFixtureTask(t, f, "verify")
			verifier := f.Worker(t, "session-verifier")
			roleType := "reviewing"
			if role == "implementer" {
				roleType = "implementation"
			}
			bind := report.Binding{TeamRun: f.Team, Session: verifier.Token, BindingID: uuid.NewString(), AgentKey: verifier.Token,
				RoleType: roleType, Repository: repo, Revision: merge, ReadinessRevision: f.LaunchRevision(t, attempt)}
			path := "/runs/" + attempt + "/launches/1" + apitest.DurableReportBind
			wrong := bind
			wrong.PullRequest = number
			apitest.WantStatus(t, "refuse a pull assignment for the checker", f.Call(t, http.MethodPut, path, f.Daemon, wrong), http.StatusConflict)
			if row.ownAgent {
				author := bind
				author.BindingID, author.AgentKey = uuid.NewString(), worker.Token
				apitest.RequireRefused(t, f.Call(t, http.MethodPut, path, f.Daemon, author), http.StatusConflict, "RUN_REPORT_CONFLICT")
			}
			confirmed := apitest.DecodeBody[report.Confirmation](t, apitest.WantStatus(t, "confirm the protected checkout", f.Call(t, http.MethodPut, path, f.Daemon, bind), http.StatusOK))
			if place := confirmed.Placement; place == nil || place.PullRequest != 0 || place.Revision != merge || place.RepositoryID != pull.RepositoryID {
				t.Fatalf("checker bound outside the protected checkout: %+v", place)
			}
			if row.afterLaunch != "" {
				draft := planFor("protected", row.afterLaunch)
				selectAuthoredCheckPlan(t, f, architect, custody, plan, draft, true, false, false, http.StatusOK, row.afterLaunch)
				requireAuthoredCheckSelection(t, f, plan, draft.Version.Number, "protected", row.afterLaunch)
				old := apitest.TaskAttemptIn(t, f.Workflow(t), attempt)
				latest := old.LatestLaunch()
				if old.Report != nil || old.Definition.Role != role || latest == nil ||
					latest.Session != verifier.Token || latest.RoleType != roleType || latest.Retired {
					t.Fatalf("the new role overrode the original live binding before its report: %+v", old)
				}
			}
			facts := report.Facts{Summary: "Checked the protected revision", Verdict: "pass"}
			if row.fail {
				facts.Verdict = "fail"
			}
			if role != "verify" {
				facts.Body = "{}"
			}
			wrongReport := facts
			wrongReport.Commit = head
			apitest.RequireRefused(t, f.Submit(t, attempt, bind.BindingID, verifier, wrongReport), http.StatusBadRequest, "RUN_REPORT_INPUT")
			firstReport := apitest.WantStatus(t, "accept the bound check report", f.Submit(t, attempt, bind.BindingID, verifier, facts), http.StatusOK)
			receipt := apitest.DecodeBody[report.Receipt](t, firstReport)
			if receipt.Status != report.Accepted || receipt.Commit != merge || receipt.PullRequest != nil {
				t.Fatalf("accepted report with no commit or pull should retain the protected revision %s: %+v", merge, receipt)
			}
			protected := receipt.Commit
			first := apitest.TaskAttemptIn(t, f.Workflow(t), attempt)
			originalCheck := first.Definition.Check
			originalDelivery := report.CheckDelivery(first.Definition.DependencyInputs)
			if originalCheck == nil || originalCheck.Block != "protected" || originalCheck.ApprovedVersion != 1 ||
				originalDelivery == nil || originalDelivery.Revision != protected || originalDelivery.Repository != repo ||
				originalDelivery.RepositoryID != pull.RepositoryID || originalDelivery.PullRequest != number ||
				originalDelivery.PullID != pull.PullID || originalDelivery.Evidence == "" {
				t.Fatalf("the taken attempt has no original check and protected delivery: %+v", first)
			}
			want := func(decision report.TaskDecision) {
				t.Helper()
				snapshot := f.Workflow(t)
				row := apitest.TaskAttemptIn(t, snapshot, attempt)
				slot := apitest.TaskSlotIn(t, snapshot, "verify")
				if !row.Current || slot.Attempt != attempt || slot.Key != first.TaskKey ||
					row.PlanVersion != first.PlanVersion || row.Report == nil || row.Report.ID != receipt.ID ||
					row.Report.Status != receipt.Status || !row.Report.ForLaunch(f.Issue.Key, attempt, 1, verifier.Token) ||
					row.Decision != decision || row.PassStands != (decision == report.TaskPass) || row.Delivered ||
					row.Definition.Role != role || row.Definition.Check == nil || *row.Definition.Check != *originalCheck {
					t.Fatalf("original receipt %s should be %s at %s on the original live attempt: %+v, slot %+v", receipt.ID, decision, merge, row, slot)
				}
				delivery := report.CheckDelivery(row.Definition.DependencyInputs)
				launch := row.LatestLaunch()
				if delivery == nil || *delivery != *originalDelivery || row.Report.Commit != protected || row.Report.PullRequest != nil ||
					launch == nil || launch.RoleType != roleType || launch.BindingID != "" ||
					launch.Placement == nil || *launch.Placement != *confirmed.Placement {
					t.Fatalf("workflow projection changed the protected placement or exposed the local binding: receipt=%+v delivery=%+v launch=%+v", row.Report, delivery, launch)
				}
				var storedBinding string
				if err := f.Database.Pool.QueryRow(t.Context(), `select binding_id::text from workflow_run_launches
					where issue_key = $1 and run_id = $2 and launch = $3`,
					f.Issue.Key, attempt, receipt.Launch).Scan(&storedBinding); err != nil || storedBinding != bind.BindingID {
					t.Fatalf("saved binding for attempt %s launch %d matches original: %t (%v)", attempt, receipt.Launch, storedBinding == bind.BindingID, err)
				}
			}
			want(report.TaskWaiting)
			var draft apitest.UploadedArtifact
			if !row.earlyClose || row.rewrite {
				selectedRole := row.role
				if row.afterLaunch != "" {
					selectedRole = row.afterLaunch
				}
				draft = planFor("other", selectedRole)
				selectAuthoredCheckPlan(t, f, architect, custody, plan, draft, true, false, false, http.StatusOK, selectedRole)
				requireAuthoredCheckSelection(t, f, plan, draft.Version.Number, "other")
				want(report.TaskWaiting)
			}
			apitest.RequireRefused(t, f.Submit(t, attempt, uuid.NewString(), verifier, facts), http.StatusConflict, "RUN_REPORT_CONFLICT")
			replayed := f.ReportFor(t, attempt, bind.BindingID, verifier, facts)
			if replayed.ID != receipt.ID || replayed.Commit != protected || replayed.PullRequest != nil {
				t.Fatalf("report replay returned %+v, want original %+v", replayed, receipt)
			}
			f.PublishAt(t, protected, nil)
			settleAuthoredCheckFixture(t, f)
			want(report.TaskWaiting)
			if row.supersession != "" {
				f.Github.Answer(http.MethodGet, "/repos/"+repo+"/git/ref/heads/main", func(w http.ResponseWriter, _ *http.Request) {
					core.WriteJSON(w, http.StatusOK, map[string]any{"ref": "refs/heads/main", "object": map[string]any{"sha": protected}})
				})
				recordOnly(architect, "other", protected, "", "pass")
				assigned := recordOnly(verifier, "protected", protected, "", "pass").Result
				close := testserver.CloseRig{RouteTour: f.RouteTour, Project: core.LegionProjectOfForTest(f.Issue.Key), Issue: f.Issue.Key, Daemon: f.Daemon}
				if row.supersession != "before_settlement" {
					settleAuthoredCheckFixture(t, f)
					want(report.TaskPass)
					if state := close.CloseState(t, f.Daemon); len(state.Blockers) != 0 {
						t.Fatalf("the unsuperseded assigned pass must permit verified Close: %+v", state.Blockers)
					}
				}
				replacement := recordOnly(architect, "protected", protected, "", "pass").Result
				request := apitest.SupersessionBody(assigned.ID, "The second measurement repeated the check in the repaired environment.")
				annotated := apitest.DispatchRequest(t, f.Handler, http.MethodPut, "/api/v2/results/"+replacement.ID+"/supersession", request, "bob")
				apitest.WantStatus(t, "an independent reviewer supersedes the assigned pass", annotated, http.StatusOK)
				stands := apitest.CheckOf(t, apitest.ReadResults(t, f.Handler, f.Issue.Key), "protected").PassStands
				if stands.Answer != model.PassStandsYes || !slices.Contains(stands.Results, replacement.ID) || slices.Contains(stands.Results, assigned.ID) {
					t.Fatalf("ordinary check must stand from %s after it supersedes %s at %s: %+v", replacement.ID, assigned.ID, protected, stands)
				}
				if row.supersession == "before_settlement" {
					settleAuthoredCheckFixture(t, f)
					current := apitest.TaskAttemptIn(t, f.Workflow(t), attempt)
					if current.Decision != report.TaskWaiting || current.PassStands || current.Report == nil || current.Report.ID != receipt.ID {
						t.Errorf("initial settlement must leave receipt %s waiting after assigned pass %s was superseded: %+v", receipt.ID, assigned.ID, current)
					}
				}
				tryClose := func() *httptest.ResponseRecorder {
					t.Helper()
					if row.supersession == "dashboard" {
						return apitest.DispatchRequest(t, f.Handler, http.MethodPut, apitest.IssueStatePath(f.Issue.Key), map[string]any{"state": "done"}, "alice")
					}
					return close.Close(t, f.Daemon, uuid.NewString(), close.Revision(t))
				}
				response := tryClose()
				if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "protected") {
					t.Fatalf("%s Close must refuse the superseded assigned pass at %s: HTTP %d %s", row.supersession, protected, response.Code, response.Body)
				}
				requireCode := "CLOSE_CHECK_PENDING"
				if row.supersession == "dashboard" {
					requireCode = "ISSUE_CHECKS_NOT_PASSING"
				}
				apitest.RequireRefused(t, response, http.StatusConflict, requireCode)
				recordAt(verifier, "protected", protected, "", "pass")
				want(report.TaskPass)
				apitest.WantStatus(t, "Close accepts a fresh pass by the assigned checker", tryClose(), http.StatusOK)
				return
			}
			if row.earlyClose {
				close := testserver.CloseRig{RouteTour: f.RouteTour, Project: core.LegionProjectOfForTest(f.Issue.Key), Issue: f.Issue.Key, Daemon: f.Daemon}
				recordAt(architect, "other", protected, "", "pass")
				if row.withdraw {
					apitest.RequireRefused(t, close.Close(t, f.Daemon, uuid.NewString(), close.Revision(t)), http.StatusConflict, "CLOSE_CHECK_PENDING")
					recordAt(verifier, "protected", head, "", "pass")
					want(report.TaskWaiting)
					apitest.RequireRefused(t, close.Close(t, f.Daemon, uuid.NewString(), close.Revision(t)), http.StatusConflict, "CLOSE_CHECK_PENDING")
				}
				recorder := verifier
				switch row.substitute {
				case "architect":
					recorder = architect
				case "worker":
					recorder = worker
				}
				result := recordOnly(recorder, "protected", protected, "", "pass")
				want(report.TaskWaiting)
				t.Logf("RAN stored signed pass %s before the original receipt %s settled", result.Result.ID, receipt.ID)
				apitest.RequireRefused(t, close.Close(t, f.Daemon, uuid.NewString(), close.Revision(t)), http.StatusConflict, "CLOSE_CHECK_PENDING")
				want(report.TaskWaiting)
				if row.substitute != "" {
					settleAuthoredCheckFixture(t, f)
					want(report.TaskWaiting)
					recordOnly(verifier, "protected", protected, "", "pass")
				}
				settleAuthoredCheckFixture(t, f)
				want(report.TaskPass)
				if row.withdraw {
					serial := apitest.TaskAttemptIn(t, f.Workflow(t), attempt).CheckSerial
					retractAuthoredFixtureResult(t, f, verifier, result.Result.ID)
					recordAt(architect, "protected", protected, "", "pass")
					want(report.TaskPass)
					if serial == 0 || apitest.TaskAttemptIn(t, f.Workflow(t), attempt).CheckSerial != serial {
						t.Fatal("withdrawing the assigned result changed the stored receipt's settlement serial")
					}
					apitest.RequireRefused(t, close.Close(t, f.Daemon, uuid.NewString(), close.Revision(t)), http.StatusConflict, "CLOSE_CHECK_PENDING")
					recordAt(verifier, "protected", protected, "", "pass")
					want(report.TaskPass)
				}
				request, revision := uuid.NewString(), close.Revision(t)
				first := apitest.WantStatus(t, "verify Close after the original assigned receipt settles",
					close.Close(t, f.Daemon, request, revision), http.StatusOK)
				replay := apitest.WantStatus(t, "replay the original verified Close",
					close.Close(t, f.Daemon, request, revision), http.StatusOK)
				if first.Body.String() != replay.Body.String() {
					t.Fatalf("verified Close replay changed the persisted receipt: first %s, replay %s", first.Body, replay.Body)
				}
				var closed int
				if err := f.Database.Pool.QueryRow(t.Context(), `select count(*) from events where issue_key = $1
					and type = 'issue.closed' and payload->'close'->>'disposition' = 'verified'`,
					f.Issue.Key).Scan(&closed); err != nil || closed != 1 {
					t.Fatalf("expected one verified Close event, got %d (%v)", closed, err)
				}
				return
			}
			recordAt(verifier, "protected", head, "", "pass")
			want(report.TaskWaiting)
			const foreignRepo = "acme/other"
			foreignPull := apitest.SettlementPull + 1
			apitest.LinkPullRequests(t, f.Handler, f.Issue.Key, fmt.Sprintf("https://github.com/%s/pull/%d", foreignRepo, foreignPull))
			apitest.WriteHead(t, f.Database, foreignRepo, foreignPull, protected, "open", "")
			apitest.VerifyFixturePullRepository(t, f.Database, foreignRepo, foreignPull)
			recordAt(verifier, "protected", protected, foreignRepo, "pass")
			want(report.TaskWaiting)
			apitest.WriteHead(t, f.Database, foreignRepo, foreignPull, strings.Repeat("d", 40), "open", "")
			recordAt(verifier, "other", protected, "", "pass")
			requireAuthoredCheckSelection(t, f, plan, draft.Version.Number, "other")
			want(report.TaskWaiting)
			switch row.substitute {
			case "architect":
				recordAt(architect, "protected", protected, "", "pass")
				want(report.TaskWaiting)
			case "worker":
				recordAt(worker, "protected", protected, "", "pass")
				want(report.TaskWaiting)
			}
			if row.fail {
				failure := recordAt(verifier, "protected", protected, "", "fail").Result
				f.RequireStoredDecision(t, receipt.ID, string(report.TaskFail))
				settleAuthoredCheckFixture(t, f)
				f.RequireStoredDecision(t, receipt.ID, string(report.TaskFail))
				snapshot := f.Workflow(t)
				preserved := apitest.TaskAttemptIn(t, snapshot, work)
				checker := apitest.TaskAttemptIn(t, snapshot, attempt)
				if !preserved.Delivered || preserved.Report == nil || preserved.Report.PullRequest == nil ||
					preserved.Report.PullRequest.Number != number || checker.Report == nil || checker.Report.ID != receipt.ID ||
					checker.TestedCommit != protected || checker.Delivered || len(snapshot.FailureRounds) != 0 {
					t.Fatalf("assigned failure changed original delivery, receipt or work: producer=%+v checker=%+v rounds=%+v", preserved, checker, snapshot.FailureRounds)
				}
				notices := slices.DeleteFunc(taskNoticeDeliveries(t, f), func(n taskNoticeDelivery) bool {
					return !strings.Contains(n.Body, failure.ID)
				})
				if len(notices) != 1 || notices[0].Target != "session:"+architect.Token ||
					notices[0].Type != "message.created" || !strings.Contains(notices[0].Body, protected) ||
					!strings.Contains(notices[0].Body, "`protected`") {
					t.Fatalf("result %s sent %+v, want one notice naming the check and protected commit to %s", failure.ID, notices, architect.Token)
				}
				requireIgnoredAuthoredVerdict(t, firstReport)
				return
			}
			exact := recordAt(verifier, "protected", protected, "", "pass").Result
			if exact.EventSeq == nil {
				t.Fatalf("the exact ordinary result %s has no recorded event", exact.ID)
			}
			want(report.TaskPass)
			requireIgnoredAuthoredVerdict(t, firstReport)
			settleAuthoredCheckFixture(t, f)
			want(report.TaskPass)
			var accepted, acceptedSeq, earlierWakes, settlements, settledSeq int64
			if err := f.Database.Pool.QueryRow(t.Context(), `
				with accepted as (
					select seq, payload->>'receipt' as receipt from events
					where issue_key = $1 and type = 'workflow.report.accepted' and payload->>'run' = $2
				), task_wakes as (
					select seq, actor->>'kind' = 'system' and actor->>'id' = $5 as check_settler from events
					where issue_key = $1 and type = 'workflow.task.changed' and payload->>'task' = 'verify'
				)
				select (select count(*) from accepted),
					coalesce((select min(seq) from accepted where receipt = $3), 0),
					count(*) filter (where seq > (select min(seq) from accepted) and seq < $4),
					count(*) filter (where seq > $4 and check_settler),
					coalesce(min(seq) filter (where seq > $4 and check_settler), 0)
				from task_wakes`, f.Issue.Key, attempt, receipt.ID, *exact.EventSeq, model.CheckStatesActor.ID).
				Scan(&accepted, &acceptedSeq, &earlierWakes, &settlements, &settledSeq); err != nil {
				t.Fatal(err)
			}
			if accepted != 1 || acceptedSeq <= 0 || acceptedSeq >= *exact.EventSeq || settlements != 1 || settledSeq <= *exact.EventSeq {
				t.Fatalf("original receipt %s: %d accepted events (matching seq %d), %d task wakes before result seq %d, %d settlement wakes starting at seq %d",
					receipt.ID, accepted, acceptedSeq, earlierWakes, *exact.EventSeq, settlements, settledSeq)
			}
			t.Logf("selected plan %s v%d names other; original receipt %s on protected: acceptance event %d, %d earlier task wakes, exact result event %d, one settlement event %d",
				plan, draft.Version.Number, receipt.ID, acceptedSeq, earlierWakes, *exact.EventSeq, settledSeq)
			retractAuthoredFixtureResult(t, f, verifier, exact.ID)
			want(report.TaskPass)
		})
	}
}

func retractAuthoredFixtureResult(t *testing.T, f testserver.TaskSettlementFixture, verifier testserver.TourCaller, id string) {
	t.Helper()
	route := *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodPut, Pattern: "/api/v2/results/{id}/state"}})
	withdrawal := f.Serve(f.Request(t, route, testserver.TourRequest{As: verifier, Path: map[string]string{"id": id}, Body: map[string]any{
		"state": "retracted", "reason": "The run omitted a failure control.", "actor": map[string]string{"kind": "session", "id": verifier.Token},
	}}, ""))
	apitest.WantStatus(t, "withdraw the ordinary result", withdrawal, http.StatusOK)
	if row, found := apitest.StoredRetraction(t, f.Database, id); !found || row.Session != verifier.Token {
		t.Fatalf("withdrawal did not stand independently of settlement: %+v", row)
	}
}

func requireIgnoredAuthoredVerdict(t *testing.T, response *httptest.ResponseRecorder) {
	t.Helper()
	if got := apitest.DecodeBody[map[string]any](t, response)["notice"]; got != core.TesterVerdictNotice {
		t.Fatalf("the authored report responds with notice %q, want %q", got, core.TesterVerdictNotice)
	}
}

func authoredCheckFixture(t *testing.T) (testserver.TaskSettlementFixture, testserver.TourCaller, string) {
	t.Helper()
	f := testserver.NewTaskSettlementFixture(t)
	close := testserver.CloseRig{RouteTour: f.RouteTour, Project: core.LegionProjectOfForTest(f.Issue.Key), Issue: f.Issue.Key, Daemon: f.Daemon}
	apitest.PublishGatedSteps(t, f.Handler, close.Project, []string{model.GatedStepCriteria})
	requirement := "dispatch://" + f.Issue.Key + "/spec#b-outcome"
	spec := apitest.UploadDocument(t, f.Handler, "/api/v1/issues/"+f.Issue.Key, "spec.md", ":::requirement{#outcome}\nThe protected delivery serves the goal.\n:::\n")
	testserver.AwaitSettled(t, f.Database, spec.Artifact.ID)
	apitest.ApproveVersion(t, f.Handler, spec.Artifact.ID, "alice", spec.Version.Number)
	attributes := fmt.Sprintf("when=\"after_merge\" serves=%q", requirement)
	close.ApproveVerification(t, apitest.CheckStatesBlock("protected", attributes, "Check the protected delivery.")+
		"\n"+apitest.CheckStatesBlock("other", attributes, "Check the same requirement independently."))
	testserver.ActivateTaskTeamRun(t, f.TaskWorkflowRig, f.Team)
	architect := f.Worker(t, "session-architect")
	state := apitest.DecodeBody[report.IssueWorkflowSnapshot](t, apitest.WantStatus(t, "read architect custody", f.Call(t, http.MethodGet, "/workflow", f.Daemon, nil), http.StatusOK))
	custody := state.PlanCustody
	if custody == nil || custody.Attempt == "" {
		t.Fatalf("the signed architect has no plan custody: %+v", custody)
	}
	apitest.WantStatus(t, "bind the signed architect", f.Call(t, http.MethodPut, "/runs/"+custody.Attempt+"/launches/1"+apitest.DurableReportBind, f.Daemon,
		report.Binding{TeamRun: f.Team, Session: architect.Token, AgentKey: architect.Token, BindingID: uuid.NewString(), ReadinessRevision: custody.ReadinessRevision}), http.StatusOK)
	return f, architect, custody.Attempt
}

func uploadAuthoredCheckPlan(t *testing.T, f testserver.TaskSettlementFixture, architect testserver.TourCaller, markdown string) apitest.UploadedArtifact {
	t.Helper()
	const routePath = "/api/v1/issues/{key}/artifacts"
	path := "/api/v1/issues/" + f.Issue.Key + "/artifacts"
	route := *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodPost, Pattern: routePath}})
	uploaded := f.Serve(f.Request(t, route, testserver.TourRequest{As: architect, Path: map[string]string{"key": f.Issue.Key}, Body: map[string]any{
		"name": "plan.md", "content": markdown, "precondition": apitest.UploadBaseNamed(t, f.Handler, path, "plan.md"),
	}}, ""))
	return apitest.DecodeBody[apitest.UploadedArtifact](t, apitest.WantStatus(t, "the current architect publishes the plan document", uploaded, http.StatusCreated))
}

func requireAuthoredCheckSelection(t *testing.T, f testserver.TaskSettlementFixture, id string, version int, check string, role ...string) {
	t.Helper()
	state := apitest.DecodeBody[report.IssueWorkflowSnapshot](t, apitest.WantStatus(t, "read the selected plan", f.Call(t, http.MethodGet, "/workflow", f.Daemon, nil), http.StatusOK))
	if state.Plan == nil || state.Plan.ID != id || state.Plan.Version == nil || *state.Plan.Version != version {
		t.Fatalf("expected selected plan %s v%d: %+v", id, version, state.Plan)
	}
	for _, task := range state.Plan.Tasks {
		if task.ID == "verify" && task.Check != nil && task.Check.Block == check && task.Check.ApprovedVersion == 1 &&
			task.Check.Reference == "dispatch://"+f.Issue.Key+"/artifact/verification-md#b-"+check && task.Check.Merger == "deliver" &&
			(len(role) == 0 || task.Role == role[0]) {
			return
		}
	}
	t.Fatalf("selected plan %s v%d does not name check %s on deliver: %+v", id, version, check, state.Plan.Tasks)
}

func authoredCheckPlan(issue, check string, attests, twoMergers bool) string {
	md := ":::plan_task{#work}\nImplement.\n:::\n\n:::plan_task{#review}\nReview independently.\n:::\n\n" +
		":::plan_task{#deliver merge_of=\"work\"}\nDeliver.\n:::\n"
	if check == "" {
		return md
	}
	base := "dispatch://" + issue + "/artifact/"
	needs := base + "plan-md#b-deliver " + base + "plan-md#b-review"
	if twoMergers {
		md += "\n:::plan_task{#side-work}\nImplement the second change.\n:::\n\n" +
			":::plan_task{#side-delivery merge_of=\"side-work\"}\nDeliver the second change.\n:::\n"
		needs += " " + base + "plan-md#b-side-delivery"
	}
	md += fmt.Sprintf("\n:::plan_task{#verify role=\"verify\" needs=%q check=%q", needs, base+"verification-md#b-"+check)
	if attests {
		md += fmt.Sprintf(" attests=%q", base+"plan-md#b-work")
	}
	return md + "}\nVerify.\n:::\n"
}

func selectAuthoredCheckPlan(t *testing.T, f testserver.TaskSettlementFixture, architect testserver.TourCaller, custody, id string, doc apitest.UploadedArtifact, verify, attests, twoMergers bool, want int, role ...string) string {
	t.Helper()
	testserver.AwaitSettled(t, f.Database, doc.Artifact.ID)
	tasks := []map[string]any{
		{"id": "work", "role": "implementer"},
		{"id": "review", "role": "reviewer", "attests": []string{"work"}},
		{"id": "deliver", "role": "merger", "merge_of": "work", "needs": []string{"review"}},
	}
	if twoMergers {
		tasks = append(tasks, map[string]any{"id": "side-work", "role": "implementer"},
			map[string]any{"id": "side-delivery", "role": "merger", "merge_of": "side-work"})
	}
	if verify {
		needs := []string{"deliver", "review"}
		if twoMergers {
			needs = append(needs, "side-delivery")
		}
		if len(role) > 1 {
			for _, prerequisite := range role[1:] {
				tasks = append(tasks, map[string]any{"id": prerequisite, "role": "reviewer"})
				needs = append(needs, prerequisite)
			}
		}
		checker := map[string]any{"id": "verify", "role": "verify", "type": "reviewing", "needs": needs}
		if len(role) != 0 && role[0] != "verify" {
			delete(checker, "type")
			if role[0] == "" {
				delete(checker, "role")
			} else {
				checker["role"] = role[0]
			}
		}
		if attests {
			checker["attests"] = []string{"work"}
		}
		tasks = append(tasks, checker)
	}
	response := f.Call(t, http.MethodPut, "/plans/"+id, architect, map[string]any{
		"source": "owner", "generation": 1, "merge_mode": "explicit", "artifact_id": doc.Artifact.ID, "version": doc.Version.Number,
		"plan_attempt": custody, "architect_session": architect.Token, "tasks": tasks,
	})
	return apitest.WantStatus(t, "select the signed plan", response, want).Body.String()
}

func takeAuthoredCheckFixtureTask(t *testing.T, f testserver.TaskSettlementFixture, id string) string {
	t.Helper()
	slot := apitest.TaskSlotIn(t, f.Workflow(t), id)
	grant := apitest.DecodeBody[report.TaskGrant](t, apitest.WantStatus(t, "take "+id,
		f.Call(t, http.MethodPost, "/tasks/"+url.PathEscape(slot.Key)+"/take", f.Daemon, report.TaskTake{
			TeamRun: f.Team, RequestID: uuid.NewString(), ReadinessRevision: slot.ReadinessRevision, DependencyInputs: slot.DependencyInputs,
		}), http.StatusOK))
	if grant.Attempt == "" || grant.Task != slot.Key {
		t.Fatalf("wrong grant for %s: %+v", id, grant)
	}
	return grant.Attempt
}

func settleAuthoredCheckFixture(t *testing.T, f testserver.TaskSettlementFixture) {
	t.Helper()
	if _, err := settler.CheckStatesSettlerSettleRoundForTest(f.Settler, t.Context(), f.Issue.Key); err != nil {
		t.Fatalf("settle the workflow: %v", err)
	}
}
