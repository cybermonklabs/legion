//go:build testhooks

package delivery_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestDeliveryWakeRule(t *testing.T) {
	t.Parallel()
	person := model.Actor{Kind: "user", ID: "alice@example.com"}
	agent := model.Actor{Kind: "session", ID: "ses_wake_agent"}
	forSession := model.Actor{Kind: "user", ID: "alice@example.com", Act: &model.ActorAct{Session: "ses_wake_acting"}}
	workflow := model.Actor{Kind: "system", ID: "dispatch-task-workflow"}
	for _, row := range []struct {
		name  string
		event model.Event
		wake  bool
	}{
		{name: "a person's comment that mentions a session", event: model.Event{Type: model.CommentCreated.Type(), Actor: person}, wake: true},
		{name: "a person's reply in a comment thread", event: model.Event{Type: model.CommentAnswered.Type(), Actor: person}, wake: true},
		{name: "a person's message", event: model.Event{Type: model.MessageCreated.Type(), Actor: person}, wake: true},
		{name: "a person's reply to a message", event: model.Event{Type: model.MessageAnswered.Type(), Actor: person}, wake: true},
		{name: "a person's answer to an ask", event: model.Event{Type: model.AskAnswered.Type(), Actor: person}, wake: true},
		{name: "a person's edit of a comment", event: model.Event{Type: model.CommentEdited.Type(), Actor: person}},
		{name: "a person's edit of a message", event: model.Event{Type: model.MessageEdited.Type(), Actor: person}},
		{name: "a person's resolution of a comment", event: model.Event{Type: model.CommentResolved.Type(), Actor: person}},
		{name: "a person's resolution of an ask", event: model.Event{Type: model.AskResolved.Type(), Actor: person}},
		{name: "the receipt of a comment's delivery", event: model.Event{Type: model.CommentDeliveryEvent.Type(), Actor: person}},
		{name: "the receipt of a message's delivery", event: model.Event{Type: model.MessageDeliveryEvent.Type(), Actor: person}},
		{name: "the receipt that a message was accepted", event: model.Event{Type: model.MessageAccepted.Type(), Actor: person}},
		{name: "a person's update of an issue", event: model.Event{Type: model.IssueUpdated.Type(), Actor: person}},
		{name: "an agent's own comment", event: model.Event{Type: model.CommentCreated.Type(), Actor: agent}},
		{name: "an agent's own message", event: model.Event{Type: model.MessageCreated.Type(), Actor: agent}},
		{name: "an agent's answer to an ask", event: model.Event{Type: model.AskAnswered.Type(), Actor: agent}},
		{name: "a comment a person's credential wrote for a session", event: model.Event{Type: model.CommentCreated.Type(), Actor: forSession}},
		{name: "a comment Dispatch's own workflow wrote", event: model.Event{Type: model.CommentCreated.Type(), Actor: workflow}},
	} {
		if got := model.DeliveryWake(row.event); got != row.wake {
			t.Errorf("the wake of %s (%s by %s %s) is %t, want %t", row.name, row.event.Type, row.event.Actor.Kind, row.event.Actor.ID, got, row.wake)
		}
	}
}
