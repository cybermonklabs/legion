//go:build testhooks

package conversations_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestEventAnswersCutServerFieldsAfterTheStoredEventIsRead(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{}, nil)
	issue := testserver.CreatePlainIssue(t, rig.Handler, "PUB")
	document := apitest.UploadDocument(t, rig.Handler, "/api/v1/projects/PUB", "proof.md", "Visible document").Artifact
	since := apitest.EventHead(t, rig.Database)
	live := rig.Dial(t, apitest.WithBearer("agent-token"))
	testserver.SubscribeEvents(t, live, "live", &since)
	const payload = `{"title":"Visible title","references_changed":[{"kind":"issue","id":"PUB-2","project":"PUB"}],"references_changed_truncated_projects":{"issue":{"PUB":101}},"result_sources":[{"project":"PUB","role":"tester"}],"event_projects":["PUB"]}`
	appendEvent := func(event model.Event) model.Event {
		t.Helper()
		tx, err := rig.Database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(t.Context())
		written, err := rig.Served.Deps.Events.Append(t.Context(), tx, event)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(t.Context(), `update events set payload = $2 where id = $1`, written.ID, payload); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
		return written
	}
	issueEvent := appendEvent(model.IssueUpdated.New(model.Event{IssueKey: &issue}, model.Actor{Kind: "user", ID: "alice"}, model.IssueEventPayload{}))
	artifactEvent := appendEvent(model.ArtifactRenamed.New(model.Event{ArtifactID: &document.ID}, model.Actor{Kind: "user", ID: "alice"}, model.ArtifactRenamedEventPayload{}))
	assertCut := func(where string, payload json.RawMessage) {
		t.Helper()
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(payload, &fields); err != nil {
			t.Fatalf("%s payload: %v: %s", where, err, payload)
		}
		for _, field := range []string{"references_changed_truncated_projects", "result_sources", "event_projects"} {
			if _, held := fields[field]; held {
				t.Errorf("%s exposed %s: %s", where, field, payload)
			}
		}
		if bytes.Contains(fields["references_changed"], []byte(`"project"`)) || string(fields["title"]) != `"Visible title"` || !bytes.Contains(fields["references_changed"], []byte("PUB-2")) {
			t.Errorf("%s did not cut only server fields: %s", where, payload)
		}
	}
	for _, written := range []model.Event{issueEvent, artifactEvent} {
		_, got := testserver.NextEvent(t, live, "live")
		if got.ID != written.ID {
			t.Fatalf("live event %d, want %d", got.ID, written.ID)
		}
		assertCut("live", got.Payload)
	}
	replay := rig.Dial(t, apitest.WithBearer("agent-token"))
	testserver.SubscribeEvents(t, replay, "replay", &since)
	for _, written := range []model.Event{issueEvent, artifactEvent} {
		_, got := testserver.NextEvent(t, replay, "replay")
		if got.ID != written.ID {
			t.Fatalf("replayed event %d, want %d", got.ID, written.ID)
		}
		assertCut("replay", got.Payload)
	}
	for _, path := range []string{
		"/api/v1/issues/" + issue + "/events?ids=" + strconv.FormatInt(issueEvent.ID, 10),
		"/api/v1/artifacts/" + document.ID + "/events",
		"/api/v1/events/log?after=" + strconv.FormatInt(since, 10),
		"/api/v2/issues/" + issue + "/events",
		"/api/v2/artifacts/" + document.ID + "/events",
		"/api/v2/events?after=" + strconv.FormatInt(since, 10),
	} {
		response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", path, response.Code, response.Body)
		}
		var rows []apitest.FeedEvent
		if bytes.HasPrefix(response.Body.Bytes(), []byte("[")) {
			rows = apitest.DecodeBody[[]apitest.FeedEvent](t, response)
		} else {
			rows = apitest.DecodeBody[struct {
				Items []apitest.FeedEvent `json:"items"`
			}](t, response).Items
		}
		seen := false
		for _, row := range rows {
			if row.ID == issueEvent.ID || row.ID == artifactEvent.ID {
				seen = true
				assertCut(path, row.Payload)
			}
		}
		if !seen {
			t.Errorf("%s returned neither fixture event: %s", path, response.Body)
		}
	}
	for _, written := range []model.Event{issueEvent, artifactEvent} {
		var stored json.RawMessage
		if err := rig.Database.Pool.QueryRow(t.Context(), `select payload from events where id = $1`, written.ID).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		internal, err := rig.Served.ReadEventRows(core.AsServerForTest(store.WithSystemWork(t.Context())), model.Actor{Kind: "user", ID: "alice"}, core.EventSelect+` where e.id = $1`, written.ID)
		if err != nil || len(internal) != 1 {
			t.Fatalf("raw auth/projection input: %v, %v", internal, err)
		}
		for _, held := range []json.RawMessage{stored, internal[0].Payload.(json.RawMessage)} {
			for _, field := range []string{"project", "references_changed_truncated_projects", "result_sources", "event_projects"} {
				if !bytes.Contains(held, []byte(`"`+field+`"`)) {
					t.Errorf("the stored/auth/projection input lost %s: %s", field, held)
				}
			}
		}
	}
}

func TestAnEventWithoutServerFieldsKeepsItsPayloadBytes(t *testing.T) {
	t.Parallel()
	const payload = `{ "title" : "Public title", "references_changed" : [{"kind":"issue","id":"PUB-2"}] }`
	event := apitest.LiveFixtureEvent()
	event.Payload = json.RawMessage(payload)
	shown, err := core.EventAnswerPayload(event)
	if err != nil || !bytes.Equal(shown.(json.RawMessage), []byte(payload)) || string(event.Payload.(json.RawMessage)) != payload {
		t.Fatalf("a public payload changed: %s, %v", shown, err)
	}
	bad := event
	bad.Payload = json.RawMessage(`{"references_changed":[7]}`)
	if _, err := core.EncodeLiveEvent(bad); err == nil {
		t.Fatal("a malformed reference entry was sent as a live event")
	}
}
