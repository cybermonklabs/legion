package fanouttest

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

// GitHubEvent is the stored body of a GitHub event on subject, the envelope the listener publishes
// (contracts.GithubEnvelope), whose payload is payload: the event's JSON document, which the
// envelope holds as a string under its "payload" key. Fan-out decides an event outside the CI kind
// by the repository the payload's "repo" names (githubevent.Repository), so a test gives each such
// event the payload its case needs: RepositoryPayload's, one naming no repository, or one whose
// keys readers disagree on. A CI-kind event is the listener's copy of GitHub's body
// (GitHubCICopy), which no payload of this envelope stands for.
func GitHubEvent(t testing.TB, subject, payload string) []byte {
	t.Helper()
	return storedEnvelope(t, contracts.Envelope{
		EventID: "event", Source: "github", SourceEventID: "delivery", Topic: subject, DedupeKey: "github.delivery",
		IssuedAt: 1, PayloadSummary: "a GitHub event", Payload: payload, TraceID: "trace",
	})
}

// RepositoryPayload is the payload of a pull request event of repository, owner/name as GitHub
// writes it, under the payload's own "repo" key, as contracts' githubPayload writes it. No CI-kind
// event carries it.
func RepositoryPayload(repository string) string {
	payload, _ := json.Marshal(map[string]string{"kind": "pr", "repo": repository})
	return string(payload)
}

// GitHubCICopy is the subject and the stored body of the copy the listener stores of a completed
// delivery of event from owner/repo, GitHub's body whole (contracts.GithubCICopy), and the stored
// body of the marker it stores on that subject in the copy's place when the hub refuses the copy
// as too large (contracts.GithubCICopyMarker), as the webhook route's publishCICopy makes both.
// The body is GitHub's own: event's object, GitHub's repository object, which names owner/repo by
// its full_name and by its owner's login and its name, and no normalized repo; the marker names the
// repository as owner/repo beside the body it leaves out. event is one of the CI events a
// delivery completes: workflow_job, workflow_run, check_run or check_suite.
func GitHubCICopy(t testing.TB, owner, repo, event string) (subject string, copied, marker []byte) {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"action": "completed",
		event: map[string]any{
			"id": 7, "run_id": 8, "run_attempt": 1, "name": "test", "workflow_name": "CI",
			"head_branch": "main", "head_sha": "3484a3fb816e0859fd6e1cea078d76385ff50625",
			"status": "completed", "conclusion": "success",
		},
		"repository": map[string]any{
			"id": 9, "name": repo, "full_name": owner + "/" + repo, "private": false,
			"owner": map[string]any{"login": owner, "id": 10, "type": "Organization"},
		},
		"sender": map[string]any{"login": "octocat", "id": 11, "type": "User"},
	})
	if err != nil {
		t.Fatalf("encode a %s delivery of %s/%s: %v", event, owner, repo, err)
	}
	// The webhook route hands the copy the body encoding/json decodes from the bytes it copies.
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatalf("decode a %s delivery of %s/%s: %v", event, owner, repo, err)
	}
	input := contracts.GithubEnvelopeInput{Event: event, Delivery: "72d3162e-cc78-11e3-81ab-4c9367dc0958", Body: body, EventID: "event", TraceID: "trace"}
	item, ok := contracts.GithubCICopy(input, raw)
	if !ok {
		t.Fatalf("a completed %s delivery of %s/%s has no CI copy", event, owner, repo)
	}
	stand := contracts.GithubCICopyMarker(item, input, len(raw), "too large to publish whole")
	return item.Topic, storedEnvelope(t, item), storedEnvelope(t, stand)
}

// storedEnvelope is envelope as the listener stores it: valid, and encoded as JSON.
func storedEnvelope(t testing.TB, envelope contracts.Envelope) []byte {
	t.Helper()
	if err := envelope.Validate(); err != nil {
		t.Fatalf("a GitHub event on %s: %v", envelope.Topic, err)
	}
	data, err := json.Marshal(envelope)
	if err != nil {
		t.Fatalf("encode a GitHub event on %s: %v", envelope.Topic, err)
	}
	return data
}
