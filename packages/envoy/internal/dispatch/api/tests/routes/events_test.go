//go:build testhooks

package routes_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model/payloadcases"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/apiform"
)

func TestEventPayloadsAreServedAsStoredForEveryEventKind(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{}, nil)
	handler, database := rig.Handler, rig.Database
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Event response bytes", "A spec")
	created := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Which path?",
		"actor":    apitest.SessionActor(),
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create ask: status=%d body=%s", created.Code, created.Body.String())
	}
	ask := apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, created)

	eventTypes := []string{
		"issue.created", "issue.updated", "issue.closed", "issue.reopened", "issue.claimed", "issue.released", "issue.deployed",
		"issue.pull_request_attribution_changed", "issue.pull_request_closed", "issue.role_holders_changed",
		"child.added", "child.removed", "child.status",
		"artifact.created", "artifact.version", "artifact.human_edited", "artifact.approved", "artifact.changes_requested",
		"ask.opened", "ask.anchor_refreshed", "ask.answered", "ask.resolved", "ask.edited", "ask.handed_back", "ask.asked_of",
		"ask.follower_added", "ask.follower_removed", "thread.follower_added", "thread.follower_removed",
		"comment.created", "comment.delivery", "comment.answered", "comment.resolved", "comment.reopened",
		"comment.edited", "comment.deleted", "comment.anchor_refreshed", "suggestion.accepted", "suggestion.rejected",
		"subscription.remove_requested", "subscription.removed",
		"message.created", "message.answered", "message.edited", "message.deleted", "message.delivery",
		"message.accepted", "message.withdrawn", "handoff.recorded", "role.undelivered",
		"block.repaired", "block.invalid", "result.recorded", "result.retracted",
		"project.created", "project.updated", "settings.repo_project.updated", "settings.architecture_source.updated",
		"settings.project_default_assignee.updated", "settings.spec_source.updated",
		"architecture.synced", "architecture.sync_failed", "user_state.updated", "user_agent_state.updated",
		"user_thread_state.updated", "decision.kept", "priority.updated",
	}
	askEventTypes := map[string]bool{
		"ask.opened": true, "ask.anchor_refreshed": true, "ask.answered": true, "ask.resolved": true,
		"ask.edited": true, "ask.handed_back": true, "ask.asked_of": true,
	}
	type storedEvent struct {
		eventType string
		ask       bool
		payload   []byte
	}
	var lastSeq int
	if err := database.Pool.QueryRow(context.Background(), `select last_seq from issues where key = $1`, issue.Key).Scan(&lastSeq); err != nil {
		t.Fatalf("read issue sequence: %v", err)
	}
	firstSeq := lastSeq
	var firstID int64
	stored := map[int64]storedEvent{}
	const nonAskPayload = `{"zeta":"last","scaled":1.00,"precise":9007199254740993,"alpha":{"kept":true},"values":["one","two"],"html":"a < b && c > d","separators":"x\u2028y\u2029z"}`
	for _, eventType := range eventTypes {
		lastSeq++
		payload := nonAskPayload
		isAsk := askEventTypes[eventType]
		if isAsk {
			payload = fmt.Sprintf(`{"id":%q,"anchor":null}`, ask.ID)
		}
		var id int64
		var text string
		if err := database.Pool.QueryRow(context.Background(), `
			insert into events (issue_key, seq, type, actor, payload, notify)
			values ($1, $2, $3, '{"kind":"session","id":"session-0123456789abcdef"}'::jsonb, $4::jsonb, false)
			returning id, payload::text
		`, issue.Key, lastSeq, eventType, payload).Scan(&id, &text); err != nil {
			t.Fatalf("insert %s event: %v", eventType, err)
		}
		if firstID == 0 {
			firstID = id
		}
		var compacted bytes.Buffer
		if err := json.Compact(&compacted, []byte(text)); err != nil {
			t.Fatalf("compact stored %s payload %s: %v", eventType, text, err)
		}
		var escaped bytes.Buffer
		json.HTMLEscape(&escaped, compacted.Bytes())
		stored[id] = storedEvent{eventType: eventType, ask: isAsk, payload: escaped.Bytes()}
	}

	type servedEvent struct {
		ID      int64           `json:"id"`
		Type    string          `json:"type"`
		Payload json.RawMessage `json:"payload"`
	}
	checkServed := func(surface string, served []servedEvent) {
		t.Helper()
		seen := map[int64]bool{}
		for _, event := range served {
			want, ok := stored[event.ID]
			if !ok {
				continue
			}
			seen[event.ID] = true
			if event.Type != want.eventType {
				t.Fatalf("%s event %d type = %s, want %s", surface, event.ID, event.Type, want.eventType)
			}
			if !want.ask {
				if !bytes.Equal(event.Payload, want.payload) {
					t.Fatalf("%s %s payload = %s, want stored jsonb text %s", surface, event.Type, event.Payload, want.payload)
				}
				continue
			}
			var payload map[string]json.RawMessage
			if err := json.Unmarshal(event.Payload, &payload); err != nil {
				t.Fatalf("%s decode %s payload: %v", surface, event.Type, err)
			}
			for _, field := range []string{"opened_event_id", "referenced_by_count"} {
				if _, ok := payload[field]; !ok {
					t.Fatalf("%s %s payload = %s, want hydrated %s", surface, event.Type, event.Payload, field)
				}
			}
			if string(payload["id"]) != fmt.Sprintf("%q", ask.ID) {
				t.Fatalf("%s %s payload id = %s, want %q", surface, event.Type, payload["id"], ask.ID)
			}
		}
		if len(seen) != len(stored) {
			t.Fatalf("%s returned %d of %d inserted events", surface, len(seen), len(stored))
		}
	}

	response := apitest.DispatchRequest(t, handler, http.MethodGet, fmt.Sprintf("/api/v1/issues/%s/events?after=%d&limit=200", issue.Key, firstSeq), nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read issue events: status=%d body=%s", response.Code, response.Body.String())
	}
	checkServed("HTTP", apitest.DecodeBody[[]servedEvent](t, response))

	client := rig.Dial(t, apitest.WithBearer("agent-token"))
	testserver.SubscribeEvents(t, client, "events", new(firstID-1))
	frames := make([]servedEvent, 0, len(stored))
	for read := 0; len(frames) < len(stored); read++ {
		if read == len(stored)+20 {
			t.Fatalf("the event feed's replay held %d of %d inserted events after %d frames", len(frames), len(stored), read)
		}
		frame := client.Event(t, "events")
		var event servedEvent
		if err := json.Unmarshal(frame.Event, &event); err != nil {
			t.Fatalf("decode event frame %+v: %v", frame, err)
		}
		if _, ok := stored[event.ID]; ok {
			frames = append(frames, event)
		}
	}
	checkServed("event feed replay", frames)
}

func createTitledChild(t *testing.T, handler http.Handler, title, parent string) model.Issue {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "TEST", "title": title, "parent": parent, "force": true,
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create %q under %s: status=%d body=%s", title, parent, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[model.Issue](t, response)
}

func TestIssueEventsSayWhatTheWriteChanged(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	root := apitest.CreateInteractionIssue(t, handler, "TEST", "Root of the tree", "A spec")
	child := createTitledChild(t, handler, "Middle of the tree", root.Key)
	grandchild := createTitledChild(t, handler, "Leaf of the tree", child.Key)

	rootCreated := apitest.NewestEventPayload[apitest.IssueEventFields](t, database, "issue.created", root.Key)
	if rootCreated.Ancestors == nil || len(rootCreated.Ancestors) != 0 {
		t.Fatalf("a root's issue.created ancestors = %#v, want []", rootCreated.Ancestors)
	}
	created := apitest.NewestEventPayload[apitest.IssueEventFields](t, database, "issue.created", grandchild.Key)
	if want := []string{"title", "status", "rank", "assignee", "parent"}; !slices.Equal(created.Changed, want) {
		t.Fatalf("issue.created changed = %#v, want every field the new issue holds, %#v", created.Changed, want)
	}
	if want := []string{child.Key, root.Key}; !slices.Equal(created.Ancestors, want) {
		t.Fatalf("a grandchild's issue.created ancestors = %#v, want %#v", created.Ancestors, want)
	}
	if created.Key != grandchild.Key || created.Title != "Leaf of the tree" || created.ThreadLogins != nil {
		t.Fatalf("issue.created = %#v, want the issue's own fields and no thread_logins", created)
	}

	patch := func(body map[string]any) {
		t.Helper()
		if response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+grandchild.Key, body, "alice"); response.Code != http.StatusOK {
			t.Fatalf("patch %v: status=%d body=%s", body, response.Code, response.Body.String())
		}
	}
	patch(map[string]any{"title": "Renamed leaf"})
	retitled := apitest.NewestEventPayload[apitest.IssueEventFields](t, database, "issue.updated", grandchild.Key)
	if !slices.Equal(retitled.Changed, []string{"title"}) || retitled.Title != "Renamed leaf" {
		t.Fatalf("a title-only PATCH's issue.updated = %#v, want changed [title] and the new title", retitled)
	}
	if want := []string{child.Key, root.Key}; !slices.Equal(retitled.Ancestors, want) || retitled.ThreadLogins != nil {
		t.Fatalf("a title-only PATCH's issue.updated = %#v, want ancestors %#v and no thread_logins", retitled, want)
	}
	if want := []model.ChangedReference{{Kind: "issue", ID: child.Key}}; !reflect.DeepEqual(retitled.ReferencesChanged, want) {
		t.Fatalf("a retitle's references_changed = %#v, want the parent whose panel shows the title, %#v", retitled.ReferencesChanged, want)
	}
	patch(map[string]any{"priority": 1})
	if reprioritised := apitest.NewestEventPayload[apitest.IssueEventFields](t, database, "issue.updated", grandchild.Key); !slices.Equal(reprioritised.Changed, []string{"priority", "resolved_priority"}) || reprioritised.ReferencesChanged != nil {
		t.Errorf("a priority-only PATCH's issue.updated = %#v, want changed [priority resolved_priority] naming no reference", reprioritised)
	}

	ask := apitest.CreateAnswerListAsk(t, handler, grandchild.Key, "Still needed?")
	apitest.CreateThreadComment(t, handler, grandchild.Key, map[string]any{"body": "Is this still needed?", "ask_id": ask.ID}, "alice")
	apitest.CreateThreadComment(t, handler, grandchild.Key, map[string]any{"body": "Unrelated."}, "bob")
	patch(map[string]any{"status": "done"})
	closed := apitest.NewestEventPayload[apitest.IssueEventFields](t, database, "issue.closed", grandchild.Key)
	if !slices.Equal(closed.Changed, []string{"status", "closed_at"}) || closed.ThreadLogins == nil || len(closed.ThreadLogins) != 0 {
		t.Fatalf("issue.closed = %#v, want changed [status closed_at] and thread_logins []", closed)
	}
	apitest.RequireThreadLogins(t, database, "ask.resolved", ask.ID, "alice")
	patch(map[string]any{"status": "backlog"})
	reopened := apitest.NewestEventPayload[apitest.IssueEventFields](t, database, "issue.updated", grandchild.Key)
	if !slices.Equal(reopened.Changed, []string{"status", "closed_at"}) || reopened.Status != "backlog" {
		t.Fatalf("a reopen's issue.updated = %#v, want changed [status closed_at] and the new status", reopened)
	}
	if !slices.Equal(reopened.ThreadLogins, []string{"alice"}) || slices.Contains(reopened.ThreadLogins, "bob") {
		t.Fatalf("a reopen's thread_logins = %#v, want alice, who wrote in a thread, and not bob", reopened.ThreadLogins)
	}
	apitest.RequireThreadLogins(t, database, "ask.opened", ask.ID, "alice")
	if want := []string{child.Key, root.Key}; !slices.Equal(reopened.Ancestors, want) {
		t.Fatalf("a reopen's ancestors = %#v, want %#v", reopened.Ancestors, want)
	}
}

func TestIssueEventsNameTheBlockersTheyMove(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	create := func(title string, blockedBy []string) model.Issue {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": "TEST", "title": title, "blocked_by": blockedBy, "force": true,
		}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create %q: status=%d body=%s", title, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[model.Issue](t, response)
	}
	named := func(eventType, key string) []string {
		t.Helper()
		payload := apitest.NewestEventPayload[apitest.IssueEventFields](t, database, eventType, key)
		keys := []string{}
		for _, reference := range payload.ReferencesChanged {
			if reference.Kind != "issue" {
				t.Fatalf("%s of %s names %#v, want only issues", eventType, key, payload.ReferencesChanged)
			}
			keys = append(keys, reference.ID)
		}
		slices.Sort(keys)
		return keys
	}
	sorted := func(keys ...string) []string {
		slices.Sort(keys)
		return keys
	}
	apitest.CreateTestProject(t, handler, "TEST")
	kept := create("Kept blocker", nil)
	dropped := create("Dropped blocker", nil)
	added := create("Added blocker", nil)
	dependent := create("Dependent", []string{kept.Key, dropped.Key})

	if got, want := named("issue.created", dependent.Key), sorted(kept.Key, dropped.Key); !slices.Equal(got, want) {
		t.Errorf("issue.created with blocked_by names %v, want its blockers %v", got, want)
	}

	patch := func(body map[string]any) apitest.IssueEventFields {
		t.Helper()
		if response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+dependent.Key, body, "alice"); response.Code != http.StatusOK {
			t.Fatalf("patch %v: status=%d body=%s", body, response.Code, response.Body.String())
		}
		return apitest.NewestEventPayload[apitest.IssueEventFields](t, database, "issue.updated", dependent.Key)
	}
	if updated := patch(map[string]any{"blocked_by": []string{kept.Key, added.Key}}); !slices.Equal(updated.Changed, []string{"blocked_by"}) {
		t.Fatalf("a blocked_by-only PATCH's changed = %v, want [blocked_by]", updated.Changed)
	}
	if got, want := named("issue.updated", dependent.Key), sorted(dropped.Key, added.Key); !slices.Equal(got, want) {
		t.Errorf("a blocked_by-only PATCH names %v, want the removed and the added blocker %v", got, want)
	}

	patch(map[string]any{"title": "Renamed dependent", "blocked_by": []string{kept.Key, dropped.Key}})
	if got, want := named("issue.updated", dependent.Key), sorted(kept.Key, dropped.Key, added.Key); !slices.Equal(got, want) {
		t.Errorf("a retitle that moves blockers names %v, want %v, each once", got, want)
	}
}

func TestUserStateEventSaysWhichFieldsMoved(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Pinned", "A spec")
	type stateEvent struct {
		Login   string   `json:"login"`
		Changed []string `json:"changed"`
		Key     *string  `json:"key"`
	}
	put := func(body map[string]any, want []string) {
		t.Helper()
		if response := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/me/issues/"+issue.Key+"/state", body, "alice"); response.Code != http.StatusOK {
			t.Fatalf("put state %v: status=%d body=%s", body, response.Code, response.Body.String())
		}
		event := apitest.NewestEventPayload[stateEvent](t, database, "user_state.updated", "")
		if event.Login != "alice" || event.Key != nil || event.Changed == nil || !slices.Equal(event.Changed, want) {
			t.Fatalf("user_state.updated after %v = %#v, want alice's changed %#v and no issue key", body, event, want)
		}
	}
	put(map[string]any{"pinned": true}, []string{"pinned"})
	put(map[string]any{"last_read_seq": 3}, []string{"last_read_seq"})
	put(map[string]any{"dismissed": []string{"ask-1"}}, []string{"dismissed"})
	put(map[string]any{"pinned": true, "last_read_seq": 3}, []string{})
	put(map[string]any{"pinned": false, "last_read_seq": 5}, []string{"pinned", "last_read_seq"})
	payloadcases.RequireNewest(t, database.Pool, apitest.RecordedPayloads+"user_state.updated-writer.json", map[string]any{
		"login": "alice", "state.pinned": false, "state.last_read_seq": 5, "state.dismissed": []string{"ask-1"}, "state.seq": 0,
		"changed": []string{"pinned", "last_read_seq"},
	})
}

func TestAnsweredEventStoredWithNullSelectedServesEmptyLists(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{}, nil)
	handler, database := rig.Handler, rig.Database
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Null selected events", "A spec")
	ask := apitest.CreateChangeableAsk(t, handler, issue.Key)
	first := apitest.AnswerAskForChange(t, handler, ask.ID, "alice", "Ship", nil)
	firstAt := apiform.Timestamp(first.Answer.At)
	apitest.AnswerAskForChange(t, handler, ask.ID, "alice", "Hold", &firstAt)

	var changedID int64
	if err := database.Pool.QueryRow(context.Background(), `
		update events
		set payload = jsonb_set(jsonb_set(payload, '{answer,selected}', 'null'), '{previous_answer,selected}', 'null')
		where type = 'ask.answered' and payload->>'id' = $1 and payload->'previous_answer' is not null
		returning id
	`, ask.ID).Scan(&changedID); err != nil {
		t.Fatalf("store null selected on the changed answer's ask.answered event: %v", err)
	}

	requireBothSelectedEmpty := func(where string, payload json.RawMessage) {
		t.Helper()
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(payload, &fields); err != nil {
			t.Fatalf("%s: decode ask.answered payload %s: %v", where, payload, err)
		}
		apitest.RequireEmptySelected(t, where+" answer", fields["answer"])
		apitest.RequireEmptySelected(t, where+" previous_answer", fields["previous_answer"])
	}
	type servedEvent struct {
		ID      int64           `json:"id"`
		Payload json.RawMessage `json:"payload"`
	}

	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/events", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read issue events: status=%d body=%s", response.Code, response.Body.String())
	}
	logged := false
	for _, event := range apitest.DecodeBody[[]servedEvent](t, response) {
		if event.ID == changedID {
			requireBothSelectedEmpty("issue event log", event.Payload)
			logged = true
		}
	}
	if !logged {
		t.Fatalf("issue event log = %s, want event %d", response.Body.String(), changedID)
	}
	replay := rig.Dial(t, apitest.WithBearer("agent-token"))
	testserver.SubscribeEvents(t, replay, "events", new(changedID-1))
	_, replayed := testserver.NextEvent(t, replay, "events")
	if replayed.ID != changedID {
		t.Fatalf("live replay sent ask.answered %d first, want %d", replayed.ID, changedID)
	}
	requireBothSelectedEmpty("live replay", replayed.Payload)
}
