package model

import (
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"testing"
)

// personTypedPayload is a text write's event payload that takes the mark of a write a person
// typed in a session (events.Broker marks it through this method).
type personTypedPayload interface{ WithPersonTyped() any }

// payloadMembers is payload's JSON object, by member.
func payloadMembers(t *testing.T, payload any) map[string]json.RawMessage {
	t.Helper()
	data, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("encode %T: %v", payload, err)
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(data, &members); err != nil {
		t.Fatalf("decode %T: %v", payload, err)
	}
	return members
}

// TestEveryTextEventPayloadKeepsItsFieldsMarkedPersonTyped: each text event payload marked as a
// person's typed write is still its own type, holds every member it held - an answer's
// previous_answer and named_targets among them - and adds person_typed: true; the payload as it
// was carries no person_typed member, so an event no person typed reads as it always did.
func TestEveryTextEventPayloadKeepsItsFieldsMarkedPersonTyped(t *testing.T) {
	t.Parallel()
	text := "The cache is warm."
	ask := Ask{ID: "ask-1", Question: "Which port should the server use?"}
	for _, payload := range []personTypedPayload{
		ArtifactReviewEventPayload{ArtifactID: "doc-1", Name: "plan.md", Version: 2, Kind: "changes_requested", Reason: &text},
		AskEventPayload{Ask: ask, ScopeArtifactID: "doc-1", ThreadLogins: []string{"alice"}},
		AskAnsweredEventPayload{
			AskEventPayload: AskEventPayload{Ask: ask, ScopeArtifactID: "doc-1"},
			PreviousAnswer:  &AskAnswer{User: "alice", Selected: []string{"Port one"}, Text: &text},
			NamedTargets:    []string{"session:s-one"},
		},
		AskEditEventPayload{Ask: ask, EditedBy: Actor{Kind: "session", ID: "s-one"}, ScopeArtifactID: "doc-1"},
		IssueEventPayload{Issue: Issue{Key: "ACME-1", Title: "A title"}, Changed: []string{"title"}, WriteID: "write-1"},
		CommentEventPayload{Comment: Comment{ID: "comment-1", Body: text}, ArtifactName: "plan.md", ThreadRootID: "comment-0"},
		MessageEventPayload{Message: Message{ID: "message-1", Body: text}, ThreadTarget: "session:s-one", ThreadLogins: []string{"alice"}},
	} {
		name := reflect.TypeOf(payload).Name()
		marked := payload.WithPersonTyped()
		if reflect.TypeOf(marked) != reflect.TypeOf(payload) {
			t.Errorf("%s marked is a %T, want its own type", name, marked)
			continue
		}
		plain, typed := payloadMembers(t, payload), payloadMembers(t, marked)
		if member, present := plain["person_typed"]; present {
			t.Errorf("%s unmarked carries person_typed %s, want none", name, member)
		}
		if string(typed["person_typed"]) != "true" {
			t.Errorf("%s marked carries person_typed %s, want true", name, typed["person_typed"])
		}
		delete(typed, "person_typed")
		if !maps.EqualFunc(plain, typed, func(left, right json.RawMessage) bool { return string(left) == string(right) }) {
			t.Errorf("%s marked holds %s, want every member it held: %s", name, slices.Sorted(maps.Keys(typed)), slices.Sorted(maps.Keys(plain)))
		}
	}
	answered := AskAnsweredEventPayload{PreviousAnswer: &AskAnswer{User: "alice", Text: &text}, NamedTargets: []string{"session:s-one"}}
	if kept := answered.WithPersonTyped().(AskAnsweredEventPayload); kept.PreviousAnswer == nil || !slices.Equal(kept.NamedTargets, answered.NamedTargets) {
		t.Errorf("an answer marked = %+v, want its previous answer and named targets kept", kept)
	}
}
