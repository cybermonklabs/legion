//go:build testhooks

package asks_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
)

func TestFinishedRecordsViews(t *testing.T) {
	t.Run("native_imported_and_mixed_attempts", testFinishedAttemptCounts)
	t.Run("authorized_plan_history", testFinishedPlanHistoryVisibility)
	t.Run("version_fields_and_repeated_write", testFinishedPlanVersionFields)
}

type finishedRecord struct {
	model.FinishedIssue
	Attempts *int `json:"attempts"`
	Failures *int `json:"failures"`
}

func finishedRows(t *testing.T, response *httptest.ResponseRecorder) []finishedRecord {
	t.Helper()
	apitest.WantStatus(t, "finished plans", response, http.StatusOK)
	page := apitest.DecodeBody[struct {
		Issues []finishedRecord `json:"issues"`
		Items  []finishedRecord `json:"items"`
	}](t, response)
	return append(page.Issues, page.Items...)
}

func finishedRow(t *testing.T, response *httptest.ResponseRecorder, key string) finishedRecord {
	t.Helper()
	rows := finishedRows(t, response)
	index := slices.IndexFunc(rows, func(row finishedRecord) bool { return row.Issue == key })
	if index < 0 {
		t.Fatalf("missing finished issue %s in %s", key, response.Body)
	}
	return rows[index]
}

func seedFinishedAttempt(t *testing.T, db *store.Store, issue, plan, run, key, role, kind, verdict, check string, start, end int, rating *int, reason *string) {
	t.Helper()
	apitest.SeedExec(t, db, "create native task slot", `
		insert into workflow_task_slots (issue_key, task_key, task_id)
		values ($1, $2, $2)`, issue, key)
	apitest.SeedExec(t, db, "record native attempt", `
		insert into workflow_task_attempts (issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task, started_at, fix_check)
		values ($1, $2::uuid, $3, $3, gen_random_uuid(), 'LEG', $4, 0, jsonb_build_object('id', $3::text, 'role', $5::text), $6, nullif($7, ''))`,
		issue, run, key, plan, role, apitest.At(start), check)
	apitest.SeedExec(t, db, "record native launch", `
		insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id, ended_at)
		values ($1, $2::uuid, 1, $3, $4, $5, 1, $6, gen_random_uuid(), $7)`,
		issue, run, key, kind, map[string]int{"step": 1, "retro": 0}[kind], "fixture-session-"+run, apitest.At(end))
	apitest.SeedExec(t, db, "record accepted native report", `
		insert into workflow_run_reports (issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks, task_decision, rating, rating_reason)
		values ($1, $2::uuid, 1, 'Fixture result.', $3, '', '{}', $3, $4, $5)`, issue, run, verdict, rating, reason)
}

func testFinishedAttemptCounts(t *testing.T) {
	handler, db := testserver.NewTestHandlerWithStore(t)
	issues := apitest.CreateListedIssues(t, handler, "LEG", 3)
	native, imported, mixed := issues[0], issues[1], issues[2]
	nativePlan, importPlan, mixedPlan := uuid.NewString(), uuid.NewString(), uuid.NewString()
	for _, pair := range [][2]string{{native, nativePlan}, {imported, importPlan}, {mixed, mixedPlan}} {
		apitest.PutPlanRecordOK(t, handler, pair[0], pair[1], apitest.DefaultPlanBody(apitest.DaemonSessionOf("LEG"), 1))
	}
	retro := uuid.NewString()
	seedFinishedAttempt(t, db, native, nativePlan, uuid.NewString(), "compile", "implementer", "step", "fail", "", 1, 4, nil, nil)
	seedFinishedAttempt(t, db, native, nativePlan, uuid.NewString(), "fix", "implementer", "step", "pass", "compiler", 4, 7, nil, nil)
	seedFinishedAttempt(t, db, native, nativePlan, retro, "generated/retro/1/compile", "retro", "retro", "pass", "", 7, 9, new(4), new("The plan made the retry clear."))
	legacyFailed := apitest.RecordRuns(t, handler, "LEG", imported,
		apitest.Run{Kind: "step", Role: "reviewer", Place: 4, Started: new(apitest.At(2)), Ended: new(apitest.At(5)), Result: "failed"})[0]
	seedFinishedAttempt(t, db, imported, importPlan, legacyFailed, "imported-review", "reviewer", "step", "fail", "", 2, 5, nil, nil)
	legacyPassed := apitest.RecordRuns(t, handler, "LEG", mixed,
		apitest.Run{Kind: "step", Role: "implementer", Place: 2, Started: new(apitest.At(3)), Ended: new(apitest.At(6)), Result: "passed"})[0]
	seedFinishedAttempt(t, db, mixed, mixedPlan, legacyPassed, "imported-build", "implementer", "step", "pass", "", 3, 6, nil, nil)
	seedFinishedAttempt(t, db, mixed, mixedPlan, uuid.NewString(), "new-check", "tester", "step", "fail", "integration", 8, 12, nil, nil)
	for i, issue := range issues {
		closeIssueAt(t, handler, db, issue, apitest.At(20+i))
	}
	for _, api := range []string{"v1", "v2"} {
		t.Run(api, func(t *testing.T) {
			path := "/api/" + api + "/projects/LEG/plans"
			for _, want := range []struct {
				name, key                  string
				attempts, failures, legacy int
				fixes, start, finish       int
			}{
				{"native", native, 3, 1, 0, 1, 1, 9},
				{"imported", imported, 1, 1, 1, 0, 2, 5},
				{"mixed", mixed, 2, 1, 0, 1, 3, 12},
			} {
				t.Run(want.name, func(t *testing.T) {
					row := finishedRow(t, apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice"), want.key)
					if row.Attempts == nil || *row.Attempts != want.attempts || row.Failures == nil || *row.Failures != want.failures || row.FailedSteps != want.legacy || row.Fixes != want.fixes {
						t.Errorf("finished counts: %s, want attempts=%d failures=%d failed_steps=%d fixes=%d", apitest.AsJSON(t, row), want.attempts, want.failures, want.legacy, want.fixes)
					}
					if row.StartedAt == nil || !row.StartedAt.Equal(apitest.At(want.start)) || row.EndedAt == nil || !row.EndedAt.Equal(apitest.At(want.finish)) || row.DurationSeconds == nil || *row.DurationSeconds != int64(60*(want.finish-want.start)) {
						t.Errorf("finished duration: %s, want minutes %d through %d", apitest.AsJSON(t, row), want.start, want.finish)
					}
					if want.key == native && (len(row.Ratings) != 1 || row.Ratings[0].StepID != retro || row.Ratings[0].Rating != 4 || row.Ratings[0].Reason != "The plan made the retry clear.") {
						t.Errorf("native retro rating = %+v, want the rated attempt and its reason", row.Ratings)
					}
				})
			}
		})
	}
}

func TestFinishedRecordsHideRunsOfARevokedTeam(t *testing.T) {
	handler, db := testserver.NewTestHandlerWithStore(t)
	const reader = "reader@example.com"
	const nativeReason = "Private native retro reason."
	const positionalReason = "Private positional retro reason."
	apitest.CreateTestProject(t, handler, "HID")
	grantPath := "/api/v2/projects/HID/access/persons/reader%40example.com"
	apitest.SeedExec(t, db, "privatize the executing team", `update projects set visibility = 'private' where key = 'HID'`)
	apitest.WantStatus(t, "grant the reader private team access", apitest.DispatchRequest(t, handler, http.MethodPut, grantPath, nil, "alice"), http.StatusOK)
	issues := apitest.CreateListedIssues(t, handler, "LEG", 3)
	native, positional, local := issues[0], issues[1], issues[2]
	nativeRun, positionalRun, localRun := uuid.NewString(), uuid.NewString(), uuid.NewString()
	seedFinishedAttempt(t, db, native, uuid.NewString(), nativeRun, "generated/retro/1/work", "retro", "retro", "pass", "", 1, 3, new(4), new(nativeReason))
	apitest.SeedExec(t, db, "assign the native run to its private executing team",
		`update workflow_task_attempts set team_project = 'HID' where issue_key = $1 and id = $2`, native, nativeRun)
	rateRetro(t, handler, "LEG", positional, positionalRun, 1, 3, positionalReason)
	apitest.SeedExec(t, db, "retain the positional run as written by the foreign daemon",
		`update workflow_nodes set made_by = '{"kind":"session","id":"legion-daemon:HID"}' where kind = 'step' and id = $1`, positionalRun)
	rateRetro(t, handler, "LEG", local, localRun, 1, 5, "Visible local retro.")
	for i, key := range issues {
		closeIssueAt(t, handler, db, key, apitest.At(20+i))
	}

	read := func(t *testing.T, version, login string, filtered bool) (*httptest.ResponseRecorder, int) {
		t.Helper()
		path := "/api/" + version + "/projects/LEG/plans?limit=10"
		if filtered {
			path += "&planned_or_rated=true"
		}
		response := apitest.WantStatus(t, "read finished issues", apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, login), http.StatusOK)
		totals := apitest.DecodeBody[struct {
			Total         int `json:"total"`
			FinishedTotal int `json:"finished_total"`
		}](t, response)
		if version == "v1" && totals.FinishedTotal != 3 {
			t.Errorf("finished_total = %d, want all three closed issues", totals.FinishedTotal)
		}
		return response, totals.Total
	}
	checkVisible := func(t *testing.T, version, login string) {
		t.Helper()
		response, total := read(t, version, login, true)
		if total != 3 || !strings.Contains(response.Body.String(), nativeReason) || !strings.Contains(response.Body.String(), positionalReason) {
			t.Fatalf("reader with access did not see both stored ratings and three eligible issues: %s", response.Body)
		}
	}
	for _, version := range []string{"v1", "v2"} {
		checkVisible(t, version, reader)
	}
	apitest.WantStatus(t, "revoke the reader's private team access", apitest.DispatchRequest(t, handler, http.MethodDelete, grantPath, nil, "alice"), http.StatusOK)
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			checkVisible(t, version, "alice")
			response, total := read(t, version, reader, false)
			for _, private := range []string{nativeReason, positionalReason, nativeRun, positionalRun} {
				if strings.Contains(response.Body.String(), private) {
					t.Errorf("finished issues disclosed %q after the grant was revoked", private)
				}
			}
			if total != 3 {
				t.Errorf("unfiltered total = %d, want 3", total)
			}
			for _, key := range []string{native, positional} {
				row := finishedRow(t, response, key)
				if len(row.Ratings) != 0 || row.Attempts == nil || *row.Attempts != 0 || row.SetModelSteps.Unknown != 0 || row.StartedAt != nil || row.EndedAt != nil {
					t.Errorf("issue %s after revocation has private runs in its aggregate: %s", key, apitest.AsJSON(t, row))
				}
			}

			response, total = read(t, version, reader, true)
			rows := finishedRows(t, response)
			if total != 1 || len(rows) != 1 || rows[0].Issue != local {
				t.Errorf("filtered finished issues should count only the visible rating and all three closed issues: %s", response.Body)
			}
		})
	}
}

func testFinishedPlanHistoryVisibility(t *testing.T) {
	apitest.UseQualifiedPlanWriter(t)
	tour := testserver.NewRouteTour(t)
	apitest.ActivateQualifiedNeedFixture(t, tour.Database)
	private, visible, waiter := testserver.DefaultDependencyIssue(t, tour), testserver.DefaultDependencyIssue(t, tour), testserver.DefaultDependencyIssue(t, tour)
	private.SetPlan(t, apitest.GraphTask("private-input"))
	visible.SetPlan(t, apitest.GraphTask("visible-input"))
	privateRef := "dispatch://" + private.Issue.Key + "/tasks/default/private-input"
	visibleRef := "dispatch://" + visible.Issue.Key + "/tasks/default/visible-input"
	const label = "finished-plan-history-reader"
	caller := testserver.NewBrokerCaller(t)
	grant := apitest.LiveNamedToken(caller.Jkt)
	project := core.LegionProjectOfForTest(waiter.Issue.Key)
	grant.Projects = []string{project}
	tour.BrokerSays(label, grant)
	var plans []string
	for _, generation := range []int{1, 2} {
		id := uuid.NewString()
		plans = append(plans, id)
		response := apitest.WantStatus(t, "write a plan with both visible needs", waiter.Call(t, http.MethodPut,
			"/plans/"+id, waiter.Daemon, map[string]any{"source": "default", "generation": generation,
				"tasks": []map[string]any{apitest.GraphTask("wait", privateRef, visibleRef)}}), http.StatusOK)
		if written := apitest.DecodeBody[model.PlanRecord](t, response); len(written.Tasks) != 1 || len(written.Tasks[0].QualifiedNeeds) != 2 {
			t.Fatalf("the write did not record both qualified inputs: %+v", written)
		}
	}
	apitest.SeedExec(t, tour.Database, "make the input project private to alice", `
		update projects set owner = 'alice', visibility = 'private' where key = $1`, core.LegionProjectOfForTest(private.Issue.Key))
	apitest.WantStatus(t, "close the visible issue", waiter.Call(t, http.MethodPatch, "", testserver.TourPerson("alice"), map[string]string{"status": "done"}), http.StatusOK)
	for _, api := range []string{"v1", "v2"} {
		t.Run(api, func(t *testing.T) {
			path := "/api/" + api + "/projects/" + project + "/plans"
			for _, access := range []struct {
				name string
				as   testserver.TourCaller
				refs []string
			}{
				{"owner", testserver.TourPerson("alice"), []string{privateRef, visibleRef}},
				{"limited", testserver.TourCaller{Broker: caller, Token: label}, []string{visibleRef}},
			} {
				t.Run(access.name, func(t *testing.T) {
					route := *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodGet, Pattern: path}})
					response := tour.Send(t, route, testserver.TourRequest{As: access.as}, "")
					row := finishedRow(t, response, waiter.Issue.Key)
					if access.name == "limited" && strings.Contains(response.Body.String(), private.Issue.Key) {
						t.Error("finished response disclosed the private input issue key")
					}
					if row.Plan == nil || row.Plan.ID != plans[1] || len(row.Plans) != 2 || row.Plans[0].ID != plans[1] || row.Plans[1].ID != plans[0] {
						t.Fatalf("finished response lost its current or earlier selection: %+v", row)
					}
					for _, plan := range append([]model.PlanRecord{*row.Plan}, row.Plans...) {
						if len(plan.Tasks) != 1 {
							t.Fatalf("plan %s lost the wait task", plan.ID)
						}
						task := plan.Tasks[0]
						if task.Needs == nil || !slices.Equal(*task.Needs, access.refs) || !slices.EqualFunc(task.QualifiedNeeds, access.refs, func(need model.TaskNeed, ref string) bool { return need.Reference == ref }) {
							t.Errorf("plan generation %d needs do not match the caller's access: %+v", plan.Generation, task)
						}
					}
				})
			}
		})
	}
}

func testFinishedPlanVersionFields(t *testing.T) {
	handler, db := testserver.NewTestHandlerWithStore(t)
	issue := testserver.CreateTestIssue(t, handler, "LEG", "Historical plan fields")
	planID, artifact, secondPlanID := uuid.NewString(), uuid.NewString(), uuid.NewString()
	write := func(id string, generation int64, version int, role *string, base *int, text string) {
		t.Helper()
		ctx := t.Context()
		tx, err := db.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		_, _, err = workflowstore.PutPlan(ctx, tx, workflowstore.PlanWrite{
			ID: id, Issue: issue, Generation: &generation, Source: new("owner"),
			Document:            workflowstore.PlanDocument{ArtifactID: artifact, Version: version},
			ProductionCheckRole: role, TextEditBaseVersion: base,
			Tasks: []workflowstore.PlanTask{{ID: "build", Role: "implementer", Text: text}},
		}, model.Actor{Kind: "user", ID: "alice"}, apitest.At(int(generation)*10+version))
		if err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	write(planID, 1, 1, nil, nil, "First selection")
	write(planID, 1, 2, new("tester"), new(1), "Second selection")
	write(planID, 1, 3, new(""), new(2), "Third selection")
	write(planID, 1, 3, new(""), nil, "Third selection")
	write(secondPlanID, 2, 1, new("tester"), nil, "Next generation")
	apitest.CloseIssue(t, handler, issue)

	for _, api := range []string{"v1", "v2"} {
		t.Run(api, func(t *testing.T) {
			row := finishedRow(t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/"+api+"/projects/LEG/plans", nil, "alice"), issue)
			if row.Plan == nil || row.Plan.ID != secondPlanID || len(row.Plans) != 4 {
				t.Fatalf("finished response lost a generation or duplicated a repeated write: %s", apitest.AsJSON(t, row))
			}
			for i, want := range []struct {
				id, role, text string
				version        int
				base           *int
			}{
				{secondPlanID, "tester", "Next generation", 1, nil},
				{planID, "", "Third selection", 3, new(2)},
				{planID, "tester", "Second selection", 2, new(1)},
				{planID, "", "First selection", 1, nil},
			} {
				plan := row.Plans[i]
				if plan.ID != want.id || plan.Version == nil || *plan.Version != want.version || plan.ProductionCheckRole != want.role ||
					(plan.TextEditBaseVersion == nil) != (want.base == nil) || (want.base != nil && plan.TextEditBaseVersion != nil && *plan.TextEditBaseVersion != *want.base) ||
					len(plan.Tasks) != 1 || plan.Tasks[0].Text != want.text {
					t.Errorf("selection %d = %s, want version %d, role %q, base %v, text %q", i, apitest.AsJSON(t, plan), want.version, want.role, want.base, want.text)
				}
			}
		})
	}
}
