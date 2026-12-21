package fanouttest

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

// GitHubEvent is the stored body of a GitHub event on subject, the envelope the listener publishes
// (contracts.GithubEnvelope), whose payload is payload: the event's JSON document, which the
// envelope holds as a string under its "payload" key. Fan-out decides the event by the repository
// the payload's "repo" names (githubevent.Repository), so a test gives each event the payload its
// case needs: RepositoryPayload's, one naming no repository, or one whose keys readers disagree on.
func GitHubEvent(t testing.TB, subject, payload string) []byte {
	t.Helper()
	envelope := contracts.Envelope{
		EventID: "event", Source: "github", SourceEventID: "delivery", Topic: subject, DedupeKey: "github.delivery",
		IssuedAt: 1, PayloadSummary: "a GitHub event", Payload: payload, TraceID: "trace",
	}
	if err := envelope.Validate(); err != nil {
		t.Fatalf("a GitHub event on %s: %v", subject, err)
	}
	data, err := json.Marshal(envelope)
	if err != nil {
		t.Fatalf("encode a GitHub event on %s: %v", subject, err)
	}
	return data
}

// RepositoryPayload is the payload of a pull request event of repository, owner/name as GitHub
// writes it, under the payload's own "repo" key, as contracts' githubPayload writes it.
func RepositoryPayload(repository string) string {
	payload, _ := json.Marshal(map[string]string{"kind": "pr", "repo": repository})
	return string(payload)
}
