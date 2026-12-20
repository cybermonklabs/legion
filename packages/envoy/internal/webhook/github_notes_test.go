package webhook

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
)

// A check run the verdict rule leaves out is recorded on no record, and its id is noted on its
// suite so the store still counts it, whether the delivery names its pull request or names none:
// a GitHub Actions job named tester is no verdict App's run. A run the rule keeps is noted as
// dropped nowhere. A failed note is answered as a failed record is, so GitHub sends the delivery
// again.
func TestARunTheVerdictRuleDropsIsNotedOnItsSuite(t *testing.T) {
	const verdictApp = "77"
	pulls := []any{map[string]any{"number": float64(7)}}
	t.Run("a run that names its pull request", func(t *testing.T) {
		logged := captureLog(t)
		recorder := &mockRecorder{}
		handler := GitHubHandler("s", "@legion", verdictApp, &mockPublisher{}, recorder, NewBodyBudget(DefaultBodyBudget, nil))
		response, _ := postHeld(t, handler, logged, "check_run", heldRunBody("tester", "15368", "feature/x", pulls))
		if response.Code != http.StatusOK || len(recorder.calls) != 0 || len(recorder.droppedCalls) != 1 {
			t.Fatalf("status=%d records=%+v dropped=%+v, want 200, no record and one dropped note", response.Code, recorder.calls, recorder.droppedCalls)
		}
		if o := recorder.droppedCalls[0]; o.CheckRunID != 500 || o.SuiteID != "900" || o.Number != "7" || o.SHA != heldSHA {
			t.Fatalf("the dropped note carried %+v, want run 500 of suite 900 on pull request 7", o)
		}
	})
	t.Run("a run that names no pull request", func(t *testing.T) {
		logged := captureLog(t)
		recorder := &mockRecorder{}
		handler := GitHubHandler("s", "@legion", verdictApp, &mockPublisher{}, recorder, NewBodyBudget(DefaultBodyBudget, nil))
		response, _ := postHeld(t, handler, logged, "check_run", heldRunBody("tester", "15368", "feature/x", []any{}))
		if response.Code != http.StatusOK || len(recorder.heldCalls) != 0 || len(recorder.droppedCalls) != 1 {
			t.Fatalf("status=%d held=%+v dropped=%+v, want 200, no held record and one dropped note", response.Code, recorder.heldCalls, recorder.droppedCalls)
		}
		if o := recorder.droppedCalls[0]; o.CheckRunID != 500 || o.SuiteID != "900" || o.Number != "" {
			t.Fatalf("the dropped note carried %+v, want run 500 of suite 900 with no number", o)
		}
	})
	t.Run("a run the rule keeps", func(t *testing.T) {
		logged := captureLog(t)
		recorder := &mockRecorder{}
		handler := GitHubHandler("s", "@legion", verdictApp, &mockPublisher{}, recorder, NewBodyBudget(DefaultBodyBudget, nil))
		if response, _ := postHeld(t, handler, logged, "check_run", heldRunBody("unit", "15368", "feature/x", pulls)); response.Code != http.StatusOK || len(recorder.calls) != 1 || len(recorder.droppedCalls) != 0 {
			t.Fatalf("status=%d records=%+v dropped=%+v, want 200, one record and no dropped note", response.Code, recorder.calls, recorder.droppedCalls)
		}
	})
	t.Run("a note that fails", func(t *testing.T) {
		logged := captureLog(t)
		recorder := &mockRecorder{droppedErr: errors.New("the CI bucket did not answer")}
		handler := GitHubHandler("s", "@legion", verdictApp, &mockPublisher{}, recorder, NewBodyBudget(DefaultBodyBudget, nil))
		if response, _ := postHeld(t, handler, logged, "check_run", heldRunBody("tester", "15368", "feature/x", pulls)); response.Code < 500 {
			t.Fatalf("a failed note answered %d, want a 5xx GitHub sends again", response.Code)
		}
	})
}

// workflowJobBody is a workflow_job delivery of action for job id in attempt of its workflow run,
// at heldSHA.
func workflowJobBody(action string, id, attempt int) map[string]any {
	return map[string]any{
		"action": action,
		"workflow_job": map[string]any{
			"id": float64(id), "run_id": float64(70), "run_attempt": float64(attempt), "head_sha": heldSHA,
			"name": "unit", "status": action, "workflow_name": "ci",
		},
		"sender":     map[string]any{"login": "ci", "type": "Bot"},
		"repository": heldRepository(),
	}
}

// recordingLane is a CI lane that keeps each envelope the route publishes on it.
type recordingLane struct{ published []contracts.Envelope }

func (l *recordingLane) PublishCI(_ context.Context, item contracts.Envelope) (bus.StoredAck, error) {
	l.published = append(l.published, item)
	return bus.StoredAck{Sequence: uint64(len(l.published))}, nil
}

// postJob posts body as a signed workflow_job delivery under a delivery GUID, which the CI lane
// stores a delivery under alone, and answers the handler's response.
func postJob(t *testing.T, handler http.HandlerFunc, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode the delivery: %v", err)
	}
	req := httptest.NewRequest(http.MethodPost, "/webhook/github", strings.NewReader(string(raw)))
	req.Header.Set("X-GitHub-Delivery", "6c1f2a3b-4d5e-11ef-8a9b-0c1d2e3f4a5b")
	req.Header.Set("X-GitHub-Event", contracts.GithubWorkflowJob)
	req.Header.Set("X-Hub-Signature-256", githubSign("s", raw))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, req)
	return response
}

// Every workflow_job delivery, whatever its action, places its job in its attempt on the records
// the store holds of its commit, and then publishes its copy: a failed note publishes nothing and
// is answered with a 5xx, so GitHub sends the delivery again and the note is not lost.
func TestAWorkflowJobDeliveryNotesItsAttemptBeforeItsPublish(t *testing.T) {
	handler := func(recorder *mockRecorder, lane *recordingLane) http.HandlerFunc {
		return GitHubHandler("s", "@legion", "", &mockPublisher{}, recorder, NewBodyBudget(DefaultBodyBudget, nil),
			WithCILane(lane, metrics.New().NewCounter("envoy_webhook_ci_lane_total", "test")))
	}
	for _, action := range []string{"queued", "in_progress", "completed"} {
		t.Run(action, func(t *testing.T) {
			captureLog(t)
			recorder, lane := &mockRecorder{}, &recordingLane{}
			response := postJob(t, handler(recorder, lane), workflowJobBody(action, 500, 2))
			want := contracts.JobAttempt{Owner: "example-org", Repo: "example-repo", SHA: heldSHA, JobID: 500, Attempt: 2}
			if response.Code != http.StatusOK || len(recorder.jobCalls) != 1 || recorder.jobCalls[0] != want {
				t.Fatalf("status=%d job notes=%+v, want 200 and one note %+v", response.Code, recorder.jobCalls, want)
			}
			if len(lane.published) != 1 {
				t.Fatalf("the delivery published %d copies on the CI lane, want 1", len(lane.published))
			}
		})
	}
	t.Run("a note that fails", func(t *testing.T) {
		captureLog(t)
		recorder, lane := &mockRecorder{jobErr: errors.New("the CI bucket did not answer")}, &recordingLane{}
		response := postJob(t, handler(recorder, lane), workflowJobBody("completed", 500, 2))
		if response.Code < 500 || len(lane.published) != 0 {
			t.Fatalf("a failed note answered %d and published %d copies, want a 5xx and nothing published", response.Code, len(lane.published))
		}
	})
}
