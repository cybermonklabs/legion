//go:build testhooks

package rest_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func keptReceipts(kind, state, failure string) string {
	if kind == listenerwire.DispatchPostComment {
		return state + "/" + failure + "//"
	}
	return state + "/" + failure
}

// The outbox settles the attempts of a kept delivery's copy that are queued when the listener's
// notice that the copy ended is read, and the notice can be read before the relay records the
// attempt queued: the send's report waits on a transaction of its own, so the attempt is still
// pending and the notice settles nothing. The outbox records the end of the copy under the post's
// owner lock, and the relay's settle, which takes the same lock, reads it before it writes queued
// (settleRelayIntent, keptDeliveryEnded) and settles the attempt and its intent failed instead,
// with the error that says why the copy ended, its envelope cleared and its receipt saying the
// same, so the attempt ends settled in either order, for a comment and for a message alike. A
// confirmed forward of that copy read by the outbox later settles it sent to the confirming
// session. A notice that names another role's copy, or another copy, is no record of this
// attempt's, and the attempt is queued as ever. With the check taken away, every row ends queued,
// and every row that expects the attempt failed fails.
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
	hourEnded := "The listener deferred the message for one hour, and no live session was the holder of role:" + role + " in that time."
	for _, kind := range []string{listenerwire.DispatchPostComment, listenerwire.DispatchPostMessage} {
		for _, tc := range []struct {
			name                       string
			recordRole, recordEnvelope string
			end                        store.KeptDeliveryEnd
			want                       string
		}{
			{"the outbox has read no notice", "", "", store.KeptDeliveryEnd{}, ""},
			{"the outbox read the notice that the copy's hour ended", role, envelope,
				store.KeptDeliveryEnd{Cause: "expired"}, hourEnded},
			{"the outbox read a notice of an earlier listener, with no cause", role, envelope,
				store.KeptDeliveryEnd{}, hourEnded},
			{"the outbox read the notice that the holder does not advertise the mode", role, envelope,
				store.KeptDeliveryEnd{Cause: "delivery_mode", Mode: "aside"},
				"The listener deferred the message, and the session that is now the holder of role:" + role + " does not advertise the delivery mode aside."},
			{"the outbox read a delivery mode notice that names no mode", role, envelope,
				store.KeptDeliveryEnd{Cause: "delivery_mode"},
				"The listener deferred the message, and the session that is now the holder of role:" + role + " does not advertise the delivery mode steer."},
			{"the outbox read the notice of a key conflict", role, envelope,
				store.KeptDeliveryEnd{Cause: "key_conflict"},
				"The listener deferred the message, and did not forward it to the holder of role:" + role + ": the Envoy hub already stores a message for another role under its id."},
			{"the outbox read the notice that the copy is too large for the bus", role, envelope,
				store.KeptDeliveryEnd{Cause: "too_large"},
				"The listener deferred the message, and did not forward it to the holder of role:" + role + ": with the header that names where it was first published, the message is too large for the message bus."},
			{"the outbox read the notice that the copy's forward may have reached the holder", role, envelope,
				store.KeptDeliveryEnd{ForwardUnconfirmed: true, Cause: "expired"},
				"The listener deferred the message, and its forward to the holder of role:" + role + " was not confirmed. " + contracts.KeptForwardUnconfirmedCause},
			{"the notice is another role's", another, envelope, store.KeptDeliveryEnd{ForwardUnconfirmed: true}, ""},
			{"the notice is another copy's", role, "another-envelope", store.KeptDeliveryEnd{ForwardUnconfirmed: true}, ""},
		} {
			t.Run(kind+", "+tc.name, func(t *testing.T) {
				ctx := context.Background()
				attempt := testserver.SeedKeptAttempt(t, s, database, issue.Key, kind, "role:"+role)
				if tc.recordRole != "" {
					tx, err := database.Pool.Begin(ctx)
					if err != nil {
						t.Fatalf("begin the outbox's record: %v", err)
					}
					defer tx.Rollback(ctx)
					end := store.KeptDeliveryCopy{EnvelopeID: tc.recordEnvelope, Role: tc.recordRole, PostKind: kind, PostID: attempt.Post.ID}
					if err := store.RecordKeptDeliveryExpiry(ctx, tx, end, tc.end); err != nil {
						t.Fatalf("record the end of the copy: %v", err)
					}
					if err := tx.Commit(ctx); err != nil {
						t.Fatalf("commit the outbox's record: %v", err)
					}
				}
				reported := envelope
				settledAs, err := attempt.Settle(*api.NewSendOutcomeForTest(api.SendOutcomeFieldsForTest{EnvelopeID: &reported, Queued: true}))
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
					if settledAs != model.IntentFailed || state != model.DeliveryStateFailed || failure == nil || *failure != want ||
						kept != nil || receipts != keptReceipts(kind, model.DeliveryStateFailed, want) {
						t.Fatalf("the attempt settled %q, is %q with error %v and envelope %v, receipts %q; want it failed with %q, no envelope and a receipt that says so",
							settledAs, state, failure, kept, receipts, want)
					}
					forwardExpiredKeptAttempt(t, deps, copies, attempt.Post, attempt.Read, role, envelope)
					state, failure, kept, receipts = attempt.Read()
					wantReceipts := keptReceipts(kind, model.DeliveryStateFailed, want) + " | " + keptReceipts(kind, model.DeliveryStateSent, "")
					if kind == listenerwire.DispatchPostComment {
						wantReceipts += "ses_later_confirmed_holder"
					}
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
				if settledAs != model.IntentQueued || state != model.DeliveryStateQueued || failure != nil ||
					kept == nil || *kept != envelope || receipts != keptReceipts(kind, model.DeliveryStateQueued, "") {
					t.Fatalf("the attempt settled %q, is %q with error %v and envelope %v, receipts %q; want it queued under %q",
						settledAs, state, failure, kept, receipts, envelope)
				}
			})
		}
	}
}

func keptAttemptSession(t *testing.T, database *store.Store, post listenerwire.DispatchPost) string {
	t.Helper()
	query := `select coalesce(session_id, '') from comment_deliveries where comment_id = $1 and attempt = 1`
	if post.Kind == listenerwire.DispatchPostMessage {
		query = `select session_id from message_deliveries where message_id = $1 and attempt = 1`
	}
	var session string
	if err := database.Pool.QueryRow(context.Background(), query, post.ID).Scan(&session); err != nil {
		t.Fatalf("read %s %s's attempt's session: %v", post.Kind, post.ID, err)
	}
	return session
}

func keptAttemptExpiryEnvelope(t *testing.T, database *store.Store, post listenerwire.DispatchPost) *string {
	t.Helper()
	query := `select kept_expiry_envelope_id from comment_deliveries where comment_id = $1 and attempt = 1`
	if post.Kind == listenerwire.DispatchPostMessage {
		query = `select kept_expiry_envelope_id from message_deliveries where message_id = $1 and attempt = 1`
	}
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

// The outbox settles the attempts of a kept delivery's copy that are queued when the listener's
// notice that the copy reached the role's session is read, and the notice can be read before the
// API records the attempt queued: the role's holder can claim the role and take the copy while the
// send's report waits on a transaction of its own. The outbox records the forward under the post's
// owner lock, and the API's settle, which takes the same lock, reads it before it writes queued
// (settleRelayIntent, keptDeliveryEnded) and settles the attempt sent to that session instead,
// its envelope kept, its receipt saying the same and the session a node of the graph store, so the
// attempt ends delivered in either order, for a comment and for a message alike. A copy recorded
// as forwarded and as ended is the session's. A forward of another role's copy, or of another copy,
// is no record of this attempt's, and the attempt is queued as ever. With the check taken away,
// every row ends queued, and the two rows that expect the attempt sent fail.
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
			t.Run(kind+", "+tc.name, func(t *testing.T) {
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
					if err := store.RecordKeptDeliveryExpiry(ctx, tx, forwarded, store.KeptDeliveryEnd{ForwardUnconfirmed: true}); err != nil {
						t.Fatalf("record the end of the copy: %v", err)
					}
				}
				if err := tx.Commit(ctx); err != nil {
					t.Fatalf("commit the outbox's record: %v", err)
				}
				reported := envelope
				settledAs, err := attempt.Settle(*api.NewSendOutcomeForTest(api.SendOutcomeFieldsForTest{EnvelopeID: &reported, Queued: true}))
				if err != nil {
					t.Fatalf("settle the attempt: %v", err)
				}
				state, failure, kept, receipts := attempt.Read()
				if provenance := keptAttemptExpiryEnvelope(t, database, attempt.Post); provenance != nil {
					t.Fatalf("an attempt not failed by expiry records private expiry copy %q", *provenance)
				}
				session := keptAttemptSession(t, database, attempt.Post)
				if !tc.sent {
					if settledAs != model.DeliveryStateQueued || state != model.DeliveryStateQueued || session != "" || failure != nil ||
						kept == nil || *kept != envelope || receipts != keptReceipts(kind, model.DeliveryStateQueued, "") {
						t.Fatalf("the attempt settled %q, is %q for session %q with error %v and envelope %v, receipts %q; want it queued under %q for no session",
							settledAs, state, session, failure, kept, receipts, envelope)
					}
					return
				}
				wantReceipts := keptReceipts(kind, model.DeliveryStateSent, "")
				if kind == listenerwire.DispatchPostComment {
					wantReceipts += holder
				}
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
