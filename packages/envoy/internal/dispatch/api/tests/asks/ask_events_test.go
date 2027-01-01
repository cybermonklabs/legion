//go:build testhooks

package asks_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func TestIssueAskEventsExposeOpenedEventID(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Ask event identity", "A spec")
	created := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Ship it?",
		"options":  []map[string]string{{"label": "Ship"}},
		"actor":    apitest.SessionActor(),
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create ask: status=%d body=%s", created.Code, created.Body.String())
	}
	ask := apitest.DecodeBody[displaymodel.AskMentionResponse](t, created)
	answered := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/asks/"+ask.ID+"/state", map[string]any{
		"state": "answered", "expected_edited_at": nil, "selected": []string{"Ship"},
	}, "alice")
	if answered.Code != http.StatusOK {
		t.Fatalf("answer ask: status=%d body=%s", answered.Code, answered.Body.String())
	}

	events := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/events", nil, "alice")
	if events.Code != http.StatusOK {
		t.Fatalf("list events: status=%d body=%s", events.Code, events.Body.String())
	}
	rows := apitest.DecodeBody[[]core.ScopedEvent](t, events)

	var openedEventID int64
	for _, row := range rows {
		if row.Type == "ask.opened" {
			openedEventID = row.ID
		}
	}
	if openedEventID == 0 {
		t.Fatal("ask.opened event was not returned")
	}
	var rawPayload []byte
	if err := database.Pool.QueryRow(context.Background(), `
		select payload from events where id = $1
	`, openedEventID).Scan(&rawPayload); err != nil {
		t.Fatalf("read persisted ask.opened payload: %v", err)
	}
	var persisted struct {
		OpenedEventID int64 `json:"opened_event_id"`
	}
	if err := json.Unmarshal(rawPayload, &persisted); err != nil {
		t.Fatalf("decode persisted ask.opened payload: %v", err)
	}
	if persisted.OpenedEventID != openedEventID {
		t.Fatalf("persisted ask.opened opened_event_id=%d, want %d", persisted.OpenedEventID, openedEventID)
	}
	if ask.OpenedEventID == nil || *ask.OpenedEventID != openedEventID {
		t.Fatalf("created ask %s, want opened_event_id %d", created.Body.String(), openedEventID)
	}
	for _, row := range rows {
		if row.Type == "ask.opened" || row.Type == "ask.answered" {
			served, err := json.Marshal(row.Payload)
			if err != nil {
				t.Fatalf("encode the served %s payload: %v", row.Type, err)
			}
			payload, err := model.DecodeEventPayload(row.Type, served)
			if err != nil {
				t.Fatalf("decode the served %s payload %s: %v", row.Type, served, err)
			}
			carried, _ := model.AskOf(model.Event{Type: row.Type, Payload: payload})
			if carried.OpenedEventID == nil || *carried.OpenedEventID != openedEventID {
				t.Fatalf("%s carries %s, want opened_event_id %d", row.Type, served, openedEventID)
			}
		}
	}

	apitest.SeedExec(t, database, "an ask.answered that does not decode",
		`update events set payload = payload || '{"options":7,"referenced_by_count":3,"anchor_artifact":{"slug":"a"},"approval_artifact":{"slug":"b"}}'
		where type = 'ask.answered' and payload->>'id' = $1`, ask.ID)
	for reader, events := range map[string]*httptest.ResponseRecorder{
		"a person":  apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/events?limit=50", nil, "alice"),
		"a session": apitest.SessionRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/events?limit=50", nil),
	} {
		if events.Code != http.StatusOK {
			t.Fatalf("list events beside one that does not decode as %s: status=%d body=%s", reader, events.Code, events.Body.String())
		}
		served := map[string]map[string]json.RawMessage{}
		raw := apitest.DecodeBody[[]struct {
			Payload map[string]json.RawMessage `json:"payload"`
		}](t, events)
		for at, row := range apitest.DecodeBody[[]core.ScopedEvent](t, events) {
			served[row.Type] = raw[at].Payload
		}
		if answered := served["ask.answered"]; string(answered["options"]) != "7" || !strings.Contains(string(served["ask.opened"]["options"]), "Ship") {
			t.Errorf("%s was served %s, want the undecodable ask.answered as it is stored, beside the ask.opened", reader, events.Body.String())
		}
		for _, member := range []string{"referenced_by_count", "anchor_artifact", "approval_artifact"} {
			if stored, given := served["ask.answered"][member]; given {
				t.Errorf("%s was served the stored %s %s of an event that does not decode, want none: it depends on the reader", reader, member, stored)
			}
		}
	}
}

func TestIssueAskEventsHydrateAnchorDocument(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Ask event document", "A quoted passage.")
	created := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/asks", map[string]any{
		"anchor":   map[string]string{"artifact": "spec", "quote": "quoted passage"},
		"question": "What does this mean?",
		"actor":    apitest.SessionActor(),
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create anchored ask: status=%d body=%s", created.Code, created.Body.String())
	}
	ask := apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, created)
	if _, err := database.Pool.Exec(context.Background(), `
		update events
		set payload = jsonb_set(payload, '{anchor_artifact}', jsonb_build_object(
			'project', 'STALE', 'slug', 'old-spec', 'name', 'Old spec', 'primary', false
		))
		where type = 'ask.opened' and payload->>'id' = $1
	`, ask.ID); err != nil {
		t.Fatalf("replace persisted anchor document: %v", err)
	}

	events := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/events", nil, "alice")
	if events.Code != http.StatusOK {
		t.Fatalf("list events: status=%d body=%s", events.Code, events.Body.String())
	}
	type anchorArtifact struct {
		Project string `json:"project"`
		Slug    string `json:"slug"`
		Name    string `json:"name"`
		Primary bool   `json:"primary"`
	}
	rows := apitest.DecodeBody[[]struct {
		Type    string `json:"type"`
		Payload struct {
			ID             string          `json:"id"`
			AnchorArtifact *anchorArtifact `json:"anchor_artifact,omitempty"`
		} `json:"payload"`
	}](t, events)
	for _, row := range rows {
		if row.Type != "ask.opened" || row.Payload.ID != ask.ID {
			continue
		}
		if row.Payload.AnchorArtifact == nil || row.Payload.AnchorArtifact.Project != "TEST" ||
			row.Payload.AnchorArtifact.Slug != "spec" || row.Payload.AnchorArtifact.Name != "spec.md" ||
			!row.Payload.AnchorArtifact.Primary {
			t.Fatalf("ask.opened anchor document = %#v, want TEST/spec spec.md primary", row.Payload.AnchorArtifact)
		}
		return
	}
	t.Fatalf("event rows = %#v, want ask.opened for %s", rows, ask.ID)
}

func TestIssueAskEventsKeepDeletedAnchorDocumentReadable(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Deleted anchor document", "A spec")
	uploaded := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
		"name": "archived.md", "content": "A quoted passage.",
	}, "alice")
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("create anchor document: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	artifact := apitest.DecodeBody[struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}](t, uploaded)
	created := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue.Key+"/asks", map[string]any{
		"anchor":   map[string]string{"artifact": artifact.Artifact.ID, "quote": "quoted passage"},
		"question": "What does this mean?",
		"actor":    apitest.SessionActor(),
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create anchored ask: status=%d body=%s", created.Code, created.Body.String())
	}
	ask := apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, created)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin anchor document delete: %v", err)
	}
	defer tx.Rollback(ctx)
	if err := store.LockOwner(ctx, tx, store.IssueOwner(issue.Key)); err != nil {
		t.Fatalf("lock owner of anchor document: %v", err)
	}
	if err := docs.LockDocumentRoom(ctx, tx, artifact.Artifact.ID); err != nil {
		t.Fatalf("lock room of anchor document: %v", err)
	}
	for _, table := range []string{"doc_snapshots", "doc_updates", "doc_checkpoints", "artifact_versions", "events"} {
		if _, err := tx.Exec(
			ctx,
			"delete from "+table+" where artifact_id = $1",
			artifact.Artifact.ID,
		); err != nil {
			t.Fatalf("delete %s for anchor document: %v", table, err)
		}
	}
	if _, err := tx.Exec(ctx, `
		delete from artifacts where id = $1
	`, artifact.Artifact.ID); err != nil {
		t.Fatalf("delete anchor document: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit anchor document delete: %v", err)
	}
	if err := deps.Docs.Evict(ctx, artifact.Artifact.ID); err != nil {
		t.Fatalf("evict anchor document: %v", err)
	}

	events := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/events", nil, "alice")
	if events.Code != http.StatusOK {
		t.Fatalf("list events with deleted anchor document: status=%d body=%s", events.Code, events.Body.String())
	}
	rows := apitest.DecodeBody[[]struct {
		Type    string `json:"type"`
		Payload struct {
			ID             string `json:"id"`
			AnchorArtifact any    `json:"anchor_artifact,omitempty"`
		} `json:"payload"`
	}](t, events)
	for _, row := range rows {
		if row.Type == "ask.opened" && row.Payload.ID == ask.ID {
			if row.Payload.AnchorArtifact != nil {
				t.Fatalf("ask.opened anchor_artifact = %#v, want omitted for deleted document", row.Payload.AnchorArtifact)
			}
			return
		}
	}
	t.Fatalf("event rows = %#v, want ask.opened for %s", rows, ask.ID)
}
