package api

import (
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/writingcheck"
)

// TestTheWritingCheckRecordsAGeneratedReplyExemptGenerated: a reply a plugin marks with the
// generated-text header, on either /api/v1 delivery reply mount, is not read and is recorded
// exempt_generated with its reader, and the same text with no header, on an attempt of its own,
// is read. On the two /api/v2 reply mounts the header changes nothing: a reply with it records
// what the same reply records without it, each on a valid attempt of its own, under the v2
// mount's own route. An ordinary comment, a document write and a message edit that carry the
// header record the agent's own outcome.
func TestTheWritingCheckRecordsAGeneratedReplyExemptGenerated(t *testing.T) {
	t.Parallel()
	rig := newWritingCheckRig(t)
	rules := writingRules()
	// reply posts badProse on attempt, which no reply has answered yet, and answers its one row.
	reply := func(target replyTarget, attempt int, headers ...string) writingCheckEventRow {
		t.Helper()
		rig.clearEvents()
		what := fmt.Sprintf("a reply to attempt %d on %s", attempt, target.route)
		if response := rig.asSession(http.MethodPost, target.target, map[string]any{"body": badProse, "attempt": attempt}, headers...); response.Code != http.StatusCreated {
			t.Fatalf("%s: %d %s, want 201", what, response.Code, response.Body.String())
		}
		return rig.lastEvent(what)
	}
	for _, target := range rig.replyTargets() {
		_, route, _ := strings.Cut(target.route, " ")
		target.deliver(2)
		marked := reply(target, 1, contracts.GeneratedTextHeader, "1")
		plain := reply(target, 2)
		if plain.Outcome != store.WritingCheckFindings || plain.Reader != "alice" || plain.Route != route {
			t.Errorf("an agent's reply on %s: event = %+v, want %s with reader alice", target.route, plain, store.WritingCheckFindings)
		}
		if rules[target.route].Generated {
			if marked.Outcome != store.WritingCheckExemptGenerated || marked.Reader != "alice" || len(marked.Rules) != 0 || marked.Route != route {
				t.Errorf("a generated reply on %s: event = %+v, want %s with reader alice and nothing read", target.route, marked, store.WritingCheckExemptGenerated)
			}
			continue
		}
		if strings.HasPrefix(route, "/api/v1/") {
			t.Errorf("%s is a v1 delivery reply mount that does not honour the generated-text header", target.route)
		}
		if marked.Outcome == store.WritingCheckExemptGenerated || marked.Outcome != plain.Outcome || marked.Reader != plain.Reader ||
			!slices.Equal(marked.Rules, plain.Rules) || marked.Route != route {
			t.Errorf("a reply with the header on %s: event = %+v, want what the reply without it records, %+v", target.route, marked, plain)
		}
	}
	generated := []string{contracts.GeneratedTextHeader, "1"}
	for _, control := range []struct {
		what    string
		request writingCheckRequest
		status  int
	}{
		{"an ordinary comment", rig.sessionWrite(checkWriter, http.MethodPost, "/api/v1/issues/"+rig.fixture.issue+"/comments", map[string]any{"body": badProse}), http.StatusCreated},
		{"a document write", rig.sessionWrite(checkWriter, http.MethodPost, "/api/v1/artifacts/"+rig.fixture.editOneID+"/edits",
			map[string]any{"ops": []map[string]any{{"op": "replace", "find": "Seed paragraph here.", "with": badProse}}}), http.StatusOK},
		{"a message edit", rig.sessionWrite(checkWriter, http.MethodPatch, "/api/v1/messages/"+rig.fixture.agentMessage, map[string]any{"body": badProse}), http.StatusOK},
	} {
		rig.clearEvents()
		if response := rig.send(control.request, generated...); response.Code != control.status {
			t.Fatalf("%s with the header: %d %s, want %d", control.what, response.Code, response.Body.String(), control.status)
		}
		if event := rig.lastEvent(control.what + " with the header"); event.Outcome != store.WritingCheckFindings {
			t.Errorf("%s with the header: event = %+v, want %s, as with no header", control.what, event, store.WritingCheckFindings)
		}
	}
}

// TestTheWritingCheckRecordsAPersonTypedWriteExemptPersonTyped: a write the person-typed header
// marks - an agent comment, an ask's create, edit and answer, a message edit, a document upload and
// edit, and a review - is not read and is recorded exempt_person_typed with its reader, and the
// events it appends carry person_typed: true. With the generated-text header beside it, on a
// delivery reply that honours that header, person-typed wins. The same write with no header is
// read as the agent's, and none of its events carries the mark.
func TestTheWritingCheckRecordsAPersonTypedWriteExemptPersonTyped(t *testing.T) {
	t.Parallel()
	rig := newWritingCheckRig(t)
	f := rig.fixture
	typed := []string{contracts.PersonTypedHeader, "1"}
	asks := "/api/v1/issues/" + f.issue + "/asks"
	edit := func(find, with string) map[string]any {
		return map[string]any{"ops": []map[string]any{{"op": "replace", "find": find, "with": with}}}
	}
	for _, write := range []struct {
		what string
		// marked and plain are the write with the header and the same write with none, each of
		// which the route takes.
		marked, plain writingCheckRequest
	}{
		{"an agent comment",
			rig.sessionWrite(checkWriter, http.MethodPost, "/api/v1/issues/"+f.issue+"/comments", map[string]any{"body": badProse}),
			rig.sessionWrite(checkWriter, http.MethodPost, "/api/v1/issues/"+f.issue+"/comments", map[string]any{"body": badProse})},
		{"an ask's create",
			rig.sessionWrite(checkWriter, http.MethodPost, asks, map[string]any{"question": badProse}),
			rig.sessionWrite(checkWriter, http.MethodPost, asks, map[string]any{"question": badProse})},
		{"an ask's edit",
			rig.sessionWrite(checkWriter, http.MethodPatch, "/api/v1/asks/"+f.askEdit, map[string]any{"question": badProse}),
			rig.sessionWrite(checkWriter, http.MethodPatch, "/api/v1/asks/"+f.askEditV2, map[string]any{"question": badProse})},
		{"an ask's answer",
			rig.tokenWrite(checkWriter, http.MethodPost, "/api/v1/asks/"+f.askAnswer+"/answer", map[string]any{"text": badProse, "expected_edited_at": nil}),
			rig.tokenWrite(checkWriter, http.MethodPost, "/api/v1/asks/"+f.askStateV2+"/answer", map[string]any{"text": badProse, "expected_edited_at": nil})},
		{"a message edit",
			rig.sessionWrite(checkWriter, http.MethodPatch, "/api/v1/messages/"+f.agentMessage, map[string]any{"body": badProse}),
			rig.sessionWrite(checkWriter, http.MethodPatch, "/api/v1/messages/"+f.agentMessage, map[string]any{"body": "We will spin up the queue."})},
		{"a document upload",
			rig.sessionWrite(checkWriter, http.MethodPost, "/api/v1/issues/"+f.issue+"/artifacts", map[string]any{"name": "typed", "content": badProse}),
			rig.sessionWrite(checkWriter, http.MethodPost, "/api/v1/issues/"+f.issue+"/artifacts", map[string]any{"name": "untyped", "content": badProse})},
		{"a document edit",
			rig.sessionWrite(checkWriter, http.MethodPost, "/api/v1/artifacts/"+f.editOneID+"/edits", edit("Seed paragraph here.", badProse)),
			rig.sessionWrite(checkWriter, http.MethodPost, "/api/v1/artifacts/"+f.editThreeID+"/edits", edit("Seed paragraph here.", badProse))},
		{"a review",
			rig.tokenWrite(checkWriter, http.MethodPost, "/api/v1/artifacts/"+f.notesID+"/reviews", map[string]any{"reason": badProse, "state": "changes_requested"}),
			rig.tokenWrite(checkWriter, http.MethodPost, "/api/v1/artifacts/"+f.notesV2ID+"/reviews", map[string]any{"reason": badProse, "state": "changes_requested"})},
	} {
		rig.clearEvents()
		before := rig.lastEventID()
		if response := rig.send(write.marked, typed...); response.Code < 200 || response.Code >= 300 {
			t.Fatalf("%s with the header: %d %s, want it taken", write.what, response.Code, response.Body.String())
		}
		if event := rig.lastEvent(write.what + " with the header"); event.Outcome != store.WritingCheckExemptPersonTyped ||
			event.Reader != "alice" || len(event.Rules) != 0 {
			t.Errorf("%s with the header: event = %+v, want %s with reader alice and nothing read", write.what, event, store.WritingCheckExemptPersonTyped)
		}
		if appended, marked := rig.eventsSince(before); appended == 0 || marked == 0 {
			t.Errorf("%s with the header appended %d events, %d of them marked person_typed, want the write's text event marked", write.what, appended, marked)
		}
		rig.clearEvents()
		before = rig.lastEventID()
		if response := rig.send(write.plain); response.Code < 200 || response.Code >= 300 {
			t.Fatalf("%s with no header: %d %s, want it taken", write.what, response.Code, response.Body.String())
		}
		if event := rig.lastEvent(write.what + " with no header"); event.Outcome != store.WritingCheckFindings {
			t.Errorf("%s with no header: event = %+v, want %s", write.what, event, store.WritingCheckFindings)
		}
		if _, marked := rig.eventsSince(before); marked != 0 {
			t.Errorf("%s with no header appended %d events marked person_typed, want none", write.what, marked)
		}
	}
	// Both headers, on a delivery reply that honours the generated-text one: the person typed it.
	rig.clearEvents()
	both := []string{contracts.PersonTypedHeader, "1", contracts.GeneratedTextHeader, "1"}
	if response := rig.asSession(http.MethodPost, "/api/v1/comments/"+f.comment+"/reply", map[string]any{"body": badProse, "attempt": 1}, both...); response.Code != http.StatusCreated {
		t.Fatalf("a reply with both headers: %d %s, want 201", response.Code, response.Body.String())
	}
	if event := rig.lastEvent("a reply with both headers"); event.Outcome != store.WritingCheckExemptPersonTyped {
		t.Errorf("a reply with both headers: event = %+v, want %s", event, store.WritingCheckExemptPersonTyped)
	}
}

// TestTheWritingCheckActorCases is the actor rule through the server: who is read and who is
// exempt, with the personal token recorded on a daemon-named write made with it.
func TestTheWritingCheckActorCases(t *testing.T) {
	t.Parallel()
	rig := newWritingCheckRig(t)
	comments := "/api/v1/issues/" + rig.fixture.issue + "/comments"
	ask := func() string {
		id := rig.created("create an ask", rig.asSession(http.MethodPost, "/api/v1/issues/"+rig.fixture.issue+"/asks",
			map[string]any{"question": "Which port should the server use?"}))
		rig.clearEvents()
		return id
	}
	answer := map[string]any{"text": badProse, "expected_edited_at": nil}

	rig.clearEvents()
	if response := rig.asSession(http.MethodPost, comments, map[string]any{"body": badProse}); response.Code != http.StatusCreated {
		t.Errorf("a session: %d %s, want 201", response.Code, response.Body.String())
	}
	if event := rig.lastEvent("a session"); event.ActorKind != "session" || event.ActorID != checkWriter || event.Outcome != store.WritingCheckFindings {
		t.Errorf("a session's event = %+v", event)
	}

	rig.clearEvents()
	if response := rig.asTokenFor(checkWriter, http.MethodPost, "/api/v1/asks/"+ask()+"/answer", maps.Clone(answer)); response.Code != http.StatusOK {
		t.Errorf("a person's token acting for a session: %d %s, want 200", response.Code, response.Body.String())
	}
	if event := rig.lastEvent("token for a session"); event.ActorKind != "user" || event.ActSession != checkWriter ||
		event.TokenID != rig.token.ID || event.Outcome != store.WritingCheckFindings {
		t.Errorf("a person's token acting for a session: event = %+v", event)
	}

	askID := ask()
	if response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer", maps.Clone(answer), "alice"); response.Code != http.StatusOK {
		t.Errorf("a person for themselves: %d %s, want 200", response.Code, response.Body.String())
	}
	if event := rig.lastEvent("a person"); event.Outcome != writingcheck.ExemptPerson || event.ActorID != "alice" || event.Reader != "alice" {
		t.Errorf("a person's event = %+v, want exempt_person with its reader recorded", event)
	}

	rig.clearEvents()
	if response := rig.asSessionNamed(daemonID, http.MethodPost, comments, map[string]any{"body": badProse}); response.Code != http.StatusCreated {
		t.Errorf("the daemon session: %d %s, want 201", response.Code, response.Body.String())
	}
	if event := rig.lastEvent("the daemon"); event.Outcome != writingcheck.ExemptDaemon || event.ActorID != daemonID || event.TokenID != "" || event.Reader != "alice" {
		t.Errorf("the daemon's event = %+v", event)
	}

	rig.clearEvents()
	named := map[string]any{"body": badProse, "actor": map[string]any{"kind": "session", "id": daemonID}}
	if response := agentRequest(t, rig.handler, http.MethodPost, comments, named, rig.token.Token); response.Code != http.StatusCreated {
		t.Errorf("a person's token naming the daemon in the body: %d %s, want 201", response.Code, response.Body.String())
	}
	if event := rig.lastEvent("token naming the daemon in the body"); event.Outcome != writingcheck.ExemptDaemon || event.TokenID != rig.token.ID {
		t.Errorf("a person's token naming the daemon in the body: event = %+v, want exempt_daemon with token %s", event, rig.token.ID)
	}

	askID = ask()
	if response := rig.asTokenFor(daemonID, http.MethodPost, "/api/v1/asks/"+askID+"/answer", maps.Clone(answer)); response.Code != http.StatusOK {
		t.Errorf("a person's token naming the daemon in ?session=: %d %s, want 200", response.Code, response.Body.String())
	}
	if event := rig.lastEvent("token naming the daemon in ?session="); event.Outcome != writingcheck.ExemptDaemon ||
		event.ActSession != daemonID || event.TokenID != rig.token.ID {
		t.Errorf("a person's token naming the daemon in ?session=: event = %+v", event)
	}
}
