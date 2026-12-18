package outbox

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"testing"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/listenerwire"
)

// keptDeliveryKind is one kind of post whose delivery Dispatch's API publishes for a role
// (publishForRole, internal/dispatch/api): the post's kind as the copy's source event id
// names it (listenerwire.DispatchPost), and what an attempt's session_id holds while it names no
// session - null on comment_deliveries, the empty string on message_deliveries.
type keptDeliveryKind struct {
	post     string
	unpinned string
}

// keptDeliveryKinds is both kinds of post a role publish delivers.
var keptDeliveryKinds = []keptDeliveryKind{
	{post: listenerwire.DispatchPostComment, unpinned: sqlNull},
	{post: listenerwire.DispatchPostMessage, unpinned: ""},
}

// sqlNull is how a roleAttempt spells a column that holds SQL null.
const sqlNull = "<null>"

// columnValue is value as a statement's argument: SQL null for sqlNull.
func columnValue(value string) *string {
	if value == sqlNull {
		return nil
	}
	return &value
}

// columnText is a nullable column as a roleAttempt spells it: sqlNull for SQL null.
func columnText(value *string) string {
	if value == nil {
		return sqlNull
	}
	return *value
}

// roleAttempt is one delivery attempt of a post to role:<role>, as a test seeds it and reads it
// back: its number, its mode, the session it names, the envelope it records, its state, its error
// and the envelope its copy's expiry kept in place of its own (kept_expiry_envelope_id), each
// nullable column sqlNull where it holds SQL null.
type roleAttempt struct {
	attempt        int
	delivery       string
	session        string
	envelope       string
	state          string
	failure        string
	expiryEnvelope string
}

// hourEndedFailure is the error settleKeptDelivery settles an attempt to role with for a notice
// that names the end of the copy's hour, or no cause, and whose forward may not have reached a
// holder (model.KeptDeliveryFailure), spelled out here so a change of the words fails this test.
func hourEndedFailure(role string) string {
	return "The listener deferred the message for one hour, and no live session was the holder of role:" + role + " in that time."
}

// expiredAttempt is attempt to role as settleKeptDelivery leaves it for a notice of the end of the
// copy's hour whose forward may not have reached a holder: failed with hourEndedFailure, its
// envelope moved to its expiry envelope, the rest as it stood.
func expiredAttempt(attempt roleAttempt, role string) roleAttempt {
	return expiredAttemptWith(attempt, hourEndedFailure(role))
}

// expiredAttemptWith is attempt as settleKeptDelivery leaves it: failed with failure, its envelope
// moved to its expiry envelope, the rest as it stood.
func expiredAttemptWith(attempt roleAttempt, failure string) roleAttempt {
	attempt.state, attempt.failure = model.DeliveryStateFailed, failure
	attempt.expiryEnvelope, attempt.envelope = attempt.envelope, sqlNull
	return attempt
}

// seedRolePost writes a post of kind on issue T-1 for role - a person's comment that mentions the
// role, or message to it - and answers it as the copy of its delivery names it.
func seedRolePost(t *testing.T, database *store.Store, kind, role string) listenerwire.DispatchPost {
	t.Helper()
	if kind == listenerwire.DispatchPostComment {
		return listenerwire.DispatchPost{Kind: kind, ID: seedComment(t, database, "T-1", model.Actor{Kind: "user", ID: "alice"}, "For the role.", nil)}
	}
	var id string
	if err := database.Pool.QueryRow(context.Background(), `
		insert into messages (issue_key, author, body, target) values ('T-1', '{"kind":"user","id":"alice"}', 'For the role.', $1)
		returning id::text
	`, "role:"+role).Scan(&id); err != nil {
		t.Fatalf("create the message to role %s: %v", role, err)
	}
	return listenerwire.DispatchPost{Kind: kind, ID: id}
}

// deliveryTable is the table post's attempts are rows of, and the column that names the post in
// it, which is also the key its receipts' payloads name the post under.
func deliveryTable(post listenerwire.DispatchPost) (table, column string) {
	if post.Kind == listenerwire.DispatchPostMessage {
		return "message_deliveries", "message_id"
	}
	return "comment_deliveries", "comment_id"
}

// receiptTypeOf is the type of the receipt each attempt of post gets.
func receiptTypeOf(post listenerwire.DispatchPost) string {
	if post.Kind == listenerwire.DispatchPostMessage {
		return "message.delivery"
	}
	return "comment.delivery"
}

// seedRoleAttempts records attempts of post's delivery to role:<role> as the API leaves each once
// its send settled, a comment's beside the mention row its attempts are opened under.
func seedRoleAttempts(t *testing.T, database *store.Store, post listenerwire.DispatchPost, role string, attempts ...roleAttempt) {
	t.Helper()
	ctx := context.Background()
	target := "role:" + role
	for _, attempt := range attempts {
		var err error
		if post.Kind == listenerwire.DispatchPostComment {
			if _, mentionErr := database.Pool.Exec(ctx, `
				insert into comment_mentions (comment_id, target, delivery) values ($1, $2, $3)
				on conflict (comment_id, target) do nothing
			`, post.ID, target, attempt.delivery); mentionErr != nil {
				t.Fatalf("seed comment %s's mention of %s: %v", post.ID, target, mentionErr)
			}
			_, err = database.Pool.Exec(ctx, `
				insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, envelope_id, state, error, kept_expiry_envelope_id)
				values ($1, $2, $3, $4, $5, $6, $7, $8, $9)
			`, post.ID, target, attempt.attempt, attempt.delivery, columnValue(attempt.session), columnValue(attempt.envelope),
				attempt.state, columnValue(attempt.failure), columnValue(attempt.expiryEnvelope))
		} else {
			_, err = database.Pool.Exec(ctx, `
				insert into message_deliveries (message_id, attempt, delivery, session_id, envelope_id, state, error, kept_expiry_envelope_id, requested_by)
				values ($1, $2, $3, $4, $5, $6, $7, $8, '{"kind":"user","id":"alice"}')
			`, post.ID, attempt.attempt, attempt.delivery, columnValue(attempt.session), columnValue(attempt.envelope),
				attempt.state, columnValue(attempt.failure), columnValue(attempt.expiryEnvelope))
		}
		if err != nil {
			t.Fatalf("seed %s %s's attempt %+v: %v", post.Kind, post.ID, attempt, err)
		}
	}
}

// roleAttempts is every attempt of post's delivery, by attempt.
func roleAttempts(t *testing.T, database *store.Store, post listenerwire.DispatchPost) []roleAttempt {
	t.Helper()
	table, column := deliveryTable(post)
	rows, err := database.Pool.Query(context.Background(), `
		select attempt, delivery, session_id, envelope_id, state, error, kept_expiry_envelope_id
		from `+table+` where `+column+` = $1 order by attempt
	`, post.ID)
	if err != nil {
		t.Fatalf("read %s %s's attempts: %v", post.Kind, post.ID, err)
	}
	defer rows.Close()
	var found []roleAttempt
	for rows.Next() {
		var attempt roleAttempt
		var session, envelope, failure, expiryEnvelope *string
		if err := rows.Scan(&attempt.attempt, &attempt.delivery, &session, &envelope, &attempt.state, &failure, &expiryEnvelope); err != nil {
			t.Fatalf("scan an attempt of %s %s: %v", post.Kind, post.ID, err)
		}
		attempt.session, attempt.envelope, attempt.failure = columnText(session), columnText(envelope), columnText(failure)
		attempt.expiryEnvelope = columnText(expiryEnvelope)
		found = append(found, attempt)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read %s %s's attempts: %v", post.Kind, post.ID, err)
	}
	return found
}

// keepDelivery stores on role's kept lane the copy of Dispatch's delivery of post that the
// listener's publish route keeps for the role's first holder (cmd/listener/api.go, the publish
// route, and bus.KeptCopyDispatchDelivery): source dispatch, no role mark, a dedupe key under the
// route's prefix (bus.PublishDedupePrefix), and post written into its source_event_id
// (bus.DispatchPostEventID). It answers the copy as the stream holds it, whose envelope's event id
// is the envelope_id publishForRole records on every attempt the copy carries.
func keepDelivery(t *testing.T, rig *roleRig, role string, post listenerwire.DispatchPost) bus.StoredMessage {
	t.Helper()
	item := contracts.MessageEnvelope(contracts.Message{Source: "dispatch", Text: "For the role's first holder."},
		contracts.RoleTopicPrefix+role, bus.PublishDedupePrefix+uuid.NewString())
	item.SourceEventID = bus.DispatchPostEventID(post)
	return keepCopy(t, rig, role, item)
}

// keepCopy stores item on role's kept lane under the message id the listener keeps it under
// (bus.KeptMsgID), and answers the copy as the stream holds it.
func keepCopy(t *testing.T, rig *roleRig, role string, item contracts.Envelope) bus.StoredMessage {
	t.Helper()
	data, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	ack, err := rig.client.JS().Publish(bus.KeptRoleSubject(role), data, natsgo.MsgId(bus.KeptMsgID(item.DedupeKey, role)))
	if err != nil {
		t.Fatalf("keep the copy %s (source event %s) on role %s's kept lane: %v", item.EventID, item.SourceEventID, role, err)
	}
	stored, err := rig.client.NextStoredMessage(context.Background(), bus.KeptRoleSubject(role), ack.Sequence)
	if err != nil || stored.Sequence != ack.Sequence {
		t.Fatalf("read the kept copy at %d back: sequence %d, %v", ack.Sequence, stored.Sequence, err)
	}
	return stored
}

// deliveryReceipts is every receipt of post's attempts the event log holds, oldest first, each
// with its payload decoded as its type's own.
func deliveryReceipts(t *testing.T, database *store.Store, post listenerwire.DispatchPost) []model.Event {
	t.Helper()
	_, column := deliveryTable(post)
	rows, err := database.Pool.Query(context.Background(), `
		select id, issue_key, actor, payload, notify from events where type = $1 and payload ->> $2::text = $3 order by id
	`, receiptTypeOf(post), column, post.ID)
	if err != nil {
		t.Fatalf("read %s %s's receipts: %v", post.Kind, post.ID, err)
	}
	defer rows.Close()
	var found []model.Event
	for rows.Next() {
		event := model.Event{Type: receiptTypeOf(post)}
		var actor, payload []byte
		if err := rows.Scan(&event.ID, &event.IssueKey, &actor, &payload, &event.Notify); err != nil {
			t.Fatalf("scan a receipt of %s %s: %v", post.Kind, post.ID, err)
		}
		if err := json.Unmarshal(actor, &event.Actor); err != nil {
			t.Fatalf("decode the actor of receipt %d: %v", event.ID, err)
		}
		var decodeErr error
		if post.Kind == listenerwire.DispatchPostMessage {
			var receipt model.MessageDeliveryEventPayload
			decodeErr = json.Unmarshal(payload, &receipt)
			event.Payload = receipt
		} else {
			var receipt model.CommentDeliveryEventPayload
			decodeErr = json.Unmarshal(payload, &receipt)
			event.Payload = receipt
		}
		if decodeErr != nil {
			t.Fatalf("decode the payload of receipt %d: %v", event.ID, decodeErr)
		}
		found = append(found, event)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read %s %s's receipts: %v", post.Kind, post.ID, err)
	}
	return found
}

// expiredReceipt is the payload of the receipt settleKeptDelivery appends for attempt of post: the
// one the API writes for a failed attempt to role:<role> that names no session, with failure.
func expiredReceipt(post listenerwire.DispatchPost, role string, attempt roleAttempt, failure string) any {
	if post.Kind == listenerwire.DispatchPostMessage {
		return model.MessageDeliveryEventPayload{
			MessageID: post.ID, Attempt: attempt.attempt, Delivery: attempt.delivery, Target: "role:" + role,
			State: model.DeliveryStateFailed, Error: failure,
		}
	}
	return model.CommentDeliveryEventPayload{
		CommentID: post.ID, Target: "role:" + role, Attempt: attempt.attempt, Delivery: attempt.delivery,
		State: model.DeliveryStateFailed, Error: failure,
	}
}

// receiptAttempt is the attempt a delivery receipt reports.
func receiptAttempt(receipt model.Event) int {
	switch payload := receipt.Payload.(type) {
	case model.CommentDeliveryEventPayload:
		return payload.Attempt
	case model.MessageDeliveryEventPayload:
		return payload.Attempt
	}
	return 0
}

// checkExpiredReceipts fails t unless receipts are one for each attempt of settled, which runs in
// attempt order: each on issue T-1, the post's owner, written by the outbox's own system actor
// (graphWriter), notifying nobody, and reporting its attempt as settleKeptDelivery settled it,
// failed with failure (expiredReceipt).
func checkExpiredReceipts(t *testing.T, receipts []model.Event, post listenerwire.DispatchPost, role string, settled []roleAttempt, failure string) {
	t.Helper()
	if len(receipts) != len(settled) {
		t.Fatalf("%s %s has %d receipts %+v, want %d, one for each attempt settled", post.Kind, post.ID, len(receipts), receipts, len(settled))
	}
	receipts = slices.Clone(receipts)
	slices.SortFunc(receipts, func(a, b model.Event) int { return receiptAttempt(a) - receiptAttempt(b) })
	for i, receipt := range receipts {
		want := expiredReceipt(post, role, settled[i], failure)
		if columnText(receipt.IssueKey) != "T-1" || !reflect.DeepEqual(receipt.Actor, graphWriter) || receipt.Notify ||
			!reflect.DeepEqual(receipt.Payload, want) {
			t.Fatalf("receipt %d is on %s by %+v, notify %t, with %+v; want one on T-1 by %+v, notifying nobody, with %+v",
				receipt.ID, columnText(receipt.IssueKey), receipt.Actor, receipt.Notify, receipt.Payload, graphWriter, want)
		}
	}
}

// receiptIDs is the ids of receipts, in their order.
func receiptIDs(receipts []model.Event) []int64 {
	ids := make([]int64, 0, len(receipts))
	for _, receipt := range receipts {
		ids = append(ids, receipt.ID)
	}
	return ids
}

// publishedReceipts is the ids of the events of receiptType subscription was handed so far, in the
// order they were published. The expiry pass publishes what a record appended once its
// transaction has committed, before the pass returns (inHolderTransaction), so a read made after
// the pass misses none of them.
func publishedReceipts(subscription <-chan model.Event, receiptType string) []int64 {
	var ids []int64
	for {
		select {
		case event, open := <-subscription:
			if !open {
				return ids
			}
			if event.Type == receiptType {
				ids = append(ids, event.ID)
			}
		default:
			return ids
		}
	}
}

// lastNotice is the stream sequence of the last expiry notice the stream holds on subject.
func lastNotice(t *testing.T, rig *roleRig, subject string) uint64 {
	t.Helper()
	stored, err := rig.client.LastStoredMessage(context.Background(), subject)
	if err != nil {
		t.Fatalf("read the last notice on %s back: %v", subject, err)
	}
	return stored.Sequence
}

// passExpiries runs outbox's expiry pass and fails t when the pass reports a failure: every notice
// these tests store is one a pass records or passes over.
func passExpiries(t *testing.T, outbox *Outbox) {
	t.Helper()
	if _, failed := outbox.passKeptExpiries(context.Background(), unfenced{}); failed {
		t.Fatal("the expiry pass reported a failure, want every notice recorded or passed over")
	}
}
