//go:build testhooks

package workflow_test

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
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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
		renameMerger, ancestorClose             bool
		fixAfterFail                            bool
	}{
		{name: "initial", role: "verify"},
		{name: "amendment", role: "verify", amended: true},
		{name: "omitted_role"},
		{name: "explicit_implementer", role: "implementer"},
		{name: "role_changed_before_the_report", role: "implementer", afterLaunch: "reviewer"},
		{name: "architect_result_on_the_assigned_revision", role: "verify", substitute: "architect"},
		{name: "unassigned_worker_result_on_the_assigned_revision", role: "verify", substitute: "worker"},
		{name: "assigned_result_fails", role: "verify", fail: true},
		{name: "assigned_failure_holds_its_check_and_starts_the_fix", role: "verify", fail: true, fixAfterFail: true},
		{name: "close_waits_for_original_receipt", role: "verify", earlyClose: true},
		{name: "architect_pass_cannot_close_assigned_check", role: "verify", earlyClose: true, substitute: "architect"},
		{name: "unassigned_worker_pass_cannot_close_assigned_check", role: "verify", earlyClose: true, substitute: "worker"},
		{name: "withdrawn_assigned_pass_cannot_close_with_another_actor", role: "verify", earlyClose: true, withdraw: true},
		{name: "rewritten_check_keeps_the_taken_assignment", role: "verify", earlyClose: true, rewrite: true},
		{name: "contributing_agent_cannot_confirm_in_a_fresh_session", role: "verify", earlyClose: true, ownAgent: true},
		{name: "check_blocks_close_before_take_with_another_pending_need", role: "verify", beforeTake: true},
		{name: "renamed_merger_keeps_the_original_pending_assignment", role: "verify", earlyClose: true, renameMerger: true},
		{name: "ancestor_verification_keeps_the_original_pending_assignment", role: "verify", earlyClose: true, ancestorClose: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			var ancestor string
			var ancestorVerification apitest.UploadedArtifact
			var prepare []func(testserver.TaskSettlementFixture)
			if row.ancestorClose {
				prepare = append(prepare, func(f testserver.TaskSettlementFixture) {
					ancestor, ancestorVerification = prepareAuthoredCheckAncestor(t, f)
				})
			}
			f, architect, custody := authoredCheckFixture(t, prepare...)
			assignmentIssue, assignmentBlock, approvedVersion := f.Issue.Key, "protected", 1
			if row.ancestorClose {
				assignmentIssue, assignmentBlock, approvedVersion = ancestor, "ancestor-protected", ancestorVerification.Version.Number
			}
			assignmentRef := "dispatch://" + assignmentIssue + "/artifact/verification-md#b-" + assignmentBlock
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
				if row.ancestorClose {
					md = strings.Replace(md, "dispatch://"+f.Issue.Key+"/artifact/verification-md#b-"+block, assignmentRef, 1)
				}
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
			if row.ancestorClose {
				selected := selectedAuthoredAssignment(t, f, plan, doc.Version.Number)
				if selected.Issue != ancestor || selected.Artifact != ancestorVerification.Artifact.ID || selected.Block != assignmentBlock ||
					selected.Reference != assignmentRef || selected.ApprovedVersion != approvedVersion || selected.BlockVersion != approvedVersion ||
					selected.Words == "" || selected.Merger != "deliver" {
					t.Fatalf("signed plan did not select the ancestor's exact approved check: %+v", selected)
				}
			} else {
				requireAuthoredCheckSelection(t, f, plan, doc.Version.Number, "protected", role)
			}
			recordSigned := func(writer testserver.TourCaller, check, commit, verdict string) apitest.RecordedResult {
				t.Helper()
				f.Github.Answer(http.MethodGet, "/repos/"+repo+"/commits/"+commit, func(w http.ResponseWriter, _ *http.Request) {
					core.WriteJSON(w, http.StatusOK, map[string]any{"sha": commit})
				})
				body := apitest.ResultBody(check, verdict, commit, map[string]any{"negative_control": "Remove the production marker and observe a failed check."})
				delete(body, "role")
				result := apitest.DecodeBody[apitest.RecordedResult](t, apitest.WantStatus(t, "record the signed ordinary result", f.Call(t, http.MethodPost, "/results", writer, body), http.StatusCreated))
				if result.Result.ID == "" || result.Result.Session != writer.Token || result.Result.CommitSHA != commit || result.Result.Verdict != verdict {
					t.Fatalf("result did not retain the signed actor, verdict and tested commit: %+v", result.Result)
				}
				return result
			}
			recordOnly := func(writer testserver.TourCaller, check, commit, expectedRepo, verdict string) apitest.RecordedResult {
				t.Helper()
				result := recordSigned(writer, check, commit, verdict)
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
			if originalCheck == nil || originalCheck.Issue != assignmentIssue || originalCheck.Block != assignmentBlock ||
				originalCheck.Reference != assignmentRef || originalCheck.ApprovedVersion != approvedVersion || originalCheck.Merger != "deliver" ||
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
			if !row.fixAfterFail && (!row.earlyClose || row.rewrite) {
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
			if row.renameMerger || row.ancestorClose {
				requireAuthoredProtectedFinalization(t, f, originalDelivery.Evidence, repo, number, head, protected)
				close := testserver.CloseRig{RouteTour: f.RouteTour, Project: core.LegionProjectOfForTest(f.Issue.Key), Issue: f.Issue.Key, Daemon: f.Daemon}
				recordAt(architect, "other", protected, "", "pass")
				localPass := recordAt(architect, "protected", protected, "", "pass").Result
				want(report.TaskWaiting)
				if row.renameMerger {
					requireCloseAwaitingOnlyAuthoredAssignment(t, close, assignmentBlock, repo, number, protected)
					before := apitest.TaskSlotIn(t, f.Workflow(t), "deliver")
					const renamed = "deliver-renamed"
					md := authoredCheckPlan(f.Issue.Key, "protected", false, false)
					md = strings.Replace(md, `{#deliver `, `{#deliver-renamed `, 1)
					md = strings.Replace(md, "plan-md#b-deliver ", "plan-md#b-deliver-renamed ", 1)
					updated := uploadAuthoredCheckPlan(t, f, architect, md)
					transferAuthoredFixtureMerger(t, f, architect, custody, plan, updated, renamed)
					selected := selectedAuthoredAssignment(t, f, plan, updated.Version.Number)
					expected := *originalCheck
					expected.Merger = renamed
					if selected != expected {
						t.Fatalf("the transfer changed more than the selected check's named merger: %+v, want %+v", selected, expected)
					}
					snapshot := f.Workflow(t)
					after := apitest.TaskSlotIn(t, snapshot, renamed)
					if before.Key == "" || before.Key != originalDelivery.TaskKey || after.Key != before.Key ||
						after.Attempt != before.Attempt || after.Cancelled || !apitest.TaskAttemptIn(t, snapshot, work).Delivered {
						t.Fatalf("the transfer did not retain the original merger slot and delivered work: before %+v, after %+v", before, after)
					}
					want(report.TaskWaiting)
					t.Logf("RAN signed merger transfer deliver -> %s of slot %s, original receipt %s still assigned to %s, outside result %s at %s", renamed, after.Key, receipt.ID, originalCheck.Merger, localPass.ID, protected)
				} else {
					qualified := fmt.Sprintf("%s@v%d", assignmentRef, approvedVersion)
					outside := recordSigned(architect, qualified, protected, "pass").Result
					if outside.IssueKey != f.Issue.Key || outside.CheckIssueKey != ancestor || outside.CheckArtifactID != ancestorVerification.Artifact.ID ||
						outside.CheckBlockID != assignmentBlock || outside.CheckVersion != originalCheck.BlockVersion || outside.CheckSHA256 != originalCheck.Words {
						t.Fatalf("the signed child result did not retain its exact ancestor check identity: %+v, want %+v", outside, originalCheck)
					}
					var recordedOnAncestor bool
					if err := f.Database.Pool.QueryRow(t.Context(), `select exists (
						select 1 from events where issue_key = $1 and type = 'result.recorded'
						and payload->>'result_id' = $2 and payload->>'issue' = $3 and payload->>'check_issue' = $1
						and payload->>'check_version' = $4::integer::text)`, ancestor, outside.ID, f.Issue.Key, originalCheck.BlockVersion).
						Scan(&recordedOnAncestor); err != nil || !recordedOnAncestor {
						t.Fatalf("the ancestor's event history did not record the child's exact result %s: %t (%v)", outside.ID, recordedOnAncestor, err)
					}
					settleAuthoredCheckFixture(t, f)
					want(report.TaskWaiting)
					t.Logf("RAN signed child result %s against %s at %s, original checker receipt %s still waiting", outside.ID, qualified, protected, receipt.ID)
				}
				requireCloseAwaitingOnlyAuthoredAssignment(t, close, assignmentBlock, repo, number, protected)
				want(report.TaskWaiting)
				if row.ancestorClose {
					qualified := fmt.Sprintf("%s@v%d", assignmentRef, approvedVersion)
					assigned := recordSigned(verifier, qualified, protected, "pass").Result
					settleAuthoredCheckFixture(t, f)
					want(report.TaskPass)
					serial := apitest.TaskAttemptIn(t, f.Workflow(t), attempt).CheckSerial
					retractAuthoredFixtureResult(t, f, verifier, assigned.ID)
					want(report.TaskPass)
					requireCloseAwaitingOnlyAuthoredAssignment(t, close, assignmentBlock, repo, number, protected)
					if serial == 0 || apitest.TaskAttemptIn(t, f.Workflow(t), attempt).CheckSerial != serial {
						t.Fatal("withdrawing the ancestor result changed the original receipt's settlement serial")
					}
					fresh := recordSigned(verifier, qualified, protected, "pass").Result
					if fresh.ID == assigned.ID {
						t.Fatal("the fresh pass reused the withdrawn result")
					}
					settleAuthoredCheckFixture(t, f)
				} else {
					recordAt(verifier, "protected", protected, "", "pass")
				}
				want(report.TaskPass)
				requireAuthoredVerifiedClose(t, f, close)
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
				requireAuthoredVerifiedClose(t, f, close)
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
			if row.fixAfterFail {
				requireAuthoredCheckSelection(t, f, plan, doc.Version.Number, "protected")
			} else {
				requireAuthoredCheckSelection(t, f, plan, draft.Version.Number, "other")
			}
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
				if row.fixAfterFail {
					requireFailedAuthoredCheckHoldsAndFixStarts(t, f, architect, custody, plan, attempt, bind.BindingID, receipt.ID, protected, failure.ID)
				}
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

func requireAuthoredVerifiedClose(t *testing.T, f testserver.TaskSettlementFixture, close testserver.CloseRig) {
	t.Helper()
	request, revision := uuid.NewString(), close.Revision(t)
	first := apitest.WantStatus(t, "verify Close after the original assigned receipt settles",
		close.Close(t, close.Daemon, request, revision), http.StatusOK)
	replay := apitest.WantStatus(t, "replay the original verified Close",
		close.Close(t, close.Daemon, request, revision), http.StatusOK)
	if first.Body.String() != replay.Body.String() {
		t.Fatalf("verified Close replay changed the persisted receipt: first %s, replay %s", first.Body, replay.Body)
	}
	var count int
	var winning string
	if err := f.Database.Pool.QueryRow(t.Context(), `select count(*), coalesce(min(payload->'close'->>'request_id'), '') from events
		where issue_key = $1 and type = 'issue.closed' and payload->'close'->>'disposition' = 'verified'`, f.Issue.Key).
		Scan(&count, &winning); err != nil || count != 1 || winning != request {
		t.Fatalf("expected one verified Close event for %s, got %d and winning key %s (%v)", request, count, winning, err)
	}
	t.Logf("RAN winning verified Close %s replayed byte for byte at requested revision %d", request, revision)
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

func requireFailedAuthoredCheckHoldsAndFixStarts(t *testing.T, f testserver.TaskSettlementFixture, architect testserver.TourCaller,
	custody, plan, attempt, binding, receipt, protected, defect string,
) {
	t.Helper()
	noRetake := func(when string, take bool) {
		t.Helper()
		slot := apitest.TaskSlotIn(t, f.Workflow(t), "verify")
		if slot.Ready {
			t.Errorf("%s: the failed assigned check %s is ready to take again on the unchanged protected delivery %s: %+v", when, attempt, protected, slot)
		}
		if take {
			response := f.Call(t, http.MethodPost, "/tasks/"+url.PathEscape(slot.Key)+"/take", f.Daemon, report.TaskTake{
				TeamRun: f.Team, RequestID: uuid.NewString(), ReadinessRevision: slot.ReadinessRevision, DependencyInputs: slot.DependencyInputs,
			})
			if response.Code == http.StatusOK {
				t.Errorf("%s: the daemon took the failed assigned check %s again on the unchanged protected delivery %s: %s", when, attempt, protected, response.Body)
			}
		}
		var attempts []string
		for _, a := range f.Workflow(t).Attempts {
			if a.TaskKey == slot.Key {
				attempts = append(attempts, a.ID)
			}
		}
		if !slices.Equal(attempts, []string{attempt}) {
			t.Errorf("%s: the assigned check has attempts %v, want only the original failed attempt %s", when, attempts, attempt)
		}
		f.RequireStoredDecision(t, receipt, string(report.TaskFail))
	}
	noRetake("while the checker's launch holds the slot", false)
	key := apitest.TaskSlotIn(t, f.Workflow(t), "verify").Key
	closed := testserver.CloseReportedTask(t, f, url.PathEscape(key), attempt)
	ended := slices.Clone(closed.Launches)
	ended[0].BindingID = binding
	apitest.WantStatus(t, "release the failed checker's slot with its exact launch end", f.Call(t, http.MethodPost, "/tasks/"+url.PathEscape(key)+"/release/open", f.Daemon, map[string]any{
		"team_run": f.Team, "release_id": closed.ReleaseID, "ended": ended,
	}), http.StatusOK)
	noRetake("after the daemon released the checker's slot", true)

	markdown := authoredCheckPlan(f.Issue.Key, "protected", false, false) +
		fmt.Sprintf("\n:::plan_task{#fix fixes_defect=%q}\nRepair the defect that the assigned check found.\n:::\n", defect) +
		"\n:::plan_task{#fix-review}\nReview the repair independently.\n:::\n" +
		"\n:::plan_task{#fix-deliver merge_of=\"fix\"}\nDeliver the repair.\n:::\n"
	doc := uploadAuthoredCheckPlan(t, f, architect, markdown)
	testserver.AwaitSettled(t, f.Database, doc.Artifact.ID)
	tasks := []map[string]any{
		{"id": "work", "role": "implementer"},
		{"id": "review", "role": "reviewer", "attests": []string{"work"}},
		{"id": "deliver", "role": "merger", "merge_of": "work", "needs": []string{"review"}},
		{"id": "verify", "role": "verify", "type": "reviewing", "needs": []string{"deliver", "review"}},
		{"id": "fix", "role": "implementer", "fixes_defect": defect},
		{"id": "fix-review", "role": "reviewer", "attests": []string{"fix"}},
		{"id": "fix-deliver", "role": "merger", "merge_of": "fix", "needs": []string{"fix-review"}},
	}
	apitest.WantStatus(t, "select the architect's signed fix of the failed result", f.Call(t, http.MethodPut, "/plans/"+plan, architect, map[string]any{
		"source": "owner", "generation": 1, "merge_mode": "explicit", "artifact_id": doc.Artifact.ID, "version": doc.Version.Number,
		"plan_attempt": custody, "architect_session": architect.Token, "tasks": tasks,
	}), http.StatusOK)
	requireAuthoredCheckSelection(t, f, plan, doc.Version.Number, "protected")
	state := apitest.DecodeBody[report.IssueWorkflowSnapshot](t, apitest.WantStatus(t, "read the selected fix", f.Call(t, http.MethodGet, "/workflow", f.Daemon, nil), http.StatusOK))
	if state.Plan == nil || !slices.ContainsFunc(state.Plan.Tasks, func(task report.PlanTask) bool {
		return task.ID == "fix" && task.FixesDefect == defect
	}) {
		t.Fatalf("the selected plan does not bind fix to the failed result %s: %+v", defect, state.Plan)
	}
	snapshot := f.Workflow(t)
	if fix := apitest.TaskSlotIn(t, snapshot, "fix"); !fix.Ready || fix.Attempt != "" {
		t.Fatalf("the fix of the failed result %s is not ready, so the failed assigned check holds the next change: fix %+v, check %+v",
			defect, fix, apitest.TaskSlotIn(t, snapshot, "verify"))
	}
	if check := apitest.TaskSlotIn(t, snapshot, "verify"); check.Ready {
		t.Errorf("selecting the fix made the failed assigned check ready again on the unchanged protected delivery %s: %+v", protected, check)
	}
	fix := takeAuthoredCheckFixtureTask(t, f, "fix")
	t.Logf("RAN failed assigned check %s held on %s; the fix of result %s was taken as attempt %s", attempt, protected, defect, fix)
}

func requireIgnoredAuthoredVerdict(t *testing.T, response *httptest.ResponseRecorder) {
	t.Helper()
	if got := apitest.DecodeBody[map[string]any](t, response)["notice"]; got != core.TesterVerdictNotice {
		t.Fatalf("the authored report responds with notice %q, want %q", got, core.TesterVerdictNotice)
	}
}

func authoredCheckFixture(t *testing.T, prepare ...func(testserver.TaskSettlementFixture)) (testserver.TaskSettlementFixture, testserver.TourCaller, string) {
	t.Helper()
	f := testserver.NewTaskSettlementFixture(t)
	storetest.ActivateNamedMergeFixture(t, f.Database)
	close := testserver.CloseRig{RouteTour: f.RouteTour, Project: core.LegionProjectOfForTest(f.Issue.Key), Issue: f.Issue.Key, Daemon: f.Daemon}
	apitest.PublishGatedSteps(t, f.Handler, close.Project, []string{model.GatedStepCriteria})
	requirement := "dispatch://" + f.Issue.Key + "/spec#b-outcome"
	spec := apitest.UploadDocument(t, f.Handler, "/api/v1/issues/"+f.Issue.Key, "spec.md", ":::requirement{#outcome}\nThe protected delivery serves the goal.\n:::\n")
	testserver.AwaitSettled(t, f.Database, spec.Artifact.ID)
	apitest.ApproveVersion(t, f.Handler, spec.Artifact.ID, "alice", spec.Version.Number)
	attributes := fmt.Sprintf("when=\"after_merge\" serves=%q", requirement)
	close.ApproveVerification(t, apitest.CheckStatesBlock("protected", attributes, "Check the protected delivery.")+
		"\n"+apitest.CheckStatesBlock("other", attributes, "Check the same requirement independently."))
	for _, setup := range prepare {
		setup(f)
	}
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

func prepareAuthoredCheckAncestor(t *testing.T, f testserver.TaskSettlementFixture) (string, apitest.UploadedArtifact) {
	t.Helper()
	parent := apitest.CreateIssue(t, f.Handler, map[string]any{
		"project": core.LegionProjectOfForTest(f.Issue.Key), "title": "Own the inherited verification", "force": true,
		"spec": ":::requirement{#outcome}\nThe delivery serves the parent requirement.\n:::\n",
	}, "alice")
	child := apitest.ChangeIssue(t, f.Handler, f.Issue.Key, map[string]string{"parent": parent.Key}, "alice")
	if child.Parent == nil || *child.Parent != parent.Key {
		t.Fatalf("put %s below %s: %+v", f.Issue.Key, parent.Key, child.Parent)
	}
	path := "/api/v1/issues/" + parent.Key
	attributes := fmt.Sprintf("when=\"after_merge\" serves=%q", "dispatch://"+parent.Key+"/spec#b-outcome")
	first := apitest.UploadDocument(t, f.Handler, path, "verification.md", apitest.CheckStatesBlock("preliminary", attributes, "Check the preliminary delivery."))
	approved := apitest.UploadDocument(t, f.Handler, path, "verification.md", apitest.CheckStatesBlock("ancestor-protected", attributes, "Check the protected delivery of the child."))
	if first.Version.Number != 1 || approved.Artifact.ID != first.Artifact.ID || approved.Version.Number != 2 {
		t.Fatalf("the ancestor's Verification does not have a distinct second version: first %+v, approved %+v", first, approved)
	}
	testserver.AwaitSettled(t, f.Database, approved.Artifact.ID)
	apitest.ApproveVersion(t, f.Handler, approved.Artifact.ID, "alice", approved.Version.Number)
	return parent.Key, approved
}

func selectedAuthoredAssignment(t *testing.T, f testserver.TaskSettlementFixture, id string, version int) report.PlanCheck {
	t.Helper()
	state := apitest.DecodeBody[report.IssueWorkflowSnapshot](t, apitest.WantStatus(t, "read the selected check assignment", f.Call(t, http.MethodGet, "/workflow", f.Daemon, nil), http.StatusOK))
	if state.Plan == nil || state.Plan.ID != id || state.Plan.Version == nil || *state.Plan.Version != version {
		t.Fatalf("expected selected plan %s v%d: %+v", id, version, state.Plan)
	}
	for _, task := range state.Plan.Tasks {
		if task.ID == "verify" && task.Check != nil {
			return *task.Check
		}
	}
	t.Fatalf("selected plan %s v%d lacks the checker assignment: %+v", id, version, state.Plan.Tasks)
	return report.PlanCheck{}
}

func transferAuthoredFixtureMerger(t *testing.T, f testserver.TaskSettlementFixture, architect testserver.TourCaller, custody, id string, doc apitest.UploadedArtifact, changed string) {
	t.Helper()
	testserver.AwaitSettled(t, f.Database, doc.Artifact.ID)
	apitest.WantStatus(t, "transfer the original merger slot to its new authored binding",
		f.Call(t, http.MethodPut, "/plans/"+id, architect, map[string]any{
			"source": "owner", "generation": 1, "merge_mode": "explicit", "artifact_id": doc.Artifact.ID, "version": doc.Version.Number,
			"plan_attempt": custody, "architect_session": architect.Token, "transfers": []map[string]string{{"task": "deliver", "binding": changed}},
			"tasks": []map[string]any{
				{"id": "work", "role": "implementer"},
				{"id": "review", "role": "reviewer", "attests": []string{"work"}},
				{"id": changed, "role": "merger", "merge_of": "work", "needs": []string{"review"}},
				{"id": "verify", "role": "verify", "type": "reviewing", "needs": []string{changed, "review"}},
			},
		}), http.StatusOK)
}

func requireAuthoredProtectedFinalization(t *testing.T, f testserver.TaskSettlementFixture, evidence, repo string, pull int, head, merge string) {
	t.Helper()
	var finalized bool
	if err := f.Database.Pool.QueryRow(t.Context(), `select exists (
		select 1 from events where issue_key = $1 and id::text = $2 and type = $3
		and payload->>'repository' = $4 and payload->>'number' = $5::integer::text
		and payload->>'head' = $6 and payload->>'merge' = $7
		and payload->>'base' = 'main' and payload->>'protected' = 'true' and payload->>'state' = 'merged')`,
		f.Issue.Key, evidence, delivery.FinalizedEventType, repo, pull, head, merge).Scan(&finalized); err != nil || !finalized {
		t.Fatalf("checker delivery evidence %s does not name protected merge %s of %s#%d: %t (%v)", evidence, merge, repo, pull, finalized, err)
	}
}

func requireCloseAwaitingOnlyAuthoredAssignment(t *testing.T, close testserver.CloseRig, block, repo string, pull int, merge string) {
	t.Helper()
	apitest.RequireRefused(t, close.Close(t, close.Daemon, uuid.NewString(), close.Revision(t)), http.StatusConflict, "CLOSE_CHECK_PENDING")
	state := close.CloseState(t, close.Daemon)
	if state.State != "open" || len(state.Blockers) != 1 || close.Events(t, "issue.closed") != 0 {
		t.Fatalf("Close did not stay open for the assigned check: %+v", state)
	}
	blocker := state.Blockers[0]
	if blocker.Rule != "CLOSE_CHECK_PENDING" || !slices.Equal(blocker.Keys, []string{block}) || len(blocker.Checks) != 1 {
		t.Fatalf("Close is not waiting solely for the %s assignment: %+v", block, blocker)
	}
	check := blocker.Checks[0]
	if check.Check != block || check.Repository != repo || check.PullRequest != pull || check.MergeCommit != merge {
		t.Fatalf("Close is waiting on the wrong delivery: %+v, want %s on %s#%d at %s", check, block, repo, pull, merge)
	}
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
