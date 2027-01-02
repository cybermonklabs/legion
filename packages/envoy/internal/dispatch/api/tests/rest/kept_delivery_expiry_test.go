//go:build testhooks

package rest_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func keptReceipts(state, failure string) string {
	return state + "/" + failure + "//"
}

// The outbox settles the attempts of a kept delivery's copy that are queued when the listener's
// notice that the copy ended is read, and the notice can be read before the relay records the
// attempt queued: the send's report waits on a transaction of its own, so the attempt is still
// pending and the notice settles nothing. The outbox records the end of the copy under the post's
// owner lock, and the relay's settle, which takes the same lock, reads it before it writes queued
// (settleRelayIntent, keptDeliveryEnded) and settles the attempt and its intent failed instead,
// with the error that says why the copy ended, its envelope cleared and its receipt saying the
// same, so the attempt ends settled in either order, for a comment and for a message alike. The
// error of a copy no session took names the keep time recorded with its end, as the outbox's own
// settle does: one hour for a notice that named none, which the outbox records as the listener's
// hour, 1h0m0s, and no keep time for a record from before Dispatch recorded keep times, or one whose
// keep time no read takes, which the outbox records as unknown (store.KeptDeliveryUnknown). A cause
// the outbox records as unknown reads as the end of the copy's keep time. The error of each other
// cause names none, whatever the record holds. A confirmed forward of that copy read by the outbox
// later settles it sent to the confirming session. A notice that names another role's copy, or
// another copy, is no record of this attempt's, and the attempt is queued as ever. An attempt the
// relay records sent, where Envoy had handed the post to the role's holder and took it back when
// that one gave the role up, ends failed with the account that no read of it was recorded
// (rolesend.UnreadCause) whatever the record holds, and a confirmed forward recovers it alike; an
// attempt that no record names stays sent. With the check taken away, every row ends as the send
// reported, queued or sent, and every row that expects the attempt failed fails; with the
// keep time taken away, every error of a copy no session took names one hour, and the rows of the
// other keep times fail. The kind that the end was recorded under decides nothing: an end can name
// the post as a message where its attempt is a comment's.
func TestAKeptDeliverysAttemptSettledAfterTheNoticeOfItsCopyWasReadEndsFailed(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A delivery kept for a role", "before")
	s := testserver.DirectServer(deps)
	_, url := testnats.Start(t)
	copies, err := envoybustest.ConnectOwningStream([]string{url})
	if err != nil {
		t.Fatalf("connect the copies' stream: %v", err)
	}
	testcleanup.Add(t, copies.Close)
	const (
		role     = "legion-kept-planner"
		another  = "legion-kept-other"
		envelope = "kept-copy-envelope"
	)
	otherKind := map[string]string{
		listenerwire.DispatchPostComment: listenerwire.DispatchPostMessage,
		listenerwire.DispatchPostMessage: listenerwire.DispatchPostComment,
	}
	keptFor := func(words string) string {
		return "The listener deferred the message for " + words + ", and no live session was the holder of role:" + role + " in that time."
	}
	hourEnded := keptFor("one hour")
	serviceEnded := "The role service deferred the message for 72 hours, and no live session was the holder of role:" + role + " in that time."
	unknownKeep := "The listener deferred the message. No live session was the holder of role:" + role + " before the message expired."
	deliveryMode := func(mode string) string {
		return "The listener deferred the message, and the session that is now the holder of role:" + role + " does not advertise the delivery mode " + mode + "."
	}
	keyConflict := "The listener deferred the message, and did not forward it to the holder of role:" + role + ": the Envoy hub already stores a message for another role under its id."
	tooLarge := "The listener deferred the message, and did not forward it to the holder of role:" + role + ": with the header that names where it was first published, the message is too large for the message bus."
	unconfirmed := "The listener deferred the message, and its forward to the holder of role:" + role + " was not confirmed. " + contracts.KeptForwardUnconfirmedCause
	outcomes := []struct {
		name          string
		queued        bool
		intent, state string
	}{
		{"kept", true, model.IntentQueued, model.DeliveryStateQueued},
		{"sent to the holder", false, model.IntentSent, model.DeliveryStateSent},
	}
	for _, kind := range []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} {
		for _, outcome := range outcomes {
			for _, tc := range []struct {
				name                       string
				recordRole, recordEnvelope string
				recordKind                 string
				end                        store.KeptDeliveryEnd
				beforeKeepTimes            bool
				want                       string
			}{
				{"the outbox has read no notice", "", "", "", store.KeptDeliveryEnd{}, false, ""},
				{"the outbox read a notice that names no keep time, which it records as the listener's hour", role, envelope, kind,
					store.KeptDeliveryEnd{Cause: "expired", KeepFor: "1h0m0s"}, false, hourEnded},
				{"the outbox read a notice of an earlier listener, with no cause", role, envelope, kind,
					store.KeptDeliveryEnd{KeepFor: "1h0m0s"}, false, hourEnded},
				{"the outbox read the notice that the two hours its copy was kept for ended", role, envelope, kind,
					store.KeptDeliveryEnd{Cause: "expired", KeepFor: "2h0m0s"}, false, keptFor("two hours")},
				{"the outbox read the notice that the three hours its copy was kept for ended", role, envelope, kind,
					store.KeptDeliveryEnd{Cause: "expired", KeepFor: "3h0m0s"}, false, keptFor("three hours")},
				{"the outbox read the notice that the one minute its copy was kept for ended", role, envelope, kind,
					store.KeptDeliveryEnd{Cause: "expired", KeepFor: "1m0s"}, false, keptFor("one minute")},
				{"the outbox read the notice that the thirteen minutes its copy was kept for ended", role, envelope, kind,
					store.KeptDeliveryEnd{Cause: "expired", KeepFor: "13m0s"}, false, keptFor("thirteen minutes")},
				{"the outbox read the notice that the 90 minutes its copy was kept for ended", role, envelope, kind,
					store.KeptDeliveryEnd{Cause: "expired", KeepFor: "1h30m0s"}, false, keptFor("90 minutes")},
				{"the outbox read the role service's notice, which names no keep time and which it records as the service's 72 hours", role, envelope, kind,
					store.KeptDeliveryEnd{Cause: "expired", KeepFor: model.RoleServiceKeepFor.String()}, false, serviceEnded},
				{"the outbox read a notice that names a keep time no read takes", role, envelope, kind,
					store.KeptDeliveryEnd{Cause: "expired", KeepFor: store.KeptDeliveryUnknown}, false, unknownKeep},
				{"the outbox read a notice that names a cause this release does not know", role, envelope, kind,
					store.KeptDeliveryEnd{Cause: store.KeptDeliveryUnknown, KeepFor: "2h0m0s"}, false, keptFor("two hours")},
				{"the outbox recorded the copy's end before Dispatch recorded keep times", role, envelope, kind,
					store.KeptDeliveryEnd{Cause: "expired"}, true, unknownKeep},
				{"the outbox recorded the end of an earlier listener's copy, with no cause, before Dispatch recorded keep times", role, envelope, kind,
					store.KeptDeliveryEnd{}, true, unknownKeep},
				{"the outbox read the notice that the holder does not advertise the mode", role, envelope, kind,
					store.KeptDeliveryEnd{Cause: "delivery_mode", Mode: "aside"}, false, deliveryMode("aside")},
				{"the outbox read a delivery mode notice that names no mode", role, envelope, kind,
					store.KeptDeliveryEnd{Cause: "delivery_mode"}, false, deliveryMode("steer")},
				{"the outbox read the notice that the holder does not advertise the mode of a copy kept for two hours", role, envelope, kind,
					store.KeptDeliveryEnd{Cause: "delivery_mode", Mode: "aside", KeepFor: "2h0m0s"}, false, deliveryMode("aside")},
				{"the outbox recorded that the holder does not advertise the mode before Dispatch recorded keep times", role, envelope, kind,
					store.KeptDeliveryEnd{Cause: "delivery_mode", Mode: "aside"}, true, deliveryMode("aside")},
				{"the outbox read the notice of a key conflict", role, envelope, kind,
					store.KeptDeliveryEnd{Cause: "key_conflict"}, false, keyConflict},
				{"the outbox read the notice of a key conflict of a copy kept for three hours", role, envelope, kind,
					store.KeptDeliveryEnd{Cause: "key_conflict", KeepFor: "3h0m0s"}, false, keyConflict},
				{"the outbox recorded a key conflict before Dispatch recorded keep times", role, envelope, kind,
					store.KeptDeliveryEnd{Cause: "key_conflict"}, true, keyConflict},
				{"the outbox read the notice that the copy is too large for the bus", role, envelope, kind,
					store.KeptDeliveryEnd{Cause: "too_large"}, false, tooLarge},
				{"the outbox read the notice that a copy kept for 90 minutes is too large for the bus", role, envelope, kind,
					store.KeptDeliveryEnd{Cause: "too_large", KeepFor: "1h30m0s"}, false, tooLarge},
				{"the outbox recorded that the copy is too large for the bus before Dispatch recorded keep times", role, envelope, kind,
					store.KeptDeliveryEnd{Cause: "too_large"}, true, tooLarge},
				{"the outbox read the notice that the copy's forward may have reached the holder", role, envelope, kind,
					store.KeptDeliveryEnd{ForwardUnconfirmed: true, Cause: "expired"}, false, unconfirmed},
				{"the outbox read the notice that the forward of a copy kept for two hours may have reached the holder", role, envelope, kind,
					store.KeptDeliveryEnd{ForwardUnconfirmed: true, Cause: "expired", KeepFor: "2h0m0s"}, false, unconfirmed},
				{"the outbox recorded that the copy's forward may have reached the holder before Dispatch recorded keep times", role, envelope, kind,
					store.KeptDeliveryEnd{ForwardUnconfirmed: true, Cause: "expired"}, true, unconfirmed},
				{"the outbox recorded the end under the post's other kind", role, envelope, otherKind[kind],
					store.KeptDeliveryEnd{ForwardUnconfirmed: true, Cause: "expired"}, false, unconfirmed},
				{"the notice is another role's", another, envelope, kind, store.KeptDeliveryEnd{ForwardUnconfirmed: true}, false, ""},
				{"the notice is another copy's", role, "another-envelope", kind, store.KeptDeliveryEnd{ForwardUnconfirmed: true}, false, ""},
			} {
				t.Run(kind+", "+outcome.name+", "+tc.name, func(t *testing.T) {
					ctx := context.Background()
					attempt := testserver.SeedKeptAttempt(t, s, database, issue.Key, kind, "role:"+role)
					if tc.recordRole != "" {
						tx, err := database.Pool.Begin(ctx)
						if err != nil {
							t.Fatalf("begin the outbox's record: %v", err)
						}
						defer tx.Rollback(ctx)
						end := store.KeptDeliveryCopy{EnvelopeID: tc.recordEnvelope, Role: tc.recordRole, PostKind: tc.recordKind, PostID: attempt.Post.ID}
						if _, err := store.RecordKeptDeliveryExpiry(ctx, tx, end, tc.end); err != nil {
							t.Fatalf("record the end of the copy: %v", err)
						}
						if tc.beforeKeepTimes {
							if _, err := tx.Exec(ctx, `
								update kept_delivery_expiries set keep_for = null
								where envelope_id = $1 and role = $2 and post_kind = $3 and post_id = $4
							`, end.EnvelopeID, end.Role, end.PostKind, end.PostID); err != nil {
								t.Fatalf("clear the keep time recorded with the end of the copy: %v", err)
							}
						}
						if err := tx.Commit(ctx); err != nil {
							t.Fatalf("commit the outbox's record: %v", err)
						}
					}
					reported := envelope
					settledAs, err := attempt.Settle(*conversations.NewSendOutcomeForTest(conversations.SendOutcomeFieldsForTest{EnvelopeID: &reported, Queued: outcome.queued}))
					if err != nil {
						t.Fatalf("settle the attempt: %v", err)
					}
					state, failure, kept, receipts := attempt.Read()
					provenance := keptAttemptExpiryEnvelope(t, database, attempt.Post)
					if tc.want != "" {
						if provenance == nil || *provenance != envelope {
							t.Fatalf("the expiry failure's private copy is %v, want %q for a later confirmed forward", provenance, envelope)
						}
					} else if provenance != nil {
						t.Fatalf("an attempt not failed by expiry records private expiry copy %q", *provenance)
					}
					if tc.want != "" {
						want := tc.want
						if !outcome.queued {
							want = rolesend.UnreadCause
						}
						if settledAs != model.IntentFailed || state != model.DeliveryStateFailed || failure == nil || *failure != want ||
							kept != nil || receipts != keptReceipts(model.DeliveryStateFailed, want) {
							t.Fatalf("the attempt settled %q, is %q with error %v and envelope %v, receipts %q; want it failed with %q, no envelope and a receipt that says so",
								settledAs, state, failure, kept, receipts, want)
						}
						forwardExpiredKeptAttempt(t, deps, copies, attempt.Post, attempt.Read, role, envelope)
						state, failure, kept, receipts = attempt.Read()
						wantReceipts := keptReceipts(model.DeliveryStateFailed, want) + " | " + keptReceipts(model.DeliveryStateSent, "") + "ses_later_confirmed_holder"
						if state != model.DeliveryStateSent || failure != nil || kept == nil || *kept != envelope ||
							keptAttemptSession(t, database, attempt.Post) != "ses_later_confirmed_holder" || receipts != wantReceipts {
							t.Fatalf("after confirmation the attempt is %q with error %v and envelope %v, receipts %q; want sent to the confirmed holder under %q, receipts %q",
								state, failure, kept, receipts, envelope, wantReceipts)
						}
						if provenance := keptAttemptExpiryEnvelope(t, database, attempt.Post); provenance != nil {
							t.Fatalf("the recovered attempt retains private expiry copy %q", *provenance)
						}
						return
					}
					if settledAs != outcome.intent || state != outcome.state || failure != nil ||
						kept == nil || *kept != envelope || receipts != keptReceipts(outcome.state, "") {
						t.Fatalf("the attempt settled %q, is %q with error %v and envelope %v, receipts %q; want it %s under %q",
							settledAs, state, failure, kept, receipts, outcome.state, envelope)
					}
				})
			}
		}
	}
}

func keptAttemptSession(t *testing.T, database *store.Store, post listenerwire.DispatchPost) string {
	t.Helper()
	query := `select coalesce(session_id, '') from comment_deliveries where comment_id = $1 and attempt = 1`
	var session string
	if err := database.Pool.QueryRow(context.Background(), query, post.ID).Scan(&session); err != nil {
		t.Fatalf("read %s %s's attempt's session: %v", post.Kind, post.ID, err)
	}
	return session
}

func keptAttemptExpiryEnvelope(t *testing.T, database *store.Store, post listenerwire.DispatchPost) *string {
	t.Helper()
	query := `select kept_expiry_envelope_id from comment_deliveries where comment_id = $1 and attempt = 1`
	var envelope *string
	if err := database.Pool.QueryRow(context.Background(), query, post.ID).Scan(&envelope); err != nil {
		t.Fatalf("read %s %s's private expiry copy: %v", post.Kind, post.ID, err)
	}
	return envelope
}

func forwardExpiredKeptAttempt(t *testing.T, deps core.Deps, client *envoybustest.Client, post listenerwire.DispatchPost,
	read func() (string, *string, *string, string), role, envelope string,
) {
	t.Helper()
	item := contracts.MessageEnvelope(contracts.Message{Source: "dispatch", Text: "For the role."},
		contracts.RoleTopicPrefix+role, envoybustest.PublishDedupePrefix+post.ID)
	item.EventID, item.SourceEventID = envelope, envoybustest.DispatchPostEventID(post)
	data, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	ack, err := client.JS().Publish(envoybustest.KeptRoleSubject(role), data, natsgo.MsgId(envoybustest.KeptMsgID(item.DedupeKey, role)))
	if err != nil {
		t.Fatalf("store the copy that later reached the holder: %v", err)
	}
	stored, err := client.NextStoredMessage(t.Context(), envoybustest.KeptRoleSubject(role), ack.Sequence)
	if err != nil {
		t.Fatalf("read the stored copy: %v", err)
	}
	if err := client.PublishKeptCopyForwarded(t.Context(), envoybustest.KeptCopyForwarded{
		NoticedCopy: envoybustest.NoticedCopy{
			EventID: envelope, SourceEventID: item.SourceEventID, Role: role, DedupeKey: item.DedupeKey,
			Sequence: stored.Sequence, KeptAt: stored.Time.UnixMilli(),
		},
		Session: "ses_later_confirmed_holder", ForwardedAt: time.Now().UnixMilli(),
	}); err != nil {
		t.Fatalf("store the confirmed forward notice: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		outbox.New(outbox.Deps{
			Store: deps.Store, Publisher: client, Broker: deps.Events,
			Listen: deps.Store.Pool.Listener, KeptLanes: client,
		}).Run(ctx)
	}()
	defer func() {
		cancel()
		testwait.Receive(t, "the confirming outbox to stop", stopped)
	}()
	testwait.Eventually(t, "the API's expiry failure to recover through the outbox", func() bool {
		state, _, _, _ := read()
		return state == model.DeliveryStateSent
	})
}

func expireKeptAttemptThroughTheOutbox(t *testing.T, deps core.Deps, s *api.ServerForTest, client *envoybustest.Client, database *store.Store,
	post listenerwire.DispatchPost, role, envelope string, notice envoybustest.KeptCopyExpiry,
) string {
	t.Helper()
	item := contracts.MessageEnvelope(contracts.Message{Source: "dispatch", Text: "For the role."},
		contracts.RoleTopicPrefix+role, envoybustest.PublishDedupePrefix+post.ID)
	item.EventID, item.SourceEventID = envelope, envoybustest.DispatchPostEventID(post)
	data, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	msgID := envoybustest.KeptMsgID(item.DedupeKey, role)
	ack, err := client.JS().Publish(envoybustest.KeptRoleSubject(role), data, natsgo.MsgId(msgID))
	if err != nil {
		t.Fatalf("store the copy whose notice the outbox reads first: %v", err)
	}
	stored, err := client.NextStoredMessage(t.Context(), envoybustest.KeptRoleSubject(role), ack.Sequence)
	if err != nil {
		t.Fatalf("read the stored copy: %v", err)
	}
	notice.NoticedCopy = envoybustest.NoticedCopy{
		EventID: envelope, SourceEventID: item.SourceEventID, Role: role, DedupeKey: item.DedupeKey,
		Sequence: stored.Sequence, KeptAt: stored.Time.UnixMilli(),
	}
	notice.Attempt = envoybustest.KeptCopyAttempt(stored.MsgID, item.DedupeKey, role)
	notice.DroppedAt = time.Now().UnixMilli()
	if err := client.PublishKeptCopyExpiry(t.Context(), notice); err != nil {
		t.Fatalf("store the expiry notice: %v", err)
	}
	noticed, err := client.LastStoredMessage(t.Context(), envoybustest.KeptExpiredSubject(role))
	if err != nil {
		t.Fatalf("read the stored expiry notice: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		outbox.New(outbox.Deps{
			Store: deps.Store, Publisher: client, Broker: deps.Events,
			Listen: deps.Store.Pool.Listener, KeptLanes: client,
			Undelivered: api.ServerBackgroundForTest(s).Undelivered,
		}).Run(ctx)
	}()
	defer func() {
		cancel()
		testwait.Receive(t, "the outbox that read the notice to stop", stopped)
	}()
	testwait.Eventually(t, "the outbox to read the expiry notice", func() bool {
		var cursor int64
		err := database.Pool.QueryRow(context.Background(), `select coalesce(max(sequence), 0) from outbox_kept_expiry_cursor`).Scan(&cursor)
		return err == nil && cursor >= int64(noticed.Sequence)
	})
	var recorded *string
	if err := database.Pool.QueryRow(context.Background(), `
		select keep_for from kept_delivery_expiries
		where envelope_id = $1 and role = $2 and post_kind = $3 and post_id = $4
	`, envelope, role, post.Kind, post.ID).Scan(&recorded); err != nil {
		t.Fatalf("read the recorded end of the copy: %v", err)
	}
	if recorded == nil {
		return "<null>"
	}
	return *recorded
}

// A copy's end is recorded once, and a repeated notice of the copy, which can name another keep
// time, cause or mode than the first, changes none of them: the row keeps the first it recorded
// (store.RecordKeptDeliveryExpiry). Only a forward that may have reached the holder is added, and a
// row recorded before Dispatch recorded keep times takes the repeat's keep time. The attempt's
// error is worded by the row, whichever comes first: the send's report, so the outbox settles the
// queued attempt when it reads the repeat (settleKeptDelivery in internal/dispatch/outbox), or the
// repeat, so the relay's settle reads the row (keptDeliveryEnded). The first end is recorded as
// the outbox records it, before the repeat. With the outbox's settle worded by the repeat instead of
// the row, every row of the send's report first whose repeat words its end otherwise fails, and
// the rows of the repeat first pass. A first end that names no cause is recorded as expired, and a
// first end that names no mode keeps none, so the error names the attempt's own mode, steer. With
// the repeat's cause or mode taking a first end's none, both orders of those two rows fail.
func TestARepeatedNoticeOfAKeptDeliveryIsWordedByItsFirstRecordedEndInEitherOrder(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A delivery kept for a role whose end repeats", "before")
	s := testserver.DirectServer(deps)
	_, url := testnats.Start(t)
	copies, err := envoybustest.ConnectOwningStream([]string{url})
	if err != nil {
		t.Fatalf("connect the copies' stream: %v", err)
	}
	testcleanup.Add(t, copies.Close)
	const role = "legion-kept-repeated"
	keptFor := func(words string) string {
		return "The listener deferred the message for " + words + ", and no live session was the holder of role:" + role + " in that time."
	}
	deliveryMode := func(mode string) string {
		return "The listener deferred the message, and the session that is now the holder of role:" + role + " does not advertise the delivery mode " + mode + "."
	}
	keyConflict := "The listener deferred the message, and did not forward it to the holder of role:" + role + ": the Envoy hub already stores a message for another role under its id."
	unconfirmed := "The listener deferred the message, and its forward to the holder of role:" + role + " was not confirmed. " + contracts.KeptForwardUnconfirmedCause
	rows := []struct {
		name            string
		first           store.KeptDeliveryEnd
		beforeKeepTimes bool
		repeat          envoybustest.KeptCopyExpiry
		recorded        string
		want            string
	}{
		{"the hour, then two hours", store.KeptDeliveryEnd{Cause: "expired", KeepFor: "1h0m0s"}, false,
			envoybustest.KeptCopyExpiry{Cause: "expired", KeepFor: "2h0m0s"}, "1h0m0s", keptFor("one hour")},
		{"two hours, then a notice that names no keep time", store.KeptDeliveryEnd{Cause: "expired", KeepFor: "2h0m0s"}, false,
			envoybustest.KeptCopyExpiry{Cause: "expired"}, "2h0m0s", keptFor("two hours")},
		{"an end recorded before Dispatch recorded keep times, then two hours", store.KeptDeliveryEnd{Cause: "expired"}, true,
			envoybustest.KeptCopyExpiry{Cause: "expired", KeepFor: "2h0m0s"}, "2h0m0s", keptFor("two hours")},
		{"a key conflict, then the end of two hours", store.KeptDeliveryEnd{Cause: "key_conflict", KeepFor: "1h0m0s"}, false,
			envoybustest.KeptCopyExpiry{Cause: "expired", KeepFor: "2h0m0s"}, "1h0m0s", keyConflict},
		{"the end of two hours, then a key conflict", store.KeptDeliveryEnd{Cause: "expired", KeepFor: "2h0m0s"}, false,
			envoybustest.KeptCopyExpiry{Cause: "key_conflict", KeepFor: "1h0m0s"}, "2h0m0s", keptFor("two hours")},
		{"the holder does not advertise aside, then steer", store.KeptDeliveryEnd{Cause: "delivery_mode", Mode: "aside", KeepFor: "1h0m0s"}, false,
			envoybustest.KeptCopyExpiry{Cause: "delivery_mode", Mode: "steer"}, "1h0m0s", deliveryMode("aside")},
		{"a notice that names no cause, then a key conflict", store.KeptDeliveryEnd{KeepFor: "1h0m0s"}, false,
			envoybustest.KeptCopyExpiry{Cause: "key_conflict", KeepFor: "1h0m0s"}, "1h0m0s", keptFor("one hour")},
		{"the holder does not advertise a mode the notice does not name, then aside", store.KeptDeliveryEnd{Cause: "delivery_mode", KeepFor: "1h0m0s"}, false,
			envoybustest.KeptCopyExpiry{Cause: "delivery_mode", Mode: "aside"}, "1h0m0s", deliveryMode("steer")},
		{"a forward not confirmed, then the end of two hours", store.KeptDeliveryEnd{ForwardUnconfirmed: true, Cause: "expired", KeepFor: "1h0m0s"}, false,
			envoybustest.KeptCopyExpiry{Cause: "expired", KeepFor: "2h0m0s"}, "1h0m0s", unconfirmed},
		{"the end of two hours, then a forward not confirmed", store.KeptDeliveryEnd{Cause: "expired", KeepFor: "2h0m0s"}, false,
			envoybustest.KeptCopyExpiry{ForwardUnconfirmed: true, Cause: "expired", KeepFor: "2h0m0s"}, "2h0m0s", unconfirmed},
	}
	for _, kind := range []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} {
		for o, order := range []string{"the send reports first", "the repeat comes first"} {
			for i, tc := range rows {
				t.Run(kind+", "+order+", "+tc.name, func(t *testing.T) {
					ctx := context.Background()
					attempt := testserver.SeedKeptAttempt(t, s, database, issue.Key, kind, "role:"+role)
					envelope := fmt.Sprintf("kept-repeated-%s-%d-%d", kind, o, i)
					reported := envelope
					settle := func() string {
						t.Helper()
						settledAs, err := attempt.Settle(*conversations.NewSendOutcomeForTest(conversations.SendOutcomeFieldsForTest{EnvelopeID: &reported, Queued: true}))
						if err != nil {
							t.Fatalf("settle the attempt: %v", err)
						}
						return settledAs
					}
					recordFirst := func() {
						t.Helper()
						tx, err := database.Pool.Begin(ctx)
						if err != nil {
							t.Fatalf("begin the record of the first end: %v", err)
						}
						defer tx.Rollback(ctx)
						ended := store.KeptDeliveryCopy{EnvelopeID: envelope, Role: role, PostKind: kind, PostID: attempt.Post.ID}
						if _, err := store.RecordKeptDeliveryExpiry(ctx, tx, ended, tc.first); err != nil {
							t.Fatalf("record the first end of the copy: %v", err)
						}
						if tc.beforeKeepTimes {
							if _, err := tx.Exec(ctx, `
								update kept_delivery_expiries set keep_for = null
								where envelope_id = $1 and role = $2 and post_kind = $3 and post_id = $4
							`, ended.EnvelopeID, ended.Role, ended.PostKind, ended.PostID); err != nil {
								t.Fatalf("clear the keep time recorded with the first end of the copy: %v", err)
							}
						}
						if err := tx.Commit(ctx); err != nil {
							t.Fatalf("commit the record of the first end: %v", err)
						}
					}
					repeat := func() {
						t.Helper()
						if recorded := expireKeptAttemptThroughTheOutbox(t, deps, s, copies, database, attempt.Post, role, envelope, tc.repeat); recorded != tc.recorded {
							t.Fatalf("after the repeat the copy's end holds the keep time %q, want %q", recorded, tc.recorded)
						}
					}
					wantReceipts := keptReceipts(model.DeliveryStateFailed, tc.want)
					if order == "the send reports first" {
						if settledAs := settle(); settledAs != model.IntentQueued {
							t.Fatalf("the send's report settled the attempt %q, want it queued before the notices", settledAs)
						}
						recordFirst()
						repeat()
						wantReceipts = keptReceipts(model.DeliveryStateQueued, "") + " | " + wantReceipts
					} else {
						recordFirst()
						repeat()
						if settledAs := settle(); settledAs != model.IntentFailed {
							t.Fatalf("the send's report settled the attempt %q, want it failed by the copy's recorded end", settledAs)
						}
					}
					state, failure, kept, receipts := attempt.Read()
					if state != model.DeliveryStateFailed || failure == nil || *failure != tc.want || kept != nil || receipts != wantReceipts {
						t.Fatalf("the attempt is %q with error %v and envelope %v, receipts %q; want it failed with %q, no envelope and receipts %q",
							state, failure, kept, receipts, tc.want, wantReceipts)
					}
					if expiry := keptAttemptExpiryEnvelope(t, database, attempt.Post); expiry == nil || *expiry != envelope {
						t.Fatalf("the failed attempt's expired copy is %v, want %q", expiry, envelope)
					}
				})
			}
		}
	}
}

// A copy kept for a long role whose first end stands under the whole role keeps that end when this
// release reads a repeated notice of the copy, whichever comes first: the send's report, so the
// outbox settles the queued attempt by the end its record answers (settleKeptDelivery in
// internal/dispatch/outbox), or the repeat, so the relay's settle reads the end
// (keptDeliveryEnded). Both releases record the end of a copy kept for a role whose key PostgreSQL
// takes under the whole role (store.RecordKeptDeliveryExpiry), here a role of 1,500 bytes, so the
// repeat finds the first row. A forward not confirmed, recorded as the release before records it,
// with no cause and no keep time, keeps its warning after a repeat that names no forward; an end of
// two hours keeps its two hours after a repeat of three. With every role longer than 1,024 bytes
// recorded and read under its digest first, the repeat records its own end under the digest, and
// each row fails in both orders: the warning is lost, and the three hours replace the two.
func TestARepeatedNoticeOfALongRolesKeptDeliveryKeepsTheEndRecordedUnderTheWholeRoleInEitherOrder(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A delivery kept for a long role whose end repeats", "before")
	s := testserver.DirectServer(deps)
	_, url := testnats.Start(t)
	copies, err := envoybustest.ConnectOwningStream([]string{url})
	if err != nil {
		t.Fatalf("connect the copies' stream: %v", err)
	}
	testcleanup.Add(t, copies.Close)
	role := strings.Repeat("kept-long-role-", 100)
	unconfirmed := "The listener deferred the message, and its forward to the holder of role:" + role + " was not confirmed. " + contracts.KeptForwardUnconfirmedCause
	twoHours := "The listener deferred the message for two hours, and no live session was the holder of role:" + role + " in that time."
	rows := []struct {
		name     string
		first    string
		repeat   envoybustest.KeptCopyExpiry
		recorded string
		want     string
	}{
		{"a forward not confirmed, as the release before records it, then the end of two hours", `
			insert into kept_delivery_expiries (envelope_id, role, post_kind, post_id, forward_unconfirmed)
			values ($1, $2, $3, $4, true)
		`, envoybustest.KeptCopyExpiry{Cause: "expired", KeepFor: "2h0m0s"}, "2h0m0s", unconfirmed},
		{"the end of two hours, then three hours", `
			insert into kept_delivery_expiries (envelope_id, role, post_kind, post_id, cause, keep_for)
			values ($1, $2, $3, $4, 'expired', '2h0m0s')
		`, envoybustest.KeptCopyExpiry{Cause: "expired", KeepFor: "3h0m0s"}, "2h0m0s", twoHours},
	}
	for _, kind := range []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} {
		for o, order := range []string{"the send reports first", "the repeat comes first"} {
			for i, tc := range rows {
				t.Run(kind+", "+order+", "+tc.name, func(t *testing.T) {
					attempt := testserver.SeedKeptAttempt(t, s, database, issue.Key, kind, "role:"+role)
					envelope := fmt.Sprintf("kept-long-role-%s-%d-%d", kind, o, i)
					reported := envelope
					settle := func() string {
						t.Helper()
						settledAs, err := attempt.Settle(*conversations.NewSendOutcomeForTest(conversations.SendOutcomeFieldsForTest{EnvelopeID: &reported, Queued: true}))
						if err != nil {
							t.Fatalf("settle the attempt: %v", err)
						}
						return settledAs
					}
					recordFirst := func() {
						t.Helper()
						if _, err := database.Pool.Exec(context.Background(), tc.first, envelope, role, kind, attempt.Post.ID); err != nil {
							t.Fatalf("record the first end of the copy under the whole role: %v", err)
						}
					}
					var recorded string
					repeat := func() {
						t.Helper()
						recorded = expireKeptAttemptThroughTheOutbox(t, deps, s, copies, database, attempt.Post, role, envelope, tc.repeat)
					}
					wantReceipts := keptReceipts(model.DeliveryStateFailed, tc.want)
					if order == "the send reports first" {
						if settledAs := settle(); settledAs != model.IntentQueued {
							t.Fatalf("the send's report settled the attempt %q, want it queued before the notices", settledAs)
						}
						recordFirst()
						repeat()
						wantReceipts = keptReceipts(model.DeliveryStateQueued, "") + " | " + wantReceipts
					} else {
						recordFirst()
						repeat()
						if settledAs := settle(); settledAs != model.IntentFailed {
							t.Fatalf("the send's report settled the attempt %q, want it failed by the copy's recorded end", settledAs)
						}
					}
					state, failure, kept, receipts := attempt.Read()
					if state != model.DeliveryStateFailed || failure == nil || *failure != tc.want || kept != nil || receipts != wantReceipts {
						t.Fatalf("the attempt is %q with error %v and envelope %v, receipts %q; want it failed with %q, no envelope and receipts %q",
							state, failure, kept, receipts, tc.want, wantReceipts)
					}
					if recorded != tc.recorded {
						t.Fatalf("after the repeat the copy's row under the whole role holds the keep time %q, want %q", recorded, tc.recorded)
					}
					if expiry := keptAttemptExpiryEnvelope(t, database, attempt.Post); expiry == nil || *expiry != envelope {
						t.Fatalf("the failed attempt's expired copy is %v, want %q", expiry, envelope)
					}
				})
			}
		}
	}
}

// An attempt whose copy the listener kept for a role and no session took fails with an error that
// names the keep time the listener's notice named, whichever comes first: the send's report, so
// the outbox settles the queued attempt when it reads the notice (settleKeptDelivery in
// internal/dispatch/outbox), or the notice, so the outbox records the copy's end with its keep time
// and the relay's settle reads that record (keptDeliveryEnded). Both orders give the same
// sentence, compared whole. A notice that names no keep time is the listener's hour, which the
// outbox records; one whose keep time no read takes is recorded as unknown
// (store.KeptDeliveryUnknown), also one that holds a NUL, which PostgreSQL does not store, and the
// error names no keep time. A cause this release does not know, also one that holds a NUL, reads as
// the end of the keep time, and a mode that holds a NUL as no mode, so the error names the
// attempt's. The error of each other cause names none, whatever the keep time. With the keep time
// taken away from the error, every row of a keep time other than the hour fails in both orders;
// with the notice's text recorded as it is, every row of a NUL fails in both orders.
func TestAKeptDeliverysErrorNamesTheNoticesKeepTimeInEitherOrder(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A delivery kept for a role for a time", "before")
	s := testserver.DirectServer(deps)
	_, url := testnats.Start(t)
	copies, err := envoybustest.ConnectOwningStream([]string{url})
	if err != nil {
		t.Fatalf("connect the copies' stream: %v", err)
	}
	testcleanup.Add(t, copies.Close)
	const role = "legion-kept-reviewer"
	keptFor := func(words string) string {
		return "The listener deferred the message for " + words + ", and no live session was the holder of role:" + role + " in that time."
	}
	unknownKeep := "The listener deferred the message. No live session was the holder of role:" + role + " before the message expired."
	rows := []struct {
		name     string
		notice   envoybustest.KeptCopyExpiry
		recorded string
		want     string
	}{
		{"the notice names no keep time", envoybustest.KeptCopyExpiry{Cause: "expired"}, "1h0m0s", keptFor("one hour")},
		{"a notice of an earlier listener names no keep time and no cause", envoybustest.KeptCopyExpiry{}, "1h0m0s", keptFor("one hour")},
		{"the notice names the hour", envoybustest.KeptCopyExpiry{Cause: "expired", KeepFor: "1h0m0s"}, "1h0m0s", keptFor("one hour")},
		{"the notice names two hours", envoybustest.KeptCopyExpiry{Cause: "expired", KeepFor: "2h0m0s"}, "2h0m0s", keptFor("two hours")},
		{"the notice names three hours", envoybustest.KeptCopyExpiry{Cause: "expired", KeepFor: "3h0m0s"}, "3h0m0s", keptFor("three hours")},
		{"the notice names one minute", envoybustest.KeptCopyExpiry{Cause: "expired", KeepFor: "1m0s"}, "1m0s", keptFor("one minute")},
		{"the notice names thirteen minutes", envoybustest.KeptCopyExpiry{Cause: "expired", KeepFor: "13m0s"}, "13m0s", keptFor("thirteen minutes")},
		{"the notice names 90 minutes", envoybustest.KeptCopyExpiry{Cause: "expired", KeepFor: "1h30m0s"}, "1h30m0s", keptFor("90 minutes")},
		{"the notice names a keep time no read takes", envoybustest.KeptCopyExpiry{Cause: "expired", KeepFor: "4h0m0s"}, store.KeptDeliveryUnknown, unknownKeep},
		{"the notice names a keep time that holds a NUL", envoybustest.KeptCopyExpiry{Cause: "expired", KeepFor: "2h0m0s\x00"}, store.KeptDeliveryUnknown, unknownKeep},
		{"the notice names a cause this release does not know", envoybustest.KeptCopyExpiry{Cause: "lost_in_transit", KeepFor: "2h0m0s"}, "2h0m0s", keptFor("two hours")},
		{"the notice names a cause that holds a NUL", envoybustest.KeptCopyExpiry{Cause: "expired\x00", KeepFor: "13m0s"}, "13m0s", keptFor("thirteen minutes")},
		{"the notice says the forward of a copy kept for two hours may have reached the holder",
			envoybustest.KeptCopyExpiry{ForwardUnconfirmed: true, Cause: "expired", KeepFor: "2h0m0s"}, "2h0m0s",
			"The listener deferred the message, and its forward to the holder of role:" + role + " was not confirmed. " + contracts.KeptForwardUnconfirmedCause},
		{"the notice says the holder does not advertise the mode of a copy kept for three hours",
			envoybustest.KeptCopyExpiry{Cause: "delivery_mode", KeepFor: "3h0m0s"}, "3h0m0s",
			"The listener deferred the message, and the session that is now the holder of role:" + role + " does not advertise the delivery mode steer."},
		{"the notice says the holder does not advertise a mode that holds a NUL",
			envoybustest.KeptCopyExpiry{Cause: "delivery_mode", Mode: "aside\x00"}, "1h0m0s",
			"The listener deferred the message, and the session that is now the holder of role:" + role + " does not advertise the delivery mode steer."},
		{"the notice says the hub holds another role's message under the id of a copy whose keep time no read takes",
			envoybustest.KeptCopyExpiry{Cause: "key_conflict", KeepFor: "4h0m0s"}, store.KeptDeliveryUnknown,
			"The listener deferred the message, and did not forward it to the holder of role:" + role + ": the Envoy hub already stores a message for another role under its id."},
		{"the notice says a copy kept for 90 minutes is too large for the bus",
			envoybustest.KeptCopyExpiry{Cause: "too_large", KeepFor: "1h30m0s"}, "1h30m0s",
			"The listener deferred the message, and did not forward it to the holder of role:" + role + ": with the header that names where it was first published, the message is too large for the message bus."},
	}
	for _, kind := range []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} {
		for _, order := range []string{"the send reports first", "the notice comes first"} {
			for i, tc := range rows {
				t.Run(kind+", "+order+", "+tc.name, func(t *testing.T) {
					attempt := testserver.SeedKeptAttempt(t, s, database, issue.Key, kind, "role:"+role)
					envelope := fmt.Sprintf("kept-copy-envelope-%s-%d-%d", kind, len(order), i)
					reported := envelope
					settle := func() string {
						t.Helper()
						settledAs, err := attempt.Settle(*conversations.NewSendOutcomeForTest(conversations.SendOutcomeFieldsForTest{EnvelopeID: &reported, Queued: true}))
						if err != nil {
							t.Fatalf("settle the attempt: %v", err)
						}
						return settledAs
					}
					expire := func() {
						t.Helper()
						if recorded := expireKeptAttemptThroughTheOutbox(t, deps, s, copies, database, attempt.Post, role, envelope, tc.notice); recorded != tc.recorded {
							t.Fatalf("the outbox recorded the keep time %q with the copy's end, want %q", recorded, tc.recorded)
						}
					}
					wantReceipts := keptReceipts(model.DeliveryStateFailed, tc.want)
					if order == "the send reports first" {
						if settledAs := settle(); settledAs != model.IntentQueued {
							t.Fatalf("the send's report settled the attempt %q, want it queued before the notice", settledAs)
						}
						expire()
						wantReceipts = keptReceipts(model.DeliveryStateQueued, "") + " | " + wantReceipts
					} else {
						expire()
						if state, failure, kept, receipts := attempt.Read(); state != model.DeliveryStatePending || failure != nil || kept != nil || receipts != "" {
							t.Fatalf("before the relay's settle the attempt is %q with error %v and envelope %v, receipts %q; want it pending, as the outbox leaves it",
								state, failure, kept, receipts)
						}
						if settledAs := settle(); settledAs != model.IntentFailed {
							t.Fatalf("the send's report settled the attempt %q, want it failed by the copy's recorded end", settledAs)
						}
					}
					state, failure, kept, receipts := attempt.Read()
					if state != model.DeliveryStateFailed || failure == nil || *failure != tc.want || kept != nil || receipts != wantReceipts {
						t.Fatalf("the attempt is %q with error %v and envelope %v, receipts %q; want it failed with %q, no envelope and receipts %q",
							state, failure, kept, receipts, tc.want, wantReceipts)
					}
					if expiry := keptAttemptExpiryEnvelope(t, database, attempt.Post); expiry == nil || *expiry != envelope {
						t.Fatalf("the failed attempt's expired copy is %v, want %q", expiry, envelope)
					}
				})
			}
		}
	}
}

// The outbox settles the attempts of a kept delivery's copy that are queued when the listener's
// notice that the copy reached the role's session is read, and the notice can be read before the
// API records the attempt queued: the role's holder can claim the role and take the copy while the
// send's report waits on a transaction of its own. The outbox records the forward under the post's
// owner lock, and the API's settle, which takes the same lock, reads it before it writes queued
// (settleRelayIntent, keptDeliveryEnded) and settles the attempt sent to that session instead,
// its envelope kept, its receipt saying the same and the session a node of the graph store, so the
// attempt ends delivered in either order, for a comment and for a message alike. A copy recorded
// as forwarded and as ended is the session's. A forward of another role's copy, or of another copy,
// is no record of this attempt's, and the attempt is queued as ever. An attempt the relay records
// sent, to the holder Envoy handed the post to, stays sent as the send reported: a copy recorded as
// forwarded reached a session, so its end does not fail the attempt. With the check taken away,
// every row ends as the send reported, the two kept rows that expect the attempt sent fail, and the
// sent row of a copy recorded as forwarded and as ended fails.
func TestAKeptDeliverysAttemptSettledAfterItsForwardNoticeWasReadEndsSent(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A delivery kept for a role and forwarded", "before")
	s := testserver.DirectServer(deps)
	const (
		role     = "legion-forwarded-planner"
		another  = "legion-forwarded-other"
		envelope = "kept-forwarded-envelope"
		holder   = "ses_forwarded_holder"
	)
	for _, kind := range []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} {
		for _, outcome := range []struct {
			name   string
			queued bool
			state  string
		}{
			{"kept", true, model.DeliveryStateQueued},
			{"sent to the holder", false, model.DeliveryStateSent},
		} {
			for _, tc := range []struct {
				name                         string
				forwardRole, forwardEnvelope string
				ended                        bool
				sent                         bool
			}{
				{"the outbox read the notice that the copy reached the holder", role, envelope, false, true},
				{"the outbox read that notice and the copy's end", role, envelope, true, true},
				{"the notice is another role's", another, envelope, false, false},
				{"the notice is another copy's", role, "another-envelope", false, false},
			} {
				t.Run(kind+", "+outcome.name+", "+tc.name, func(t *testing.T) {
					ctx := context.Background()
					attempt := testserver.SeedKeptAttempt(t, s, database, issue.Key, kind, "role:"+role)
					tx, err := database.Pool.Begin(ctx)
					if err != nil {
						t.Fatalf("begin the outbox's record: %v", err)
					}
					defer tx.Rollback(ctx)
					forwarded := store.KeptDeliveryCopy{EnvelopeID: tc.forwardEnvelope, Role: tc.forwardRole, PostKind: kind, PostID: attempt.Post.ID}
					if err := store.RecordKeptDeliveryForward(ctx, tx, forwarded, holder); err != nil {
						t.Fatalf("record the forward of the copy: %v", err)
					}
					if tc.ended {
						if _, err := store.RecordKeptDeliveryExpiry(ctx, tx, forwarded, store.KeptDeliveryEnd{ForwardUnconfirmed: true}); err != nil {
							t.Fatalf("record the end of the copy: %v", err)
						}
					}
					if err := tx.Commit(ctx); err != nil {
						t.Fatalf("commit the outbox's record: %v", err)
					}
					reported := envelope
					settledAs, err := attempt.Settle(*conversations.NewSendOutcomeForTest(conversations.SendOutcomeFieldsForTest{EnvelopeID: &reported, Queued: outcome.queued}))
					if err != nil {
						t.Fatalf("settle the attempt: %v", err)
					}
					state, failure, kept, receipts := attempt.Read()
					if provenance := keptAttemptExpiryEnvelope(t, database, attempt.Post); provenance != nil {
						t.Fatalf("an attempt not failed by expiry records private expiry copy %q", *provenance)
					}
					session := keptAttemptSession(t, database, attempt.Post)
					if !tc.sent || !outcome.queued {
						if settledAs != outcome.state || state != outcome.state || session != "" || failure != nil ||
							kept == nil || *kept != envelope || receipts != keptReceipts(outcome.state, "") {
							t.Fatalf("the attempt settled %q, is %q for session %q with error %v and envelope %v, receipts %q; want it %s under %q for no session",
								settledAs, state, session, failure, kept, receipts, outcome.state, envelope)
						}
						return
					}
					wantReceipts := keptReceipts(model.DeliveryStateSent, "") + holder
					if settledAs != model.DeliveryStateSent || state != model.DeliveryStateSent || session != holder || failure != nil ||
						kept == nil || *kept != envelope || receipts != wantReceipts {
						t.Fatalf("the attempt settled %q, is %q for session %q with error %v and envelope %v, receipts %q; want it sent to %s under %q, receipts %q",
							settledAs, state, session, failure, kept, receipts, holder, envelope, wantReceipts)
					}
					var nodes int
					if err := database.Pool.QueryRow(ctx, `select count(*) from graph_nodes where kind = $1 and id = $2`,
						graphstore.KindSession, holder).Scan(&nodes); err != nil || nodes != 1 {
						t.Fatalf("the graph store holds %d nodes of session %s (%v), want the one a sent attempt reached", nodes, holder, err)
					}
				})
			}
		}
	}
}

func TestASettleWaitsForTheRecordOfTheEndOfItsKeptCopy(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "A delivery kept for a role", "before")
	const role, envelope = "legion-kept-planner", "kept-copy-envelope"
	attempt := testserver.SeedKeptAttempt(t, testserver.DirectServer(deps), database, issue.Key, listenerwire.DispatchPostComment, "role:"+role)
	ctx := testwait.Context(t)
	outbox, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the outbox's record: %v", err)
	}
	testcleanup.Add(t, func() { _ = outbox.Rollback(context.Background()) })
	end := store.KeptDeliveryCopy{EnvelopeID: envelope, Role: role, PostKind: attempt.Post.Kind, PostID: attempt.Post.ID}
	if _, err := store.RecordKeptDeliveryExpiry(ctx, outbox, end, store.KeptDeliveryEnd{}); err != nil {
		t.Fatalf("record the end of the copy: %v", err)
	}
	type answer struct {
		state string
		err   error
	}
	settled := make(chan answer, 1)
	go func() {
		reported := envelope
		state, err := attempt.Settle(*conversations.NewSendOutcomeForTest(conversations.SendOutcomeFieldsForTest{EnvelopeID: &reported, Queued: true}))
		settled <- answer{state, err}
	}()
	testwait.UntilBeforeAnswer(t, "the settle to queue behind the record of the end", "the settle", settled, func() (int, bool) {
		waiting, err := storetest.LockWaiters(ctx, outbox)
		if err != nil {
			t.Fatal(err)
		}
		return waiting, waiting == 1
	})
	if err := outbox.Commit(ctx); err != nil {
		t.Fatalf("commit the outbox's record: %v", err)
	}
	if got := testwait.Receive(t, "the settle", settled); got.err != nil || got.state != model.IntentFailed {
		t.Fatalf("the settle answered %+v, want the intent failed", got)
	}
	if state, failure, kept, _ := attempt.Read(); state != model.DeliveryStateFailed || failure == nil ||
		*failure != "The listener deferred the message. No live session was the holder of role:"+role+" before the message expired." || kept != nil {
		t.Errorf("the attempt is %q with error %v and envelope %v, want it failed as its copy ended, with no envelope", state, failure, kept)
	}
}
