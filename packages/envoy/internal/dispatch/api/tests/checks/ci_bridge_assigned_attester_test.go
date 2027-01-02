//go:build testhooks

package checks_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestTheReviewerFallbackRequiresATaskWithoutATester(t *testing.T) {
	for _, row := range []struct{ name, steps, want string }{
		{"reviewer-only", "implementer reviewer acceptance:owner", model.PassStandsYes},
		{"tester-assigned", "implementer tester reviewer acceptance:owner", model.PassStandsNo},
	} {
		t.Run(row.name, func(t *testing.T) {
			const repo = "acme/widgets"
			const session = "ses-bridge-reviewer"
			f := &apitest.ListenerBridgeFixture{}
			f.Set(settledBridgeFixture(""), true, nil)
			handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{CiRecords: f, StagedCI: true})
			issue := testserver.IssueInRepository(t, handler, "CIATTEST", repo, "An absent job is the assigned tester's check")
			apitest.WriteHeadOf(t, database, repo, 70, issue.Key, apitest.PrEventOf("opened", apitest.HeadCommit, 0))
			testserver.CreateIssueDocument(t, handler, issue.Key, "plan.md",
				":::plan_task{#default steps=\""+row.steps+"\"}\nVerify the implemented check.\n:::\n")
			apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
				apitest.CiCheckBlock("fixture", `negative_control="Make the fixture fail." ci_check="runme"`))
			testserver.HoldRole(t, handler, issue.Key, "reviewer", session)
			if row.name == "tester-assigned" {
				testserver.HoldRole(t, handler, issue.Key, "tester", "ses-bridge-tester")
			}
			body := apitest.ResultBody("fixture", "pass", apitest.HeadCommit, map[string]any{
				"actor": map[string]string{"kind": "session", "id": session},
			})
			delete(body, "role")
			response := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/results", body)
			if response.Code != http.StatusCreated {
				t.Fatalf("writing the reviewer's result: %d %s", response.Code, response.Body.String())
			}
			result := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "fixture")
			if len(result.Results) != 1 || result.Results[0].Role != "reviewer" || result.Results[0].CommitSHA != apitest.HeadCommit {
				t.Fatalf("wrong result at the fixture head %s: %+v", apitest.HeadCommit, result.Results)
			}
			gate, err := readBridgeGateChecks(t, served, repo, gatePullRequest(issue.Key, apitest.HeadCommit, 70))
			if err != nil || len(gate.Checks) != 1 {
				t.Fatalf("read legacy gate: %+v, %v", gate, err)
			}
			t.Logf("steps=%q, only the reviewer recorded pass at %s: results=%s gate=%s", row.steps, apitest.HeadCommit, result.PassStands.Answer, gate.Checks[0].PassStands.Answer)
			if result.PassStands.Answer != row.want || gate.Checks[0].PassStands.Answer != row.want {
				t.Errorf("reviewer fallback for %s: results=%s gate=%s; want %s", row.name, result.PassStands.Answer, gate.Checks[0].PassStands.Answer, row.want)
			}
		})
	}
}

func TestTheReviewersAbsentJobPassDoesNotTakeTheUnstartedTestersPlace(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, roleType, startedType, want, afterStart string }{
		{"default tester", "", "", model.PassStandsNo, ""},
		{"custom tester", "testing", "", model.PassStandsNo, ""},
		{"custom non-tester", "implementation", "", model.PassStandsYes, ""},
		{"reviewer with owner acceptance", "", "", model.PassStandsYes, ""},
		{"untyped checker starts as testing", "", "testing", model.PassStandsNo, model.PassStandsNo},
		{"untyped checker starts as review", "", "review", model.PassStandsNo, model.PassStandsYes},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const repo = "acme/widgets"
			const project = "CIPLAN"
			f := &apitest.ListenerBridgeFixture{}
			f.Set(settledBridgeFixture(""), true, nil)
			handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{CiRecords: f, StagedCI: true})
			issue := testserver.IssueInRepository(t, handler, project, repo, "The selected plan assigns the absent-job check")
			apitest.WriteHeadOf(t, database, repo, 70, issue.Key, apitest.PrEventOf("opened", apitest.HeadCommit, 0))
			body := apitest.DefaultPlanBody(apitest.DaemonSessionOf(project), 1)
			if row.roleType != "" {
				plan := testserver.CreateIssueDocument(t, handler, issue.Key, "plan.md",
					":::plan_role{#checker type=\""+row.roleType+"\"}\nCheck this change.\n:::\n\n"+
						":::plan_task{#default steps=\"implementer checker reviewer\"}\nVerify the change.\n:::\n")
				body["source"], body["artifact_id"], body["version"] = "owner", plan.ID, 1
				body["tasks"] = []map[string]any{{"id": "default", "block_id": "default", "steps": []string{"implementer", "checker", "reviewer"}}}
			} else if row.startedType != "" {
				body["tasks"] = []map[string]any{{"id": "default", "steps": []string{"implementer", "checker+reviewer"}}}
			} else if row.name == "reviewer with owner acceptance" {
				body["tasks"] = []map[string]any{{"id": "default", "steps": []string{"implementer", "reviewer", "acceptance:owner"}}}
			}
			apitest.PutPlanRecordOK(t, handler, issue.Key, uuid.NewString(), body)
			apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
				apitest.CiCheckBlock("fixture", `negative_control="Make the fixture fail." ci_check="runme"`))
			response := testserver.RecordResultAsRole(t, handler, issue.Key, "reviewer", apitest.ResultBody("fixture", "pass", apitest.HeadCommit, nil))
			if response.Code != http.StatusCreated {
				t.Fatalf("write the reviewer's result: %d %s", response.Code, response.Body.String())
			}
			result := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "fixture")
			if len(result.Results) != 1 || result.Results[0].Role != "reviewer" {
				t.Fatalf("the reviewer's result was not recorded: %+v", result.Results)
			}
			if got := result.PassStands.Answer; got != row.want || (result.Results[0].NotCounted != "") != (row.want == model.PassStandsNo) {
				t.Errorf("reviewer's pass before the custom step starts: standing=%s not_counted=%q, want standing=%s", got, result.Results[0].NotCounted, row.want)
			}
			gate, err := readBridgeGateChecks(t, served, repo, gatePullRequest(issue.Key, apitest.HeadCommit, 70))
			if err != nil || len(gate.Checks) != 1 || gate.Checks[0].PassStands.Answer != row.want {
				t.Errorf("legacy gate before the custom step starts: %+v (%v), want standing=%s", gate.Checks, err, row.want)
			}
			if row.startedType != "" {
				apitest.SeedExec(t, database, "the merge window's read of the check's repository", storetest.WindowSeed(`
					insert into merge_window_repositories (repo, followed_branch, followed_commit, required_checks, read_at)
					values ($1, 'main', $2, '{}', now())`), repo, apitest.HeadCommit)
				callers, err := database.Pool.Leases()
				if err != nil {
					t.Fatal(err)
				}
				leases, err := callers.For("attester check publication")
				if err != nil {
					t.Fatal(err)
				}
				settler := delivery.NewCheckStatesSettlerForTest((*api.ServerDepsForTest(served)), leases, testserver.CheckStatesTestSchedule, core.CheckStatesHooksForTest{})
				testserver.SettleOwedBy(t, database, settler)
				if held, ok := apitest.PublishedRow(t, database, issue.Key, repo, apitest.HeadCommit, "fixture"); !ok || held.State != row.want {
					t.Fatalf("published before the checker starts: %+v (held=%t), want %s", held, ok, row.want)
				}
				if marks := apitest.DueCheckStateMarks(t, database); marks != 0 {
					t.Fatalf("the first publication left %d due marks", marks)
				}
				var journalFloor int64
				if err := database.Pool.QueryRow(t.Context(), `select coalesce(max(id), 0) from merge_window_dispatch_changes`).Scan(&journalFloor); err != nil {
					t.Fatal(err)
				}
				step := apitest.PutStepOK(t, handler, issue.Key, uuid.NewString(), map[string]any{
					"actor": apitest.DaemonSessionOf(project), "generation": 1, "task": "default", "step": 2, "kind": "step",
					"role": "checker", "type": row.startedType, "started_at": apitest.DatabaseClock(t, database),
				})
				if step.Type != row.startedType || step.StartedAt == nil {
					t.Fatalf("the checker did not start as %s: %+v", row.startedType, step)
				}
				if marks := apitest.DueCheckStateMarks(t, database); marks == 0 {
					t.Errorf("the checker starting as %s did not mark the check owed", row.startedType)
				}
				var journalOwed bool
				if err := database.Pool.QueryRow(t.Context(), `select exists (
					select from merge_window_dispatch_changes where id > $1 and issue = $2 and kind = 'result'
				)`, journalFloor, issue.Key).Scan(&journalOwed); err != nil || !journalOwed {
					t.Errorf("the checker starting as %s did not schedule a results refresh for the merge window: %v", row.startedType, err)
				}
				events := apitest.EventsOfCheck(testserver.SettleOwedBy(t, database, settler), "fixture", apitest.HeadCommit)
				if held, ok := apitest.PublishedRow(t, database, issue.Key, repo, apitest.HeadCommit, "fixture"); !ok || held.State != row.afterStart {
					t.Errorf("published after the checker starts as %s: %+v (held=%t), want %s; events=%v",
						row.startedType, held, ok, row.afterStart, apitest.EventLines(events))
				}
				if (row.afterStart == model.PassStandsYes && (len(events) != 1 || events[0].State() != row.afterStart)) ||
					(row.afterStart == model.PassStandsNo && len(events) != 0) {
					t.Errorf("published events after step start as %s: %v", row.startedType, apitest.EventLines(events))
				}
				got := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "fixture").PassStands.Answer
				if got != row.afterStart {
					t.Errorf("reviewer's result after the checker starts as %s: standing=%s, want %s", row.startedType, got, row.afterStart)
				}
			}
		})
	}
}

func TestAnAbsentJobUsesTheRecordedStepTypeForACustomRole(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, stepType, standing string }{
		{"testing", "testing", model.PassStandsYes},
		{"active testing", "testing", model.PassStandsYes},
		{"implementation", "implementation", model.PassStandsNo},
		{"review", "review", model.PassStandsYes},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const project = "ACME"
			const repo = "acme/widgets"
			const role = "checker"
			const session = "ses-ci-checker"
			f := &apitest.ListenerBridgeFixture{}
			f.Set(settledBridgeFixture(""), true, nil)
			handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{CiRecords: f, StagedCI: true})
			issue := testserver.IssueInRepository(t, handler, project, repo, "An absent job uses the role type of the recorded step")
			apitest.WriteHeadOf(t, database, repo, 70, issue.Key, apitest.PrEventOf("opened", apitest.HeadCommit, 0))
			daemon := apitest.DaemonSessionOf(project)
			apitest.PutPlanRecordOK(t, handler, issue.Key, uuid.NewString(), map[string]any{
				"actor": daemon, "generation": 1, "source": "default",
				"tasks": []map[string]any{{"id": "default", "steps": []string{"implementer", role, "reviewer"}}},
			})
			agent := testserver.ClaimTokenOf(issue.Key, role)
			id := uuid.NewString()
			step := map[string]any{
				"actor": daemon, "generation": 1, "task": "default", "step": 2, "kind": "step",
				"role": role, "type": row.stepType, "agent": agent, "started_at": apitest.StepStart,
			}
			active := row.name == "active testing"
			if !active {
				step["session"] = session
			}
			run := apitest.PutStepOK(t, handler, issue.Key, id, step)
			if run.Type != row.stepType || active && run.Session != "" || !active && run.Session != session {
				t.Fatalf("wrong identity for %s step to test: %+v", row.name, run)
			}
			testserver.PublishRoleHolderSessionSet(t, handler, issue.Key, []legionkit.IssueRoleHolderSetEntryForTest{
				{Role: role, Session: session, Claim: agent, WorksStep: true},
			})
			apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
				apitest.CiCheckBlock("fixture", `negative_control="Make the fixture fail." ci_check="runme"`))
			body := apitest.ResultBody("fixture", "pass", apitest.HeadCommit, map[string]any{
				"actor": map[string]string{"kind": "session", "id": session},
			})
			delete(body, "role")
			response := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/results", body)
			if response.Code != http.StatusCreated {
				t.Fatalf("write the %s step's result: %d %s", row.stepType, response.Code, response.Body.String())
			}
			result := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "fixture")
			if len(result.Results) != 1 || result.Results[0].Role != role {
				t.Fatalf("results = %+v, want one result stored under %s", result.Results, role)
			}
			gate, err := readBridgeGateChecks(t, served, repo, gatePullRequest(issue.Key, apitest.HeadCommit, 70))
			if err != nil || len(gate.Checks) != 1 {
				t.Fatalf("read the legacy gate: %+v, %v", gate, err)
			}
			if read, gate := result.PassStands.Answer, gate.Checks[0].PassStands.Answer; read != row.standing || gate != row.standing {
				t.Errorf("%s held by the %s step: results=%s gate=%s; want %s", role, row.stepType, read, gate, row.standing)
			}
			if active {
				apitest.PutStepOK(t, handler, issue.Key, id, apitest.WithFields(step, map[string]any{
					"session": session, "result": "passed", "ended_at": apitest.StepEnd,
				}))
				testserver.PublishRoleHolderSessionSet(t, handler, issue.Key, []legionkit.IssueRoleHolderSetEntryForTest{})
				if after := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "fixture"); after.PassStands.Answer != model.PassStandsYes {
					t.Errorf("the testing step's pass was lost after its live role assignment ended: %+v", after.PassStands)
				}
			}
		})
	}
}

type ciAttesterPlanReads struct {
	core.QueryerForTest
	reads []string
}

func (q *ciAttesterPlanReads) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if strings.Contains(sql, "from artifact_versions v") && len(args) == 2 {
		q.reads = append(q.reads, fmt.Sprintf("%s@%v", args[0], args[1]))
	}
	return q.QueryerForTest.QueryRow(ctx, sql, args...)
}

func (q *ciAttesterPlanReads) WithOwnerReads(_ context.Context, _ store.OwnerRule, read func(store.Queryer) error) error {
	return read(q)
}

func TestCIAttesterPlanFailuresFollowCheckAndResultOrder(t *testing.T) {
	t.Parallel()
	const project = "CIORDER"
	handler, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	parent := apitest.CreateInteractionIssue(t, handler, project, "Two inherited checks", "A spec.\n")
	verification := apitest.UploadDocument(t, handler, "/api/v1/issues/"+parent.Key, "verification.md",
		apitest.CheckStatesBlock("alpha", "", "The first check runs.")+apitest.CheckStatesBlock("zeta", "", "The last check runs.")).Artifact.ID
	var children, plans []string
	for _, name := range []string{"last", "first"} {
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": project, "title": "The " + name + " reviewer's results", "parent": parent.Key, "force": true,
		}, "alice")
		apitest.RequireTaken(t, "file the "+name+" descendant", response, http.StatusCreated)
		child := apitest.DecodeBody[model.Issue](t, response).Key
		children = append(children, child)
		plan := testserver.CreateIssueDocument(t, handler, child, "plan.md",
			":::plan_task{#default steps=\"implementer reviewer acceptance:owner\"}\nReview the inherited check.\n:::\n")
		plans = append(plans, plan.ID)
		apitest.PutPlanRecordOK(t, handler, child, uuid.NewString(), map[string]any{
			"actor": apitest.DaemonSessionOf(project), "generation": 1, "source": "owner", "artifact_id": plan.ID, "version": 1,
			"tasks": []map[string]any{{"id": "default", "block_id": "default", "steps": []string{"implementer", "reviewer", "acceptance:owner"}}},
		})
	}
	record := func(child, block string) string {
		t.Helper()
		check := "dispatch://" + parent.Key + "/artifact/verification-md#b-" + block + "@v1"
		response := testserver.RecordResultAsRole(t, handler, child, "reviewer", apitest.ResultBody(check, "pass", apitest.HeadCommit, nil))
		apitest.RequireTaken(t, "record "+child+"'s inherited "+block+" result", response, http.StatusCreated)
		result := apitest.DecodeBody[apitest.RecordedResult](t, response).Result
		if result.CheckArtifactID != verification || result.CheckIssueKey != parent.Key || result.CheckBlockID != block || result.Role != "reviewer" {
			t.Fatalf("recorded %+v, want %s's reviewer result on the ancestor's %s check", result, child, block)
		}
		return result.ID
	}
	older := record(children[0], "alpha")
	last := record(children[0], "zeta")
	newer := record(children[1], "alpha")
	for index, id := range []string{older, last, newer} {
		apitest.SeedExec(t, database, "the stored reviewer fallback's ordered recording time", `
			update check_results set ci_absent = true, commit_repo = 'acme/order',
				recorded_at = '2026-12-01 12:00:00+00'::timestamptz + $2::integer * interval '1 minute'
			where id = $1::uuid`, id, index)
	}
	q := &ciAttesterPlanReads{QueryerForTest: database.Pool}
	loaded, err := checkkit.LoadCheckResultsForTest(t.Context(), q, verification)
	if err != nil {
		t.Fatalf("load the reviewer's stored ancestor results: %v", err)
	}
	alpha, zeta := loaded["alpha"], loaded["zeta"]
	if len(alpha) != 2 || alpha[0].ID != newer || alpha[1].ID != older || len(zeta) != 1 || zeta[0].ID != last {
		t.Fatalf("loaded alpha=%+v zeta=%+v, want alpha newest %s before %s and zeta %s", alpha, zeta, newer, older, last)
	}
	if !alpha[0].CIAbsent || !alpha[1].CIAbsent || !zeta[0].CIAbsent {
		t.Fatal("the loaded reviewer results lost their stored absent-job markers")
	}
	for index, plan := range plans {
		apitest.SeedExec(t, database, "the selected plan's unreadable schema", `
			insert into artifact_version_forms (version_id, schema_version)
			select id, $2::integer from artifact_versions where artifact_id = $1::uuid and number = 1
			on conflict (version_id) do update set schema_version = excluded.schema_version`, plan, pmdoc.SchemaVersion()+index+1)
	}
	for _, first := range []struct {
		name string
		plan int
	}{
		{name: "first block before last block", plan: 1},
		{name: "newest result within the first block", plan: 0},
	} {
		t.Run(first.name, func(t *testing.T) {
			if first.plan == 0 {
				apitest.SeedExec(t, database, "the first block's now-newest reviewer result", `
					update check_results set recorded_at = '2026-12-01 12:03:00+00'::timestamptz where id = $1::uuid`, older)
			}
			q.reads = nil
			_, err := checkkit.LoadCheckResultsForTest(t.Context(), q, verification)
			want := fmt.Sprintf("read roles of the selected plan %s at version 1: outside Proof schema: element this build does not know: "+
				"the version declares schema version %d, and this build reads schema version %d and below",
				plans[first.plan], pmdoc.SchemaVersion()+first.plan+1, pmdoc.SchemaVersion())
			if !errors.Is(err, pmdoc.ErrUnknownElement) || err.Error() != want {
				t.Fatalf("the first selected-plan failure was %v, want %s", err, want)
			}
			if want := []string{plans[first.plan] + "@1"}; !slices.Equal(q.reads, want) {
				t.Errorf("selected-plan reads before refusal were %v, want only the first block's newest result: %v", q.reads, want)
			}
		})
	}
}
