package telemetrytest

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

// topLevelSelect finds the query's own SELECT, past a WITH clause, and not one in a subquery, a
// string, a quoted name or a comment.
func TestTopLevelSelectFindsTheQuerysOwnSelect(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		query string
		want  int
	}{
		{"SELECT 1", 0},
		{"WITH (SELECT 1) AS x\nselect x", 21},
		{"WITH 'SELECT' AS x SELECT x", 19},
		{"WITH `SELECT` AS x SELECT x", 19},
		{"-- SELECT\nSELECT 1", 10},
		{"/* SELECT */ SELECT 1", 13},
		{"WITH selection AS x SELECT x", 20},
		{"WITH 'it\\'s' AS x SELECT x", 18},
		{"INSERT INTO t VALUES (1)", -1},
	} {
		if got := topLevelSelect(row.query); got != row.want {
			t.Errorf("topLevelSelect(%q) = %d, want %d", row.query, got, row.want)
		}
	}
}

// A github-ci publish is what the CI lane's route stores for the delivery: the envelope
// contracts.GithubCIEnvelope builds over GitHub's body as sent, workflow_job's or workflow_run's,
// on the lane's subject for that event, under the delivery's key; with BodyBytes, that body is
// exactly that many bytes; and with Marker, the marker contracts.GithubCIMarkerEnvelope builds in
// its place, naming the body's size and the reason. Each envelope is compared with the route's own
// function's, field by field, but for the ids and the time each call mints. An event the CI lane
// does not carry is refused.
func TestACIPublishIsTheEnvelopeTheCILaneStores(t *testing.T) {
	t.Parallel()
	const delivery = "0a1b2c3d-4b5a-11f1-8000-0000000000aa"
	job := json.RawMessage(`{"action": "completed", "repository": {"full_name": "acme/gadgets"}, "workflow_job": {"id": 77002, "run_id": 5500, "head_sha": "89abcdef", "status": "completed"}}`)
	run := json.RawMessage(`{"action": "completed", "repository": {"full_name": "acme/gadgets"}, "workflow_run": {"id": 6600, "run_attempt": 1, "head_sha": "89abcdef", "status": "completed", "conclusion": "success"}}`)
	jobEvent, runEvent := json.RawMessage(`"workflow_job"`), json.RawMessage(`"workflow_run"`)
	for _, row := range []struct {
		name      string
		event     string
		publish   Publish
		wantBytes int
	}{
		{"whole job", contracts.GithubWorkflowJob, Publish{Route: "github-ci", Event: jobEvent, Delivery: delivery, Body: job}, 0},
		{"padded job", contracts.GithubWorkflowJob, Publish{Route: "github-ci", Event: jobEvent, Delivery: delivery, Body: job, BodyBytes: 4096}, 4096},
		{"marker of a job", contracts.GithubWorkflowJob, Publish{Route: "github-ci", Event: jobEvent, Delivery: delivery, Body: job, BodyBytes: 4096, Marker: "too large to publish whole: a payload of 4096 bytes"}, 4096},
		{"whole run", contracts.GithubWorkflowRun, Publish{Route: "github-ci", Event: runEvent, Delivery: delivery, Body: run}, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			raw, err := row.publish.CIBody()
			if err != nil {
				t.Fatal(err)
			}
			if row.wantBytes != 0 && len(raw) != row.wantBytes {
				t.Fatalf("CIBody is %d bytes, want %d", len(raw), row.wantBytes)
			}
			decoded, err := contracts.DecodeGithubEvent(row.event, raw)
			if err != nil {
				t.Fatalf("CIBody does not decode as a %s: %v", row.event, err)
			}
			messages, err := row.publish.Messages()
			if err != nil {
				t.Fatal(err)
			}
			if len(messages) != 1 || messages[0].Subject != contracts.GithubCISubject("acme", "gadgets", row.event) {
				t.Fatalf("Messages() = %d messages, the first on %q; want one on the CI lane's subject for %s", len(messages), messages[0].Subject, row.event)
			}
			var got contracts.Envelope
			if err := json.Unmarshal(messages[0].Data, &got); err != nil {
				t.Fatal(err)
			}
			input := contracts.GithubEnvelopeInput{Event: row.event, Delivery: delivery, Body: decoded, EventID: got.EventID, TraceID: got.TraceID}
			want := contracts.GithubCIEnvelope(input, raw)
			if row.publish.Marker != "" {
				want = contracts.GithubCIMarkerEnvelope(input, len(raw), row.publish.Marker)
				if !strings.Contains(got.Payload, row.publish.Marker) {
					t.Errorf("the marker's payload %s does not name its reason %q", got.Payload, row.publish.Marker)
				}
			}
			want.IssuedAt = got.IssuedAt
			if wantJSON, _ := json.Marshal(want); string(wantJSON) != string(messages[0].Data) {
				t.Errorf("Messages() built\n%s\nwant the route's own envelope\n%s", messages[0].Data, wantJSON)
			}
		})
	}
	if _, err := (Publish{Route: "github-ci", Event: json.RawMessage(`"push"`), Delivery: delivery, Body: job}).Messages(); err == nil {
		t.Error("a github-ci publish of push, an event the CI lane does not carry, was built")
	}
}
