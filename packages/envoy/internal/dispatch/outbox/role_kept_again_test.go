package outbox

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/roleresolution"
)

func expireAltered(t *testing.T, rig *roleRig, role string, first contracts.Envelope, dedupeKey string) contracts.Envelope {
	t.Helper()
	altered := first
	altered.Payload, altered.PayloadSummary, altered.DedupeKey = `{"payload":{"body":"altered"}}`, "altered", dedupeKey
	altered.MentionDedupeKeys, altered.KeptAt = nil, nil
	if err := rig.client.PublishStoredAs(context.Background(), envoybustest.KeptRoleSubject(role), altered, "altered-copy"); err != nil {
		t.Fatalf("store the altered copy of %s: %v", first.EventID, err)
	}
	lane := keptLane(t, rig.client, role)
	expire(t, rig.client, role, lane[len(lane)-1])
	return altered
}

func mentioningComment(t *testing.T, rig *roleRig, role, target, holder string) (model.Event, string) {
	t.Helper()
	seedIssue(t, rig.database, "T-1", new("role:"+role))
	alice := model.Actor{Kind: "user", ID: "alice"}
	const body = "Is the plan ready?"
	commentID := seedComment(t, rig.database, "T-1", alice, body, nil)
	event := appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new("T-1"), Type: "comment.created", Actor: alice,
		Payload: model.CommentEventPayload{Comment: model.Comment{
			ID: commentID, IssueKey: new("T-1"), Body: body,
			Mentions: []model.Mention{{Target: target, Delivery: "steer", SessionID: new(holder)}},
		}},
	})
	seedDelivery(t, rig.database, commentID, target, holder, "failed")
	seedIntents(t, rig.database, event, commentID)
	return event, commentID
}

func TestAKeptAgainCopyHoldsTheEventsOwnContent(t *testing.T) {
	t.Parallel()
	const holder = "ses_kept_again_holder"
	alice := model.Actor{Kind: "user", ID: "alice"}
	for _, row := range []struct {
		name string
		role string
		seed func(t *testing.T, rig *roleRig, role string) (event int64, mentionKeys map[string]string)
	}{
		{name: "a comment", role: "kept-again-comment", seed: func(t *testing.T, rig *roleRig, role string) (int64, map[string]string) {
			seedIssue(t, rig.database, "T-1", new("role:"+role))
			id := seedComment(t, rig.database, "T-1", alice, "The plan is ready.", nil)
			return appendEvent(t, rig.database, rig.broker, model.Event{
				IssueKey: new("T-1"), Type: "comment.created", Actor: alice,
				Payload: model.CommentEventPayload{Comment: model.Comment{ID: id, IssueKey: new("T-1"), Body: "The plan is ready."}},
			}).ID, nil
		}},
		{name: "a comment whose mention of the new holder failed", role: "kept-again-mention", seed: func(t *testing.T, rig *roleRig, role string) (int64, map[string]string) {
			event, commentID := mentioningComment(t, rig, role, "session:"+holder, holder)
			return event.ID, map[string]string{
				holder: contracts.AgentSendDedupeKey(holder, model.CommentMentionIdempotencyKey(commentID, "session:"+holder, "steer", 1)),
			}
		}},
		{name: "a document's event", role: "kept-again-document", seed: func(t *testing.T, rig *roleRig, role string) (int64, map[string]string) {
			event, _, _ := projectDocumentAnswer(t, rig, role)
			return event, nil
		}},
		{name: "a person's unsubscribe request", role: "kept-again-unsubscribe", seed: func(t *testing.T, rig *roleRig, role string) (int64, map[string]string) {
			seedIssue(t, rig.database, "T-1", new("role:"+role))
			request := unsubscribeEvent(model.SubscriptionRemoveRequested, alice)
			request.IssueKey = new("T-1")
			return appendEvent(t, rig.database, rig.broker, request).ID, nil
		}},
		{name: "an answer that names a role", role: "kept-again-answer", seed: func(t *testing.T, rig *roleRig, role string) (int64, map[string]string) {
			seedIssue(t, rig.database, "T-1", nil)
			asker := model.Actor{Kind: "session", ID: "session-asker"}
			askID := seedAsk(t, rig.database, "T-1", asker, "Which region goes first?")
			appendEvent(t, rig.database, rig.broker, model.Event{
				IssueKey: new("T-1"), Type: "ask.opened", Actor: asker,
				Payload: model.NewAskEventPayload(model.Ask{
					ID: askID, IssueKey: new("T-1"), Author: asker, Question: "Which region goes first?", State: "open",
				}, model.ReferenceChanges{}, ""),
			})
			answerAs(t, answerRoute(t, rig.database, rig.broker), askID, "alice", "East first. [@Reviewer](dispatch://role/"+role+") takes it.")
			return answeredEvent(t, rig.database, askID), nil
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			rig := newRoleRig(t)
			rig.silent(t, contracts.RoleTopicPrefix+row.role)
			event, mentionKeys := row.seed(t, rig, row.role)
			outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
			outbox.scan(ctx, unfenced{})
			lane := keptLane(t, rig.client, row.role)
			if len(lane) != 1 {
				t.Fatalf("role %s's kept lane holds %d copies, want the scan's one", row.role, len(lane))
			}
			first := envelopeOf(t, lane[0])
			if !reflect.DeepEqual(first.MentionDedupeKeys, mentionKeys) {
				t.Fatalf("the first copy carries the mention keys %v, want %v", first.MentionDedupeKeys, mentionKeys)
			}
			expireAltered(t, rig, row.role, first, first.DedupeKey)

			outbox.passKeptExpiries(ctx, unfenced{})

			lane = keptLane(t, rig.client, row.role)
			if len(lane) != 3 || lane[2].MsgID != envoybustest.KeptAttemptMsgID(first.DedupeKey, row.role, 2) {
				t.Fatalf("role %s's kept lane holds %d copies (last id %q), want the first, the altered one and the event's second keep", row.role, len(lane), lastMsgID(lane))
			}
			if string(lane[2].Data) != string(lane[0].Data) {
				t.Fatalf("the second keep is\n%s\nwant the first\n%s", lane[2].Data, lane[0].Data)
			}

			recv := rig.receiver(t, holder)
			rig.claim(t, row.role, holder, roleresolution.SessionEntry{SelfSubscribed: true})
			expire(t, rig.client, row.role, lane[2])
			outbox.passKeptExpiries(ctx, unfenced{})
			forward := handedNow(t, recv, "the event kept twice")
			if want := contracts.RoleForwardDedupeKey(first, holder); forward.DedupeKey != want || forward.Payload != first.Payload {
				t.Fatalf("the holder took %q under key %q, want event %d's own payload under %q", forward.Payload, forward.DedupeKey, event, want)
			}
			if comments := undeliveredComments(t, rig.database); len(comments) != 0 {
				t.Fatalf("the outbox wrote %+v about an event a session took, want no comment", comments)
			}
		})
	}

	t.Run("a controller feed", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		rig := newRoleRig(t)
		seedProject(t, rig.database)
		const previous = "ses_controller_before"
		rig.claim(t, feedRole, previous, roleresolution.SessionEntry{SelfSubscribed: true})
		before := rig.receiver(t, previous)
		event := appendFeedCopy(t, rig, alice)
		outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
		outbox.scan(ctx, unfenced{})
		first := requireOneFeedForward(t, rig, before, event)
		altered := expireAltered(t, rig, feedRole, first, "agent.takeover.0123456789abcdef0123456789abcdef")
		recv := rig.receiver(t, holder)
		rig.claim(t, feedRole, holder, roleresolution.SessionEntry{SelfSubscribed: true})

		outbox.passKeptExpiries(ctx, unfenced{})

		want := first
		want.DedupeKey = contracts.RoleForwardDedupeKey(altered, holder)
		if forward := handedNow(t, recv, "the feed kept for the next controller"); !reflect.DeepEqual(forward, want) {
			t.Fatalf("the next controller took\n%+v\nwant the first controller's\n%+v", forward, want)
		}
	})

	t.Run("a comment the role's own mention took since", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		rig := newRoleRig(t)
		const role = "kept-again-taken"
		rig.silent(t, contracts.RoleTopicPrefix+role)
		event, commentID := mentioningComment(t, rig, role, "role:"+role, holder)
		outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
		outbox.scan(ctx, unfenced{})
		expire(t, rig.client, role, newestCopyOf(t, rig, role, event.ID))
		seedDelivery(t, rig.database, commentID, "role:"+role, holder, "sent")

		outbox.passKeptExpiries(ctx, unfenced{})

		if rows := expiryRows(t, rig.database, event.ID, role); len(rows) != 1 || rows[0].outcome == nil || *rows[0].outcome != expirySkipped {
			t.Fatalf("event %d's expiries are %+v, want its one settled %s", event.ID, rows, expirySkipped)
		}
		if lane := keptLane(t, rig.client, role); len(lane) != 1 {
			t.Fatalf("role %s's kept lane holds %d copies, want no second keep of a comment the role has", role, len(lane))
		}
	})
	t.Run("a mention is on its way", func(t *testing.T) {
		t.Parallel()
		ctx := context.Background()
		rig := newRoleRig(t)
		const role, target = "kept-again-waits", "session:" + holder
		rig.silent(t, contracts.RoleTopicPrefix+role)
		event, commentID := mentioningComment(t, rig, role, target, holder)
		outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
		outbox.scan(ctx, unfenced{})
		expire(t, rig.client, role, newestCopyOf(t, rig, role, event.ID))
		seedDelivery(t, rig.database, commentID, target, holder, "pending")

		before := databaseNow(t, rig.database)
		outbox.passKeptExpiries(ctx, unfenced{})

		if rows := expiryRows(t, rig.database, event.ID, role); len(rows) != 1 || rows[0].settled || rows[0].failures != 0 ||
			rows[0].due == nil || rows[0].due.Before(before.Add(mentionPendingDelay)) {
			t.Fatalf("event %d's expiries are %+v, want its one still owed, with no try counted, and due %v after the pass", event.ID, rows, mentionPendingDelay)
		}
		if lane := keptLane(t, rig.client, role); len(lane) != 1 {
			t.Fatalf("role %s's kept lane holds %d copies, want no keep without the pending mention's key", role, len(lane))
		}

		settleMentions(t, rig.database, commentID, model.DeliveryStateSent)
		if _, err := rig.database.Pool.Exec(ctx, `
			update outbox_role_copy_expiries set next_attempt_at = now() where event_id = $1 and role = $2
		`, event.ID, role); err != nil {
			t.Fatalf("make the owed expiry's retry due: %v", err)
		}
		outbox.passKeptExpiries(ctx, unfenced{})

		want := map[string]string{holder: contracts.AgentSendDedupeKey(holder, model.CommentMentionIdempotencyKey(commentID, target, "steer", 2))}
		if again := envelopeOf(t, newestCopyOf(t, rig, role, event.ID)); len(keptLane(t, rig.client, role)) != 2 || !maps.Equal(again.MentionDedupeKeys, want) {
			t.Fatalf("role %s's kept lane holds %d copies, the newest with the mention keys %v, want a second one with %v",
				role, len(keptLane(t, rig.client, role)), again.MentionDedupeKeys, want)
		}
	})
}

func TestALargeEventIsKeptAgainWithItsPayloadLeftOut(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig := newRoleRig(t)
	const role = "kept-again-large"
	rig.silent(t, contracts.RoleTopicPrefix+role)
	seedIssue(t, rig.database, "T-1", new("role:"+role))
	alice := model.Actor{Kind: "user", ID: "alice"}
	event := appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new("T-1"), Type: "message.created", Actor: alice,
		Payload: model.MessageEventPayload{Message: model.Message{ID: "8f14e45f-ceea-467a-9c1e-000000000001", IssueKey: new("T-1"), Body: strings.Repeat("a", int(rig.conn.MaxPayload()))}},
	})
	outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
	outbox.scan(ctx, unfenced{})
	lane := keptLane(t, rig.client, role)
	if len(lane) != 1 {
		t.Fatalf("role %s's kept lane holds %d copies, want the scan's one", role, len(lane))
	}
	var frame struct {
		Payload struct {
			Omitted bool    `json:"payload_omitted"`
			Body    *string `json:"body"`
		} `json:"payload"`
	}
	if err := json.Unmarshal([]byte(envelopeOf(t, lane[0]).Payload), &frame); err != nil || !frame.Payload.Omitted || frame.Payload.Body != nil {
		t.Fatalf("the first copy's frame is %+v (%v), want its payload left out", frame, err)
	}

	expire(t, rig.client, role, lane[0])
	outbox.passKeptExpiries(ctx, unfenced{})

	if rows := expiryRows(t, rig.database, event.ID, role); len(rows) != 1 || rows[0].outcome == nil || *rows[0].outcome != expiryKept {
		t.Fatalf("event %d's expiries are %+v, want its one settled %s", event.ID, rows, expiryKept)
	}
	lane = keptLane(t, rig.client, role)
	if len(lane) != 2 || string(lane[1].Data) != string(lane[0].Data) || lane[1].Keep.Attempt != 2 {
		t.Fatalf("role %s's kept lane holds %d copies, the newest with attempt %d in its header; want a second one equal to the first, its payload left out, with attempt 2", role, len(lane), lane[len(lane)-1].Keep.Attempt)
	}
	if comments := undeliveredComments(t, rig.database); len(comments) != 0 {
		t.Fatalf("the outbox wrote %+v about an event it kept again, want no comment", comments)
	}
}

func TestALargeEventKeptAgainKeepsItsPlace(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, role, holder string
	}{
		{name: "for the role's next holder", role: "kept-again-in-place"},
		{name: "for the session that holds the role by then", role: "forwarded-in-place", holder: "ses_forwarded_in_place"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			rig := newRoleRig(t)
			rig.silent(t, contracts.RoleTopicPrefix+row.role)
			seedIssue(t, rig.database, "T-1", new("role:"+row.role))
			alice := model.Actor{Kind: "user", ID: "alice"}
			large := appendEvent(t, rig.database, rig.broker, model.Event{
				IssueKey: new("T-1"), Type: "message.created", Actor: alice,
				Payload: model.MessageEventPayload{Message: model.Message{ID: "8f14e45f-ceea-467a-9c1e-000000000001", IssueKey: new("T-1"), Body: strings.Repeat("a", int(rig.conn.MaxPayload()))}},
			})
			written := []string{fmt.Sprint(large.ID)}
			for range 5 {
				written = append(written, fmt.Sprint(rig.laterEvent(t, "T-1", alice).ID))
			}
			outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
			outbox.scan(ctx, unfenced{})
			lane := keptLane(t, rig.client, row.role)
			var kept []string
			for _, stored := range lane {
				kept = append(kept, envelopeOf(t, stored).SourceEventID)
			}
			if !slices.Equal(kept, written) {
				t.Fatalf("role %s's kept lane holds the events %v, want %v as they were written", row.role, kept, written)
			}
			var recv *receiver
			if row.holder != "" {
				recv = rig.receiver(t, row.holder)
				rig.claim(t, row.role, row.holder, roleresolution.SessionEntry{SelfSubscribed: true})
			}
			for _, stored := range lane {
				expire(t, rig.client, row.role, stored)
			}

			outbox.passKeptExpiries(ctx, unfenced{})

			var again []string
			if recv != nil {
				for _, item := range recv.receivedNow(t, rig.client) {
					again = append(again, item.SourceEventID)
				}
			} else {
				for _, stored := range keptLane(t, rig.client, row.role)[len(lane):] {
					again = append(again, envelopeOf(t, stored).SourceEventID)
				}
			}
			if !slices.Equal(again, written) {
				t.Fatalf("the events went again in the order %v, want %v", again, written)
			}
		})
	}
}
