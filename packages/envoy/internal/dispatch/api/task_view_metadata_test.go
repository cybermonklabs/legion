package api

import (
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestTaskViewsReadTheOriginalLaunchAndRetroRating(t *testing.T) {
	rig := newTaskWorkflowRig(t)
	issue, project := rig.issue.Key, legionProjectOf(rig.issue.Key)
	const planned = "configured-model"
	const executed = "anthropic/observed-model"
	const reason = "The plan gave the checker the right files."
	ended := at(42)
	rig.setPlan(t, map[string]any{"id": "rated", "role": "retro", "model": planned},
		map[string]any{"id": "unrated", "role": "retro"}, map[string]any{"id": "history", "role": "retro"})
	writeRetro := func(task string, rating *int, why *string, historical bool) report.Receipt {
		t.Helper()
		team := uuid.NewString()
		attempt := rig.take(t, task, team)
		worker := rig.worker(t, "session-retro-"+task)
		binding := rig.confirm(t, attempt, team, worker)
		if task == "rated" {
			wantStatus(t, "record the observed model and end under the exact launch binding",
				rig.call(t, http.MethodPut, "/runs/"+attempt+"/launches/1/execution", rig.daemon,
					report.LaunchExecution{TeamRun: team, BindingID: binding, ExecutionModel: new(executed), EndedAt: &ended}), http.StatusOK)
		}
		state := report.Accepted
		if historical {
			wantStatus(t, "stop the exact retro before its report arrives", rig.call(t, http.MethodPost,
				"/tasks/"+task+"/release/close", rig.daemon, map[string]string{"team_run": team, "attempt": attempt}), http.StatusOK)
			state = report.Historical
		}
		response := wantStatus(t, "accept the signed report from the original launch",
			rig.submit(t, attempt, binding, worker, report.Facts{Summary: "Retro for " + task, Rating: rating, RatingReason: why}), http.StatusOK)
		receipt := decodeBody[report.Receipt](t, response)
		if receipt.ID == "" || receipt.Run != attempt || receipt.Launch != 1 || receipt.Session != worker.Token || receipt.Status != state {
			t.Fatalf("wrong stored report for %s: %+v", task, receipt)
		}
		if (rating == nil) != (receipt.Rating == nil) || (why == nil) != (receipt.RatingReason == nil) ||
			rating != nil && (*receipt.Rating != *rating || *receipt.RatingReason != *why) {
			t.Fatalf("signed report did not retain the authored rating of %s: %s", task, response.Body)
		}
		return receipt
	}
	rated := writeRetro("rated", new(4), new(reason), false)
	unrated := writeRetro("unrated", nil, nil, false)
	historical := writeRetro("history", new(2), new("A stopped retro supplied a separate view."), true)

	steps := wantStatus(t, "read the original launch and reports through Steps", dispatchRequest(t, rig.handler,
		http.MethodGet, "/api/v1/issues/"+issue+"/steps", nil, "alice"), http.StatusOK)
	view := decodeBody[IssueSteps](t, steps).TaskWorkflow
	if view == nil || len(view.Attempts) != 3 {
		t.Fatalf("Steps did not carry the three recorded attempts: %s", steps.Body)
	}
	for _, written := range []report.Receipt{rated, unrated, historical} {
		found := false
		for _, attempt := range view.Attempts {
			if attempt.ID != written.Run {
				continue
			}
			found = true
			if len(attempt.Reports) != 1 || len(attempt.Launches) != 1 {
				t.Fatalf("the original attempt %s lost its launch or report: %s", written.Run, steps.Body)
			}
			got, launch := attempt.Reports[0], attempt.Launches[0]
			if got.ID != written.ID || got.Launch != written.Launch || got.Session != written.Session || got.Status != written.Status {
				t.Errorf("Steps selected the wrong original receipt: got %+v, written %+v", got, written)
			}
			if written.Rating == nil {
				if got.Rating != nil || got.RatingReason != nil {
					t.Errorf("Steps added a rating to the unrated receipt: %+v", got)
				}
			} else if got.Rating == nil || *got.Rating != *written.Rating || got.RatingReason == nil || *got.RatingReason != *written.RatingReason {
				t.Errorf("Steps omitted the rating or reason of the written receipt %s: %+v", written.ID, got)
			}
			if written.ID == rated.ID {
				if launch.ExecutionModel == nil || *launch.ExecutionModel != executed || launch.EndedAt == nil || !launch.EndedAt.Equal(ended) {
					t.Errorf("Steps lost the exact launch execution facts: %+v", launch)
				}
			} else if launch.ExecutionModel != nil || launch.EndedAt != nil {
				t.Errorf("Steps added execution facts to an unobserved launch: %+v", launch)
			}
		}
		if !found {
			t.Errorf("Steps lost the original attempt %s", written.Run)
		}
	}

	closeIssue(t, rig.handler, issue)
	wantRating := func(rows []model.FinishedIssue) {
		t.Helper()
		if len(rows) != 1 || rows[0].Issue != issue || rows[0].Attempts == nil || *rows[0].Attempts != 3 {
			t.Fatalf("project reader did not return the single finished issue and its three attempts: %+v", rows)
		}
		if len(rows[0].Ratings) != 1 {
			t.Errorf("project reader returned %+v, want just the authored rating for standing retro %s", rows[0].Ratings, rated.Run)
			return
		}
		got := rows[0].Ratings[0]
		if got.StepID != rated.Run || got.Rating != 4 || got.Reason != reason || got.EndedAt == nil || !got.EndedAt.Equal(ended) {
			t.Errorf("project reader returned %+v, want the exact rating, reason and observed end for %s", got, rated.Run)
		}
	}
	wantRating(readPlans(t, rig.handler, project, "?planned_or_rated=true").Issues)
	path := "/api/v2/projects/" + project + "/plans"
	page := decodeBody[page[model.FinishedIssue]](t, wantStatus(t, "read the finished issue through the Delivery route",
		dispatchRequest(t, rig.handler, http.MethodGet, path, nil, "alice"), http.StatusOK))
	wantRating(page.Items)
}
