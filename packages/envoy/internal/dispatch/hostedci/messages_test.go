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

// ciCopy is one delivery's copy as the webhook listener stores it on the CI copy stream
// (internal/webhook/ci_copy.go): contracts.GithubCICopy of GitHub's body, on the copy stream's
// subject, with the input it was built from.
func ciCopy(t *testing.T, event, delivery, repository string, object map[string]any) (contracts.Envelope, contracts.GithubEnvelopeInput) {
	t.Helper()
	input := contracts.GithubEnvelopeInput{Event: event, Delivery: delivery, Body: githubBody(event, repository, object), EventID: "event-" + delivery, TraceID: "trace-" + delivery}
	raw, err := json.Marshal(input.Body)
	if err != nil {
		t.Fatal(err)
	}
	copied, ok := contracts.GithubCICopy(input, raw)
	if !ok {
		t.Fatalf("contracts.GithubCICopy carries no copy of a %s delivery", event)
	}
	if copied.Topic = contracts.GitHubCICopyReferenceStreamSubject(copied.Topic); copied.Topic == "" {
		t.Fatalf("the %s copy of %s has no subject on the CI copy stream", event, repository)
	}
	return copied, input
}

func encoded(t *testing.T, envelope contracts.Envelope) []byte {
	t.Helper()
	data, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func ciMessage(t *testing.T, event, delivery, repository string, object map[string]any) []byte {
	t.Helper()
	copied, _ := ciCopy(t, event, delivery, repository, object)
	return encoded(t, copied)
}

func runMessage(t *testing.T, delivery, repository string, run map[string]any) []byte {
	t.Helper()
	return ciMessage(t, contracts.GithubWorkflowRun, delivery, repository, run)
}

func jobMessage(t *testing.T, delivery, repository string, job map[string]any) []byte {
	t.Helper()
	return ciMessage(t, contracts.GithubWorkflowJob, delivery, repository, job)
}

// omittedMessage is the marker the webhook listener stores in place of a copy the hub cannot take
// whole (contracts.GithubCICopyMarker).
func omittedMessage(t *testing.T, event, delivery, repository string, object map[string]any) []byte {
	t.Helper()
	copied, input := ciCopy(t, event, delivery, repository, object)
	return encoded(t, contracts.GithubCICopyMarker(copied, input, 4<<20, "too large"))
}
