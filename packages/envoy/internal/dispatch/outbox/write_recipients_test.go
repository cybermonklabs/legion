package outbox

import (
	"context"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/session"
)

func TestWriteRecipientSelectionDoesNotSettleOrKeepMentions(t *testing.T) {
	for _, state := range []mentionState{mentionAbandoned, mentionResending, mentionSending, mentionSent, mentionFailed} {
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

type architectScopeReader struct {
	heldRoles
	read func(context.Context, string) (session.SessionEntry, error)
}

func (r architectScopeReader) Holder(ctx context.Context, id string) (session.SessionEntry, error) {
	return r.read(ctx, id)
}

func TestWriteRecipientSelectionReadsArchitectScopeOncePerPass(t *testing.T) {
	ctx := t.Context()
	first := childArchitectScope{"PUB-1", "PRIV"}
	second := childArchitectScope{"PUB-2", "PRIV"}
	scopes := map[childArchitectScope]struct{}{first: {}, second: {}}
	look := &lookups{
		privateArchitectProjects: map[string]bool{"PRIV": true},
		architects: map[string]architectRoute{
			first.issue: {session: "holder"}, second.issue: {session: "holder"},
		},
	}
	for _, tc := range []struct {
		name    string
		stamp   int64
		err     error
		pending bool
	}{
		{name: "unreadable", stamp: 2, err: context.DeadlineExceeded, pending: true},
		{name: "registered service", stamp: 2},
		{name: "stale service", stamp: 1, pending: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reads := 0
			deps := Deps{Sessions: architectScopeReader{read: func(gotCtx context.Context, id string) (session.SessionEntry, error) {
				if gotCtx != ctx || id != "holder" {
					t.Fatalf("scope lookup selected %q with original context = %t", id, gotCtx == ctx)
				}
				reads++
				return session.SessionEntry{UpdatedAt: 2, CredentialAt: tc.stamp}, tc.err
			}}}
			look.checkChildArchitectScopes(ctx, deps.readArchitectScope, scopes)
			for scope := range scopes {
				route, err := look.issueArchitect(scope.issue, scope.childProject)
				if err != nil || route.scopePending != tc.pending {
					t.Errorf("%s scope pending = %t, error = %v, want pending = %t", scope.issue, route.scopePending, err, tc.pending)
				}
			}
			if reads != 1 {
				t.Errorf("read holder registration %d times for two facts, want 1", reads)
			}
		})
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
