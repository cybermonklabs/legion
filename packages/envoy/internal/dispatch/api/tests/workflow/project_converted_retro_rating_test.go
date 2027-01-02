//go:build testhooks

package workflow_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestFinishedProjectKeepsTheOriginalConvertedRetroRating(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                                               string
		unrelated, retired, unrated, preRated, beforeClose bool
	}{
		{name: "original worker reports after close"},
		{name: "original worker reports before close", beforeClose: true},
		{name: "positional rating remains authoritative", preRated: true},
		{name: "unrated retrospective stays unrated", unrated: true},
		{name: "retired report is historical", retired: true},
		{name: "unrelated merge source cannot qualify", unrelated: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := testserver.NewTaskSettlementFixture(t)
			issue, head := f.Issue.Key, apitest.TaskWorkflowHead
			project, _, _ := strings.Cut(issue, "-")
			importID, planID, work, retro := uuid.New(), uuid.NewString(), uuid.NewString(), uuid.NewString()
			producer, worker := f.Worker(t, "session-rating-producer"), f.Worker(t, "session-rating-retro")
			placement := map[string]any{"workspace": "issue", "place_key": "legion/" + issue, "revision": head,
				"repository": apitest.SettlementRepo, "pull_request": apitest.SettlementPull}
			placement["repository_id"], placement["pull_id"] = apitest.TestPullIDs(apitest.SettlementRepo, apitest.SettlementPull)
			apitest.WriteKnownMergeOnBase(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull, head, issue, "main", apitest.MergeCommit)
			apitest.VerifyFixturePullRepository(t, f.Database, apitest.SettlementRepo, apitest.SettlementPull)
			f.WriteStep(t, f.Issue, work, map[string]any{"task": "work", "step": 1, "kind": "step", "role": "implementer", "type": "implementation",
				"generation": 1, "session": producer.Token, "started_at": apitest.At(0), "ended_at": apitest.At(1), "result": "passed"})
			apitest.WantStatus(t, "record the producer's revision", f.Send(t,
				f.StepRoute(t, testserver.TourStep{Method: http.MethodPut, Pattern: "/issues/{key}/steps/{id}/commit-set"}),
				testserver.StepWriteOf(f.Issue, work, map[string]any{"end_commit": head}), ""), http.StatusOK)
			const oldReason = "The positional retrospective recorded its own reason."
			step := map[string]any{"task": "work", "step": 0, "kind": "retro", "role": "implementer",
				"generation": 1, "session": worker.Token, "started_at": apitest.At(2)}
			f.WriteStep(t, f.Issue, retro, step)
			if tc.preRated {
				rated := apitest.PutRatingOK(t, f.Handler, issue, retro, apitest.WithFields(
					apitest.RetroIdentity(apitest.DaemonSessionOf(project), 1),
					map[string]any{"task": "work", "rating": 3, "rating_reason": oldReason}))
				if rated.ID != retro || rated.Rating == nil || *rated.Rating != 3 ||
					rated.RatingReason == nil || *rated.RatingReason != oldReason {
					t.Fatalf("the positional rating route returned %+v", rated)
				}
			}

			alias := "converted-" + uuid.NewSHA1(importID, []byte("retro/work")).String()
			binding := uuid.NewString()
			reply := f.Call(t, http.MethodPut, "/workflow/import", f.Daemon, map[string]any{
				"import_id": importID.String(), "team_run": f.Team,
				"plan": map[string]any{"id": planID, "source": "default", "generation": 1, "tasks": []map[string]any{
					{"id": "work", "role": "implementer"}, {"id": alias, "role": "retro", "merges": false},
				}},
				"attempts": []map[string]any{
					{"id": work, "task": "work", "team_run": f.Team, "current": true, "decision": "pass", "legacy_task": "work", "legacy_place": 1,
						"launches": []map[string]any{{"number": 1, "session": producer.Token, "retired": true, "binding_id": uuid.NewString(), "placement": placement}},
						"report": map[string]any{"id": uuid.NewString(), "issue": issue, "run": work, "launch": 1, "session": producer.Token,
							"status": "applied", "verdict": "pass", "commit": head,
							"pull_request": map[string]any{"repository": apitest.SettlementRepo, "number": apitest.SettlementPull}}},
					{"id": retro, "task": alias, "team_run": f.Team, "current": true, "legacy_task": "work",
						"launches": []map[string]any{{"number": 1, "session": worker.Token, "retired": tc.retired,
							"binding_id": binding, "agent_key": worker.Token, "placement": placement}}},
				},
			})
			apitest.CheckImportReceipt(t, reply, importID.String(), planID, 1)
			closeIssue := func() {
				t.Helper()
				apitest.CloseIssue(t, f.Handler, issue)
				if f.Workflow(t).Open {
					t.Fatal("the issue is still open")
				}
			}
			if !tc.beforeClose {
				closeIssue()
			}
			const reason = "The plan identified a single merge owner."
			facts := report.Facts{Summary: "Reviewed the original plan."}
			if !tc.unrated {
				facts.Rating, facts.RatingReason = new(4), new(reason)
			}
			submission := report.Submission{Launch: 1, BindingID: binding, Facts: facts}
			apitest.WantStatus(t, "refuse the same rating from an unrelated worker",
				f.Serve(f.ReportRequest(t, retro, producer, submission, uuid.NewString())), http.StatusForbidden)
			requestID := uuid.NewString()
			submit := func() report.Receipt {
				t.Helper()
				return apitest.DecodeBody[report.Receipt](t, apitest.WantStatus(t, "submit the original retrospective",
					f.Serve(f.ReportRequest(t, retro, worker, submission, requestID)), http.StatusOK))
			}
			first := submit()
			wantStatus := report.Accepted
			if tc.retired {
				wantStatus = report.Historical
			}
			if first.Status != wantStatus || first.Run != retro || first.ID == "" || !facts.SameAs(first.Facts) {
				t.Fatalf("the original Step's report = %+v, want %s", first, wantStatus)
			}
			if tc.beforeClose {
				closeIssue()
			}
			if replay := submit(); replay.ID != first.ID || replay.Status != first.Status {
				t.Fatalf("report replay = %+v, want receipt %s (%s)", replay, first.ID, first.Status)
			}
			if tc.unrelated {
				apitest.SeedExec(t, f.Database, "substitute an unrelated revision in the original merge source",
					`update workflow_nodes set attributes = jsonb_set(attributes, '{end_commit}', to_jsonb($2::text))
					where kind = 'step' and id = $1`, work, strings.Repeat("d", 40))
			}
			ineligible := tc.unrated || tc.retired || tc.unrelated
			want, because := 4, reason
			if tc.preRated {
				want, because = 3, oldReason
			}
			checkRatings := func(surface string, got []model.PlanRating) {
				t.Helper()
				if ineligible {
					if len(got) != 0 {
						t.Fatalf("%s: ineligible report contributed a rating: %+v", surface, got)
					}
				} else if len(got) != 1 || got[0].StepID != retro || got[0].Rating != want || got[0].Reason != because {
					t.Fatalf("%s: got ratings %+v, want one rating %d (%q) on original Step %s", surface, got, want, because, retro)
				}
			}
			for _, version := range []string{"v1", "v2"} {
				path := "/api/" + version + "/projects/" + project + "/plans?limit=20&planned_or_rated=true"
				reply := apitest.WantStatus(t, "read finished project plans",
					apitest.DispatchRequest(t, f.Handler, http.MethodGet, path, nil, "alice"), http.StatusOK)
				page := apitest.DecodeBody[struct {
					Issues []model.FinishedIssue `json:"issues"`
					Items  []model.FinishedIssue `json:"items"`
				}](t, reply)
				found := false
				for _, finished := range append(page.Issues, page.Items...) {
					if finished.Issue != issue {
						continue
					}
					found = true
					checkRatings(path, finished.Ratings)
				}
				if !found {
					t.Fatalf("%s: finished project plans omitted issue %s", version, issue)
				}
			}
			checkRuns := func(surface string, steps []model.StepRecord) {
				t.Helper()
				seen := 0
				for _, got := range steps {
					if got.ID == retro {
						seen++
					}
					if ineligible || got.ID != retro {
						if got.Rating != nil || got.RatingReason != nil {
							t.Fatalf("%s: ineligible Step %s contributed a rating: %+v", surface, got.ID, got)
						}
					} else if got.Rating == nil || *got.Rating != want || got.RatingReason == nil || *got.RatingReason != because {
						t.Fatalf("%s: original Step %s: want rating %d (%q), got %+v", surface, retro, want, because, got)
					}
				}
				if seen != 1 {
					t.Fatalf("%s: original Step %s occurs %d times, want once", surface, retro, seen)
				}
			}
			checkRuns("v1 steps", apitest.StepsOf(t, f.Handler, issue))
			for _, path := range []string{"/api/v2/issues/" + issue + "/steps", "/api/v2/issues/" + issue + "/runs"} {
				reply := apitest.WantStatus(t, path, apitest.DispatchRequest(t, f.Handler, http.MethodGet, path, nil, "alice"), http.StatusOK)
				view := apitest.DecodeBody[struct {
					Items []model.StepRecord `json:"items"`
					Runs  []model.StepRecord `json:"runs"`
				}](t, reply)
				checkRuns(path, append(view.Items, view.Runs...))
			}
			path := "/api/v2/issues?key=" + issue + "&include=steps,plan_facts"
			listedReply := apitest.WantStatus(t, path, apitest.DispatchRequest(t, f.Handler, http.MethodGet, path, nil, "alice"), http.StatusOK)
			listed := apitest.DecodeBody[struct {
				Items []struct {
					Key       string             `json:"key"`
					Steps     []model.StepRecord `json:"steps"`
					PlanFacts *model.PlanFacts   `json:"plan_facts"`
				} `json:"items"`
			}](t, listedReply)
			if len(listed.Items) != 1 || listed.Items[0].Key != issue {
				t.Fatalf("the issue list did not return %s", issue)
			}
			checkRuns(path, listed.Items[0].Steps)
			if listed.Items[0].PlanFacts == nil {
				t.Fatalf("the issue list returned no plan facts for %s", issue)
			}
			checkRatings(path, listed.Items[0].PlanFacts.Ratings)
		})
	}
}
