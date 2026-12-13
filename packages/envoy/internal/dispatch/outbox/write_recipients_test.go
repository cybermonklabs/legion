package outbox

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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
	selected, err := selectEventDestinations(item, newWanted())
	if err != nil {
		t.Fatal(err)
	}
	if len(selected.list) != 3 {
		t.Fatalf("destinations = %#v, want owner, session and role", selected.list)
	}
}

func TestWriteRecipientSelectionDefersCreditRowChanges(t *testing.T) {
	const commentID = "8f14e45f-ceea-467a-9c1e-1b4d9a3f1c2b"
	const rootID = "45c48cce-2e2d-4fbd-a1ce-1c6ad26e4468"
	const recipient = "credit-session"
	subject := contracts.LegacyAgentSubject(recipient)
	for _, effect := range []mentionEffect{mentionHoldCredit, mentionDropCredit, mentionReopenCredit} {
		t.Run(map[mentionEffect]string{
			mentionHoldCredit: "hold", mentionDropCredit: "drop", mentionReopenCredit: "reopen",
		}[effect], func(t *testing.T) {
			mentions := newMentionDeliveries()
			mentions.targets.states["role:reviewer"] = mentionFailed
			item := &batchEvent{pendingEvent: pendingEvent{
				event: model.Event{
					IssueKey: new("T-1"), Type: "comment.created", Notify: true,
					Actor: model.Actor{Kind: "user", ID: "alice"},
					Payload: map[string]any{
						"id": commentID, "reply_to": rootID,
						"mentions": []any{map[string]any{"target": "role:reviewer"}},
					},
				},
				routing: routing{claimant: "thread-session"},
			}}
			item.item.Topic = "notifications.dispatch.issue.T-1"
			switch effect {
			case mentionDropCredit:
				item.routing.claimant = recipient
				mentions.held[subject], mentions.creditRows[subject] = struct{}{}, struct{}{}
			case mentionReopenCredit:
				item.event.Type = "comment.delivery"
				item.event.Payload = map[string]any{
					"comment_id": commentID, "session_id": recipient, "state": "failed",
				}
				mentions.held[subject], mentions.creditRows[subject] = struct{}{}, struct{}{}
				mentions.sessions.states[recipient] = mentionFailed
				mentions.fallbackKeys[recipient] = "failed-mention-key"
			}
			look := &lookups{
				mentions: map[string]mentionDeliveries{commentID: mentions},
				threads: map[string][]threadRecipient{rootID: {
					{sessionID: recipient},
				}},
			}
			selected, err := selectEventDestinations(item, look)
			if err != nil {
				t.Fatal(err)
			}
			if len(selected.actions) != 1 || selected.actions[0].effect != effect ||
				selected.actions[0].destination != subject {
				t.Fatalf("credit effects = %+v, want one %v for %s", selected.actions, effect, subject)
			}
			_, held := mentions.held[subject]
			_, credit := mentions.creditRows[subject]
			_, unsettled := mentions.unsettled[subject]
			if held != (effect != mentionHoldCredit) || credit != held || unsettled {
				t.Fatalf("selection changed credit ownership: held=%t credit=%t unsettled=%t", held, credit, unsettled)
			}
		})
	}
}

func TestWriteRecipientsReadThreadLivenessBeforeFilteringCredits(t *testing.T) {
	for _, state := range []string{envoy.StateLive, envoy.StateUnresponsive, envoy.StateGone} {
		t.Run(state, func(t *testing.T) {
			database := storetest.Open(t)
			issue := seedThreadRuleIssue(t, database)
			root := seedThreadComment(t, database, "T-1", "", issue.b, nil)
			reply := seedThreadComment(t, database, "T-1", "", issue.person, &root)
			event := appendEvent(t, database, events.NewBroker(), model.Event{
				IssueKey: new("T-1"), Type: "comment.created", Actor: issue.person,
				Payload: model.CommentEventPayload{Comment: model.Comment{
					ID: reply, IssueKey: new("T-1"), Author: issue.person, ReplyTo: &root,
				}},
			})
			answers, err := SelectWriteDestinations(context.Background(), Deps{
				Store: database,
				Registry: newFakeRegistry(map[string]registryAnswer{
					issue.b.ID: {state: state},
				}),
			}, []int64{event.ID})
			if err != nil || len(answers) != 1 {
				t.Fatalf("write recipients = %+v, %v; want one answer", answers, err)
			}
			found := map[string]bool{}
			for _, recipient := range answers[0].Items {
				if recipient.Kind == "session" {
					found[recipient.ID] = true
				}
			}
			if !found[issue.b.ID] || found[issue.a.ID] != (state == envoy.StateGone) {
				t.Fatalf("write recipients = %+v; want thread session, and document credit only when thread is gone", answers[0].Items)
			}
		})
	}
}
