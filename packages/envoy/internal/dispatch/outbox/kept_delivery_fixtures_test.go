package outbox

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

type keptDeliveryKind struct{ post string }

var keptDeliveryKinds = []keptDeliveryKind{
	{post: listenerwire.DispatchPostComment},
	{post: listenerwire.DispatchPostMessage},
}

const sqlNull = "<null>"

func columnValue(value string) *string {
	if value == sqlNull {
		return nil
	}
	return &value
}

func columnText(value *string) string {
	if value == nil {
		return sqlNull
	}
	return *value
}

type roleAttempt struct {
	attempt        int
	delivery       string
	session        string
	envelope       string
	state          string
	failure        string
	expiryEnvelope string
}

func recordedCause(cause string) string {
	if cause == "" {
		return listenerwire.KeptExpiryCauseExpired
	}
	return cause
}

func keptEndedFailure(role, keptFor string) string {
	return "The listener deferred the message for " + keptFor + ", and no live session was the holder of role:" + role + " in that time."
}

func hourEndedFailure(role string) string {
	return keptEndedFailure(role, "one hour")
}

func unknownKeepEndedFailure(role string) string {
	return "The listener deferred the message. No live session was the holder of role:" + role + " before the message expired."
}

func keptFailure(role, keptFor string) string {
	if keptFor == "" {
		return unknownKeepEndedFailure(role)
	}
	return keptEndedFailure(role, keptFor)
}

func expiredAttempt(attempt roleAttempt, role string) roleAttempt {
	return expiredAttemptWith(attempt, hourEndedFailure(role))
}

func expiredAttemptWith(attempt roleAttempt, failure string) roleAttempt {
	attempt.state, attempt.failure = model.DeliveryStateFailed, failure
	attempt.expiryEnvelope, attempt.envelope = attempt.envelope, sqlNull
	return attempt
}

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

const receiptType = "comment.delivery"

func seedRoleAttempts(t *testing.T, database *store.Store, post listenerwire.DispatchPost, role string, attempts ...roleAttempt) {
	t.Helper()
	ctx := context.Background()
	target := "role:" + role
	for _, attempt := range attempts {
		if _, err := database.Pool.Exec(ctx, `
			insert into comment_mentions (comment_id, target, delivery) values ($1, $2, $3)
			on conflict (comment_id, target) do nothing
		`, post.ID, target, attempt.delivery); err != nil {
			t.Fatalf("seed %s %s's mention of %s: %v", post.Kind, post.ID, target, err)
		}
		if _, err := database.Pool.Exec(ctx, `
			insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, envelope_id, state, error, kept_expiry_envelope_id,
			                                queues_unknown_session)
			values ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
		`, post.ID, target, attempt.attempt, attempt.delivery, columnValue(attempt.session), columnValue(attempt.envelope),
			attempt.state, columnValue(attempt.failure), columnValue(attempt.expiryEnvelope), post.Kind == listenerwire.DispatchPostMessage); err != nil {
			t.Fatalf("seed %s %s's attempt %+v: %v", post.Kind, post.ID, attempt, err)
		}
	}
}

func replyToAttempt(t *testing.T, database *store.Store, post listenerwire.DispatchPost, attempt int) {
	t.Helper()
	reply := seedComment(t, database, "T-1", model.Actor{Kind: "session", ID: "ses_replied"}, "Done.", &post.ID)
	if _, err := database.Pool.Exec(context.Background(),
		`update comment_deliveries set reply_id = $3 where comment_id = $1 and attempt = $2`, post.ID, attempt, reply); err != nil {
		t.Fatalf("reply to attempt %d of %s %s: %v", attempt, post.Kind, post.ID, err)
	}
}

func roleAttempts(t *testing.T, database *store.Store, post listenerwire.DispatchPost) []roleAttempt {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select attempt, delivery, session_id, envelope_id, state, error, kept_expiry_envelope_id
		from comment_deliveries where comment_id = $1 order by attempt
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

func keepDelivery(t *testing.T, rig *roleRig, role string, post listenerwire.DispatchPost) envoybustest.StoredMessage {
	t.Helper()
	return keepDeliveryFor(t, rig, role, post, 0)
}

func keepDeliveryFor(t *testing.T, rig *roleRig, role string, post listenerwire.DispatchPost, keepFor time.Duration) envoybustest.StoredMessage {
	t.Helper()
	item := contracts.MessageEnvelope(contracts.Message{Source: "dispatch", Text: "For the role's first holder."},
		contracts.RoleTopicPrefix+role, envoybustest.PublishDedupePrefix+uuid.NewString())
	item.SourceEventID = envoybustest.DispatchPostEventID(post)
	return keepCopyFor(t, rig, role, item, envoybustest.KeepFor(keepFor, item.DedupeKey))
}

func keepCopy(t *testing.T, rig *roleRig, role string, item contracts.Envelope) envoybustest.StoredMessage {
	t.Helper()
	return keepCopyFor(t, rig, role, item, envoybustest.Keep{})
}

func keepCopyFor(t *testing.T, rig *roleRig, role string, item contracts.Envelope, keep envoybustest.Keep) envoybustest.StoredMessage {
	t.Helper()
	subject := envoybustest.KeptRoleSubject(role)
	if keep.For > 0 {
		subject = envoybustest.KeptRoleForSubject(keep.For, role)
	}
	msgID := envoybustest.KeptMsgID(item.DedupeKey, role)
	if keep.WriterCopy != nil {
		msgID = keep.WriterCopy.LogicalID()
	}
	ack, err := rig.client.PublishStoredAckKeptFor(testwait.Context(t), subject, item, msgID, keep)
	if err != nil {
		t.Fatalf("keep the copy %s (source event %s) on %s: %v", item.EventID, item.SourceEventID, subject, err)
	}
	stored, err := rig.client.NextStoredMessage(context.Background(), subject, ack.Sequence)
	if err != nil || stored.Sequence != ack.Sequence {
		t.Fatalf("read the kept copy at %d back: sequence %d, %v", ack.Sequence, stored.Sequence, err)
	}
	return stored
}

func deliveryReceipts(t *testing.T, database *store.Store, post listenerwire.DispatchPost) []model.Event {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select id, issue_key, actor, payload, notify from events where type = $1 and payload ->> 'comment_id' = $2 order by id
	`, receiptType, post.ID)
	if err != nil {
		t.Fatalf("read %s %s's receipts: %v", post.Kind, post.ID, err)
	}
	defer rows.Close()
	var found []model.Event
	for rows.Next() {
		event := model.Event{Type: receiptType}
		var actor, payload []byte
		if err := rows.Scan(&event.ID, &event.IssueKey, &actor, &payload, &event.Notify); err != nil {
			t.Fatalf("scan a receipt of %s %s: %v", post.Kind, post.ID, err)
		}
		if err := json.Unmarshal(actor, &event.Actor); err != nil {
			t.Fatalf("decode the actor of receipt %d: %v", event.ID, err)
		}
		var receipt model.CommentDeliveryEventPayload
		if err := json.Unmarshal(payload, &receipt); err != nil {
			t.Fatalf("decode the payload of receipt %d: %v", event.ID, err)
		}
		event.Payload = receipt
		found = append(found, event)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read %s %s's receipts: %v", post.Kind, post.ID, err)
	}
	return found
}

func expiredReceipt(post listenerwire.DispatchPost, role string, attempt roleAttempt, failure string) any {
	return model.CommentDeliveryEventPayload{
		CommentID: post.ID, Target: "role:" + role, Attempt: attempt.attempt, Delivery: attempt.delivery,
		SessionID: columnValue(attempt.session), State: model.DeliveryStateFailed, Error: failure,
	}
}

func receiptAttempt(receipt model.Event) int {
	payload, _ := receipt.Payload.(model.CommentDeliveryEventPayload)
	return payload.Attempt
}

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

func receiptIDs(receipts []model.Event) []int64 {
	ids := make([]int64, 0, len(receipts))
	for _, receipt := range receipts {
		ids = append(ids, receipt.ID)
	}
	return ids
}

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

func lastNotice(t *testing.T, rig *roleRig, subject string) uint64 {
	t.Helper()
	stored, err := rig.client.LastStoredMessage(context.Background(), subject)
	if err != nil {
		t.Fatalf("read the last notice on %s back: %v", subject, err)
	}
	return stored.Sequence
}

func passExpiries(t *testing.T, outbox *Outbox) {
	t.Helper()
	if _, failed := outbox.passKeptExpiries(context.Background(), unfenced{}); failed {
		t.Fatal("the expiry pass reported a failure, want every notice recorded or passed over")
	}
}
