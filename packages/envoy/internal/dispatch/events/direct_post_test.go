package events

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func directPostEvent(eventType string, payload any) model.Event {
	return model.Event{Type: eventType, Actor: model.Actor{Kind: "user", ID: "alice"}, Payload: payload}
}

func storedPayload(t *testing.T, eventType, raw string) any {
	t.Helper()
	payload, err := model.DecodeEventPayload(eventType, []byte(raw))
	if err != nil {
		t.Fatalf("decode the stored %s: %v", eventType, err)
	}
	return payload
}

// TestAnOwnerlessCommentEventIsTheSessionsLane: a comment.* event of a direct post names no owner,
// so its lane is its session's (agent:<session>), as a direct message's is: the post's own events
// and its attempts' receipts alike. An event that names no owner of any kind has no lane, and the append
// refuses it. Reading the
// payloads' direct_session_id nowhere answers the error for each of the first two.
func TestAnOwnerlessCommentEventIsTheSessionsLane(t *testing.T) {
	t.Parallel()
	session := "s-alpha"
	for _, event := range []model.Event{
		directPostEvent("comment.created", model.CommentEventPayload{Comment: model.Comment{ID: "a-post", DirectSessionID: &session}}),
		directPostEvent("comment.answered", model.CommentEventPayload{Comment: model.Comment{ID: "a-reply", DirectSessionID: &session}}),
		directPostEvent("comment.delivery", model.CommentDeliveryEventPayload{
			CommentID: "a-post", Target: "session:" + session, Attempt: 1, Delivery: "steer", State: model.DeliveryStateSent,
			DirectSessionID: &session,
		}),
		directPostEvent("comment.accepted", model.CommentAcceptedEventPayload{
			CommentID: "a-post", Attempt: 1, SessionID: session, AcceptedAs: "user_turn", Target: "session:" + session,
			DirectSessionID: session,
		}),
		directPostEvent("comment.withdrawn", model.CommentWithdrawnEventPayload{
			CommentID: "a-post", Attempt: 1, SessionID: session, Target: "session:" + session, TurnID: "a-turn",
			DirectSessionID: session,
		}),
		directPostEvent("comment.written", model.CommentWrittenEventPayload{
			CommentID: "a-post", Attempt: 1, SessionID: session, Target: "session:" + session, DirectSessionID: session,
			WriteReceipt: model.WriteReceiptWritten, WriteReceiptAt: time.Unix(0, 0).UTC(),
		}),
	} {
		key, err := eventOwnerKey(event)
		if err != nil || key != "agent:"+session {
			t.Errorf("%s of a direct post: owner %q (%v), want agent:%s", event.Type, key, err, session)
		}
		if _, locked := eventOwnerLock(event); locked {
			t.Errorf("%s of a direct post takes an owner lock, want none: a session's conversation has no owner row", event.Type)
		}
	}
	ownerless := directPostEvent("comment.created", model.CommentEventPayload{Comment: model.Comment{ID: "a-post"}})
	if key, err := eventOwnerKey(ownerless); err == nil {
		t.Errorf("a comment.created that names no session has the owner %q, want it refused", key)
	}
}

// TestATargetedDirectPostIsQuiet: a direct post's comment.created and comment.answered are quiet,
// as a targeted message's message.created and message.answered are: the post reaches its session
// as a delivery, so the event wakes nobody. The payload a writer appends and the one a reader decodes
// from the stored event are read. An issue comment's comment.created is not quiet, and nor is an
// event whose payload does not decode: nothing then says whose post it is.
func TestATargetedDirectPostIsQuiet(t *testing.T) {
	t.Parallel()
	broker := NewBroker()
	session := "s-alpha"
	issue := "REL-1"
	for _, event := range []model.Event{
		directPostEvent("comment.created", model.CommentEventPayload{Comment: model.Comment{ID: "a-post", DirectSessionID: &session}}),
		directPostEvent("comment.answered", model.CommentEventPayload{Comment: model.Comment{ID: "a-reply", DirectSessionID: &session}}),
		directPostEvent("comment.created", storedPayload(t, "comment.created", `{"id":"a-post","direct_session_id":"s-alpha"}`)),
		directPostEvent("comment.answered", storedPayload(t, "comment.answered", `{"id":"a-reply","direct_session_id":"s-alpha"}`)),
	} {
		if !Quiet(event) || broker.Notify(event) {
			t.Errorf("%s of a direct post (%T): quiet %t, notify %t; want quiet and no wake", event.Type, event.Payload, Quiet(event), broker.Notify(event))
		}
	}
	for _, event := range []model.Event{
		{Type: "comment.created", IssueKey: &issue, Actor: model.Actor{Kind: "user", ID: "alice"},
			Payload: model.CommentEventPayload{Comment: model.Comment{ID: "an-issue-comment", IssueKey: &issue}}},
		{Type: "comment.created", IssueKey: &issue, Actor: model.Actor{Kind: "user", ID: "alice"},
			Payload: storedPayload(t, "comment.created", `{"id":"an-issue-comment","issue_key":"REL-1","direct_session_id":null}`)},
		{Type: "comment.created", IssueKey: &issue, Actor: model.Actor{Kind: "user", ID: "alice"},
			Payload: model.UndecodedEventPayload(`{"id":7,"issue_key":"REL-1","direct_session_id":null}`)},
		directPostEvent("comment.created", model.UndecodedEventPayload(`{"id":7,"direct_session_id":"s-alpha"}`)),
	} {
		if Quiet(event) {
			t.Errorf("a comment.created (%T) of issue %v is quiet, want it shown", event.Payload, event.IssueKey)
		}
	}
}

// TestACommentWithdrawalIsQuiet: every comment.withdrawn is quiet and wakes nobody, as every
// message.withdrawn is: a Stop withdrew the post from its session, which is bookkeeping of the
// delivery, whatever the payload holds.
func TestACommentWithdrawalIsQuiet(t *testing.T) {
	t.Parallel()
	broker := NewBroker()
	issue := "REL-1"
	for _, event := range []model.Event{
		directPostEvent("comment.withdrawn", map[string]any{"comment_id": "a-post", "attempt": 1, "target": "session:s-alpha"}),
		{Type: "comment.withdrawn", IssueKey: &issue, Actor: model.Actor{Kind: "user", ID: "alice"},
			Payload: map[string]any{"comment_id": "an-issue-comment", "attempt": 1, "target": "session:s-alpha"}},
	} {
		if !Quiet(event) || broker.Notify(event) {
			t.Errorf("comment.withdrawn (issue %v): quiet %t, notify %t; want quiet and no wake", event.IssueKey, Quiet(event), broker.Notify(event))
		}
	}
}

// TestACommentWriteReceiptIsQuiet: every comment.written is quiet and wakes nobody, as a
// withdrawal is: the session's receipt that it saved the post is bookkeeping of the delivery.
func TestACommentWriteReceiptIsQuiet(t *testing.T) {
	t.Parallel()
	broker := NewBroker()
	for _, event := range []model.Event{
		directPostEvent("comment.written", model.CommentWrittenEventPayload{
			CommentID: "a-post", Attempt: 1, SessionID: "s-alpha", Target: "session:s-alpha", DirectSessionID: "s-alpha",
			WriteReceipt: model.WriteReceiptWritten, WriteReceiptAt: time.Unix(0, 0).UTC(),
		}),
		directPostEvent("comment.written", map[string]any{"comment_id": "a-post", "attempt": 1, "direct_session_id": "s-alpha"}),
	} {
		if !Quiet(event) || broker.Notify(event) {
			t.Errorf("comment.written (%T): quiet %t, notify %t; want quiet and no wake", event.Payload, Quiet(event), broker.Notify(event))
		}
	}
}
