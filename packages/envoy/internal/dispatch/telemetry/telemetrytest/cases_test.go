package telemetrytest

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

// A case and a directory of symlinks to its files, as a Bazel test's runfiles hold it, are one
// case; a copy of its files elsewhere, a case missing one of its files, and an empty or missing
// directory are not.
func TestSameCaseFollowsRunfilesSymlinksAndNoCopy(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dir := func(name string) string {
		path := filepath.Join(root, name)
		if err := os.Mkdir(path, 0o755); err != nil {
			t.Fatal(err)
		}
		return path
	}
	source, runfiles, copied, partial, empty := dir("source"), dir("runfiles"), dir("copied"), dir("partial"), dir("empty")
	for _, name := range []string{"01-publish.json", "rows.sql", "rows.want"} {
		if err := os.WriteFile(filepath.Join(source, name), []byte(name), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(source, name), filepath.Join(runfiles, name)); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(copied, name), []byte(name), 0o644); err != nil {
			t.Fatal(err)
		}
		if name != "rows.want" {
			if err := os.Symlink(filepath.Join(source, name), filepath.Join(partial, name)); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, row := range []struct {
		a, b string
		want bool
	}{
		{source, source, true},
		{source, runfiles, true},
		{runfiles, source, true},
		{source, copied, false},
		{source, partial, false},
		{empty, empty, false},
		{source, filepath.Join(root, "missing"), false},
	} {
		if got := SameCase(row.a, row.b); got != row.want {
			t.Errorf("SameCase(%s, %s) = %t, want %t", filepath.Base(row.a), filepath.Base(row.b), got, row.want)
		}
	}
}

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
			var decoded map[string]any
			if err := json.Unmarshal(raw, &decoded); err != nil {
				t.Fatalf("CIBody is no JSON object: %v", err)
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
			body, err := contracts.DecodeGithubEvent(row.event, raw)
			if err != nil {
				t.Fatal(err)
			}
			input := contracts.GithubEnvelopeInput{Event: row.event, Delivery: delivery, Body: body, EventID: got.EventID, TraceID: got.TraceID}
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

// A github-rate publish is the message INFRA-3663's intake plan (section W1-I) defines: on the
// notification stream's subject of its scope, notifications.envoy.github_rate.<scope>.<id> as the
// examples file's version 10 gives it, the account made one subject token; source the payload's
// program; source_event_id and dedupe_key the id I3 builds, with process_started_at in unix
// nanoseconds; event_id and trace_id 32 lowercase hex; the summary worded as the lane's example of
// the kind words it, with the calls and holds the payload counts, where a call refused locally
// under a hold (status class refused) is no call, as the example's 57 calls leave its 3 refused
// out; and the payload compact. Each build mints a new event_id, which names no
// copy: the id stays. Where the publish gives a subject, an id or a source, the message takes it
// instead.
func TestAGithubRatePublishIsTheMessageTheIntakePlanDefines(t *testing.T) {
	t.Parallel()
	payload := func(scopeKind, scopeID string) json.RawMessage {
		return json.RawMessage(`{"scope_kind": "` + scopeKind + `", "scope_id": "` + scopeID + `", "app_id": 5341305, "installation_id": 171974194,
			"account": "acme.widgets", "deployment": "dispatch", "project": "", "program": "dispatch", "process": "dispatch-6b9f7c-x2k4p/1",
			"process_started_at": "2026-12-18T09:58:00.123456789Z", "seq": 7, "read_at": "2026-12-18T10:06:30Z",
			"previous_read_at": "2026-12-18T10:05:30Z", "leaving": false, "windows": [],
			"callers": [{"caller": "api", "calls": [{"resource": "core", "status_class": "2xx", "count": 40}, {"resource": "core", "status_class": "304", "count": 2}, {"resource": "core", "status_class": "refused", "count": 5}]}, {"caller": "idle", "calls": []}],
			"holds_set": [{"hold_id": "installation:171974194@1797588012000"}]}`)
	}
	const started = "1797587880123456789"
	for _, row := range []struct {
		name                         string
		publish                      Publish
		subject, id, source, summary string
	}{
		{"installation", Publish{Route: "github-rate", Payload: payload("installation", "171974194")},
			"notifications.envoy.github_rate.acme_widgets._", "github-rate.dispatch.dispatch.dispatch-6b9f7c-x2k4p/1." + started + ".installation.171974194.7", "dispatch", "github rate dispatch installation 171974194 seq 7: 42 calls, 1 hold"},
		{"app", Publish{Route: "github-rate", Payload: payload("app", "5341305")},
			"notifications.envoy.github_rate._app.5341305", "github-rate.dispatch.dispatch.dispatch-6b9f7c-x2k4p/1." + started + ".app.5341305.7", "dispatch", "github rate dispatch app 5341305 seq 7: 42 calls, 1 hold"},
		{"none", Publish{Route: "github-rate", Payload: payload("none", "dispatch")},
			"notifications.envoy.github_rate._none.dispatch", "github-rate.dispatch.dispatch.dispatch-6b9f7c-x2k4p/1." + started + ".none.dispatch.7", "dispatch", "github rate dispatch none dispatch seq 7: 42 calls, 1 hold"},
		{"given", Publish{Route: "github-rate", Payload: payload("none", "dispatch"), Subject: "notifications.envoy.github_rate._none.other", ID: "github-rate.given", Source: "broker"},
			"notifications.envoy.github_rate._none.other", "github-rate.given", "broker", "github rate dispatch none dispatch seq 7: 42 calls, 1 hold"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			first, err := row.publish.Messages()
			if err != nil {
				t.Fatal(err)
			}
			again, err := row.publish.Messages()
			if err != nil {
				t.Fatal(err)
			}
			if len(first) != 1 || len(again) != 1 {
				t.Fatalf("Messages() = %d and %d messages, want one each", len(first), len(again))
			}
			var got, second contracts.Envelope
			if err := json.Unmarshal(first[0].Data, &got); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(again[0].Data, &second); err != nil {
				t.Fatal(err)
			}
			if first[0].Subject != row.subject || got.Topic != row.subject {
				t.Errorf("subject %q, topic %q; want %q", first[0].Subject, got.Topic, row.subject)
			}
			if got.SourceEventID != row.id || got.DedupeKey != row.id || got.Source != row.source || got.PayloadSummary != row.summary {
				t.Errorf("source_event_id %q, dedupe_key %q, source %q, summary %q; want the id %q, the id, %q and %q", got.SourceEventID, got.DedupeKey, got.Source, got.PayloadSummary, row.id, row.source, row.summary)
			}
			if want, _ := compact(row.publish.Payload); got.Payload != want {
				t.Errorf("payload %s, want the case's payload compact %s", got.Payload, want)
			}
			hex := regexp.MustCompile(`^[0-9a-f]{32}$`)
			if !hex.MatchString(got.EventID) || !hex.MatchString(got.TraceID) || got.EventID == second.EventID || second.SourceEventID != got.SourceEventID {
				t.Errorf("two builds carry event_id %q and %q (trace_id %q) and ids %q and %q; want a new event_id of 32 lowercase hex each, and one id", got.EventID, second.EventID, got.TraceID, got.SourceEventID, second.SourceEventID)
			}
		})
	}
	if _, err := (Publish{Route: "github-rate", Payload: json.RawMessage(`{"scope_kind": "installation", "account": "a", "program": "dispatch", "process_started_at": "1797587880"}`)}).Messages(); err == nil {
		t.Error("a publish whose process_started_at is no RFC 3339 time and that gives no id built a message, want an error asking for its id")
	}
	if _, err := (Publish{Route: "github-rate", Payload: payload("user", "1")}).Messages(); err == nil {
		t.Error("a publish of scope_kind user built a message, want an error: that scope has no subject")
	}
	// A count that is no number, as the store's malformed test sends, still builds its message, and
	// the summary counts only the counts that are numbers.
	odd := json.RawMessage(strings.Replace(string(payload("installation", "171974194")), `"count": 40`, `"count": "40"`, 1))
	messages, err := (Publish{Route: "github-rate", Payload: odd}).Messages()
	if err != nil || len(messages) != 1 {
		t.Fatalf("a publish with a count that is no number built %d messages, %v; want one", len(messages), err)
	}
	var item contracts.Envelope
	if err := json.Unmarshal(messages[0].Data, &item); err != nil {
		t.Fatal(err)
	}
	if want := "github rate dispatch installation 171974194 seq 7: 2 calls, 1 hold"; item.PayloadSummary != want {
		t.Errorf("the summary of a publish with a count that is no number is %q, want %q", item.PayloadSummary, want)
	}
}
