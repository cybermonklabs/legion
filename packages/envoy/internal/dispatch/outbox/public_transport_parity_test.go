package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/session"
)

func publicTransportParityDeps(t *testing.T, rig *roleRig, unavailable bool) Deps {
	t.Helper()
	if required, err := access.RecipientAccessRequired(t.Context(), rig.database.Pool); err != nil || required {
		t.Fatalf("all-public deployment: recipient access required=%t, error=%v, want false and no error", required, err)
	}
	deps := rig.deps()
	credential := rigRecipientCredential(rig)
	var lookups atomic.Int32
	deps.RecipientCredential = func(ctx context.Context, sessionID string) (model.Actor, error) {
		lookups.Add(1)
		if unavailable {
			return model.Actor{Kind: "session", ID: sessionID}, errors.New("receiving-credential service temporarily unavailable")
		}
		return credential(ctx, sessionID)
	}
	t.Cleanup(func() {
		if got := lookups.Load(); got != 0 {
			t.Errorf("all-public delivery made %d receiving-credential lookups, want none", got)
		}
	})
	return deps
}

func requirePublicTransportEnvelope(t *testing.T, item contracts.Envelope, event model.Event, topic, dedupe, replyTo, urgency, summary, field, text string) json.RawMessage {
	t.Helper()
	payload := requireRecipientEvent(t, item, event, field, text)
	var frame struct {
		model.Event
		Quiet bool `json:"quiet"`
	}
	if err := json.Unmarshal([]byte(item.Payload), &frame); err != nil {
		t.Fatalf("decode public transport event: %v", err)
	}
	key := fmt.Sprintf("dispatch-%d", event.ID)
	if item.Topic != topic || item.DedupeKey != dedupe || item.InReplyTo != replyTo || item.Urgency != urgency ||
		item.TraceID != key || item.IssuedAt != event.CreatedAt.UnixMilli() || item.SourceSession != "" || item.PayloadSummary != summary ||
		frame.Seq != event.Seq || frame.Actor != event.Actor || frame.IssueKey == nil || *frame.IssueKey != "T-1" ||
		frame.Project != "TT" || frame.Notify != event.Notify || !frame.CreatedAt.Equal(event.CreatedAt) || frame.Quiet {
		t.Fatalf("public delivery envelope=%+v, frame=%+v; want topic=%q dedupe=%q in_reply_to=%q urgency=%q summary=%q and unchanged event %d",
			item, frame, topic, dedupe, replyTo, urgency, summary, event.ID)
	}
	if err := item.Validate(); err != nil {
		t.Fatalf("validate public transport envelope: %v", err)
	}
	return payload
}

func requirePublicTransportPublished(t *testing.T, rig *roleRig, event model.Event, attempts int, extra ...string) eventRow {
	t.Helper()
	row := readEventRow(t, rig.database, event.ID)
	want := append([]string{
		"notifications.dispatch.issue.T-1." + event.Type,
		"notifications.dispatch.issue.TT.T-1." + event.Type,
	}, extra...)
	got := slices.Clone(row.destinations)
	slices.Sort(got)
	slices.Sort(want)
	_, failure, _ := eventState(t, rig.database, event.ID)
	if row.publishedAt == nil || row.attempts != attempts || row.nextAttempt != nil || failure != nil || !slices.Equal(got, want) {
		t.Fatalf("public event %d publication=%+v, error=%s; want published, attempts=%d, no retry or error and destinations=%v",
			event.ID, row, publishFailure(failure), attempts, want)
	}
	return row
}

func requirePublicTransportAcknowledged(t *testing.T, consumer *recipientConsumer, count uint64) {
	t.Helper()
	consumer.take(t, 0)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	info, err := consumer.rig.client.JS().ConsumerInfo(bus.Stream, consumer.name, natsgo.Context(ctx))
	if err != nil {
		t.Fatalf("read public recipient acknowledgement: %v", err)
	}
	if info.Delivered.Consumer != count || info.AckFloor.Consumer != count || info.NumPending != 0 || info.NumAckPending != 0 {
		t.Fatalf("public recipient consumer=%+v, want %d delivered and acknowledged copies with none pending", info, count)
	}
}

func TestAllPublicTransportDeliveryBehaviorUnchanged(t *testing.T) {
	publicTransportDeliversAsOnMain(t, newRoleRig)
	t.Run("rows_with_empty_keys_and_the_fill_paused", func(t *testing.T) {
		publicTransportDeliversAsOnMain(t, func(t *testing.T) *roleRig {
			rig := newRoleRig(t)
			storetest.LeaveRowKeysEmpty(t, rig.database)
			return rig
		})
	})
}

func publicTransportDeliversAsOnMain(t *testing.T, newRig func(*testing.T) *roleRig) {
	t.Run("route_reply_with_credential_service_unavailable", func(t *testing.T) {
		rig := newRig(t)
		const recipient = "public-route"
		durable := newRecipientConsumer(t, rig, recipient)
		seedIssue(t, rig.database, "T-1", new("session:"+recipient))
		author := model.Actor{Kind: "user", ID: "alice"}
		root := seedComment(t, rig.database, "T-1", author, "Public review request", nil)
		comment := seedComment(t, rig.database, "T-1", author, "Public route reply", &root)
		event := appendEvent(t, rig.database, rig.broker, model.Event{
			IssueKey: new("T-1"), Type: "comment.created", Actor: author,
			Payload: model.CommentEventPayload{Comment: model.Comment{
				ID: comment, IssueKey: new("T-1"), Body: "Public route reply", ReplyTo: &root,
			}},
		})
		box := holding(t, publicTransportParityDeps(t, rig, true))
		box.scan(t.Context(), unfenced{})
		copies := durable.take(t, 1)
		payload := requirePublicTransportEnvelope(t, copies[0], event, "notifications.agent.public-route", fmt.Sprintf("dispatch-%d", event.ID),
			root, "", "T-1 comment created: Public route reply", "body", "Public route reply")
		var delivered model.CommentEventPayload
		if err := json.Unmarshal(payload, &delivered); err != nil {
			t.Fatal(err)
		}
		if delivered.ID != comment || delivered.IssueKey == nil || *delivered.IssueKey != "T-1" || delivered.ReplyTo == nil || *delivered.ReplyTo != root || copies[0].KeptAt != nil {
			t.Fatalf("route reply payload=%+v, envelope=%+v, want comment %s replying to %s without a keep", delivered, copies[0], comment, root)
		}
		requirePublicTransportPublished(t, rig, event, 0, "notifications.agent.public-route")
		box.scan(t.Context(), unfenced{})
		requirePublicTransportAcknowledged(t, durable, 1)
	})

	t.Run("follower_answer_with_unknown_receiving_session", func(t *testing.T) {
		rig := newRig(t)
		const recipient = "public-unknown-follower"
		durable := newRecipientConsumer(t, rig, recipient)
		seedIssue(t, rig.database, "T-1", nil)
		unknown, err := rigRecipientCredential(rig)(t.Context(), recipient)
		if err != nil || unknown.Kind != "session" || unknown.ID != recipient || unknown.Credential != nil {
			t.Fatalf("unregistered recipient=%+v, error=%v, want an unknown session credential", unknown, err)
		}
		ask := seedAsk(t, rig.database, "T-1", model.Actor{Kind: "session", ID: recipient}, "Publish the public answer?")
		answer := model.AskAnswer{User: "alice", Selected: []string{"Ship"}, Text: new("Public answer")}
		event := appendEvent(t, rig.database, rig.broker, model.Event{
			IssueKey: new("T-1"), Type: "ask.answered", Actor: model.Actor{Kind: "user", ID: "alice"},
			Payload: model.Ask{ID: ask, IssueKey: new("T-1"), Question: "Publish the public answer?", State: "answered", Urgency: "blocking", Answer: &answer},
		})
		box := holding(t, publicTransportParityDeps(t, rig, false))
		box.scan(t.Context(), unfenced{})
		copies := durable.take(t, 1)
		payload := requirePublicTransportEnvelope(t, copies[0], event, "notifications.agent.public-unknown-follower", fmt.Sprintf("dispatch-%d", event.ID),
			ask, "blocking", "T-1 ask answered: Ship - Public answer", "question", "Publish the public answer?")
		var delivered model.Ask
		if err := json.Unmarshal(payload, &delivered); err != nil {
			t.Fatal(err)
		}
		if delivered.ID != ask || delivered.State != "answered" || delivered.Answer == nil || delivered.Answer.User != "alice" ||
			!slices.Equal(delivered.Answer.Selected, []string{"Ship"}) || delivered.Answer.Text == nil || *delivered.Answer.Text != "Public answer" || copies[0].KeptAt != nil {
			t.Fatalf("follower answer payload=%+v, envelope=%+v, want the complete public answer correlated to %s", delivered, copies[0], ask)
		}
		requirePublicTransportPublished(t, rig, event, 0, "notifications.agent.public-unknown-follower")
		box.scan(t.Context(), unfenced{})
		requirePublicTransportAcknowledged(t, durable, 1)
	})

	t.Run("fallback_writer_holds_then_delivers_after_failed_mention", func(t *testing.T) {
		rig := newRig(t)
		durable := newRecipientConsumer(t, rig, "s1")
		deps := publicTransportParityDeps(t, rig, true)
		comment := seedHeldFallbackCopy(t.Context(), t, deps)
		const destination = "notifications.agent.s1"
		var event model.Event
		event.Type, event.Actor = "comment.created", model.Actor{Kind: "user", ID: "alice"}
		if err := rig.database.Pool.QueryRow(t.Context(), `
			select e.id, e.seq, e.created_at, e.notify
			from comment_fallback_copies f join events e on e.id = f.event_id
			where f.comment_id = $1 and f.destination = $2
		`, comment, destination).Scan(&event.ID, &event.Seq, &event.CreatedAt, &event.Notify); err != nil {
			t.Fatalf("read the fallback row written by the event scan: %v", err)
		}
		held := readHeldCopy(t, rig.database, comment, destination)
		if held.settled || held.published || held.attempts != 0 {
			t.Fatalf("writer's fallback row=%+v, want unsettled and unpublished with no failed pass", held)
		}
		durable.take(t, 0)
		before := requirePublicTransportPublished(t, rig, event, 0)
		box := bareOutbox(deps, holdingProcess(t, rig.database))
		if full, failed, lost := box.publishFallbackCopies(t.Context(), unfenced{}); full || failed || lost {
			t.Fatalf("fallback pass: full=%t failed=%t NATS lost=%t, want none", full, failed, lost)
		}
		copies := durable.take(t, 1)
		payload := requirePublicTransportEnvelope(t, copies[0], event, destination, "agent.s1."+comment+":session:s1:steer",
			"", "", "T-1 comment created: @s1 are you there?", "body", "@s1 are you there?")
		var delivered model.CommentEventPayload
		if err := json.Unmarshal(payload, &delivered); err != nil {
			t.Fatal(err)
		}
		if delivered.ID != comment || delivered.ReplyTo != nil || copies[0].KeptAt != nil {
			t.Fatalf("fallback payload=%+v, envelope=%+v, want the original comment %s under its failed mention's key", delivered, copies[0], comment)
		}
		if settled := readHeldCopy(t, rig.database, comment, destination); !settled.settled || !settled.published || settled.attempts != 0 || settled.due != nil {
			t.Fatalf("fallback row after acknowledgement=%+v, want settled published without retry", settled)
		}
		after := requirePublicTransportPublished(t, rig, event, 0)
		if !after.publishedAt.Equal(*before.publishedAt) || !slices.Equal(after.destinations, before.destinations) {
			t.Fatalf("fallback pass changed its source event: before=%+v after=%+v", before, after)
		}
		box.publishFallbackCopies(t.Context(), unfenced{})
		requirePublicTransportAcknowledged(t, durable, 1)
	})

	t.Run("vacant_role_lost_ack_retry_and_later_holder_handover", func(t *testing.T) {
		rig := newRig(t)
		const role, holder = "public-vacant-role", "public-later-holder"
		const roleTopic = "notifications.role.public-vacant-role"
		durable := newRecipientConsumer(t, rig, holder)
		seedIssue(t, rig.database, "T-1", new("role:"+role))
		author := model.Actor{Kind: "user", ID: "alice"}
		root := seedMessage(t, rig.database, "T-1", author, "Public role request", nil)
		message := seedMessage(t, rig.database, "T-1", author, "Public role reply", &root)
		event := appendEvent(t, rig.database, rig.broker, model.Event{
			IssueKey: new("T-1"), Type: "message.created", Actor: author,
			Payload: model.MessageEventPayload{
				Message:   model.Message{ID: message, IssueKey: new("T-1"), Body: "Public role reply", InReplyTo: &root},
				ReplyBody: "Public role request",
			},
		})
		deps := publicTransportParityDeps(t, rig, true)
		deps.Publisher = lostKeepAck(rig.client)
		box := holding(t, deps)
		box.scan(t.Context(), unfenced{})
		row := readEventRow(t, rig.database, event.ID)
		_, failure, _ := eventState(t, rig.database, event.ID)
		if row.publishedAt != nil || row.attempts != 1 || row.nextAttempt == nil || !row.nextAttempt.After(databaseNow(t, rig.database)) || failure == nil ||
			slices.Contains(row.destinations, roleTopic) || len(row.destinations) != 2 {
			t.Fatalf("lost keep acknowledgement left event=%+v error=%s, want backed off once with only the two owner subjects reached", row, publishFailure(failure))
		}
		key := fmt.Sprintf("dispatch-%d", event.ID)
		lane := keptLane(t, rig.client, role)
		if len(lane) != 1 || lane[0].MsgID != bus.KeptMsgID(key, role) {
			t.Fatalf("vacant role's durable lane=%+v, want one stored copy despite the lost acknowledgement", lane)
		}
		kept := envelopeOf(t, lane[0])
		requirePublicTransportEnvelope(t, kept, event, roleTopic, key, root, "", "T-1 message created: Public role reply", "body", "Public role reply")
		if kept.KeptAt != nil {
			t.Fatalf("stored role copy has kept_at=%v, want only a later forward stamped", kept.KeptAt)
		}
		durable.take(t, 0)
		dueNow(t, rig.database, event.ID)
		box.scan(t.Context(), unfenced{})
		requirePublicTransportPublished(t, rig, event, 1, roleTopic)
		if retried := keptLane(t, rig.client, role); len(retried) != 1 || retried[0].Sequence != lane[0].Sequence || retried[0].MsgID != lane[0].MsgID || string(retried[0].Data) != string(lane[0].Data) {
			t.Fatalf("retry changed or duplicated the vacant role's stored copy: before=%+v after=%+v", lane, retried)
		}
		durable.take(t, 0)
		rig.claim(t, role, holder, session.SessionEntry{Delivery: session.DeliveryConsumer})
		handed := newKeptHandovers()
		handOver := func() {
			t.Helper()
			if err := handOverKeptCopy(t.Context(), box.deps, rig.client.WindowUntil(nil), role, kept, lane[0].Time, handed); err != nil {
				t.Fatalf("hand the durable role copy to its later holder: %v", err)
			}
		}
		handOver()
		copies := durable.take(t, 1)
		payload := requirePublicTransportEnvelope(t, copies[0], event, roleTopic, "envoy.role.forward."+key, root, "",
			"T-1 message created: Public role reply", "body", "Public role reply")
		var delivered model.MessageEventPayload
		if err := json.Unmarshal(payload, &delivered); err != nil {
			t.Fatal(err)
		}
		if delivered.ID != message || delivered.InReplyTo == nil || *delivered.InReplyTo != root || delivered.ReplyBody != "Public role request" ||
			copies[0].Payload != kept.Payload || copies[0].KeptAt == nil || *copies[0].KeptAt != lane[0].Time.UnixMilli() || handed.handedTo(role, holder) != lane[0].Sequence {
			t.Fatalf("later holder payload=%+v, envelope=%+v, handover sequence=%d; want unchanged kept reply and its durable sequence %d",
				delivered, copies[0], handed.handedTo(role, holder), lane[0].Sequence)
		}
		handOver()
		box.scan(t.Context(), unfenced{})
		message = seedMessage(t, rig.database, "T-1", author, "Public live role delivery", nil)
		next := appendEvent(t, rig.database, rig.broker, model.Event{
			IssueKey: new("T-1"), Type: "message.created", Actor: author,
			Payload: model.MessageEventPayload{Message: model.Message{
				ID: message, IssueKey: new("T-1"), Body: "Public live role delivery",
			}},
		})
		box.scan(t.Context(), unfenced{})
		live := durable.take(t, 1)
		livePayload := requirePublicTransportEnvelope(t, live[0], next, roleTopic, fmt.Sprintf("envoy.role.forward.dispatch-%d", next.ID),
			"", "", "T-1 message created: Public live role delivery", "body", "Public live role delivery")
		delivered = model.MessageEventPayload{}
		if err := json.Unmarshal(livePayload, &delivered); err != nil {
			t.Fatal(err)
		}
		if delivered.ID != message || delivered.InReplyTo != nil || live[0].KeptAt != nil {
			t.Fatalf("live role payload=%+v, envelope=%+v, want the next message forwarded without a keep", delivered, live[0])
		}
		requirePublicTransportPublished(t, rig, next, 0, roleTopic)
		if kept := keptLane(t, rig.client, role); len(kept) != 1 || kept[0].Sequence != lane[0].Sequence {
			t.Fatalf("live role delivery changed its kept lane: %+v, want only the earlier copy", kept)
		}
		requirePublicTransportPublished(t, rig, event, 1, roleTopic)
		requirePublicTransportAcknowledged(t, durable, 2)
	})

	t.Run("approval_reply_carries_no_approval_followers_and_matches_main_bytes", func(t *testing.T) {
		rig := newRig(t)
		const follower = "public-approval-follower"
		durable := newRecipientConsumer(t, rig, follower)
		seedIssue(t, rig.database, "T-1", nil)
		author := model.Actor{Kind: "user", ID: "alice"}
		const askID = "11111111-1111-4111-8111-111111111111"
		const commentID = "22222222-2222-4222-8222-222222222222"
		if _, err := rig.database.Pool.Exec(t.Context(), `
			insert into asks (id, issue_key, author, question, kind, approval)
			values ($1::uuid, 'T-1', '{"kind":"session","id":"public-approval-follower"}', 'Approve spec?', 'approval',
				'{"artifact_id":"33333333-3333-4333-8333-333333333333","name":"spec.md","version":1,"requested_version":1,
				  "documents":[{"artifact_id":"33333333-3333-4333-8333-333333333333","name":"spec.md","version":1,"requested_version":1}]}')
		`, askID); err != nil {
			t.Fatal(err)
		}
		if _, err := rig.database.Pool.Exec(t.Context(), `
			insert into ask_followers (ask_id, session_id)
			values ($1::uuid, $2)
		`, askID, follower); err != nil {
			t.Fatal(err)
		}
		event := appendEvent(t, rig.database, rig.broker, model.Event{
			IssueKey: new("T-1"), Type: "comment.created", Actor: author,
			Payload: map[string]any{
				"id":           commentID,
				"issue_key":    "T-1",
				"ask_id":       askID,
				"body":         "Approved in public.",
				"ask_sessions": []string{follower},
			},
		})
		event.Project = "TT"
		wantBytes, err := json.Marshal(struct {
			model.Event
			Quiet bool `json:"quiet"`
		}{Event: event, Quiet: false})
		if err != nil {
			t.Fatal(err)
		}
		box := holding(t, publicTransportParityDeps(t, rig, true))
		box.scan(t.Context(), unfenced{})
		got := durable.take(t, 1)[0]
		var delivered map[string]json.RawMessage
		if err := json.Unmarshal([]byte(got.Payload), &delivered); err != nil {
			t.Fatal(err)
		}
		var payload map[string]json.RawMessage
		if err := json.Unmarshal(delivered["payload"], &payload); err != nil {
			t.Fatal(err)
		}
		if _, present := payload["approval_followers"]; present {
			t.Fatalf("all-public approval reply carries approval_followers: %s", got.Payload)
		}
		if got.Payload != string(wantBytes) {
			t.Fatalf("all-public approval reply payload differs from main bytes:\ngot:  %s\nwant: %s", got.Payload, wantBytes)
		}
		requirePublicTransportAcknowledged(t, durable, 1)
	})
}
