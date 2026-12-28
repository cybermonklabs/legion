package outbox

import (
	"maps"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestWriteRecipientSelectionDoesNotSettleOrKeepMentions(t *testing.T) {
	for _, state := range []mentionState{mentionAbandoned, mentionResending, mentionSending, mentionSent, mentionLaterRelease, mentionFailed} {
		t.Run(writeRecipientStateName(state), func(t *testing.T) {
			mentions := newMentionDeliveries()
			mentions.sessions.states["recipient"] = state
			commentID := "8f14e45f-ceea-467a-9c1e-1b4d9a3f1c2b"
			look := &lookups{mentions: map[string]mentionDeliveries{commentID: mentions}}
			item := &batchEvent{pendingEvent: pendingEvent{
				event: model.Event{IssueKey: new("T-1"), Type: "comment.created", Notify: true,
					Actor:   model.Actor{Kind: "user", ID: "alice"},
					Payload: map[string]any{"id": commentID, "mentions": []any{map[string]any{"target": "session:recipient"}}}},
				routing: routing{claimant: "recipient"},
			}}
			item.item.Topic = "notifications.dispatch.issue.T-1"
			selected, err := selectEventDestinations(item, look)
			if err != nil {
				t.Fatal(err)
			}
			if got := mentions.sessions.states["recipient"]; got != state {
				t.Fatalf("selection changed attempt state from %v to %v", state, got)
			}
			if len(mentions.held) != 0 {
				t.Fatal("selection recorded a fallback copy")
			}
			found := false
			for _, destination := range selected.list {
				found = found || destination.subject == contracts.LegacyAgentSubject("recipient")
			}
			if found != (state == mentionFailed) {
				t.Fatalf("session destination = %v for attempt state %v", found, state)
			}
			wantActions := 0
			if state == mentionAbandoned || state == mentionResending {
				wantActions = 1
			}
			if len(selected.actions) != wantActions {
				t.Fatalf("actions = %d, want %d", len(selected.actions), wantActions)
			}
		})
	}
}

func TestTheReportOfAnUnsubscribeNamesNobody(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	seedIssue(t, rig.database, "T-1", new("session:router"))
	itself := model.Actor{Kind: "session", ID: "planner"}
	for _, tc := range []struct {
		name  string
		actor model.Actor
		more  map[string]any
		names bool
	}{
		{"a session's report", itself, map[string]any{"request_event_id": 1, "reported": true}, false},
		{"a removal that an older build stored", model.Actor{Kind: "user", ID: "alice"}, map[string]any{"request_event_id": 1}, true},
	} {
		payload := map[string]any{"session_id": "planner", "by": tc.actor, "topics": []any{"notifications.dispatch.issue.T-1.>"}}
		maps.Copy(payload, tc.more)
		event := appendEvent(t, rig.database, rig.broker, model.Event{
			IssueKey: new("T-1"), Type: "subscription.removed", Actor: tc.actor, Payload: payload,
		})
		chosen, err := SelectWriteDestinations(t.Context(), rig.deps(), []int64{event.ID})
		if err != nil || len(chosen) != 1 {
			t.Fatalf("%s: %+v (%v), want the destinations of one event", tc.name, chosen, err)
		}
		if named := len(chosen[0].Subjects)+len(chosen[0].Items) > 0; named != tc.names {
			t.Errorf("%s: the write's answer names topics %q and recipients %+v, want some: %v", tc.name, chosen[0].Subjects, chosen[0].Items, tc.names)
		}
	}
}

func writeRecipientStateName(state mentionState) string {
	switch state {
	case mentionAbandoned:
		return "abandoned"
	case mentionResending:
		return "resending"
	case mentionSending:
		return "pending"
	case mentionSent:
		return "sent"
	case mentionLaterRelease:
		return "later release"
	default:
		return "failed"
	}
}

func TestWriteRecipientSelectionKeepsAgentAnswerPartiesWithoutNotify(t *testing.T) {
	item := &batchEvent{pendingEvent: pendingEvent{event: model.Event{
		Type: "ask.answered", Actor: model.Actor{Kind: "session", ID: "writer"},
		Payload: map[string]any{"named_targets": []any{"session:recipient", "role:reviewer"}},
	}}}
	item.item.Topic = "notifications.dispatch.issue.T-1"
	selected, err := selectEventDestinations(item, &lookups{})
	if err != nil {
		t.Fatal(err)
	}
	if len(selected.list) != 3 {
		t.Fatalf("destinations = %#v, want owner, session and role", selected.list)
	}
}

func TestWriteRecipientSelectionListsADispatchFormDestinationAsRouted(t *testing.T) {
	topic := "notifications.dispatch.issue.T-1.comment.created"
	var answer model.WriteEventDestinations
	for _, subject := range []string{
		topic, contracts.LegacyAgentSubject("s1"), dispatchForm(t, contracts.NoProject, "s2"), dispatchForm(t, "TT", "s3"),
	} {
		routedTo(&answer, subject)
	}
	want := []model.WriteRecipient{
		{Kind: "session", ID: "s1", State: "routed"},
		{Kind: "session", ID: "s2", State: "routed"},
		{Kind: "session", ID: "s3", State: "routed"},
	}
	if !reflect.DeepEqual(answer.Subjects, []string{topic}) || !reflect.DeepEqual(answer.Items, want) {
		t.Fatalf("the answer lists subjects %v and recipients %+v, want %v and %+v", answer.Subjects, answer.Items, []string{topic}, want)
	}
}
