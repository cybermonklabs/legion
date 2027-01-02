package outbox

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/testnatsstream"
)

func deliveryReceiptCount(t *testing.T, database *store.Store) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from events where type in ('comment.delivery', 'message.delivery')`).Scan(&count); err != nil {
		t.Fatalf("count the delivery receipts: %v", err)
	}
	return count
}

func checkKeptDeliverySettled(t *testing.T, rig *roleRig, subscription <-chan model.Event, post listenerwire.DispatchPost, role string, want, settled []roleAttempt) {
	t.Helper()
	checkKeptDeliverySettledWith(t, rig, subscription, post, role, want, settled, hourEndedFailure(role))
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

func copyExpiryCount(t *testing.T, database *store.Store) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from outbox_role_copy_expiries`).Scan(&count); err != nil {
		t.Fatalf("count the recorded copy expiries: %v", err)
	}
	return count
}

// A copy's expiry fails each attempt it carried with an error that names how long the listener
// kept the copy: the keep time its notice names, or the listener's default hour for a notice that
// names none. The outbox records that keep time with the copy's end, which the API reads when the
// attempt's send reports after the notice (keptDeliveryEnded in internal/dispatch/api), so the
// attempt's error is the same in either order. A notice whose keep time no read takes leaves the
// keep time unknown, and the error names none; the outbox records it as unknown
// (store.KeptDeliveryUnknown), which the API cannot read either, also a keep time that holds a NUL,
// which PostgreSQL does not store. With the keep time taken away, every error names one hour, and
// the rows of the other keep times fail.
func TestAKeptDeliverysExpirySettlesEveryAttemptItsCopyCarried(t *testing.T) {
	for _, kind := range keptDeliveryKinds {
		for _, tc := range []struct {
			name     string
			attempts int
			keepFor  time.Duration
			noticed  string
			keptFor  string
			recorded string
		}{
			{"one attempt whose notice names no keep time", 1, 0, "", "one hour", "1h0m0s"},
			{"a second attempt that repeated the key and rode the same copy", 2, 0, "", "one hour", "1h0m0s"},
			{"one attempt kept for the hour its notice names", 1, time.Hour, "", "one hour", "1h0m0s"},
			{"one attempt kept for a time of its own", 1, 2 * time.Hour, "", "two hours", "2h0m0s"},
			{"one attempt kept for the longest time a copy is kept", 1, 3 * time.Hour, "", "three hours", "3h0m0s"},
			{"one attempt kept for one minute", 1, time.Minute, "", "one minute", "1m0s"},
			{"one attempt kept for thirteen minutes", 1, 13 * time.Minute, "", "thirteen minutes", "13m0s"},
			{"one attempt kept for a time that is no whole number of hours", 1, 90 * time.Minute, "", "90 minutes", "1h30m0s"},
			{"one attempt whose notice names a keep time no read takes", 1, 2 * time.Hour, "4h0m0s", "", store.KeptDeliveryUnknown},
			{"one attempt whose notice names a keep time that holds a NUL", 1, 2 * time.Hour, "2h0m0s\x00", "", store.KeptDeliveryUnknown},
		} {
			t.Run(kind.post+", "+tc.name, func(t *testing.T) {
				rig := newRoleRig(t)
				role := "kept-delivery-" + kind.post
				rig.silent(t, contracts.RoleTopicPrefix+role)
				seedIssue(t, rig.database, "T-1", nil)
				post := seedRolePost(t, rig.database, kind.post, role)
				kept := keepDeliveryFor(t, rig, role, post, tc.keepFor)
				failure := keptFailure(role, tc.keptFor)
				var carried, settled []roleAttempt
				for attempt := 1; attempt <= tc.attempts; attempt++ {
					queued := roleAttempt{
						attempt: attempt, delivery: "aside", session: sqlNull, envelope: envelopeOf(t, kept).EventID,
						state: model.DeliveryStateQueued, failure: sqlNull, expiryEnvelope: sqlNull,
					}
					carried, settled = append(carried, queued), append(settled, expiredAttemptWith(queued, failure))
				}
				seedRoleAttempts(t, rig.database, post, role, carried...)
				outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
				subscription, unsubscribe := rig.broker.Subscribe()
				defer unsubscribe()
				notice := expiryNoticeOf(t, role, kept)
				if tc.noticed != "" {
					notice.KeepFor = tc.noticed
				}
				if err := rig.client.PublishKeptCopyExpiry(context.Background(), notice); err != nil {
					t.Fatalf("store the expiry notice: %v", err)
				}
				noticed := lastNotice(t, rig, envoybustest.KeptExpiredSubject(role))

				passExpiries(t, outbox)

				checkKeptDeliverySettledWith(t, rig, subscription, post, role, settled, carried, failure)
				if cursor := expiryCursor(t, rig.database); cursor != int64(noticed) {
					t.Fatalf("the expiry cursor is %d, want it at the notice's sequence %d", cursor, noticed)
				}
				if expiries := copyExpiryCount(t, rig.database); expiries != 0 {
					t.Fatalf("the outbox recorded %d copy expiries, want none for a delivery's copy", expiries)
				}
				if copies := storedCopies(t, rig.client, envoybustest.KeptRoleSubject(role)) + storedCopies(t, rig.client, envoybustest.KeptRoleForSubjects(role)); copies != 1 {
					t.Fatalf("role %s's kept lanes hold %d messages, want the delivery's one copy and nothing kept again", role, copies)
				}
				if want := map[string]string{envelopeOf(t, kept).EventID: tc.recorded}; !maps.Equal(keptDeliveryKeepTimes(t, rig.database), want) {
					t.Fatalf("the keep times recorded with the ends of kept deliveries are %v, want %v", keptDeliveryKeepTimes(t, rig.database), want)
				}
			})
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
	queued := func(post listenerwire.DispatchPost) []roleAttempt {
		return []roleAttempt{{attempt: 1, delivery: "aside", session: sqlNull, envelope: envelopeOf(t, kept[post.ID]).EventID, state: model.DeliveryStateQueued, failure: sqlNull, expiryEnvelope: sqlNull}}
	}
	expired := func(attempts []roleAttempt) []roleAttempt { return []roleAttempt{expiredAttempt(attempts[0], role)} }
	for _, post := range []listenerwire.DispatchPost{owned, edited} {
		kept[post.ID] = keepDelivery(t, rig, role, post)
	}
	seedRoleAttempts(t, rig.database, owned, role, queued(owned)...)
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
		insert into delivery_intents (`+model.DeliveryIntentInsertColumns+`, state, settled_at)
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
	for _, post := range []listenerwire.DispatchPost{owned, edited} {
		before := queued(post)
		if got := roleAttempts(t, rig.database, post); !slices.Equal(got, expired(before)) {
			t.Fatalf("%s %s's attempts are %+v, want %+v", post.Kind, post.ID, got, expired(before))
		}
		receipts := deliveryReceipts(t, rig.database, post)
		checkExpiredReceipts(t, receipts, post, role, before, hourEndedFailure(role))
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

			failure := keptEndedFailure(role, "two hours")
			checkKeptDeliverySettledWith(t, rig, subscription, post, role,
				[]roleAttempt{expiredAttemptWith(carried, failure)}, []roleAttempt{carried}, failure)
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
				attempt: 1, delivery: "steer", session: sqlNull, envelope: envelope,
				state: model.DeliveryStateQueued, failure: sqlNull, expiryEnvelope: sqlNull,
			}
			untouched := []roleAttempt{
				{attempt: 2, delivery: "steer", session: "ses_replied", envelope: envelope, state: model.DeliveryStateSent, failure: sqlNull, expiryEnvelope: sqlNull},
				{attempt: 3, delivery: "steer", session: "ses_kept_holder", envelope: envelope, state: model.DeliveryStateQueued, failure: sqlNull, expiryEnvelope: sqlNull},
				{attempt: 4, delivery: "steer", session: sqlNull, envelope: "another-copy", state: model.DeliveryStateQueued, failure: sqlNull, expiryEnvelope: sqlNull},
				{attempt: 5, delivery: "steer", session: sqlNull, envelope: envelope, state: model.DeliveryStateFailed, failure: contracts.NoLiveSession, expiryEnvelope: sqlNull},
				{attempt: 6, delivery: "steer", session: "ses_other_copy", envelope: "another-copy", state: model.DeliveryStateSent, failure: sqlNull, expiryEnvelope: sqlNull},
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
				append([]roleAttempt{expiredAttempt(carried, role)}, untouched...), []roleAttempt{carried})
			if cursor := expiryCursor(t, rig.database); cursor != int64(notice) {
				t.Fatalf("the expiry cursor is %d, want it at the notice's sequence %d", cursor, notice)
			}
		})
	}
}

// The end of a copy that Envoy took back from the session that held its role when that one gave the
// role up fails the attempt sent to that session: no read of it was recorded
// (rolesend.UnreadCause). A confirmed forward of that copy reached a session, whichever of the two
// notices the outbox reads first: read first, the end leaves the attempt sent and posts no comment,
// and read after, it settles the attempt sent to the forward's session. With the outbox's read of
// the forward taken away, the row of the forward read first fails.
func TestAKeptDeliverysExpiryEndsTheSendToTheSessionThatHeldItsRole(t *testing.T) {
	const holder = "ses_took_the_role"
	for _, kind := range keptDeliveryKinds {
		for _, tc := range []struct {
			name                           string
			forward                        bool
			forwardedFirst, forwardedAfter bool
			underOtherKind                 bool
		}{
			{"no later forward was claimed", false, false, false, false},
			{"a later forward may have reached a holder", true, false, false, false},
			{"a confirmed forward of the copy was read first", false, true, false, false},
			{"a confirmed forward of the copy recorded under the other kind of post was read first", false, true, false, true},
			{"a confirmed forward of the copy is read after its end", false, false, true, false},
		} {
			t.Run(kind.post+", "+tc.name, func(t *testing.T) {
				rig := newRoleRig(t)
				role := "kept-delivery-sent-" + kind.post
				seedIssue(t, rig.database, "T-1", nil)
				post := seedRolePost(t, rig.database, kind.post, role)
				moved := keepDelivery(t, rig, role, post)
				sent := roleAttempt{
					attempt: 1, delivery: "aside", session: "ses_held_the_role", envelope: envelopeOf(t, moved).EventID,
					state: model.DeliveryStateSent, failure: sqlNull, expiryEnvelope: sqlNull,
				}
				seedRoleAttempts(t, rig.database, post, role, sent)
				if tc.forwardedFirst {
					copied := store.KeptDeliveryCopy{EnvelopeID: sent.envelope, Role: role, PostKind: post.Kind, PostID: post.ID}
					if tc.underOtherKind {
						copied.PostKind = listenerwire.DispatchPostMessage
						if post.Kind == listenerwire.DispatchPostMessage {
							copied.PostKind = listenerwire.DispatchPostComment
						}
					}
					if err := pgx.BeginFunc(context.Background(), rig.database.Pool, func(tx pgx.Tx) error {
						return store.RecordKeptDeliveryForward(context.Background(), tx, copied, holder)
					}); err != nil {
						t.Fatalf("record the forward of the copy: %v", err)
					}
				}
				outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
				subscription, unsubscribe := rig.broker.Subscribe()
				defer unsubscribe()
				notice := expiryNoticeOf(t, role, moved)
				notice.ForwardUnconfirmed = tc.forward
				if err := rig.client.PublishKeptCopyExpiry(context.Background(), notice); err != nil {
					t.Fatalf("store the expiry notice: %v", err)
				}

				passExpiries(t, outbox)

				comments := undeliveredComments(t, rig.database)
				if tc.forwardedFirst {
					checkKeptDeliverySettledWith(t, rig, subscription, post, role, []roleAttempt{sent}, nil, rolesend.UnreadCause)
					if len(comments) != 0 {
						t.Errorf("the undelivered comments are %+v, want none for a copy that reached a session", comments)
					}
					return
				}
				checkKeptDeliverySettledWith(t, rig, subscription, post, role,
					[]roleAttempt{expiredAttemptWith(sent, rolesend.UnreadCause)}, []roleAttempt{sent}, rolesend.UnreadCause)
				if len(comments) != 1 || !strings.HasPrefix(comments[0].body, noReadSeen) || !strings.Contains(comments[0].body, lookFirst) {
					t.Errorf("the undelivered comments are %+v, want one that opens with %q and says %q", comments, noReadSeen, lookFirst)
				}
				if !tc.forwardedAfter {
					return
				}
				forward(t, rig.client, role, holder, moved)

				passExpiries(t, outbox)

				if got, want := roleAttempts(t, rig.database, post), []roleAttempt{deliveredAttempt(sent, holder)}; !slices.Equal(got, want) {
					t.Fatalf("after the forward the attempts are %+v, want %+v", got, want)
				}
			})
		}
	}
}

// TestTheEndOfAKeptDeliveryAfterAnAttemptThatMayHaveArrivedSaysSo holds the comment on the end of a copy that Envoy
// kept for the role to what an earlier attempt of the post says (readUndeliveredPost in
// internal/dispatch/api/conversations). After an attempt whose copy's forward to the holder was not confirmed, whose
// failure ends with contracts.KeptForwardUnconfirmedCause and holds no rolesend.PossiblyDeliveredWords, the comment
// says that Dispatch does not know whether the post arrived, as after an attempt whose send the role service did not
// confirm (rolesend.UnconfirmedCause). After an attempt whose copy's hour ended, it says that Dispatch did not deliver
// the post. An earlier attempt that a row seeds failed with no copy to carry it. With the failure of the forward read
// by rolesend.PossiblyDeliveredWords alone, the first row fails.
func TestTheEndOfAKeptDeliveryAfterAnAttemptThatMayHaveArrivedSaysSo(t *testing.T) {
	for _, kind := range keptDeliveryKinds {
		role := "kept-delivery-earlier-" + kind.post
		unconfirmed := "The listener deferred the message, and its forward to the holder of role:" + role + " was not confirmed. " +
			contracts.KeptForwardUnconfirmedCause
		for _, tc := range []struct {
			name               string
			forwardUnconfirmed bool
			seeded, failure    string
			want               string
		}{
			{name: "an earlier copy's forward was not confirmed", forwardUnconfirmed: true, failure: unconfirmed, want: mayBeThere},
			{name: "an earlier try's send was not confirmed", seeded: rolesend.UnconfirmedCause, failure: rolesend.UnconfirmedCause, want: mayBeThere},
			{name: "an earlier copy's hour ended", failure: hourEndedFailure(role), want: notDelivered},
		} {
			t.Run(kind.post+", "+tc.name, func(t *testing.T) {
				rig := newRoleRig(t)
				seedIssue(t, rig.database, "T-1", nil)
				post := seedRolePost(t, rig.database, kind.post, role)
				earlierCopy, laterCopy := keepDelivery(t, rig, role, post), keepDelivery(t, rig, role, post)
				earlier := roleAttempt{
					attempt: 1, delivery: "aside", session: sqlNull, envelope: envelopeOf(t, earlierCopy).EventID,
					state: model.DeliveryStateQueued, failure: sqlNull, expiryEnvelope: sqlNull,
				}
				if tc.seeded != "" {
					earlier.envelope, earlier.state, earlier.failure = sqlNull, model.DeliveryStateFailed, tc.seeded
				}
				later := roleAttempt{
					attempt: 2, delivery: "aside", session: sqlNull, envelope: envelopeOf(t, laterCopy).EventID,
					state: model.DeliveryStateQueued, failure: sqlNull, expiryEnvelope: sqlNull,
				}
				seedRoleAttempts(t, rig.database, post, role, earlier, later)
				outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
				if tc.seeded == "" {
					notice := expiryNoticeOf(t, role, earlierCopy)
					notice.ForwardUnconfirmed = tc.forwardUnconfirmed
					if err := rig.client.PublishKeptCopyExpiry(context.Background(), notice); err != nil {
						t.Fatalf("store the expiry notice of the earlier copy: %v", err)
					}
					passExpiries(t, outbox)
					earlier = expiredAttemptWith(earlier, tc.failure)
				}
				before := len(undeliveredComments(t, rig.database))
				expire(t, rig.client, role, laterCopy)

				passExpiries(t, outbox)

				if got, want := roleAttempts(t, rig.database, post), []roleAttempt{earlier, expiredAttempt(later, role)}; !slices.Equal(got, want) {
					t.Fatalf("%s %s's attempts are %+v, want %+v", post.Kind, post.ID, got, want)
				}
				told := undeliveredComments(t, rig.database)
				if len(told) != before+1 || !strings.HasPrefix(told[len(told)-1].body, tc.want) {
					t.Errorf("after the later copy's end the comments are %+v, want %d, the last one opening with %q", told, before+1, tc.want)
				}
			})
		}
	}
}

// TestSaysPossiblyDeliveredReadsATextInSQLAsInGo holds rolesend.SaysPossiblyDeliveredSQL, by which the settle of a
// kept copy's attempts, the copy of a comment's mention and the comment on the end of a post read the failure of an
// attempt or of its intent, to rolesend.SaysPossiblyDelivered and to what each text says: each text that may have
// arrived, among them one with a quote, says so, and none of the others, nor a null, does.
func TestSaysPossiblyDeliveredReadsATextInSQLAsInGo(t *testing.T) {
	database := storetest.Open(t)
	forward := model.KeptDeliveryFailure("planner", time.Hour, true, "", "")
	mayHaveArrived := append([]string{model.MessageSupersededByModeChange, forward, "% " + contracts.KeptForwardUnconfirmedCause}, rolesend.PossiblyDeliveredCauses...)
	mayNotHaveArrived := []string{
		"", "%", "_", "'", model.KeptDeliveryFailure("planner", time.Hour, false, "", ""),
		model.KeptDeliveryFailure("planner", 0, false, listenerwire.KeptExpiryCauseKeyConflict, ""),
		"x" + contracts.KeptForwardUnconfirmedCause, forward + " It was sent again.", strings.TrimSuffix(forward, "."),
	}
	for _, rows := range []struct {
		texts []string
		want  bool
	}{{mayHaveArrived, true}, {mayNotHaveArrived, false}} {
		for _, text := range rows.texts {
			var inSQL bool
			if err := database.Pool.QueryRow(context.Background(), `select `+rolesend.SaysPossiblyDeliveredSQL("$1::text"), text).Scan(&inSQL); err != nil {
				t.Fatalf("read %q in SQL: %v", text, err)
			}
			if inGo := rolesend.SaysPossiblyDelivered(text); inSQL != rows.want || inGo != rows.want {
				t.Errorf("the text %q says that it may have arrived: %t in SQL and %t in Go, want %t", text, inSQL, inGo, rows.want)
			}
		}
	}
	var null bool
	if err := database.Pool.QueryRow(context.Background(), `select `+rolesend.SaysPossiblyDeliveredSQL("null::text")).Scan(&null); err != nil || null {
		t.Errorf("a null text reads %t, %v; want false", null, err)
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
				attempt: 1, delivery: "aside", session: sqlNull, envelope: envelopeOf(t, kept).EventID,
				state: model.DeliveryStateQueued, failure: sqlNull, expiryEnvelope: sqlNull,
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

			checkKeptDeliverySettled(t, rig, subscription, post, role, []roleAttempt{expiredAttempt(carried, role)}, []roleAttempt{carried})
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
				attempt: 1, delivery: "aside", session: sqlNull, envelope: envelopeOf(t, kept).EventID,
				state: model.DeliveryStateQueued, failure: sqlNull, expiryEnvelope: sqlNull,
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
				state: model.DeliveryStateQueued, failure: sqlNull, expiryEnvelope: sqlNull,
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
	cause    string
	mode     string
}

func keptDeliveryExpiryRows(t *testing.T, database *store.Store) []keptDeliveryExpiryRow {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select envelope_id, role, post_kind, post_id::text, forward_unconfirmed, coalesce(cause, ''), coalesce(delivery_mode, '')
		from kept_delivery_expiries
		order by envelope_id, role, post_kind, post_id
	`)
	if err != nil {
		t.Fatalf("read the recorded ends of kept deliveries: %v", err)
	}
	defer rows.Close()
	var found []keptDeliveryExpiryRow
	for rows.Next() {
		var row keptDeliveryExpiryRow
		if err := rows.Scan(&row.envelope, &row.role, &row.kind, &row.post, &row.forward, &row.cause, &row.mode); err != nil {
			t.Fatalf("scan a recorded end of a kept delivery: %v", err)
		}
		found = append(found, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the recorded ends of kept deliveries: %v", err)
	}
	return found
}

// If this test fails because it is brittle, delete it.
func TestAnEndLeftUnderEitherKindSettlesTheAttemptThatWasQueuedAfterIt(t *testing.T) {
	for _, recorded := range []string{listenerwire.DispatchPostMessage, listenerwire.DispatchPostComment} {
		t.Run(recorded, func(t *testing.T) {
			ctx := context.Background()
			rig := newRoleRig(t)
			role := "kept-delivery-left-" + recorded
			seedIssue(t, rig.database, "T-1", nil)
			post := seedRolePost(t, rig.database, listenerwire.DispatchPostMessage, role)
			queued := roleAttempt{
				attempt: 1, delivery: "aside", session: sqlNull, envelope: "left-" + recorded,
				state: model.DeliveryStateQueued, failure: sqlNull, expiryEnvelope: sqlNull,
			}
			tx, err := rig.database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the older process's record: %v", err)
			}
			defer tx.Rollback(ctx)
			end := store.KeptDeliveryCopy{EnvelopeID: queued.envelope, Role: role, PostKind: recorded, PostID: post.ID}
			if _, err := store.RecordKeptDeliveryExpiry(ctx, tx, end, store.KeptDeliveryEnd{}); err != nil {
				t.Fatalf("record the end of the copy: %v", err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatalf("commit the older process's record: %v", err)
			}
			seedRoleAttempts(t, rig.database, post, role, queued)
			outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
			subscription, unsubscribe := rig.broker.Subscribe()
			defer unsubscribe()

			passExpiries(t, outbox)

			checkKeptDeliverySettledWith(t, rig, subscription, post, role,
				[]roleAttempt{expiredAttemptWith(queued, unknownKeepEndedFailure(role))}, []roleAttempt{queued}, unknownKeepEndedFailure(role))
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
		attempt: 1, delivery: "aside", session: sqlNull, envelope: envelopeOf(t, kept).EventID,
		state: model.DeliveryStateQueued, failure: sqlNull, expiryEnvelope: sqlNull,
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

	if got, want := roleAttempts(t, rig.database, post), []roleAttempt{expiredAttempt(queued, role)}; !slices.Equal(got, want) {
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

func keptDeliveryKeepTimes(t *testing.T, database *store.Store) map[string]string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select envelope_id, keep_for from kept_delivery_expiries`)
	if err != nil {
		t.Fatalf("read the keep times recorded with the ends of kept deliveries: %v", err)
	}
	defer rows.Close()
	found := map[string]string{}
	for rows.Next() {
		var envelope string
		var keepFor *string
		if err := rows.Scan(&envelope, &keepFor); err != nil {
			t.Fatalf("scan a keep time recorded with the end of a kept delivery: %v", err)
		}
		found[envelope] = columnText(keepFor)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the keep times recorded with the ends of kept deliveries: %v", err)
	}
	return found
}

// A notice's cause words the error of each attempt the copy carried. Only the error of a copy no
// session took names the copy's keep time; the error of a forward not confirmed, of a mode the
// holder does not advertise, of a key another role's message holds and of a copy too large for the
// bus names none, whatever the keep time, also one no read takes. The outbox records the keep time
// with the copy's end in each case, as unknown (store.KeptDeliveryUnknown) where no read takes it.
func TestAKeptDeliverysNoticeSaysWhetherItsForwardMayHaveReachedAHolder(t *testing.T) {
	for _, kind := range keptDeliveryKinds {
		role := "kept-delivery-forward-" + kind.post
		for _, keep := range []struct {
			name     string
			keepFor  time.Duration
			noticed  string
			keptFor  string
			recorded string
		}{
			{"", 0, "", "one hour", "1h0m0s"},
			{", the copy kept for two hours", 2 * time.Hour, "", "two hours", "2h0m0s"},
			{", its notice naming a keep time no read takes", 2 * time.Hour, "4h0m0s", "", store.KeptDeliveryUnknown},
		} {
			for _, tc := range []struct {
				name        string
				forward     bool
				cause, mode string
				failure     string
				why         string
			}{
				{"the forward may have reached the holder", true, "expired", "",
					"The listener deferred the message, and its forward to the holder of role:" + role + " was not confirmed. " + contracts.KeptForwardUnconfirmedCause,
					"Envoy did not confirm it, so it may have arrived"},
				{"the copy's keep time ended", false, "expired", "", "", "no session took it in time (`expired`)"},
				{"a notice of an earlier listener names no cause", false, "", "", "", "no session took it in time (`expired`)"},
				{"the holder does not advertise the mode", false, "delivery_mode", "steer",
					"The listener deferred the message, and the session that is now the holder of role:" + role + " does not advertise the delivery mode steer.",
					"the session that holds this role does not take this kind of message (`delivery_mode`)"},
				{"the holder does not advertise a mode the notice does not name", false, "delivery_mode", "",
					"The listener deferred the message, and the session that is now the holder of role:" + role + " does not advertise the delivery mode aside.",
					"the session that holds this role does not take this kind of message (`delivery_mode`)"},
				{"the hub holds another role's message under the copy's id", false, "key_conflict", "",
					"The listener deferred the message, and did not forward it to the holder of role:" + role + ": the Envoy hub already stores a message for another role under its id.",
					"Envoy already holds another message under its id (`key_conflict`)"},
				{"the copy is too large for the bus", false, "too_large", "",
					"The listener deferred the message, and did not forward it to the holder of role:" + role + ": with the header that names where it was first published, the message is too large for the message bus.",
					"it is too large for Envoy (`too_large`)"},
			} {
				t.Run(kind.post+", "+tc.name+keep.name, func(t *testing.T) {
					failure := tc.failure
					if failure == "" {
						failure = keptFailure(role, keep.keptFor)
					}
					rig := newRoleRig(t)
					seedIssue(t, rig.database, "T-1", nil)
					post := seedRolePost(t, rig.database, kind.post, role)
					kept := keepDeliveryFor(t, rig, role, post, keep.keepFor)
					carried := roleAttempt{
						attempt: 1, delivery: "aside", session: sqlNull, envelope: envelopeOf(t, kept).EventID,
						state: model.DeliveryStateQueued, failure: sqlNull, expiryEnvelope: sqlNull,
					}
					seedRoleAttempts(t, rig.database, post, role, carried)
					outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
					subscription, unsubscribe := rig.broker.Subscribe()
					defer unsubscribe()
					notice := expiryNoticeOf(t, role, kept)
					notice.ForwardUnconfirmed, notice.Cause, notice.Mode = tc.forward, tc.cause, tc.mode
					if keep.noticed != "" {
						notice.KeepFor = keep.noticed
					}
					if err := rig.client.PublishKeptCopyExpiry(context.Background(), notice); err != nil {
						t.Fatalf("store the expiry notice: %v", err)
					}

					passExpiries(t, outbox)

					checkKeptDeliverySettledWith(t, rig, subscription, post, role,
						[]roleAttempt{expiredAttemptWith(carried, failure)}, []roleAttempt{carried}, failure)
					want := []keptDeliveryExpiryRow{{envelope: carried.envelope, role: role, kind: kind.post, post: post.ID,
						forward: tc.forward, cause: recordedCause(tc.cause), mode: tc.mode}}
					if got := keptDeliveryExpiryRows(t, rig.database); !slices.Equal(got, want) {
						t.Fatalf("the recorded ends of kept deliveries are %+v, want %+v", got, want)
					}
					if want := map[string]string{carried.envelope: keep.recorded}; !maps.Equal(keptDeliveryKeepTimes(t, rig.database), want) {
						t.Fatalf("the keep times recorded with the ends of kept deliveries are %v, want %v", keptDeliveryKeepTimes(t, rig.database), want)
					}
					if comments := undeliveredComments(t, rig.database); len(comments) != 1 || !strings.Contains(comments[0].body, ": "+tc.why+". ") {
						t.Fatalf("the comments about the post's end are %+v, want one that gives its end as %q", comments, tc.why)
					}
				})
			}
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
			earlyCopy := keepDeliveryFor(t, rig, role, early, 3*time.Hour)
			pending := roleAttempt{
				attempt: 1, delivery: "aside", session: sqlNull, envelope: sqlNull,
				state: model.DeliveryStatePending, failure: sqlNull, expiryEnvelope: sqlNull,
			}
			seedRoleAttempts(t, rig.database, early, role, pending)
			later := seedRolePost(t, rig.database, kind.post, role)
			laterCopy := keepDelivery(t, rig, role, later)
			queued := roleAttempt{
				attempt: 1, delivery: "aside", session: sqlNull, envelope: envelopeOf(t, laterCopy).EventID,
				state: model.DeliveryStateQueued, failure: sqlNull, expiryEnvelope: sqlNull,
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
			checkKeptDeliverySettled(t, rig, subscription, later, role, []roleAttempt{expiredAttempt(queued, role)}, []roleAttempt{queued})
			if cursor := expiryCursor(t, rig.database); cursor != int64(last) {
				t.Fatalf("the expiry cursor is %d, want it at the last notice's sequence %d: the pending attempt held nothing back", cursor, last)
			}
			earlyEnvelope := envelopeOf(t, earlyCopy).EventID
			ends := keptDeliveryEnds(t, rig.database)
			if len(ends) != 2 ||
				ends[earlyEnvelope] != (keptDeliveryExpiryRow{envelope: earlyEnvelope, role: role, kind: kind.post, post: early.ID, forward: true, cause: listenerwire.KeptExpiryCauseExpired}) ||
				ends[queued.envelope] != (keptDeliveryExpiryRow{envelope: queued.envelope, role: role, kind: kind.post, post: later.ID, forward: false, cause: listenerwire.KeptExpiryCauseExpired}) {
				t.Fatalf("the recorded ends of kept deliveries are %+v, want the early copy's with its forward unconfirmed and the later copy's", ends)
			}
			if want := map[string]string{earlyEnvelope: "3h0m0s", queued.envelope: "1h0m0s"}; !maps.Equal(keptDeliveryKeepTimes(t, rig.database), want) {
				t.Fatalf("the keep times recorded with the ends of kept deliveries are %v, want the keep time each notice named, or the listener's hour, %v",
					keptDeliveryKeepTimes(t, rig.database), want)
			}

			ctx := context.Background()
			tx, err := rig.database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the API's settle: %v", err)
			}
			defer tx.Rollback(ctx)
			ended := store.KeptDeliveryCopy{EnvelopeID: earlyEnvelope, Role: role, PostKind: kind.post, PostID: early.ID}
			if end, found, err := store.ReadKeptDeliveryExpiry(ctx, tx, ended); err != nil || !found || !end.ForwardUnconfirmed || end.KeepFor != "3h0m0s" {
				t.Fatalf("the settle reads the early copy's end as %+v, found %t, %v; want found, with its forward unconfirmed and the three hours its notice named", end, found, err)
			}
			ended.Role = "kept-delivery-another-role"
			if end, found, err := store.ReadKeptDeliveryExpiry(ctx, tx, ended); err != nil || found {
				t.Fatalf("the settle of another role's attempt reads the early copy's end as %+v, found %t, %v; want none", end, found, err)
			}
		})
	}
}

// A notice whose keep time, cause or mode holds text PostgreSQL does not store, such as a NUL,
// which a JSON notice carries as \u0000, is recorded in the one form a kept_delivery_expiries row
// holds (keptDeliveryEndOf): the keep time and the cause as unknown (store.KeptDeliveryUnknown),
// the mode as none. A cause this release does not know is recorded as unknown too. Its copy's
// attempts are settled with the error that form gives: no keep time for an unknown one, the end of
// the keep time for an unknown cause, and the attempt's own delivery mode for a mode not stored.
// The notice holds no later notice back: the next copy's attempts are settled too, and the cursor
// moves past both. With the notice's text recorded as it is, PostgreSQL refuses the record of each
// row of a NUL (SQLSTATE 22021), the pass reports a failure, and the cursor stays below the notice.
func TestAKeptDeliverysNoticeWithTextPostgreSQLDoesNotStoreHoldsNoLaterNoticeBack(t *testing.T) {
	for _, kind := range keptDeliveryKinds {
		role := "kept-delivery-unstorable-" + kind.post
		deliveryMode := "The listener deferred the message, and the session that is now the holder of role:" + role +
			" does not advertise the delivery mode aside."
		for _, tc := range []struct {
			name                                   string
			keepFor, cause, mode                   string
			failure                                string
			storedCause, storedMode, storedKeepFor string
		}{
			{"its keep time holds a NUL", "2h0m0s\x00", "expired", "",
				unknownKeepEndedFailure(role), "expired", "", store.KeptDeliveryUnknown},
			{"its cause holds a NUL", "2h0m0s", "expired\x00", "",
				keptEndedFailure(role, "two hours"), store.KeptDeliveryUnknown, "", "2h0m0s"},
			{"its cause is one this release does not know", "2h0m0s", "lost_in_transit", "",
				keptEndedFailure(role, "two hours"), store.KeptDeliveryUnknown, "", "2h0m0s"},
			{"its mode holds a NUL", "2h0m0s", "delivery_mode", "steer\x00",
				deliveryMode, "delivery_mode", "", "2h0m0s"},
		} {
			t.Run(kind.post+", "+tc.name, func(t *testing.T) {
				rig := newRoleRig(t)
				seedIssue(t, rig.database, "T-1", nil)
				post := seedRolePost(t, rig.database, kind.post, role)
				kept := keepDeliveryFor(t, rig, role, post, 2*time.Hour)
				carried := roleAttempt{
					attempt: 1, delivery: "aside", session: sqlNull, envelope: envelopeOf(t, kept).EventID,
					state: model.DeliveryStateQueued, failure: sqlNull, expiryEnvelope: sqlNull,
				}
				seedRoleAttempts(t, rig.database, post, role, carried)
				next := seedRolePost(t, rig.database, kind.post, role)
				nextCopy := keepDelivery(t, rig, role, next)
				queued := roleAttempt{
					attempt: 1, delivery: "aside", session: sqlNull, envelope: envelopeOf(t, nextCopy).EventID,
					state: model.DeliveryStateQueued, failure: sqlNull, expiryEnvelope: sqlNull,
				}
				seedRoleAttempts(t, rig.database, next, role, queued)
				outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
				notice := expiryNoticeOf(t, role, kept)
				notice.KeepFor, notice.Cause, notice.Mode = tc.keepFor, tc.cause, tc.mode
				if err := rig.client.PublishKeptCopyExpiry(context.Background(), notice); err != nil {
					t.Fatalf("store the expiry notice: %v", err)
				}
				expire(t, rig.client, role, nextCopy)
				last := lastNotice(t, rig, envoybustest.KeptExpiredSubject(role))

				passExpiries(t, outbox)

				if got, want := roleAttempts(t, rig.database, post), []roleAttempt{expiredAttemptWith(carried, tc.failure)}; !slices.Equal(got, want) {
					t.Fatalf("the attempts of the copy whose notice holds the text are %+v, want %+v", got, want)
				}
				if got, want := roleAttempts(t, rig.database, next), []roleAttempt{expiredAttempt(queued, role)}; !slices.Equal(got, want) {
					t.Fatalf("the attempts of the next copy are %+v, want %+v: the notice before it held it back", got, want)
				}
				if cursor := expiryCursor(t, rig.database); cursor != int64(last) {
					t.Fatalf("the expiry cursor is %d, want it at the next notice's sequence %d", cursor, last)
				}
				want := keptDeliveryExpiryRow{envelope: carried.envelope, role: role, kind: kind.post, post: post.ID, cause: tc.storedCause, mode: tc.storedMode}
				if got := keptDeliveryEnds(t, rig.database)[carried.envelope]; got != want {
					t.Fatalf("the recorded end of the copy is %+v, want %+v", got, want)
				}
				if got := keptDeliveryKeepTimes(t, rig.database)[carried.envelope]; got != tc.storedKeepFor {
					t.Fatalf("the keep time recorded with the end of the copy is %q, want %q", got, tc.storedKeepFor)
				}
			})
		}
	}
}

// A forward notice whose session or envelope id holds a NUL names no session or copy Dispatch
// recorded, as PostgreSQL stores neither, so the outbox passes it over and settles nothing from it.
// The next forward notice is read, and the cursor moves past both. With the check taken away,
// PostgreSQL refuses the settle (SQLSTATE 22021), the pass reports a failure, and the cursor stays
// below the notice.
func TestAKeptDeliverysForwardNoticeWithTextPostgreSQLDoesNotStoreHoldsNoLaterNoticeBack(t *testing.T) {
	for _, kind := range keptDeliveryKinds {
		t.Run(kind.post, func(t *testing.T) {
			role := "kept-delivery-forward-unstorable-" + kind.post
			const holder = "ses_kept_delivery_unstorable_holder"
			rig := newRoleRig(t)
			seedIssue(t, rig.database, "T-1", nil)
			post := seedRolePost(t, rig.database, kind.post, role)
			kept := keepDelivery(t, rig, role, post)
			carried := roleAttempt{
				attempt: 1, delivery: "aside", session: sqlNull, envelope: envelopeOf(t, kept).EventID,
				state: model.DeliveryStateQueued, failure: sqlNull, expiryEnvelope: sqlNull,
			}
			seedRoleAttempts(t, rig.database, post, role, carried)
			next := seedRolePost(t, rig.database, kind.post, role)
			nextCopy := keepDelivery(t, rig, role, next)
			queued := roleAttempt{
				attempt: 1, delivery: "aside", session: sqlNull, envelope: envelopeOf(t, nextCopy).EventID,
				state: model.DeliveryStateQueued, failure: sqlNull, expiryEnvelope: sqlNull,
			}
			seedRoleAttempts(t, rig.database, next, role, queued)
			outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
			forward(t, rig.client, role, "ses_\x00"+holder, kept)
			forward(t, rig.client, role, holder, nextCopy)
			last := lastNotice(t, rig, envoybustest.KeptForwardedSubject(role))

			passExpiries(t, outbox)

			if got := roleAttempts(t, rig.database, post); !slices.Equal(got, []roleAttempt{carried}) {
				t.Fatalf("the attempts of the copy whose notice holds the text are %+v, want them as they were, %+v", got, carried)
			}
			if got, want := roleAttempts(t, rig.database, next), []roleAttempt{deliveredAttempt(queued, holder)}; !slices.Equal(got, want) {
				t.Fatalf("the attempts of the next copy are %+v, want %+v: the notice before it held it back", got, want)
			}
			if records := forwardRecords(t, rig.database); !maps.Equal(records, map[string]string{queued.envelope: holder}) {
				t.Fatalf("the forward records are %v, want only the next copy %s reaching %s", records, queued.envelope, holder)
			}
			if cursor := forwardCursor(t, rig.database); cursor != int64(last) {
				t.Fatalf("the forward notices' cursor is %d, want it at the next notice's sequence %d", cursor, last)
			}
		})
	}
}

// An expiry notice whose envelope id or dedupe key holds a NUL, or whose role, envelope id or
// dedupe key is longer than any that Dispatch answers for (native.RoleMaxBytes,
// keptEnvelopeIDMaxBytes and keptDedupeKeyMaxBytes), is refused before the outbox's transaction:
// PostgreSQL stores no NUL, and no copy that Dispatch answers for names such an identity. The check
// of the lane's copy passes a notice whose copy has left the stream, and the outbox's write of such
// a notice would stop the cursor or settle attempts. An identity of each bound's length passes
// those checks, and its notice is refused at the check of the lane's copy, which holds another
// copy. With a check taken away, the refusal is another, or none, and with one bound for every
// identity, a role of native.RoleMaxBytes is refused for its length.
func TestAnExpiryNoticeWhoseEnvelopeIDOrKeyHoldsTextPostgreSQLDoesNotStoreIsRefused(t *testing.T) {
	rig := newRoleRig(t)
	const role = "kept-delivery-unstorable-identity"
	seedIssue(t, rig.database, "T-1", nil)
	post := seedRolePost(t, rig.database, listenerwire.DispatchPostComment, role)
	kept := keepDelivery(t, rig, role, post)
	keptKey := envelopeOf(t, kept).DedupeKey
	const unstorable = "holds text PostgreSQL does not store"
	pastBound := func(name string, length, bound int) string {
		return fmt.Sprintf("its %s is %d bytes, longer than any %s that Dispatch answers for (%d bytes)", name, length, name, bound)
	}
	oversized := incompressible(t, 6000)
	boundRole, otherEnvelope := strings.Repeat("r", native.RoleMaxBytes), strings.Repeat("e", keptEnvelopeIDMaxBytes)
	for _, tc := range []struct {
		name   string
		forge  func(notice *envoybustest.KeptCopyExpiry)
		reason string
	}{
		{"its envelope id", func(notice *envoybustest.KeptCopyExpiry) { notice.EventID = nulAtEnd(notice.EventID) }, unstorable},
		{"its dedupe key", func(notice *envoybustest.KeptCopyExpiry) { notice.DedupeKey += "\x00" }, unstorable},
		{"its envelope id of 6000 bytes", func(notice *envoybustest.KeptCopyExpiry) { notice.EventID = oversized },
			pastBound("envelope id", 6000, keptEnvelopeIDMaxBytes)},
		{"its envelope id one byte past the bound", func(notice *envoybustest.KeptCopyExpiry) { notice.EventID += "0" },
			pastBound("envelope id", keptEnvelopeIDMaxBytes+1, keptEnvelopeIDMaxBytes)},
		{"its dedupe key of more than 6000 bytes", func(notice *envoybustest.KeptCopyExpiry) { notice.DedupeKey += oversized },
			pastBound("dedupe key", len(keptKey)+6000, keptDedupeKeyMaxBytes)},
		{"its dedupe key one byte past the bound", func(notice *envoybustest.KeptCopyExpiry) {
			notice.DedupeKey = keptKey + strings.Repeat("k", keptDedupeKeyMaxBytes+1-len(keptKey))
		}, pastBound("dedupe key", keptDedupeKeyMaxBytes+1, keptDedupeKeyMaxBytes)},
		{"its role one byte past the bound", func(notice *envoybustest.KeptCopyExpiry) { notice.Role = boundRole + "r" },
			pastBound("role", native.RoleMaxBytes+1, native.RoleMaxBytes)},
		{"another envelope id of the bound's length", func(notice *envoybustest.KeptCopyExpiry) { notice.EventID = otherEnvelope },
			"not the notice's envelope"},
		{"another dedupe key of the bound's length", func(notice *envoybustest.KeptCopyExpiry) {
			notice.DedupeKey = keptKey + strings.Repeat("k", keptDedupeKeyMaxBytes-len(keptKey))
		}, "another copy than event"},
		{"another role of the bound's length", func(notice *envoybustest.KeptCopyExpiry) { notice.Role = boundRole },
			"which is no kept lane of role"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			notice := expiryNoticeOf(t, role, kept)
			tc.forge(&notice)
			data, err := json.Marshal(notice)
			if err != nil {
				t.Fatal(err)
			}
			stored := envoybustest.StoredMessage{Sequence: kept.Sequence + 1, Subject: envoybustest.KeptExpiredSubject(notice.Role), Data: data}
			reason, err := ExpiryNoticeRefusal(context.Background(), rig.client, stored)
			if err != nil || !strings.Contains(reason, tc.reason) {
				t.Fatalf("the notice is refused with %q (%v), want a refusal that says %s", reason, err, tc.reason)
			}
		})
	}
}

func incompressible(t *testing.T, n int) string {
	t.Helper()
	random := make([]byte, n)
	if _, err := rand.Read(random); err != nil {
		t.Fatalf("read random bytes: %v", err)
	}
	return base64.RawURLEncoding.EncodeToString(random)[:n]
}

func nulAtEnd(text string) string {
	return text[:len(text)-1] + "\x00"
}

func ageOutCopies(t *testing.T, rig *roleRig, through uint64) {
	t.Helper()
	if err := rig.client.JS().PurgeStream(testnatsstream.NotificationsStream, &natsgo.StreamPurgeRequest{Sequence: through + 1}); err != nil {
		t.Fatalf("purge the stream through the message at %d: %v", through, err)
	}
}

// A notice whose copy has left the stream passes the check of the lane's copy (noticedCopy), so
// only the checks of its identity stand between an expiry notice whose envelope id or dedupe key
// names no copy that Dispatch answers for and a write: one that holds a NUL, which PostgreSQL does
// not store (SQLSTATE 22021), or one longer than its bound (keptEnvelopeIDMaxBytes and
// keptDedupeKeyMaxBytes). An envelope id of 6000 bytes of random text, which PostgreSQL's
// compression does not shrink, is also longer than an index entry holds (SQLSTATE 54000, "index
// row size exceeds btree version 4 maximum 2704"). The outbox passes such a notice over and
// settles nothing from it, the next notice's attempts are settled, and the cursor moves past both.
// With the checks taken away, the write of the envelope id fails, the pass reports a failure, and
// the cursor stays below the notice; a notice whose dedupe key, which the settle of a delivery
// does not write, is past them settles its copy's attempts.
func TestAnExpiryNoticeOfACopyTheStreamNoLongerHoldsWhoseIdentityPostgreSQLCannotStoreHoldsNoLaterNoticeBack(t *testing.T) {
	oversized := incompressible(t, 6000)
	for _, kind := range keptDeliveryKinds {
		for _, tc := range []struct {
			name  string
			forge func(notice *envoybustest.KeptCopyExpiry)
		}{
			{"its envelope id holds a NUL", func(notice *envoybustest.KeptCopyExpiry) { notice.EventID = nulAtEnd(notice.EventID) }},
			{"its dedupe key holds a NUL", func(notice *envoybustest.KeptCopyExpiry) { notice.DedupeKey += "\x00" }},
			{"its envelope id is 6000 bytes", func(notice *envoybustest.KeptCopyExpiry) { notice.EventID = oversized }},
			{"its dedupe key is longer than 6000 bytes", func(notice *envoybustest.KeptCopyExpiry) { notice.DedupeKey += oversized }},
		} {
			t.Run(kind.post+", "+tc.name, func(t *testing.T) {
				role := "kept-delivery-aged-identity-" + kind.post
				rig := newRoleRig(t)
				seedIssue(t, rig.database, "T-1", nil)
				post := seedRolePost(t, rig.database, kind.post, role)
				kept := keepDelivery(t, rig, role, post)
				carried := roleAttempt{
					attempt: 1, delivery: "aside", session: sqlNull, envelope: envelopeOf(t, kept).EventID,
					state: model.DeliveryStateQueued, failure: sqlNull, expiryEnvelope: sqlNull,
				}
				seedRoleAttempts(t, rig.database, post, role, carried)
				next := seedRolePost(t, rig.database, kind.post, role)
				nextCopy := keepDelivery(t, rig, role, next)
				queued := roleAttempt{
					attempt: 1, delivery: "aside", session: sqlNull, envelope: envelopeOf(t, nextCopy).EventID,
					state: model.DeliveryStateQueued, failure: sqlNull, expiryEnvelope: sqlNull,
				}
				seedRoleAttempts(t, rig.database, next, role, queued)
				outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
				ageOutCopies(t, rig, nextCopy.Sequence)
				notice := expiryNoticeOf(t, role, kept)
				tc.forge(&notice)
				if err := rig.client.PublishKeptCopyExpiry(context.Background(), notice); err != nil {
					t.Fatalf("store the expiry notice: %v", err)
				}
				expire(t, rig.client, role, nextCopy)
				last := lastNotice(t, rig, envoybustest.KeptExpiredSubject(role))

				passExpiries(t, outbox)

				if got := roleAttempts(t, rig.database, post); !slices.Equal(got, []roleAttempt{carried}) {
					t.Fatalf("the attempts of the copy whose notice names the identity are %+v, want them as they were, %+v", got, carried)
				}
				if got, want := roleAttempts(t, rig.database, next), []roleAttempt{expiredAttempt(queued, role)}; !slices.Equal(got, want) {
					t.Fatalf("the attempts of the next copy are %+v, want %+v: the notice before it held it back", got, want)
				}
				if cursor := expiryCursor(t, rig.database); cursor != int64(last) {
					t.Fatalf("the expiry cursor is %d, want it at the next notice's sequence %d", cursor, last)
				}
				if ends := keptDeliveryEnds(t, rig.database); len(ends) != 1 || ends[queued.envelope].post != next.ID {
					t.Fatalf("the recorded ends of kept deliveries are %+v, want only the next copy's", ends)
				}
			})
		}
	}
}

// A forward notice whose copy has left the stream passes the check of the lane's copy
// (noticedCopy), so only the checks of its identity stand between a forward notice whose session,
// envelope id or dedupe key names no session or copy that Dispatch recorded and a write: one that
// holds a NUL (SQLSTATE 22021), or one longer than its bound (native.NativeSessionIDMaxBytes,
// keptEnvelopeIDMaxBytes and keptDedupeKeyMaxBytes). Random text of 6000 bytes is also longer
// than an index entry holds (SQLSTATE 54000): the forward's record keys its envelope id, and the
// attempts it delivers index their session. The outbox passes such a notice over and settles
// nothing from it, the next forward notice is read, and the cursor moves past both. With the
// checks taken away, the write of a session or an envelope id fails, the pass reports a failure,
// and the cursor stays below the notice; a notice whose dedupe key, which the settle does not
// write, is past them settles its copy's attempts.
func TestAForwardNoticeOfACopyTheStreamNoLongerHoldsWhoseIdentityPostgreSQLCannotStoreHoldsNoLaterNoticeBack(t *testing.T) {
	oversized := incompressible(t, 6000)
	for _, kind := range keptDeliveryKinds {
		for _, tc := range []struct {
			name  string
			forge func(notice *envoybustest.KeptCopyForwarded)
		}{
			{"its session holds a NUL", func(notice *envoybustest.KeptCopyForwarded) { notice.Session = "ses_\x00" + notice.Session }},
			{"its envelope id holds a NUL", func(notice *envoybustest.KeptCopyForwarded) { notice.EventID = nulAtEnd(notice.EventID) }},
			{"its session is longer than 6000 bytes", func(notice *envoybustest.KeptCopyForwarded) { notice.Session += oversized }},
			{"its envelope id is 6000 bytes", func(notice *envoybustest.KeptCopyForwarded) { notice.EventID = oversized }},
			{"its dedupe key is longer than 6000 bytes", func(notice *envoybustest.KeptCopyForwarded) { notice.DedupeKey += oversized }},
		} {
			t.Run(kind.post+", "+tc.name, func(t *testing.T) {
				role := "kept-delivery-forward-aged-identity-" + kind.post
				const holder = "ses_kept_delivery_aged_identity_holder"
				rig := newRoleRig(t)
				seedIssue(t, rig.database, "T-1", nil)
				post := seedRolePost(t, rig.database, kind.post, role)
				kept := keepDelivery(t, rig, role, post)
				carried := roleAttempt{
					attempt: 1, delivery: "aside", session: sqlNull, envelope: envelopeOf(t, kept).EventID,
					state: model.DeliveryStateQueued, failure: sqlNull, expiryEnvelope: sqlNull,
				}
				seedRoleAttempts(t, rig.database, post, role, carried)
				next := seedRolePost(t, rig.database, kind.post, role)
				nextCopy := keepDelivery(t, rig, role, next)
				queued := roleAttempt{
					attempt: 1, delivery: "aside", session: sqlNull, envelope: envelopeOf(t, nextCopy).EventID,
					state: model.DeliveryStateQueued, failure: sqlNull, expiryEnvelope: sqlNull,
				}
				seedRoleAttempts(t, rig.database, next, role, queued)
				outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
				ageOutCopies(t, rig, nextCopy.Sequence)
				item := envelopeOf(t, kept)
				notice := envoybustest.KeptCopyForwarded{
					NoticedCopy: envoybustest.NoticedCopy{
						EventID: item.EventID, SourceEventID: item.SourceEventID, Role: role,
						DedupeKey: item.DedupeKey, Sequence: kept.Sequence, KeptAt: kept.Time.UnixMilli(),
					},
					Session: holder, ForwardedAt: time.Now().UnixMilli(),
				}
				tc.forge(&notice)
				if err := rig.client.PublishKeptCopyForwarded(context.Background(), notice); err != nil {
					t.Fatalf("store the forward notice: %v", err)
				}
				forward(t, rig.client, role, holder, nextCopy)
				last := lastNotice(t, rig, envoybustest.KeptForwardedSubject(role))

				passExpiries(t, outbox)

				if got := roleAttempts(t, rig.database, post); !slices.Equal(got, []roleAttempt{carried}) {
					t.Fatalf("the attempts of the copy whose notice names the identity are %+v, want them as they were, %+v", got, carried)
				}
				if got, want := roleAttempts(t, rig.database, next), []roleAttempt{deliveredAttempt(queued, holder)}; !slices.Equal(got, want) {
					t.Fatalf("the attempts of the next copy are %+v, want %+v: the notice before it held it back", got, want)
				}
				if records := forwardRecords(t, rig.database); !maps.Equal(records, map[string]string{queued.envelope: holder}) {
					t.Fatalf("the forward records are %v, want only the next copy %s reaching %s", records, queued.envelope, holder)
				}
				if cursor := forwardCursor(t, rig.database); cursor != int64(last) {
					t.Fatalf("the forward notices' cursor is %d, want it at the next notice's sequence %d", cursor, last)
				}
			})
		}
	}
}

func randomRole(t *testing.T, n int) string {
	t.Helper()
	const letters, others = "abcdefghijklmnopqrstuvwxyz", "0123456789_-"
	random := make([]byte, n)
	if _, err := rand.Read(random); err != nil {
		t.Fatalf("read random bytes: %v", err)
	}
	for i, b := range random {
		if i == 0 {
			random[i] = letters[int(b)%len(letters)]
		} else {
			random[i] = (letters + others)[int(b)%len(letters+others)]
		}
	}
	return string(random)
}

// A role or a session id as long as the wire allows names a copy or a session that Dispatch
// answers for: a role of up to native.RoleMaxBytes, and a session id of up to
// native.NativeSessionIDMaxBytes. An expiry notice of a copy kept for such a role settles the
// copy's attempts failed, and a forward notice of such a copy, or of a copy forwarded to such a
// session, settles them sent, for a comment and for a message. Each case's last notice, of a copy
// kept for a short role, settles too, and the cursor moves past both. A role of 513 bytes is random
// text. One of native.RoleMaxBytes is text that PostgreSQL's compression shrinks: the attempts of
// a role are stored under "role:"+role, which an index entry holds for a role that long only so
// (2704 bytes, SQLSTATE 54000), so no role of random text that long has attempts to settle. With
// one bound of 512 bytes on every identity, each long row's notice is passed over and its attempts
// stay queued.
func TestAKeptDeliverysNoticeOfARoleOrSessionAsLongAsTheWireAllowsSettlesItsAttempts(t *testing.T) {
	const holder, nextRole = "ses_kept_delivery_long_identity_holder", "kept-delivery-after-a-long-identity"
	for _, kind := range keptDeliveryKinds {
		longestRole := strings.Repeat(kind.post+"-", native.RoleMaxBytes)[:native.RoleMaxBytes]
		for _, tc := range []struct {
			name, role string
			session    string
		}{
			{"an expiry of a role of 513 bytes", randomRole(t, 513), ""},
			{"an expiry of a role of the longest a role holds", longestRole, ""},
			{"a forward of a role of 513 bytes", randomRole(t, 513), holder},
			{"a forward of a role of the longest a role holds", longestRole, holder},
			{"a forward to a session of 513 bytes", "kept-delivery-long-session-" + kind.post, "ses_" + incompressible(t, 509)},
			{"a forward to a session of the longest a session id holds", "kept-delivery-long-session-" + kind.post,
				"ses_" + incompressible(t, native.NativeSessionIDMaxBytes-len("ses_"))},
		} {
			t.Run(kind.post+", "+tc.name, func(t *testing.T) {
				rig := newRoleRig(t)
				seedIssue(t, rig.database, "T-1", nil)
				post := seedRolePost(t, rig.database, kind.post, tc.role)
				kept := keepDelivery(t, rig, tc.role, post)
				queued := roleAttempt{
					attempt: 1, delivery: "aside", session: sqlNull, envelope: envelopeOf(t, kept).EventID,
					state: model.DeliveryStateQueued, failure: sqlNull, expiryEnvelope: sqlNull,
				}
				seedRoleAttempts(t, rig.database, post, tc.role, queued)
				next := seedRolePost(t, rig.database, kind.post, nextRole)
				nextCopy := keepDelivery(t, rig, nextRole, next)
				nextQueued := roleAttempt{
					attempt: 1, delivery: "aside", session: sqlNull, envelope: envelopeOf(t, nextCopy).EventID,
					state: model.DeliveryStateQueued, failure: sqlNull, expiryEnvelope: sqlNull,
				}
				seedRoleAttempts(t, rig.database, next, nextRole, nextQueued)
				outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
				want, wantNext := expiredAttempt(queued, tc.role), expiredAttempt(nextQueued, nextRole)
				cursor, lastSubject := expiryCursor, envoybustest.KeptExpiredSubject(nextRole)
				if tc.session == "" {
					expire(t, rig.client, tc.role, kept)
					expire(t, rig.client, nextRole, nextCopy)
				} else {
					forward(t, rig.client, tc.role, tc.session, kept)
					forward(t, rig.client, nextRole, holder, nextCopy)
					want, wantNext = deliveredAttempt(queued, tc.session), deliveredAttempt(nextQueued, holder)
					cursor, lastSubject = forwardCursor, envoybustest.KeptForwardedSubject(nextRole)
				}
				last := lastNotice(t, rig, lastSubject)

				passExpiries(t, outbox)

				if got := roleAttempts(t, rig.database, post); !slices.Equal(got, []roleAttempt{want}) {
					t.Fatalf("the attempts of the copy whose notice names the identity are %+v, want %+v", got, want)
				}
				if got := roleAttempts(t, rig.database, next); !slices.Equal(got, []roleAttempt{wantNext}) {
					t.Fatalf("the attempts of the next copy are %+v, want %+v", got, wantNext)
				}
				if at := cursor(t, rig.database); at != int64(last) {
					t.Fatalf("the notices' cursor is %d, want it at the next notice's sequence %d", at, last)
				}
			})
		}
	}
}

func refusesKeptDeliveryKey(t *testing.T, database *store.Store, envelope, role string, post listenerwire.DispatchPost) {
	t.Helper()
	_, err := database.Pool.Exec(context.Background(), `
		insert into kept_delivery_expiries (envelope_id, role, post_kind, post_id) values ($1, $2, $3, $4)
	`, envelope, role, post.Kind, post.ID)
	if pgErr := (*pgconn.PgError)(nil); !errors.As(err, &pgErr) || pgErr.Code != pgerrcode.ProgramLimitExceeded {
		t.Fatalf("control: the key of a kept delivery's record for a role of %d bytes of random text is written with %v, want SQLSTATE %s",
			len(role), err, pgerrcode.ProgramLimitExceeded)
	}
}

func keptRecordRoles(t *testing.T, database *store.Store, forwarded bool) map[string]string {
	t.Helper()
	query := `select envelope_id, role from kept_delivery_expiries`
	if forwarded {
		query = `select envelope_id, role from kept_delivery_forwards`
	}
	rows, err := database.Pool.Query(context.Background(), query)
	if err != nil {
		t.Fatalf("read the roles of the kept deliveries' records: %v", err)
	}
	defer rows.Close()
	roles := map[string]string{}
	for rows.Next() {
		var envelope, role string
		if err := rows.Scan(&envelope, &role); err != nil {
			t.Fatalf("scan the role of a kept delivery's record: %v", err)
		}
		roles[envelope] = role
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the roles of the kept deliveries' records: %v", err)
	}
	return roles
}

func roleDigest(role string) string {
	sum := sha256.Sum256([]byte(role))
	return "role-digest." + hex.EncodeToString(sum[:])
}

// A copy kept for a role of any length the wire allows has its expiry or its forward recorded, and
// its attempt settled, for a comment and for a message: failed for an expiry, sent to the holder for
// a forward. The record holds the whole role, as the release before records every role, where
// PostgreSQL takes the key that holds it, and "role-digest." and the role's SHA-256 where it
// refuses that key. A role of 1,025 bytes, and one of 2,600 bytes of random text, are each recorded
// as themselves: beside the copy's envelope id of 32 bytes, its post kind and its post id, the role
// of 2,600 bytes is within the 2704 bytes of a btree entry. A role of 2,645 bytes of random text is
// within native.RoleMaxBytes, and the attempts of a comment's mention of it, keyed by "role:"+role,
// and of a message to it, whose target an index holds, are each within an index entry, but a key
// that holds the whole role beside the copy's envelope id is not (more than 2704 bytes, SQLSTATE
// 54000, which the case checks first): PostgreSQL's compression does not shrink random text. So
// that role is recorded as its digest. Each case's next notice, of a copy kept for a short role,
// settles too, and the cursor moves past both. With every role longer than 1,024 bytes recorded as
// its digest, the roles of 1,025 and 2,600 bytes are recorded as their digests; with the whole role
// recorded alone, the record of the 2,645-byte role is refused, its notice is passed over and its
// attempt stays queued.
func TestAKeptDeliverysNoticeOfARoleOfAnyLengthIsRecordedUnderTheWholeRoleOrItsDigestAndSettlesItsAttempt(t *testing.T) {
	const holder, nextRole = "ses_kept_delivery_role_key_holder", "kept-delivery-after-a-long-role"
	for _, kind := range keptDeliveryKinds {
		for _, notice := range []string{"an expiry notice", "a forward notice"} {
			for _, length := range []struct {
				name    string
				bytes   int
				itself  bool
				refused bool
			}{
				{"a role of 1025 bytes", 1025, true, false},
				{"a role of 2600 bytes", 2600, true, false},
				{"a role whose whole key PostgreSQL refuses", 2645, false, true},
			} {
				t.Run(kind.post+", "+notice+", "+length.name, func(t *testing.T) {
					forwarded := notice == "a forward notice"
					role := randomRole(t, length.bytes)
					wantKey := roleDigest(role)
					if length.itself {
						wantKey = role
					}
					rig := newRoleRig(t)
					seedIssue(t, rig.database, "T-1", nil)
					post := seedRolePost(t, rig.database, kind.post, role)
					kept := keepDelivery(t, rig, role, post)
					carried := roleAttempt{
						attempt: 1, delivery: "aside", session: sqlNull, envelope: envelopeOf(t, kept).EventID,
						state: model.DeliveryStateQueued, failure: sqlNull, expiryEnvelope: sqlNull,
					}
					seedRoleAttempts(t, rig.database, post, role, carried)
					if length.refused {
						refusesKeptDeliveryKey(t, rig.database, carried.envelope, role, post)
					}
					next := seedRolePost(t, rig.database, kind.post, nextRole)
					nextCopy := keepDelivery(t, rig, nextRole, next)
					queued := roleAttempt{
						attempt: 1, delivery: "aside", session: sqlNull, envelope: envelopeOf(t, nextCopy).EventID,
						state: model.DeliveryStateQueued, failure: sqlNull, expiryEnvelope: sqlNull,
					}
					seedRoleAttempts(t, rig.database, next, nextRole, queued)
					outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
					want, wantNext := expiredAttempt(carried, role), expiredAttempt(queued, nextRole)
					cursor, lastSubject := expiryCursor, envoybustest.KeptExpiredSubject(nextRole)
					if forwarded {
						forward(t, rig.client, role, holder, kept)
						forward(t, rig.client, nextRole, holder, nextCopy)
						want, wantNext = deliveredAttempt(carried, holder), deliveredAttempt(queued, holder)
						cursor, lastSubject = forwardCursor, envoybustest.KeptForwardedSubject(nextRole)
					} else {
						expire(t, rig.client, role, kept)
						expire(t, rig.client, nextRole, nextCopy)
					}
					last := lastNotice(t, rig, lastSubject)

					passExpiries(t, outbox)

					if got := roleAttempts(t, rig.database, post); !slices.Equal(got, []roleAttempt{want}) {
						t.Fatalf("the attempts of the copy kept for a role of %d bytes are %+v, want %+v", len(role), got, want)
					}
					if got := roleAttempts(t, rig.database, next); !slices.Equal(got, []roleAttempt{wantNext}) {
						t.Fatalf("the attempts of the next copy are %+v, want %+v", got, wantNext)
					}
					if at := cursor(t, rig.database); at != int64(last) {
						t.Fatalf("the notices' cursor is %d, want it at the next notice's sequence %d", at, last)
					}
					wantRoles := map[string]string{carried.envelope: wantKey, queued.envelope: nextRole}
					if roles := keptRecordRoles(t, rig.database, forwarded); !maps.Equal(roles, wantRoles) {
						t.Fatalf("the records hold the roles %v, want %v: a role of %d bytes recorded as itself is %t",
							roles, wantRoles, len(role), length.itself)
					}
				})
			}
		}
	}
}

// The record of a copy kept for a role keeps the first end and the first forward recorded for it,
// under the whole role where PostgreSQL takes the key that holds it, and under the role's digest
// where it refuses that key. A copy kept for a role of 1,500 bytes has its end recorded under the
// whole role, as this release and the release before record it: a repeat that names three hours
// answers the two hours recorded first, a read finds them, and no row stands under the digest; rows
// under the digest beside the rows under the whole role change no read. A copy kept for a role of
// 2,645 bytes of random text, whose whole key PostgreSQL refuses (which the case checks first), has
// its end recorded under the digest, and its repeat and its read keep two hours too. A forward of
// each keeps its first holder alike. With every role longer than 1,024 bytes recorded as its digest
// and read by it first, the repeat of the 1,500-byte role's end records three hours under the
// digest and answers them.
func TestAKeptDeliverysRecordKeepsItsFirstEndAndForwardUnderTheWholeRoleOrItsDigest(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name    string
		bytes   int
		refused bool
	}{
		{"a role whose whole key PostgreSQL takes", 1500, false},
		{"a role whose whole key PostgreSQL refuses", 2645, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newRoleRig(t)
			role := randomRole(t, tc.bytes)
			seedIssue(t, rig.database, "T-1", nil)
			post := seedRolePost(t, rig.database, listenerwire.DispatchPostMessage, role)
			copyOf := store.KeptDeliveryCopy{EnvelopeID: strings.Repeat("e", 32), Role: role, PostKind: post.Kind, PostID: post.ID}
			inTx := func(step string, write func(tx pgx.Tx) error) {
				t.Helper()
				tx, err := rig.database.Pool.Begin(ctx)
				if err != nil {
					t.Fatalf("%s: begin: %v", step, err)
				}
				defer func() { _ = tx.Rollback(ctx) }()
				if err := write(tx); err != nil {
					t.Fatalf("%s: %v", step, err)
				}
				if err := tx.Commit(ctx); err != nil {
					t.Fatalf("%s: commit: %v", step, err)
				}
			}
			under, beside := "the whole role", "the digest"
			column, other := role, roleDigest(role)
			if tc.refused {
				under, beside = beside, under
				column, other = other, column
				refusesKeptDeliveryKey(t, rig.database, copyOf.EnvelopeID, role, post)
				inTx("record the first end", func(tx pgx.Tx) error {
					_, err := store.RecordKeptDeliveryExpiry(ctx, tx, copyOf, store.KeptDeliveryEnd{Cause: "expired", KeepFor: "2h0m0s"})
					return err
				})
			} else if _, err := rig.database.Pool.Exec(ctx, `
				insert into kept_delivery_expiries (envelope_id, role, post_kind, post_id, cause, keep_for)
				values ($1, $2, $3, $4, 'expired', '2h0m0s')
			`, copyOf.EnvelopeID, role, post.Kind, post.ID); err != nil {
				t.Fatalf("record the first end under the whole role, as both releases record it: %v", err)
			}
			var repeated store.KeptDeliveryEnd
			inTx("record the repeat", func(tx pgx.Tx) (err error) {
				repeated, err = store.RecordKeptDeliveryExpiry(ctx, tx, copyOf, store.KeptDeliveryEnd{Cause: "expired", KeepFor: "3h0m0s"})
				return err
			})
			if repeated.KeepFor != "2h0m0s" {
				t.Fatalf("the repeat of the copy's end answers %+v, want the keep time recorded first, 2h0m0s", repeated)
			}
			inTx("record the forwards", func(tx pgx.Tx) error {
				if err := store.RecordKeptDeliveryForward(ctx, tx, copyOf, "ses_first_holder"); err != nil {
					return err
				}
				return store.RecordKeptDeliveryForward(ctx, tx, copyOf, "ses_second_holder")
			})
			requireReads := func(step string) {
				t.Helper()
				inTx(step, func(tx pgx.Tx) error {
					end, found, err := store.ReadKeptDeliveryExpiry(ctx, tx, copyOf)
					if err != nil {
						return err
					}
					if !found || end.KeepFor != "2h0m0s" {
						t.Fatalf("%s: the read of the copy's end found %t with %+v, want the keep time recorded first, 2h0m0s", step, found, end)
					}
					session, forwarded, err := store.ReadKeptDeliveryForward(ctx, tx, copyOf)
					if err != nil {
						return err
					}
					if !forwarded || session != "ses_first_holder" {
						t.Fatalf("%s: the read of the copy's forward found %t with %q, want the holder recorded first", step, forwarded, session)
					}
					return nil
				})
			}
			requireReads("the reads of the recorded rows")
			for _, table := range []string{"kept_delivery_expiries", "kept_delivery_forwards"} {
				var rows, besideRows int
				if err := rig.database.Pool.QueryRow(ctx, `
					select count(*) filter (where role = $2), count(*) filter (where role = $3)
					from `+table+` where envelope_id = $1
				`, copyOf.EnvelopeID, column, other).Scan(&rows, &besideRows); err != nil || rows != 1 || besideRows != 0 {
					t.Fatalf("%s holds %d rows of the copy under %s and %d under %s (%v), want 1 and 0", table, rows, under, besideRows, beside, err)
				}
			}
			if tc.refused {
				return
			}
			if _, err := rig.database.Pool.Exec(ctx, `
				insert into kept_delivery_expiries (envelope_id, role, post_kind, post_id, cause, keep_for)
				values ($1, $2, $3, $4, 'expired', '3h0m0s')
			`, copyOf.EnvelopeID, other, post.Kind, post.ID); err != nil {
				t.Fatalf("record another end under the digest: %v", err)
			}
			if _, err := rig.database.Pool.Exec(ctx, `
				insert into kept_delivery_forwards (envelope_id, role, post_kind, post_id, session_id)
				values ($1, $2, $3, $4, 'ses_under_the_digest')
			`, copyOf.EnvelopeID, other, post.Kind, post.ID); err != nil {
				t.Fatalf("record another forward under the digest: %v", err)
			}
			requireReads("the reads beside rows under the digest")
		})
	}
}

func refusesRoleCopyExpiryKey(t *testing.T, database *store.Store, eventID int64, role string) {
	t.Helper()
	_, err := database.Pool.Exec(context.Background(), `
		insert into outbox_role_copy_expiries (event_id, role, keep_attempt, copy_sequence, dedupe_key, kept_at, dropped_at)
		values ($1, $2, 1, 1, 'control', now(), now())
	`, eventID, role)
	if pgErr := (*pgconn.PgError)(nil); !errors.As(err, &pgErr) || pgErr.Code != pgerrcode.ProgramLimitExceeded {
		t.Fatalf("control: the key of an event copy's expiry record for a role of %d bytes of random text is written with %v, want SQLSTATE %s",
			len(role), err, pgerrcode.ProgramLimitExceeded)
	}
}

// An expiry notice of an outbox event's copy whose record PostgreSQL refuses is passed over, and
// holds no later notice back. outbox_role_copy_expiries keys the whole role, which the re-keep of
// the event publishes to, and PostgreSQL refuses that key for a role of 2,800 bytes of random text
// (more than 2704 bytes, SQLSTATE 54000, which the test checks first). The notice of one event's
// copy kept for such a role comes first, then the notice of another event's copy kept for a short
// role. One pass records nothing for the long role and keeps nothing again on its lane, records the
// later expiry and keeps that event again, and moves the cursor past both notices. The first
// event's delivery state names the long role's topic among its destinations. With the record
// written outside a savepoint, the refusal ends the pass's transaction: the cursor stays before the
// long role's notice, and the later expiry is not recorded.
func TestAnEventCopysExpiryNoticeWhoseRecordPostgreSQLRefusesHoldsNoLaterNoticeBack(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const role, first = "expiry-after-a-refused-record", "expiry-before-a-refused-record"
	long := randomRole(t, 2800)
	rig.silent(t, contracts.RoleTopicPrefix+role)
	rig.silent(t, contracts.RoleTopicPrefix+first)
	refused := rig.routedEvent(t, "T-1", first, model.Actor{Kind: "user", ID: "alice"})
	later := rig.routedEvent(t, "T-2", role, model.Actor{Kind: "user", ID: "alice"})
	outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
	outbox.scan(ctx, unfenced{})
	firstLane, lane := keptLane(t, rig.client, first), keptLane(t, rig.client, role)
	if len(firstLane) != 1 || len(lane) != 1 {
		t.Fatalf("the kept lanes of roles %s and %s hold %d and %d copies, want the scan's one each", first, role, len(firstLane), len(lane))
	}
	if tag, err := rig.database.Pool.Exec(ctx, `
		update event_delivery_state set published_destinations = array_append(published_destinations, $2)
		where id = $1
	`, refused.ID, contracts.RoleTopicPrefix+long); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("name the long role's topic among event %d's destinations: %v %v", refused.ID, tag, err)
	}
	refusesRoleCopyExpiryKey(t, rig.database, refused.ID, long)
	planted, err := rig.client.JS().Publish(envoybustest.KeptRoleSubject(long), firstLane[0].Data)
	if err != nil {
		t.Fatalf("store event %d's copy on the long role's kept lane: %v", refused.ID, err)
	}
	notice := expiryNoticeOf(t, first, firstLane[0])
	notice.Role, notice.Sequence = long, planted.Sequence
	if err := rig.client.PublishKeptCopyExpiry(ctx, notice); err != nil {
		t.Fatalf("store the notice of the long role's copy: %v", err)
	}
	expire(t, rig.client, role, lane[0])
	last := lastNotice(t, rig, envoybustest.KeptExpiredSubject(role))

	outbox.passKeptExpiries(ctx, unfenced{})

	if rows := expiryRows(t, rig.database, refused.ID, long); len(rows) != 0 {
		t.Fatalf("the outbox recorded %+v for the long role, want nothing", rows)
	}
	if copies := keptLane(t, rig.client, long); len(copies) != 1 {
		t.Fatalf("the long role's kept lane holds %d copies, want only the planted one: the event is not kept again for it", len(copies))
	}
	if rows := expiryRows(t, rig.database, later.ID, role); len(rows) != 1 || rows[0].attempt != 1 || !rows[0].settled ||
		rows[0].outcome == nil || *rows[0].outcome != expiryKept {
		t.Fatalf("event %d's expiries are %+v, want attempt 1 settled with the copy kept again", later.ID, rows)
	}
	if copies := keptLane(t, rig.client, role); len(copies) != 2 {
		t.Fatalf("role %s's kept lane holds %d copies, want the first and its keep again", role, len(copies))
	}
	if at := expiryCursor(t, rig.database); at != int64(last) {
		t.Fatalf("the expiry cursor is %d, want it at the later notice's sequence %d, past both notices", at, last)
	}
}

// The bounds that the outbox holds the identities of a kept copy's notice to are the longest that
// Envoy mints for such a copy. An envelope id of contracts.MessageEnvelope, which gives each
// delivery for a role its envelope, is id.New's 32 hexadecimal digits, and events.EnvelopeEventID,
// an outbox event's envelope id and dedupe key, is no longer. The dedupe key of the last attempt
// of a comment's mention of a role of native.RoleMaxBytes in its longest mode is
// keptDedupeKeyMaxBytes, and a message's key is shorter. A mint that grew past a bound would have
// its notices passed over.
func TestTheBoundsOnAKeptNoticesIdentitiesAreTheLongestEnvoyMints(t *testing.T) {
	minted := contracts.MessageEnvelope(contracts.Message{Source: "dispatch", Text: "For the role."},
		contracts.RoleTopicPrefix+"reviewer", envoybustest.PublishDedupePrefix+uuid.NewString())
	if len(minted.EventID) != keptEnvelopeIDMaxBytes {
		t.Errorf("a delivery's envelope id %q is %d bytes, want the bound, %d", minted.EventID, len(minted.EventID), keptEnvelopeIDMaxBytes)
	}
	for _, id := range []int64{math.MinInt64, math.MaxInt64} {
		if outboxID := events.EnvelopeEventID(id); len(outboxID) > keptEnvelopeIDMaxBytes {
			t.Errorf("an outbox event's envelope id and dedupe key %q is %d bytes, past the bound, %d", outboxID, len(outboxID), keptEnvelopeIDMaxBytes)
		}
	}
	longest := envoybustest.PublishDedupePrefix + model.CommentMentionIdempotencyKey(uuid.NewString(), "role:"+strings.Repeat("r", native.RoleMaxBytes), "steer", math.MaxInt)
	if len(longest) != keptDedupeKeyMaxBytes {
		t.Errorf("the dedupe key of a comment's mention of the longest role is %d bytes, want the bound, %d", len(longest), keptDedupeKeyMaxBytes)
	}
	for _, mode := range []string{"btw", "aside", "steer"} {
		if key := envoybustest.PublishDedupePrefix + model.MessageIdempotencyKey(uuid.NewString(), mode); len(key) > keptDedupeKeyMaxBytes {
			t.Errorf("a message's dedupe key %q is %d bytes, past the bound, %d", key, len(key), keptDedupeKeyMaxBytes)
		}
	}
}

// A kept notice's dedupe key may be longer than a btree entry holds (keptDedupeKeyMaxBytes is
// above 2704 bytes), since no index holds one. Of the tables with a dedupe_key column, which
// outbox_role_copy_expiries is, where the expiry of an outbox event's copy records the notice's
// key, no index names the column, and a row whose key is random text of the bound's length is
// stored. Each such table's indexes are listed, so a listing that reads no index fails, as does an
// index that names the column, or PostgreSQL's refusal of a key of the bound (SQLSTATE 54000).
func TestNoIndexHoldsAKeptNoticesDedupeKey(t *testing.T) {
	rig := newRoleRig(t)
	ctx := context.Background()
	rows, err := rig.database.Pool.Query(ctx, `
		select c.table_name, coalesce(string_agg(pg_get_indexdef(i.indexrelid), '; '), '')
		from information_schema.columns c
		left join pg_index i on i.indrelid = format('%I.%I', c.table_schema, c.table_name)::regclass
		where c.table_schema = 'public' and c.column_name = 'dedupe_key'
		group by c.table_name order by c.table_name`)
	if err != nil {
		t.Fatalf("list the indexes of the tables with a dedupe_key column: %v", err)
	}
	defer rows.Close()
	indexes := map[string]string{}
	for rows.Next() {
		var table, definitions string
		if err := rows.Scan(&table, &definitions); err != nil {
			t.Fatalf("read the indexes of a table with a dedupe_key column: %v", err)
		}
		indexes[table] = definitions
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("list the indexes of the tables with a dedupe_key column: %v", err)
	}
	if _, listed := indexes["outbox_role_copy_expiries"]; !listed {
		t.Fatalf("the tables with a dedupe_key column are %v, want outbox_role_copy_expiries among them", indexes)
	}
	for table, definitions := range indexes {
		if definitions == "" {
			t.Errorf("table %s lists no index, want its key's index at least: the listing does not read its indexes", table)
		}
		if strings.Contains(definitions, "dedupe_key") {
			t.Errorf("an index of table %s names its dedupe key: %s", table, definitions)
		}
	}
	key := envoybustest.PublishDedupePrefix + incompressible(t, keptDedupeKeyMaxBytes-len(envoybustest.PublishDedupePrefix))
	if _, err := rig.database.Pool.Exec(ctx, `
		insert into outbox_role_copy_expiries (event_id, role, keep_attempt, copy_sequence, dedupe_key, kept_at, dropped_at)
		values (1, 'kept-delivery-longest-key', 1, 1, $1, now(), now())
	`, key); err != nil {
		t.Fatalf("store a dedupe key of %d bytes of random text: %v", len(key), err)
	}
}

// A listener of another release can write an expiry notice's keep_for empty, null or as no string,
// though this release's encoding omits an empty one and writes a string. Only a notice that holds
// no keep_for was kept for the listener's default window of one hour: an empty, a null, or a
// keep_for that is no string (a number of seconds, a list) names no keep time that a read takes,
// so its copy's keep time is recorded as unknown (store.KeptDeliveryUnknown) and its attempts'
// error names no keep time. With an empty keep_for read as none, the empty and the null rows are
// worded "for one hour" and record 1h0m0s; with a keep_for that is no string refused at its
// decode, the notice is passed over and its attempts stay queued.
func TestAnExpiryNoticeWhoseKeepForIsEmptyOrNullIsWordedWithNoKeepTime(t *testing.T) {
	for _, kind := range keptDeliveryKinds {
		role := "kept-delivery-empty-keep-" + kind.post
		for _, tc := range []struct {
			name     string
			keepFor  string
			failure  string
			recorded string
		}{
			{"no keep_for", "", hourEndedFailure(role), "1h0m0s"},
			{"an empty keep_for", `""`, unknownKeepEndedFailure(role), store.KeptDeliveryUnknown},
			{"a null keep_for", `null`, unknownKeepEndedFailure(role), store.KeptDeliveryUnknown},
			{"a keep_for of 7200, a number", `7200`, unknownKeepEndedFailure(role), store.KeptDeliveryUnknown},
			{"a keep_for that is a list", `["2h0m0s"]`, unknownKeepEndedFailure(role), store.KeptDeliveryUnknown},
		} {
			t.Run(kind.post+", "+tc.name, func(t *testing.T) {
				rig := newRoleRig(t)
				seedIssue(t, rig.database, "T-1", nil)
				post := seedRolePost(t, rig.database, kind.post, role)
				kept := keepDelivery(t, rig, role, post)
				carried := roleAttempt{
					attempt: 1, delivery: "aside", session: sqlNull, envelope: envelopeOf(t, kept).EventID,
					state: model.DeliveryStateQueued, failure: sqlNull, expiryEnvelope: sqlNull,
				}
				seedRoleAttempts(t, rig.database, post, role, carried)
				outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
				notice := expiryNoticeOf(t, role, kept)
				data, err := json.Marshal(notice)
				if err != nil {
					t.Fatal(err)
				}
				if strings.Contains(string(data), `"keep_for"`) {
					t.Fatalf("the notice of a copy kept for the default window encodes a keep_for: %s", data)
				}
				if tc.keepFor != "" {
					data = append(data[:len(data)-1], `,"keep_for":`+tc.keepFor+`}`...)
				}
				if _, err := rig.client.JS().Publish(envoybustest.KeptExpiredSubject(role), data, natsgo.MsgId(envoybustest.KeptExpiryMsgID(role, kept.Sequence))); err != nil {
					t.Fatalf("store the expiry notice %s: %v", data, err)
				}

				passExpiries(t, outbox)

				if got, want := roleAttempts(t, rig.database, post), []roleAttempt{expiredAttemptWith(carried, tc.failure)}; !slices.Equal(got, want) {
					t.Fatalf("the attempts of the copy whose notice is %s are %+v, want %+v", data, got, want)
				}
				if got := keptDeliveryKeepTimes(t, rig.database)[carried.envelope]; got != tc.recorded {
					t.Fatalf("the keep time recorded with the end of the copy whose notice is %s is %q, want %q", data, got, tc.recorded)
				}
			})
		}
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
					attempt: 1, delivery: "aside", session: sqlNull, envelope: envelopeOf(t, homeCopy).EventID,
					state: model.DeliveryStateQueued, failure: sqlNull, expiryEnvelope: sqlNull,
				}
				seedRoleAttempts(t, rig.database, post, home, carried)
				forgerCopy := keepDelivery(t, rig, forger, post)
				standing := []roleAttempt{carried}
				if kind.post == listenerwire.DispatchPostComment {
					mentioned := roleAttempt{
						attempt: 2, delivery: "aside", session: sqlNull, envelope: envelopeOf(t, forgerCopy).EventID,
						state: model.DeliveryStateQueued, failure: sqlNull, expiryEnvelope: sqlNull,
					}
					seedRoleAttempts(t, rig.database, post, forger, mentioned)
					standing = append(standing, mentioned)
				}
				var forged envoybustest.KeptCopyExpiry
				var forgedEnds []keptDeliveryExpiryRow
				if tc.carriesEnvelope {
					forged = expiryNoticeOf(t, forger, keepCopy(t, rig, forger, envelopeOf(t, homeCopy)))
					if kind.post == listenerwire.DispatchPostComment {
						forgedEnds = []keptDeliveryExpiryRow{{envelope: carried.envelope, role: forger, kind: kind.post, post: post.ID, cause: listenerwire.KeptExpiryCauseExpired}}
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

				want := append([]roleAttempt{expiredAttempt(carried, home)}, standing[1:]...)
				checkKeptDeliverySettled(t, rig, subscription, post, home, want, []roleAttempt{carried})
				wantEnds := append([]keptDeliveryExpiryRow{{envelope: carried.envelope, role: home, kind: kind.post, post: post.ID, cause: listenerwire.KeptExpiryCauseExpired}}, forgedEnds...)
				if ends := keptDeliveryExpiryRows(t, rig.database); !slices.Equal(ends, wantEnds) {
					t.Fatalf("the recorded ends of kept deliveries are %+v, want the real notice's and no other role's settled, %+v", ends, wantEnds)
				}
			})
		}
	}
}

func TestARecordOfAKeptDeliverysEndIsPrunedOnceItIsPastItsRetention(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const role = "kept-delivery-pruned"
	outbox := holding(t, rig.deps())
	recent := keptDeliveryExpiryRow{envelope: "recorded-72-hours-ago", role: role, kind: listenerwire.DispatchPostMessage, post: uuid.NewString()}
	for _, row := range []struct {
		end   keptDeliveryExpiryRow
		hours int
	}{
		{keptDeliveryExpiryRow{envelope: "recorded-74-hours-ago", role: role, kind: listenerwire.DispatchPostComment, post: uuid.NewString()}, 74},
		{recent, 72},
	} {
		if _, err := rig.database.Pool.Exec(ctx, `
			insert into kept_delivery_expiries (envelope_id, role, post_kind, post_id, recorded_at)
			values ($1, $2, $3, $4, now() - make_interval(hours => $5))
		`, row.end.envelope, row.end.role, row.end.kind, row.end.post, row.hours); err != nil {
			t.Fatalf("record the end of the copy %s %d hours ago: %v", row.end.envelope, row.hours, err)
		}
	}

	passExpiries(t, outbox)

	if ends := keptDeliveryExpiryRows(t, rig.database); !slices.Equal(ends, []keptDeliveryExpiryRow{recent}) {
		t.Fatalf("the recorded ends of kept deliveries are %+v, want only the one recorded inside the retention, %+v", ends, recent)
	}
}
