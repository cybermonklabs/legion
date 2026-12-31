package hostedci

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

const exampleSHA = "0123456789abcdef0123456789abcdef01234567"

func exampleRun(id, attempt int64, status, conclusion string) map[string]any {
	run := map[string]any{
		"id": id, "run_attempt": attempt, "path": ".github/workflows/envoy.yaml", "head_branch": "main",
		"head_sha": exampleSHA, "event": "push", "status": status, "conclusion": nil,
		"run_started_at": "2026-12-30T10:00:00Z", "updated_at": "2026-12-30T10:05:00Z",
	}
	if conclusion != "" {
		run["conclusion"] = conclusion
	}
	return run
}

func exampleJob(id, runID, attempt int64, status, conclusion string) map[string]any {
	job := map[string]any{
		"id": id, "run_id": runID, "run_attempt": attempt, "name": "build", "head_sha": exampleSHA,
		"status": status, "conclusion": nil, "started_at": "2026-12-30T10:01:00Z", "completed_at": nil,
	}
	if conclusion != "" {
		job["conclusion"] = conclusion
		job["completed_at"] = "2026-12-30T10:04:00Z"
	}
	return job
}

func githubBody(event, repository string, object map[string]any) map[string]any {
	return map[string]any{
		"action":     "completed",
		event:        object,
		"repository": map[string]any{"full_name": repository, "id": 2000001},
	}
}

func ciMessage(t *testing.T, event, delivery, repository string, object map[string]any) []byte {
	t.Helper()
	body := githubBody(event, repository, object)
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	envelope := contracts.GithubCIEnvelope(contracts.GithubEnvelopeInput{Event: event, Delivery: delivery, Body: body, EventID: "event-" + delivery, TraceID: "trace-" + delivery}, raw)
	data, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func runMessage(t *testing.T, delivery, repository string, run map[string]any) []byte {
	t.Helper()
	return ciMessage(t, contracts.GithubWorkflowRun, delivery, repository, run)
}

func jobMessage(t *testing.T, delivery, repository string, job map[string]any) []byte {
	t.Helper()
	return ciMessage(t, contracts.GithubWorkflowJob, delivery, repository, job)
}

func omittedMessage(t *testing.T, event, delivery, repository string, object map[string]any) []byte {
	t.Helper()
	envelope := contracts.GithubCIMarkerEnvelope(contracts.GithubEnvelopeInput{
		Event: event, Delivery: delivery, Body: githubBody(event, repository, object), EventID: "event-" + delivery, TraceID: "trace-" + delivery,
	}, 4<<20, "too large")
	data, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
