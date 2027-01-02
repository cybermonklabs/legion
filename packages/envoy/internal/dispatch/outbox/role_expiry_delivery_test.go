package outbox

import (
	"bytes"
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/attempts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

type keptDeliveryKind struct {
	post     string
	unpinned string
}

var keptDeliveryKinds = []keptDeliveryKind{
	{post: listenerwire.DispatchPostComment, unpinned: sqlNull},
	{post: listenerwire.DispatchPostMessage, unpinned: ""},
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
	attempt  int
	delivery string
	session  string
	envelope string
	state    string
	failure  string
}

func expiredAttempt(attempt roleAttempt) roleAttempt {
	return expiredAttemptWith(attempt, model.KeptDeliveryExpiredError(false))
}

func expiredAttemptWith(attempt roleAttempt, failure string) roleAttempt {
	attempt.state, attempt.failure, attempt.envelope = model.DeliveryStateFailed, failure, sqlNull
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

func deliveryTable(post listenerwire.DispatchPost) (table, column string) {
	if post.Kind == listenerwire.DispatchPostMessage {
		return "message_deliveries", "message_id"
	}
	return "comment_deliveries", "comment_id"
}

const receiptType = "comment.delivery"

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
				insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, envelope_id, state, error)
				values ($1, $2, $3, $4, $5, $6, $7, $8)
			`, post.ID, target, attempt.attempt, attempt.delivery, columnValue(attempt.session), columnValue(attempt.envelope),
				attempt.state, columnValue(attempt.failure))
		} else {
			_, err = database.Pool.Exec(ctx, `
				insert into message_deliveries (message_id, attempt, delivery, session_id, envelope_id, state, error, requested_by)
				values ($1, $2, $3, $4, $5, $6, $7, '{"kind":"user","id":"alice"}')
			`, post.ID, attempt.attempt, attempt.delivery, columnValue(attempt.session), columnValue(attempt.envelope),
				attempt.state, columnValue(attempt.failure))
		}
		if err != nil {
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
	table, column := deliveryTable(post)
	rows, err := database.Pool.Query(context.Background(), `
		select attempt, delivery, session_id, envelope_id, state, error from `+table+` where `+column+` = $1 order by attempt
	`, post.ID)
	if err != nil {
		t.Fatalf("read %s %s's attempts: %v", post.Kind, post.ID, err)
	}
	defer rows.Close()
	var found []roleAttempt
	for rows.Next() {
		var attempt roleAttempt
		var session, envelope, failure *string
		if err := rows.Scan(&attempt.attempt, &attempt.delivery, &session, &envelope, &attempt.state, &failure); err != nil {
			t.Fatalf("scan an attempt of %s %s: %v", post.Kind, post.ID, err)
		}
		attempt.session, attempt.envelope, attempt.failure = columnText(session), columnText(envelope), columnText(failure)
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

func deliveryReceiptCount(t *testing.T, database *store.Store) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from events where type in ('comment.delivery', 'message.delivery')`).Scan(&count); err != nil {
		t.Fatalf("count the delivery receipts: %v", err)
	}
	return count
}

func expiredReceipt(post listenerwire.DispatchPost, role string, attempt roleAttempt, failure string) any {
	var session *string
	if attempt.session != "" {
		session = columnValue(attempt.session)
	}
	return model.CommentDeliveryEventPayload{
		CommentID: post.ID, Target: "role:" + role, Attempt: attempt.attempt, Delivery: attempt.delivery,
		SessionID: session, State: model.DeliveryStateFailed, Error: failure,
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

func checkKeptDeliverySettled(t *testing.T, rig *roleRig, subscription <-chan model.Event, post listenerwire.DispatchPost, role string, want, settled []roleAttempt) {
	t.Helper()
	checkKeptDeliverySettledWith(t, rig, subscription, post, role, want, settled, model.KeptDeliveryExpiredError(false))
}

func checkKeptDeliverySettledWith(t *testing.T, rig *roleRig, subscription <-chan model.Event, post listenerwire.DispatchPost, role string, want, settled []roleAttempt, failure string) {
	t.Helper()
	if got := roleAttempts(t, rig.database, post); !slices.Equal(got, want) {
		t.Fatalf("%s %s's attempts are %+v, want %+v", post.Kind, post.ID, got, want)
	}
	receipts := deliveryReceipts(t, rig.database, post)
	checkExpiredReceipts(t, receipts, post, role, settled, failure)
	if published, appended := publishedReceipts(subscription, receiptType), receiptIDs(receipts); !slices.Equal(published, appended) {
		t.Fatalf("the expiry pass published %s receipts %v, want the ones it appended, %v", receiptType, published, appended)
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

func copyExpiryCount(t *testing.T, database *store.Store) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from outbox_role_copy_expiries`).Scan(&count); err != nil {
		t.Fatalf("count the recorded copy expiries: %v", err)
	}
	return count
}

func passExpiries(t *testing.T, outbox *Outbox) {
	t.Helper()
	if _, failed := outbox.passKeptExpiries(context.Background(), unfenced{}); failed {
		t.Fatal("the expiry pass reported a failure, want every notice recorded or passed over")
	}
}

func TestAKeptDeliverysExpirySettlesEveryAttemptItsCopyCarried(t *testing.T) {
	for _, kind := range keptDeliveryKinds {
		for _, tc := range []struct {
			name     string
			attempts int
			keepFor  time.Duration
		}{
			{"one attempt", 1, 0},
			{"a second attempt that repeated the key and rode the same copy", 2, 0},
			{"one attempt kept for a time of its own", 1, 2 * time.Hour},
		} {
			t.Run(kind.post+", "+tc.name, func(t *testing.T) {
				rig := newRoleRig(t)
				role := "kept-delivery-" + kind.post
				rig.silent(t, contracts.RoleTopicPrefix+role)
				seedIssue(t, rig.database, "T-1", nil)
				post := seedRolePost(t, rig.database, kind.post, role)
				kept := keepDeliveryFor(t, rig, role, post, tc.keepFor)
				var carried, settled []roleAttempt
				for attempt := 1; attempt <= tc.attempts; attempt++ {
					queued := roleAttempt{
						attempt: attempt, delivery: "aside", session: kind.unpinned, envelope: envelopeOf(t, kept).EventID,
						state: model.DeliveryStateQueued, failure: sqlNull,
					}
					carried, settled = append(carried, queued), append(settled, expiredAttempt(queued))
				}
				seedRoleAttempts(t, rig.database, post, role, carried...)
				outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
				subscription, unsubscribe := rig.broker.Subscribe()
				defer unsubscribe()
				expire(t, rig.client, role, kept)
				notice := lastNotice(t, rig, envoybustest.KeptExpiredSubject(role))

				passExpiries(t, outbox)

				checkKeptDeliverySettled(t, rig, subscription, post, role, settled, carried)
				if cursor := expiryCursor(t, rig.database); cursor != int64(notice) {
					t.Fatalf("the expiry cursor is %d, want it at the notice's sequence %d", cursor, notice)
				}
				if expiries := copyExpiryCount(t, rig.database); expiries != 0 {
					t.Fatalf("the outbox recorded %d copy expiries, want none for a delivery's copy", expiries)
				}
				if copies := storedCopies(t, rig.client, envoybustest.KeptRoleSubject(role)) + storedCopies(t, rig.client, envoybustest.KeptRoleForSubjects(role)); copies != 1 {
					t.Fatalf("role %s's kept lanes hold %d messages, want the delivery's one copy and nothing kept again", role, copies)
				}
			})
		}
	}
}

func TestAKeptDeliverysExpiryWhoseAskerDoesNotDecodeHoldsNoLaterNoticeBack(t *testing.T) {
	const role = "kept-delivery-undecodable-asker"
	rig := newRoleRig(t)
	rig.silent(t, contracts.RoleTopicPrefix+role)
	seedIssue(t, rig.database, "T-1", nil)
	outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
	var posts []listenerwire.DispatchPost
	var queued []roleAttempt
	for index, kind := range keptDeliveryKinds {
		post := seedRolePost(t, rig.database, kind.post, role)
		kept := keepDelivery(t, rig, role, post)
		carried := roleAttempt{
			attempt: 1, delivery: "aside", session: kind.unpinned, envelope: envelopeOf(t, kept).EventID,
			state: model.DeliveryStateQueued, failure: sqlNull,
		}
		seedRoleAttempts(t, rig.database, post, role, carried)
		if index == 0 {
			seedExec(t, rig.database, "an asker whose owner is a number",
				`update comment_deliveries set requested_by = '{"kind":"user","id":"alice","owner":7}' where comment_id = $1`, post.ID)
		}
		expire(t, rig.client, role, kept)
		posts, queued = append(posts, post), append(queued, carried)
	}
	if len(posts) < 2 {
		t.Fatalf("the test has %d posts, want a later one behind the first", len(posts))
	}

	passExpiries(t, outbox)

	for index, post := range posts {
		if got, want := roleAttempts(t, rig.database, post), []roleAttempt{expiredAttempt(queued[index])}; !slices.Equal(got, want) {
			t.Errorf("the attempts of post %d are %+v once both copies ended, want %+v", index+1, got, want)
		}
	}
}

// TestReleaseOnesExpiryPassSettlesTheKeptRoleCopiesOfMovedPosts: one expiry pass settles, in the
// order their kept copies ended, the queued attempt of a moved issue message to a role, and that of a
// moved issue message whose edit gave it a mention of the role, whose attempt a comment intent names.
// The cursor moves past both, and one comment tells of each.
func TestReleaseOnesExpiryPassSettlesTheKeptRoleCopiesOfMovedPosts(t *testing.T) {
	rig := newRoleRig(t)
	ctx := context.Background()
	role := "kept-delivery-moved"
	seedIssue(t, rig.database, "T-1", nil)
	owned := seedRolePost(t, rig.database, listenerwire.DispatchPostMessage, role)
	edited := listenerwire.DispatchPost{Kind: listenerwire.DispatchPostComment}
	if err := rig.database.Pool.QueryRow(ctx, `
		insert into messages (issue_key, author, body, target)
		values ('T-1', '{"kind":"user","id":"alice"}', 'For the role.', 'session:ses_first_target')
		returning id::text
	`).Scan(&edited.ID); err != nil {
		t.Fatalf("create the message that an edit addresses to the role: %v", err)
	}
	kept := map[string]envoybustest.StoredMessage{}
	queued := func(post listenerwire.DispatchPost, unpinned string) []roleAttempt {
		return []roleAttempt{{attempt: 1, delivery: "aside", session: unpinned, envelope: envelopeOf(t, kept[post.ID]).EventID, state: model.DeliveryStateQueued, failure: sqlNull}}
	}
	expired := func(attempts []roleAttempt) []roleAttempt { return []roleAttempt{expiredAttempt(attempts[0])} }
	for _, post := range []listenerwire.DispatchPost{owned, edited} {
		kept[post.ID] = keepDelivery(t, rig, role, post)
	}
	seedRoleAttempts(t, rig.database, owned, role, queued(owned, "")...)
	if _, err := rig.database.Pool.Exec(ctx, `
		insert into comment_mentions (comment_id, target, delivery, added_at) values ($1, $2, 'aside', now())
	`, edited.ID, "role:"+role); err != nil {
		t.Fatalf("add the edit's mention: %v", err)
	}
	if _, err := rig.database.Pool.Exec(ctx, `
		insert into comment_deliveries (comment_id, target, attempt, delivery, envelope_id, state)
		values ($1, $2, 1, 'aside', $3, 'queued')
	`, edited.ID, "role:"+role, envelopeOf(t, kept[edited.ID]).EventID); err != nil {
		t.Fatalf("seed the attempt of the edit's mention: %v", err)
	}
	if _, err := rig.database.Pool.Exec(ctx, `
		insert into delivery_intents (`+storetest.DeliveryIntentColumns+`, state, settled_at)
		values ('comment', $1, $2, 1, null, 'issue:T-1', 0, $3, 'mention', 'aside', false, $4, now(), 'queued', now())
	`, edited.ID, "role:"+role, role, edited.ID+":aside"); err != nil {
		t.Fatalf("seed the comment intent of the edit's mention: %v", err)
	}
	outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
	subscription, unsubscribe := rig.broker.Subscribe()
	defer unsubscribe()
	for _, post := range []listenerwire.DispatchPost{owned, edited} {
		expire(t, rig.client, role, kept[post.ID])
	}
	notice := lastNotice(t, rig, envoybustest.KeptExpiredSubject(role))

	passExpiries(t, outbox)

	var appended []int64
	for _, post := range []struct {
		listenerwire.DispatchPost
		unpinned string
	}{{owned, ""}, {edited, sqlNull}} {
		before := queued(post.DispatchPost, post.unpinned)
		if got := roleAttempts(t, rig.database, post.DispatchPost); !slices.Equal(got, expired(before)) {
			t.Fatalf("%s %s's attempts are %+v, want %+v", post.Kind, post.ID, got, expired(before))
		}
		receipts := deliveryReceipts(t, rig.database, post.DispatchPost)
		checkExpiredReceipts(t, receipts, post.DispatchPost, role, before, model.KeptDeliveryExpiredError(false))
		appended = append(appended, receiptIDs(receipts)...)
	}
	if published := publishedReceipts(subscription, receiptType); !slices.Equal(published, appended) {
		t.Fatalf("the expiry pass published receipts %v, want the ones it appended, %v", published, appended)
	}
	comments := undeliveredRecords(t, rig.database, "T-1")
	if len(comments) != 2 || !strings.Contains(comments[0].body, owned.ID) || !strings.Contains(comments[1].body, edited.ID) {
		t.Fatalf("the pass left the comments %+v, want one about %s and then one about %s", comments, owned.ID, edited.ID)
	}
	if cursor := expiryCursor(t, rig.database); cursor != int64(notice) {
		t.Fatalf("the expiry cursor is %d, want it past both notices, at %d", cursor, notice)
	}
}

func TestATimedPostsExpirySettlesItsDeliveryFromATakeoversCopy(t *testing.T) {
	for _, row := range []struct {
		name  string
		keyed bool
	}{
		{"the listener holds no message id key", false},
		{"the listener holds the message id key and Dispatch does not", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := newRoleRig(t)
			const role = "kept-delivery-taken-over"
			seedIssue(t, rig.database, "T-1", nil)
			post := seedRolePost(t, rig.database, listenerwire.DispatchPostComment, role)
			kept := keepDeliveryFor(t, rig, role, post, 2*time.Hour)
			carried := roleAttempt{
				attempt: 1, delivery: "aside", session: sqlNull, envelope: envelopeOf(t, kept).EventID,
				state: model.DeliveryStateQueued, failure: sqlNull,
			}
			seedRoleAttempts(t, rig.database, post, role, carried)
			taken, keep, listener := envelopeOf(t, kept), kept.Keep, *rig
			firstKey := taken.DedupeKey
			taken.DedupeKey = envoybustest.TakenFrameDedupeKey(firstKey, taken.Source, kept.Sequence)
			if row.keyed {
				listener.client = keyedClient(t, rig.url)
				keep.WriterCopy = &envoybustest.KeptCopyIdentity{Key: firstKey, Role: role, Frame: kept.Sequence, Attempt: 1}
			}
			again := keepCopyFor(t, &listener, role, taken, keep)
			if stored := bytes.Contains(again.HeaderBlock, []byte(envoybustest.KeptKeepKeyHeader)); stored == row.keyed {
				t.Fatalf("the takeover's copy is stored with the keep key's header: %t, want %t", stored, !row.keyed)
			}
			held, err := laneCopyAt(testwait.Context(t), rig.client, role, again.Sequence, envoybustest.KeptCopyDispatchDelivery, taken.SourceEventID, firstKey)
			if err != nil || held.state != laneCopyOfEvent {
				t.Fatalf("the read of the takeover's copy answered state %d, %v; want the post's copy (%d)", held.state, err, laneCopyOfEvent)
			}
			outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
			subscription, unsubscribe := rig.broker.Subscribe()
			defer unsubscribe()
			if notice := expire(t, rig.client, role, again); notice.DedupeKey != firstKey {
				t.Fatalf("the notice of the takeover's copy names the key %q, want %q, the key the post was first kept under", notice.DedupeKey, firstKey)
			}

			passExpiries(t, outbox)

			checkKeptDeliverySettled(t, rig, subscription, post, role, []roleAttempt{expiredAttempt(carried)}, []roleAttempt{carried})
		})
	}
}

func TestAKeptDeliverysExpiryLeavesAttemptsItsCopyDidNotCarryAsTheyAre(t *testing.T) {
	for _, kind := range keptDeliveryKinds {
		t.Run(kind.post, func(t *testing.T) {
			rig := newRoleRig(t)
			role := "kept-delivery-answered-" + kind.post
			seedIssue(t, rig.database, "T-1", nil)
			post := seedRolePost(t, rig.database, kind.post, role)
			kept := keepDelivery(t, rig, role, post)
			envelope := envelopeOf(t, kept).EventID
			carried := roleAttempt{
				attempt: 1, delivery: "steer", session: kind.unpinned, envelope: envelope,
				state: model.DeliveryStateQueued, failure: sqlNull,
			}
			untouched := []roleAttempt{
				{attempt: 2, delivery: "steer", session: "ses_replied", envelope: envelope, state: model.DeliveryStateSent, failure: sqlNull},
				{attempt: 3, delivery: "steer", session: "ses_kept_holder", envelope: envelope, state: model.DeliveryStateQueued, failure: sqlNull},
				{attempt: 4, delivery: "steer", session: kind.unpinned, envelope: "another-copy", state: model.DeliveryStateQueued, failure: sqlNull},
				{attempt: 5, delivery: "steer", session: kind.unpinned, envelope: envelope, state: model.DeliveryStateFailed, failure: contracts.NoLiveSession},
				{attempt: 6, delivery: "steer", session: "ses_other_copy", envelope: "another-copy", state: model.DeliveryStateSent, failure: sqlNull},
			}
			seedRoleAttempts(t, rig.database, post, role, append([]roleAttempt{carried}, untouched...)...)
			replyToAttempt(t, rig.database, post, 2)
			outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
			subscription, unsubscribe := rig.broker.Subscribe()
			defer unsubscribe()
			expire(t, rig.client, role, kept)
			notice := lastNotice(t, rig, envoybustest.KeptExpiredSubject(role))

			passExpiries(t, outbox)

			checkKeptDeliverySettled(t, rig, subscription, post, role,
				append([]roleAttempt{expiredAttempt(carried)}, untouched...), []roleAttempt{carried})
			if cursor := expiryCursor(t, rig.database); cursor != int64(notice) {
				t.Fatalf("the expiry cursor is %d, want it at the notice's sequence %d", cursor, notice)
			}
		})
	}
}

func TestAKeptDeliverysExpiryEndsTheSendToTheSessionThatHeldItsRole(t *testing.T) {
	for _, kind := range keptDeliveryKinds {
		for _, tc := range []struct {
			name    string
			forward bool
		}{
			{"no later forward was claimed", false},
			{"a later forward may have reached a holder", true},
		} {
			t.Run(kind.post+", "+tc.name, func(t *testing.T) {
				rig := newRoleRig(t)
				role := "kept-delivery-sent-" + kind.post
				seedIssue(t, rig.database, "T-1", nil)
				post := seedRolePost(t, rig.database, kind.post, role)
				moved := keepDelivery(t, rig, role, post)
				sent := roleAttempt{
					attempt: 1, delivery: "aside", session: "ses_held_the_role", envelope: envelopeOf(t, moved).EventID,
					state: model.DeliveryStateSent, failure: sqlNull,
				}
				seedRoleAttempts(t, rig.database, post, role, sent)
				outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
				subscription, unsubscribe := rig.broker.Subscribe()
				defer unsubscribe()
				notice := expiryNoticeOf(t, role, moved)
				notice.ForwardUnconfirmed = tc.forward
				if err := rig.client.PublishKeptCopyExpiry(context.Background(), notice); err != nil {
					t.Fatalf("store the expiry notice: %v", err)
				}

				passExpiries(t, outbox)

				checkKeptDeliverySettledWith(t, rig, subscription, post, role,
					[]roleAttempt{expiredAttemptWith(sent, rolesend.UnreadCause)}, []roleAttempt{sent}, rolesend.UnreadCause)
				comments := undeliveredComments(t, rig.database)
				if len(comments) != 1 || !strings.HasPrefix(comments[0].body, noReadSeen) || !strings.Contains(comments[0].body, lookFirst) {
					t.Errorf("the undelivered comments are %+v, want one that opens with %q and says %q", comments, noReadSeen, lookFirst)
				}
			})
		}
	}
}

func TestAKeptDeliverysExpiryNoticeReadAgainSettlesNothingMore(t *testing.T) {
	for _, kind := range keptDeliveryKinds {
		t.Run(kind.post, func(t *testing.T) {
			ctx := context.Background()
			rig := newRoleRig(t)
			role := "kept-delivery-repeat-" + kind.post
			seedIssue(t, rig.database, "T-1", nil)
			post := seedRolePost(t, rig.database, kind.post, role)
			kept := keepDelivery(t, rig, role, post)
			carried := roleAttempt{
				attempt: 1, delivery: "aside", session: kind.unpinned, envelope: envelopeOf(t, kept).EventID,
				state: model.DeliveryStateQueued, failure: sqlNull,
			}
			seedRoleAttempts(t, rig.database, post, role, carried)
			outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
			subscription, unsubscribe := rig.broker.Subscribe()
			defer unsubscribe()
			notice := expire(t, rig.client, role, kept)
			data, err := json.Marshal(notice)
			if err != nil {
				t.Fatal(err)
			}
			second, err := rig.client.JS().Publish(envoybustest.KeptExpiredSubject(role), data, natsgo.MsgId("another listener's store"))
			if err != nil {
				t.Fatalf("store the same notice under a second message id: %v", err)
			}
			if notices := storedCopies(t, rig.client, envoybustest.KeptExpiredSubject(role)); notices != 2 {
				t.Fatalf("the stream holds %d notices of the copy, want the two the test stored", notices)
			}

			passExpiries(t, outbox)
			expire(t, rig.client, role, kept)
			if notices := storedCopies(t, rig.client, envoybustest.KeptExpiredSubject(role)); notices != 2 {
				t.Fatalf("the stream holds %d notices of the copy after the walk that took the claim over stored it, want still two", notices)
			}
			passExpiries(t, outbox)
			if _, err := rig.database.Pool.Exec(ctx, `
				update outbox_kept_expiry_cursor set stream_id = 'a-stream-before-this-one', sequence = sequence + 1000
			`); err != nil {
				t.Fatalf("name another stream in the cursor, past every notice this one holds: %v", err)
			}
			passExpiries(t, outbox)

			checkKeptDeliverySettled(t, rig, subscription, post, role, []roleAttempt{expiredAttempt(carried)}, []roleAttempt{carried})
			if comments := undeliveredRecords(t, rig.database, "T-1"); len(comments) != 1 {
				t.Fatalf("the passes left the comments %+v, want the one of the pass that settled the attempt", comments)
			}
			streamID, err := rig.client.StreamID(ctx)
			if err != nil {
				t.Fatalf("read the stream's identity: %v", err)
			}
			var cursor int64
			var cursorStream string
			if err := rig.database.Pool.QueryRow(ctx, `select sequence, stream_id from outbox_kept_expiry_cursor`).Scan(&cursor, &cursorStream); err != nil {
				t.Fatalf("read the cursor: %v", err)
			}
			if cursor != int64(second.Sequence) || cursorStream != streamID {
				t.Fatalf("the cursor is %d in stream %q, want %d in stream %q: both notices read again from this stream's start",
					cursor, cursorStream, second.Sequence, streamID)
			}
			if expiries := copyExpiryCount(t, rig.database); expiries != 0 {
				t.Fatalf("the outbox recorded %d copy expiries, want none for a delivery's copy", expiries)
			}
		})
	}
}

func TestAKeptDeliverysExpiryOfAPostTheStoreDoesNotHoldIsPassedOver(t *testing.T) {
	for _, kind := range keptDeliveryKinds {
		t.Run(kind.post, func(t *testing.T) {
			rig := newRoleRig(t)
			role := "kept-delivery-unheld-" + kind.post
			seedIssue(t, rig.database, "T-1", nil)
			held := seedRolePost(t, rig.database, kind.post, role)
			missing := listenerwire.DispatchPost{Kind: kind.post, ID: uuid.NewString()}
			kept := keepDelivery(t, rig, role, missing)
			other := roleAttempt{
				attempt: 1, delivery: "aside", session: kind.unpinned, envelope: envelopeOf(t, kept).EventID,
				state: model.DeliveryStateQueued, failure: sqlNull,
			}
			seedRoleAttempts(t, rig.database, held, role, other)
			outbox := holding(t, rig.deps())
			subscription, unsubscribe := rig.broker.Subscribe()
			defer unsubscribe()
			expire(t, rig.client, role, kept)
			notice := lastNotice(t, rig, envoybustest.KeptExpiredSubject(role))

			passExpiries(t, outbox)

			checkKeptDeliverySettled(t, rig, subscription, held, role, []roleAttempt{other}, nil)
			if receipts := deliveryReceiptCount(t, rig.database); receipts != 0 {
				t.Fatalf("the event log holds %d delivery receipts, want none", receipts)
			}
			if cursor := expiryCursor(t, rig.database); cursor != int64(notice) {
				t.Fatalf("the expiry cursor is %d, want it at the notice's sequence %d", cursor, notice)
			}
			if expiries := copyExpiryCount(t, rig.database); expiries != 0 {
				t.Fatalf("the outbox recorded %d copy expiries, want none", expiries)
			}
			if ends := keptDeliveryExpiryRows(t, rig.database); len(ends) != 0 {
				t.Fatalf("the outbox recorded the ends %+v of copies, want none for a post the store does not hold", ends)
			}
		})
	}
}

func TestAKeptDeliverysNoticeThatNamesNoCopyOfItIsPassedOver(t *testing.T) {
	for _, tc := range []struct {
		name  string
		role  string
		forge func(t *testing.T, rig *roleRig, role string, kept envoybustest.StoredMessage) uint64
	}{
		{"its role is no role name", "Not-A-Role", func(t *testing.T, rig *roleRig, role string, kept envoybustest.StoredMessage) uint64 {
			expire(t, rig.client, role, kept)
			return lastNotice(t, rig, envoybustest.KeptExpiredSubject(role))
		}},
		{"stored on another role's expiry subject", "kept-delivery-misfiled", func(t *testing.T, rig *roleRig, role string, kept envoybustest.StoredMessage) uint64 {
			data, err := json.Marshal(expiryNoticeOf(t, role, kept))
			if err != nil {
				t.Fatal(err)
			}
			ack, err := rig.client.JS().Publish(envoybustest.KeptExpiredSubject("kept-delivery-elsewhere"), data)
			if err != nil {
				t.Fatalf("store the notice on another role's expiry subject: %v", err)
			}
			return ack.Sequence
		}},
		{"its lane holds another post's copy at the sequence it names", "kept-delivery-other-copy", func(t *testing.T, rig *roleRig, role string, kept envoybustest.StoredMessage) uint64 {
			other := keepDelivery(t, rig, role, seedRolePost(t, rig.database, listenerwire.DispatchPostComment, role))
			notice := expiryNoticeOf(t, role, kept)
			notice.Sequence = other.Sequence
			if err := rig.client.PublishKeptCopyExpiry(context.Background(), notice); err != nil {
				t.Fatalf("store the notice naming the other post's copy: %v", err)
			}
			return lastNotice(t, rig, envoybustest.KeptExpiredSubject(role))
		}},
		{"its key is the outbox's while its source event id names a post", "kept-delivery-crossed", func(t *testing.T, rig *roleRig, role string, kept envoybustest.StoredMessage) uint64 {
			item := envelopeOf(t, kept)
			item.DedupeKey = "dispatch-" + uuid.NewString()
			expire(t, rig.client, role, keepCopy(t, rig, role, item))
			return lastNotice(t, rig, envoybustest.KeptExpiredSubject(role))
		}},
		{"another role's keep-time lane holds the post's copy at the sequence it names", "kept-delivery-other-lane", func(t *testing.T, rig *roleRig, role string, kept envoybustest.StoredMessage) uint64 {
			copied := envelopeOf(t, kept)
			expire(t, rig.client, role, keepCopyFor(t, rig, "kept-delivery-elsewhere", copied, envoybustest.KeepFor(2*time.Hour, copied.DedupeKey)))
			return lastNotice(t, rig, envoybustest.KeptExpiredSubject(role))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newRoleRig(t)
			seedIssue(t, rig.database, "T-1", nil)
			post := seedRolePost(t, rig.database, listenerwire.DispatchPostComment, tc.role)
			kept := keepDelivery(t, rig, tc.role, post)
			carried := roleAttempt{
				attempt: 1, delivery: "aside", session: sqlNull, envelope: envelopeOf(t, kept).EventID,
				state: model.DeliveryStateQueued, failure: sqlNull,
			}
			seedRoleAttempts(t, rig.database, post, tc.role, carried)
			outbox := holding(t, rig.deps())
			subscription, unsubscribe := rig.broker.Subscribe()
			defer unsubscribe()
			notice := tc.forge(t, rig, tc.role, kept)

			passExpiries(t, outbox)

			checkKeptDeliverySettled(t, rig, subscription, post, tc.role, []roleAttempt{carried}, nil)
			if cursor := expiryCursor(t, rig.database); cursor != int64(notice) {
				t.Fatalf("the expiry cursor is %d, want it at the notice's sequence %d", cursor, notice)
			}
			if expiries := copyExpiryCount(t, rig.database); expiries != 0 {
				t.Fatalf("the outbox recorded %d copy expiries, want none", expiries)
			}
			if ends := keptDeliveryExpiryRows(t, rig.database); len(ends) != 0 {
				t.Fatalf("the outbox recorded the ends %+v of copies, want none for a notice it passed over", ends)
			}
		})
	}
}

type keptDeliveryExpiryRow struct {
	envelope string
	role     string
	kind     string
	post     string
	forward  bool
}

func keptDeliveryExpiryRows(t *testing.T, database *store.Store) []keptDeliveryExpiryRow {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select envelope_id, role, post_kind, post_id::text, forward_unconfirmed from kept_delivery_expiries
		order by envelope_id, role, post_kind, post_id
	`)
	if err != nil {
		t.Fatalf("read the recorded ends of kept deliveries: %v", err)
	}
	defer rows.Close()
	var found []keptDeliveryExpiryRow
	for rows.Next() {
		var row keptDeliveryExpiryRow
		if err := rows.Scan(&row.envelope, &row.role, &row.kind, &row.post, &row.forward); err != nil {
			t.Fatalf("scan a recorded end of a kept delivery: %v", err)
		}
		found = append(found, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the recorded ends of kept deliveries: %v", err)
	}
	return found
}

// An older process records the end of a kept copy under either kind of post, and it can come before the relay has given the
// attempt the copy's envelope.
//
// If this test fails because it is brittle, delete it.
func TestAnEndLeftUnderEitherKindSettlesTheAttemptThatWasQueuedAfterIt(t *testing.T) {
	for _, recorded := range []string{listenerwire.DispatchPostMessage, listenerwire.DispatchPostComment} {
		t.Run(recorded, func(t *testing.T) {
			rig := newRoleRig(t)
			role := "kept-delivery-left-" + recorded
			seedIssue(t, rig.database, "T-1", nil)
			post := seedRolePost(t, rig.database, listenerwire.DispatchPostMessage, role)
			pending := roleAttempt{attempt: 1, delivery: "aside", session: "", envelope: sqlNull, state: model.DeliveryStatePending, failure: sqlNull}
			queued := pending
			queued.state, queued.envelope = model.DeliveryStateQueued, "left-"+recorded
			seedRoleAttempts(t, rig.database, post, role, pending)
			seedExec(t, rig.database, "the older process's record of the copy's end", `
				insert into kept_delivery_expiries (envelope_id, role, post_kind, post_id) values ($1, $2, $3, $4)
			`, queued.envelope, role, recorded, post.ID)
			seedExec(t, rig.database, "the kept copy on its attempt", `
				update comment_deliveries set state = 'queued', envelope_id = $2 where comment_id = $1
			`, post.ID, queued.envelope)
			outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
			subscription, unsubscribe := rig.broker.Subscribe()
			defer unsubscribe()

			passExpiries(t, outbox)

			checkKeptDeliverySettled(t, rig, subscription, post, role, []roleAttempt{expiredAttempt(queued)}, []roleAttempt{queued})
			if comments := undeliveredRecords(t, rig.database, "T-1"); len(comments) != 1 {
				t.Fatalf("the pass left the comments %+v, want one", comments)
			}
		})
	}
}

// A message that an older build sent to a role is a comment now, so the end of its kept copy can stand
// under both kinds of post, and the listener's notice of it comes as well. One comment tells of it.
func TestACarriedRoleMessageThatEndsUndeliveredGetsOneComment(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const role = "kept-delivery-carried"
	rig.silent(t, contracts.RoleTopicPrefix+role)
	seedIssue(t, rig.database, "T-1", nil)
	post := seedRolePost(t, rig.database, listenerwire.DispatchPostMessage, role)
	kept := keepDelivery(t, rig, role, post)
	queued := roleAttempt{
		attempt: 1, delivery: "aside", session: "", envelope: envelopeOf(t, kept).EventID,
		state: model.DeliveryStateQueued, failure: sqlNull,
	}
	seedRoleAttempts(t, rig.database, post, role, queued)
	for _, kind := range []string{listenerwire.DispatchPostMessage, listenerwire.DispatchPostComment} {
		if _, err := rig.database.Pool.Exec(ctx, `
			insert into kept_delivery_expiries (envelope_id, role, post_kind, post_id, forward_unconfirmed) values ($1, $2, $3, $4, false)
		`, queued.envelope, role, kind, post.ID); err != nil {
			t.Fatalf("record the end of the copy of a %s: %v", kind, err)
		}
	}
	outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
	expire(t, rig.client, role, kept)

	passExpiries(t, outbox)
	passExpiries(t, outbox)

	if got, want := roleAttempts(t, rig.database, post), []roleAttempt{expiredAttempt(queued)}; !slices.Equal(got, want) {
		t.Fatalf("the message's attempts are %+v, want %+v", got, want)
	}
	if comments := undeliveredRecords(t, rig.database, "T-1"); len(comments) != 1 ||
		!strings.Contains(comments[0].body, post.ID) || !strings.Contains(comments[0].body, "`"+role+"`") {
		t.Fatalf("the ends left the comments %+v, want one about the message %s to role %s", comments, post.ID, role)
	}
}

func keptDeliveryEnds(t *testing.T, database *store.Store) map[string]keptDeliveryExpiryRow {
	t.Helper()
	ends := map[string]keptDeliveryExpiryRow{}
	for _, end := range keptDeliveryExpiryRows(t, database) {
		ends[end.envelope] = end
	}
	return ends
}

func TestAKeptDeliverysNoticeSaysWhetherItsForwardMayHaveReachedAHolder(t *testing.T) {
	for _, kind := range keptDeliveryKinds {
		for _, tc := range []struct {
			name    string
			forward bool
			failure string
		}{
			{"the forward may have reached the holder", true, contracts.KeptForwardUnconfirmedCause},
			{"no forward was claimed", false, "The Envoy listener kept this message for the role, and no session took it before the listener dropped it."},
		} {
			t.Run(kind.post+", "+tc.name, func(t *testing.T) {
				rig := newRoleRig(t)
				role := "kept-delivery-forward-" + kind.post
				seedIssue(t, rig.database, "T-1", nil)
				post := seedRolePost(t, rig.database, kind.post, role)
				kept := keepDelivery(t, rig, role, post)
				carried := roleAttempt{
					attempt: 1, delivery: "aside", session: kind.unpinned, envelope: envelopeOf(t, kept).EventID,
					state: model.DeliveryStateQueued, failure: sqlNull,
				}
				seedRoleAttempts(t, rig.database, post, role, carried)
				outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
				subscription, unsubscribe := rig.broker.Subscribe()
				defer unsubscribe()
				notice := expiryNoticeOf(t, role, kept)
				notice.ForwardUnconfirmed = tc.forward
				if err := rig.client.PublishKeptCopyExpiry(context.Background(), notice); err != nil {
					t.Fatalf("store the expiry notice: %v", err)
				}

				passExpiries(t, outbox)

				checkKeptDeliverySettledWith(t, rig, subscription, post, role,
					[]roleAttempt{expiredAttemptWith(carried, tc.failure)}, []roleAttempt{carried}, tc.failure)
				want := []keptDeliveryExpiryRow{{envelope: carried.envelope, role: role, kind: listenerwire.DispatchPostComment, post: post.ID, forward: tc.forward}}
				if got := keptDeliveryExpiryRows(t, rig.database); !slices.Equal(got, want) {
					t.Fatalf("the recorded ends of kept deliveries are %+v, want %+v", got, want)
				}
			})
		}
	}
}

func TestAKeptDeliverysNoticeReadBeforeItsAttemptIsQueuedIsRecordedAndHoldsNothingBack(t *testing.T) {
	for _, kind := range keptDeliveryKinds {
		t.Run(kind.post, func(t *testing.T) {
			rig := newRoleRig(t)
			role := "kept-delivery-early-" + kind.post
			seedIssue(t, rig.database, "T-1", nil)
			early := seedRolePost(t, rig.database, kind.post, role)
			earlyCopy := keepDelivery(t, rig, role, early)
			pending := roleAttempt{
				attempt: 1, delivery: "aside", session: kind.unpinned, envelope: sqlNull,
				state: model.DeliveryStatePending, failure: sqlNull,
			}
			seedRoleAttempts(t, rig.database, early, role, pending)
			later := seedRolePost(t, rig.database, kind.post, role)
			laterCopy := keepDelivery(t, rig, role, later)
			queued := roleAttempt{
				attempt: 1, delivery: "aside", session: kind.unpinned, envelope: envelopeOf(t, laterCopy).EventID,
				state: model.DeliveryStateQueued, failure: sqlNull,
			}
			seedRoleAttempts(t, rig.database, later, role, queued)
			outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
			subscription, unsubscribe := rig.broker.Subscribe()
			defer unsubscribe()
			notice := expiryNoticeOf(t, role, earlyCopy)
			notice.ForwardUnconfirmed = true
			if err := rig.client.PublishKeptCopyExpiry(context.Background(), notice); err != nil {
				t.Fatalf("store the early notice: %v", err)
			}
			expire(t, rig.client, role, laterCopy)
			last := lastNotice(t, rig, envoybustest.KeptExpiredSubject(role))

			passExpiries(t, outbox)

			if got := roleAttempts(t, rig.database, early); !slices.Equal(got, []roleAttempt{pending}) {
				t.Fatalf("the attempt still pending is %+v, want it as it was", got)
			}
			if receipts := deliveryReceipts(t, rig.database, early); len(receipts) != 0 {
				t.Fatalf("the attempt still pending has %d receipts %+v, want none", len(receipts), receipts)
			}
			checkKeptDeliverySettled(t, rig, subscription, later, role, []roleAttempt{expiredAttempt(queued)}, []roleAttempt{queued})
			if cursor := expiryCursor(t, rig.database); cursor != int64(last) {
				t.Fatalf("the expiry cursor is %d, want it at the last notice's sequence %d: the pending attempt held nothing back", cursor, last)
			}
			earlyEnvelope := envelopeOf(t, earlyCopy).EventID
			ends := keptDeliveryEnds(t, rig.database)
			if len(ends) != 2 ||
				ends[earlyEnvelope] != (keptDeliveryExpiryRow{envelope: earlyEnvelope, role: role, kind: listenerwire.DispatchPostComment, post: early.ID, forward: true}) ||
				ends[queued.envelope] != (keptDeliveryExpiryRow{envelope: queued.envelope, role: role, kind: listenerwire.DispatchPostComment, post: later.ID, forward: false}) {
				t.Fatalf("the recorded ends of kept deliveries are %+v, want the early copy's with its forward unconfirmed and the later copy's", ends)
			}

			ctx := context.Background()
			tx, err := rig.database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the API's settle: %v", err)
			}
			defer tx.Rollback(ctx)
			ended := attempts.KeptCopy{EnvelopeID: earlyEnvelope, Role: role, PostID: early.ID}
			if forward, found, err := attempts.KeptCopyEnd(ctx, tx, ended); err != nil || !found || !forward {
				t.Fatalf("the settle reads the early copy's end as forward %t, found %t, %v; want found, with its forward unconfirmed", forward, found, err)
			}
			ended.Role = "kept-delivery-another-role"
			if forward, found, err := attempts.KeptCopyEnd(ctx, tx, ended); err != nil || found {
				t.Fatalf("the settle of another role's attempt reads the early copy's end as forward %t, found %t, %v; want none", forward, found, err)
			}
		})
	}
}

func TestAKeptDeliverysNoticeOfAnotherRoleSettlesNothingAndBlocksNothing(t *testing.T) {
	for _, kind := range keptDeliveryKinds {
		for _, tc := range []struct {
			name            string
			carriesEnvelope bool
		}{
			{"the notice names another copy's envelope", false},
			{"the forged copy carries the other role's envelope", true},
		} {
			t.Run(kind.post+", "+tc.name, func(t *testing.T) {
				rig := newRoleRig(t)
				home, forger := "kept-delivery-project-a-"+kind.post, "kept-delivery-project-b-"+kind.post
				seedIssue(t, rig.database, "T-1", nil)
				post := seedRolePost(t, rig.database, kind.post, home)
				homeCopy := keepDelivery(t, rig, home, post)
				carried := roleAttempt{
					attempt: 1, delivery: "aside", session: kind.unpinned, envelope: envelopeOf(t, homeCopy).EventID,
					state: model.DeliveryStateQueued, failure: sqlNull,
				}
				seedRoleAttempts(t, rig.database, post, home, carried)
				forgerCopy := keepDelivery(t, rig, forger, post)
				standing := []roleAttempt{carried}
				if kind.post == listenerwire.DispatchPostComment {
					mentioned := roleAttempt{
						attempt: 2, delivery: "aside", session: kind.unpinned, envelope: envelopeOf(t, forgerCopy).EventID,
						state: model.DeliveryStateQueued, failure: sqlNull,
					}
					seedRoleAttempts(t, rig.database, post, forger, mentioned)
					standing = append(standing, mentioned)
				}
				var forged envoybustest.KeptCopyExpiry
				var forgedEnds []keptDeliveryExpiryRow
				if tc.carriesEnvelope {
					forged = expiryNoticeOf(t, forger, keepCopy(t, rig, forger, envelopeOf(t, homeCopy)))
					if kind.post == listenerwire.DispatchPostComment {
						forgedEnds = []keptDeliveryExpiryRow{{envelope: carried.envelope, role: forger, kind: kind.post, post: post.ID}}
					}
				} else {
					forged = expiryNoticeOf(t, forger, forgerCopy)
					forged.EventID = carried.envelope
				}
				outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
				subscription, unsubscribe := rig.broker.Subscribe()
				defer unsubscribe()
				if err := rig.client.PublishKeptCopyExpiry(context.Background(), forged); err != nil {
					t.Fatalf("store the forged notice: %v", err)
				}
				forgery := lastNotice(t, rig, envoybustest.KeptExpiredSubject(forger))

				passExpiries(t, outbox)

				if got := roleAttempts(t, rig.database, post); !slices.Equal(got, standing) {
					t.Fatalf("the attempts after the forged notice are %+v, want them as they were %+v", got, standing)
				}
				if receipts := deliveryReceiptCount(t, rig.database); receipts != 0 {
					t.Fatalf("the forged notice appended %d delivery receipts, want none", receipts)
				}
				if ends := keptDeliveryExpiryRows(t, rig.database); !slices.Equal(ends, forgedEnds) {
					t.Fatalf("the forged notice left the recorded ends %+v of copies, want %+v", ends, forgedEnds)
				}
				if cursor := expiryCursor(t, rig.database); cursor != int64(forgery) {
					t.Fatalf("the expiry cursor is %d, want it at the forged notice's sequence %d", cursor, forgery)
				}

				expire(t, rig.client, home, homeCopy)
				passExpiries(t, outbox)

				want := append([]roleAttempt{expiredAttempt(carried)}, standing[1:]...)
				checkKeptDeliverySettled(t, rig, subscription, post, home, want, []roleAttempt{carried})
				wantEnds := append([]keptDeliveryExpiryRow{{envelope: carried.envelope, role: home, kind: listenerwire.DispatchPostComment, post: post.ID}}, forgedEnds...)
				if ends := keptDeliveryExpiryRows(t, rig.database); !slices.Equal(ends, wantEnds) {
					t.Fatalf("the recorded ends of kept deliveries are %+v, want the real notice's and no other role's settled, %+v", ends, wantEnds)
				}
			})
		}
	}
}
