package outbox

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
)

func forward(t *testing.T, client *envoybustest.Client, role, session string, stored envoybustest.StoredMessage) envoybustest.KeptCopyForwarded {
	t.Helper()
	item := envelopeOf(t, stored)
	notice := envoybustest.KeptCopyForwarded{
		NoticedCopy: envoybustest.NoticedCopy{
			EventID: item.EventID, SourceEventID: item.SourceEventID, Role: role,
			DedupeKey: item.DedupeKey, Sequence: stored.Sequence, KeptAt: stored.Time.UnixMilli(),
		},
		Session: session, ForwardedAt: time.Now().UnixMilli(),
	}
	if err := client.PublishKeptCopyForwarded(context.Background(), notice); err != nil {
		t.Fatalf("store the forward notice of role %s's copy at %d: %v", role, stored.Sequence, err)
	}
	return notice
}

func forwardCursor(t *testing.T, database *store.Store) int64 {
	t.Helper()
	var cursor int64
	if err := database.Pool.QueryRow(context.Background(), `select coalesce(max(forward_sequence), 0) from outbox_kept_expiry_cursor`).Scan(&cursor); err != nil {
		t.Fatalf("read the forward notices' cursor: %v", err)
	}
	return cursor
}

func forwardRecords(t *testing.T, database *store.Store) map[string]string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select envelope_id, session_id from kept_delivery_forwards`)
	if err != nil {
		t.Fatalf("read the forward records: %v", err)
	}
	defer rows.Close()
	found := map[string]string{}
	for rows.Next() {
		var envelope, session string
		if err := rows.Scan(&envelope, &session); err != nil {
			t.Fatalf("scan a forward record: %v", err)
		}
		found[envelope] = session
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the forward records: %v", err)
	}
	return found
}

func deliveredAttempt(attempt roleAttempt, session string) roleAttempt {
	attempt.state, attempt.session = model.DeliveryStateSent, session
	return attempt
}

func deliveredReceipt(post listenerwire.DispatchPost, role string, attempt roleAttempt, session string) any {
	if post.Kind == listenerwire.DispatchPostMessage {
		return model.MessageDeliveryEventPayload{
			MessageID: post.ID, Attempt: attempt.attempt, Delivery: attempt.delivery, Target: "role:" + role,
			SessionID: session, State: model.DeliveryStateSent,
		}
	}
	return model.CommentDeliveryEventPayload{
		CommentID: post.ID, Target: "role:" + role, Attempt: attempt.attempt, Delivery: attempt.delivery,
		SessionID: &session, State: model.DeliveryStateSent,
	}
}

func sessionNodes(t *testing.T, database *store.Store, session string) int {
	t.Helper()
	var nodes int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from graph_nodes where kind = $1 and id = $2`,
		graphstore.KindSession, session).Scan(&nodes); err != nil {
		t.Fatalf("count the nodes of session %s: %v", session, err)
	}
	return nodes
}

type unreadForwardNotices struct {
	KeptLaneReader
	unread bool
}

func (r *unreadForwardNotices) NextKeptMessage(ctx context.Context, subject string, after uint64, searched envoybustest.KeptSearch) (envoybustest.StoredMessage, envoybustest.KeptSearch, error) {
	if r.unread && subject == keptForwardNotices {
		return envoybustest.StoredMessage{}, searched, envoybustest.ErrUnavailable
	}
	return r.KeptLaneReader.NextKeptMessage(ctx, subject, after, searched)
}

type forwardReads struct {
	KeptLaneReader
	answered []uint64
}

func (r *forwardReads) NextKeptMessage(ctx context.Context, subject string, after uint64, searched envoybustest.KeptSearch) (envoybustest.StoredMessage, envoybustest.KeptSearch, error) {
	stored, crossed, err := r.KeptLaneReader.NextKeptMessage(ctx, subject, after, searched)
	if subject == keptForwardNotices && err == nil {
		r.answered = append(r.answered, stored.Sequence)
	}
	return stored, crossed, err
}

func TestTheForwardReadDoesNotGoOnFromTheExpiryReadsSearch(t *testing.T) {
	ctx := context.Background()
	lanes := startKeptLanes(t)
	rig := newRoleRigOn(t, lanes.reads.URL(), lanes.client, testnats.Connect(t, lanes.reads.URL()))
	reads := &forwardReads{KeptLaneReader: lanes.client}
	deps := rig.withIssueMessages(t, rig.deps())
	deps.KeptLanes = reads
	outbox := holding(t, deps)
	alice := model.Actor{Kind: "user", ID: "alice"}
	const forwardedFirst, expiredOne, expiredTwo, forwardedLast = "forward-search-first", "forward-search-expired-one", "forward-search-expired-two", "forward-search-last"
	routed := []string{forwardedFirst, expiredOne, expiredTwo, forwardedLast}
	for i, role := range routed {
		rig.routedEvent(t, "T-"+strconv.Itoa(i+1), role, alice)
	}
	outbox.scan(ctx, unfenced{})
	copies := map[string]envoybustest.StoredMessage{}
	for _, role := range routed {
		lane := keptLane(t, lanes.client, role)
		if len(lane) != 1 {
			t.Fatalf("role %s's lane holds %d copies, want the scan's one", role, len(lane))
		}
		copies[role] = lane[0]
	}
	forward(t, lanes.client, forwardedFirst, "ses_forward_search_first", copies[forwardedFirst])
	first, err := lanes.client.LastStoredMessage(ctx, envoybustest.KeptForwardedSubject(forwardedFirst))
	if err != nil {
		t.Fatalf("read back role %s's forward notice: %v", forwardedFirst, err)
	}
	expire(t, lanes.client, expiredOne, copies[expiredOne])
	expire(t, lanes.client, expiredTwo, copies[expiredTwo])
	forward(t, lanes.client, forwardedLast, "ses_forward_search_last", copies[forwardedLast])

	if _, failed := outbox.readKeptExpiries(ctx, unfenced{}); failed {
		t.Fatal("the expiry read failed")
	}
	outbox.readKeptForwards(ctx, unfenced{})
	if len(reads.answered) == 0 || reads.answered[0] != first.Sequence {
		t.Fatalf("the forward read answered the notices at %v, want role %s's at %d first, which the expiry read's search crossed", reads.answered, forwardedFirst, first.Sequence)
	}
}

// TestAKeptDeliverysForwardNoticeSettlesItsAttemptsDelivered holds a forward notice - a listener's
// walk forwarded the copy it kept of Dispatch's delivery of a post to the session that holds the
// role - to settling the attempt that copy carried sent to that session, under the copy's
// envelope, with no error and no kept_expiry_envelope_id, in each order the two notices of one
// copy are read in:
//
//   - the forward alone, which finds the attempt queued;
//   - the copy's expiry in one pass and its forward in a later one. Between them the attempt reads
//     failed with the expiry's error, no envelope, so the page offers Retry, and the copy's
//     envelope in kept_expiry_envelope_id, and the forward then settles it sent. This order runs
//     for each thing an expiry says: the end of the copy's hour, an earlier listener's notice with
//     no cause, a forward that may have reached the holder, a holder that does not advertise the
//     delivery mode, and a key conflict;
//   - the forward and then the expiry, which finds the attempt sent and changes nothing;
//   - both notices stored, forward first, with the pass's read of the forward notices failing
//     (unreadForwardNotices): the pass reports the failure, leaves the forward cursor where it
//     stood and settles the attempt failed by the expiry, and the next pass settles it sent.
//
// Each settle appends the comment.delivery or message.delivery receipt the API writes for that
// state, on the post's owner, by the outbox's own actor, published once its record has committed,
// and the sent one states the session's node in the graph store. The forward is recorded in
// kept_delivery_forwards and the forward notices' cursor moves past it. Beside the carried
// attempt, seven are left as they are in every order: one failed for another reason under the
// copy's envelope, one failed with the expiry's own words and no kept_expiry_envelope_id, one
// queued with a session pinned, one queued under another copy's envelope, one another copy's
// expiry failed, one a reply answered, and another role's. One more was sent to a session under
// the copy's envelope, and no reply records its read. The forward read first leaves it sent; the
// expiry read first fails it with rolesend.UnreadCause, and the forward then settles it sent to
// the forward's session, as TestAKeptDeliverysExpiryEndsTheSendToTheSessionThatHeldItsRole holds.
// Both notices read again from their cursors' starts settle nothing more and append nothing.
//
// Once for each kind, since neither depends on the order: a forward notice stored for another
// role, whose post holds no delivery to that role, is passed over, with only the cursor moved;
// and one whose copy no attempt records yet is recorded, for the API's settle to read
// (keptDeliveryEnded), and settles nothing.
func TestAKeptDeliverysForwardNoticeSettlesItsAttemptsDelivered(t *testing.T) {
	for _, kind := range keptDeliveryKinds {
		role := "kept-delivery-forwarded-" + kind.post
		hourEnded := hourEndedFailure(role)
		unconfirmed := "The listener deferred the message, and its forward to the holder of role:" + role + " was not confirmed. " +
			contracts.KeptForwardUnconfirmedCause
		deliveryMode := "The listener deferred the message, and the session that is now the holder of role:" + role +
			" does not advertise the delivery mode steer."
		keyConflict := "The listener deferred the message, and did not forward it to the holder of role:" + role +
			": the Envoy hub already stores a message for another role under its id."
		for _, tc := range []struct {
			name                      string
			expiryBefore, expiryAfter bool
			forwardReadFails          bool
			forwardUnconfirmed        bool
			cause, mode               string
			failure                   string
			receipts                  int
		}{
			{name: "forward only", receipts: 1},
			{name: "expiry then forward", expiryBefore: true, cause: listenerwire.KeptExpiryCauseExpired, failure: hourEnded, receipts: 4},
			{name: "forward then expiry", expiryAfter: true, cause: listenerwire.KeptExpiryCauseExpired, receipts: 1},
			{name: "forward read fails after expiry", expiryBefore: true, forwardReadFails: true,
				cause: listenerwire.KeptExpiryCauseExpired, failure: hourEnded, receipts: 4},
			{name: "expiry of an earlier listener, with no cause, then forward", expiryBefore: true, failure: hourEnded, receipts: 4},
			{name: "expiry whose forward may have reached the holder, then forward", expiryBefore: true,
				forwardUnconfirmed: true, cause: listenerwire.KeptExpiryCauseExpired, failure: unconfirmed, receipts: 4},
			{name: "delivery mode expiry then forward", expiryBefore: true,
				cause: listenerwire.KeptExpiryCauseDeliveryMode, mode: "steer", failure: deliveryMode, receipts: 4},
			{name: "key conflict expiry then forward", expiryBefore: true,
				cause: listenerwire.KeptExpiryCauseKeyConflict, failure: keyConflict, receipts: 4},
		} {
			t.Run(kind.post+"/"+tc.name, func(t *testing.T) {
				ctx := context.Background()
				rig := newRoleRig(t)
				const holder = "ses_kept_delivery_holder"
				seedIssue(t, rig.database, "T-1", nil)
				post := seedRolePost(t, rig.database, kind.post, role)
				kept := keepDelivery(t, rig, role, post)
				otherExpiredCopy := keepDelivery(t, rig, role, post)
				envelope := envelopeOf(t, kept).EventID
				carried := roleAttempt{attempt: 1, delivery: "aside", session: kind.unpinned, envelope: envelope, state: model.DeliveryStateQueued, failure: sqlNull, expiryEnvelope: sqlNull}
				failed := roleAttempt{attempt: 2, delivery: "aside", session: kind.unpinned, envelope: envelope, state: model.DeliveryStateFailed, failure: "an unrelated failure", expiryEnvelope: sqlNull}
				answered := roleAttempt{attempt: 3, delivery: "aside", session: "ses_answered", envelope: envelope, state: model.DeliveryStateSent, failure: sqlNull, expiryEnvelope: sqlNull}
				pinned := roleAttempt{attempt: 4, delivery: "aside", session: "ses_pinned", envelope: envelope, state: model.DeliveryStateQueued, failure: sqlNull, expiryEnvelope: sqlNull}
				another := roleAttempt{attempt: 5, delivery: "aside", session: kind.unpinned, envelope: "kept-another-copy", state: model.DeliveryStateQueued, failure: sqlNull, expiryEnvelope: sqlNull}
				expiryWords := roleAttempt{attempt: 6, delivery: "aside", session: kind.unpinned, envelope: sqlNull, state: model.DeliveryStateFailed, failure: hourEndedFailure(role), expiryEnvelope: sqlNull}
				otherFailed := roleAttempt{attempt: 7, delivery: "aside", session: kind.unpinned, envelope: envelopeOf(t, otherExpiredCopy).EventID, state: model.DeliveryStateQueued, failure: sqlNull, expiryEnvelope: sqlNull}
				replied := roleAttempt{attempt: 8, delivery: "aside", session: kind.unpinned, envelope: envelope, state: model.DeliveryStateQueued, failure: sqlNull, expiryEnvelope: sqlNull}
				seedRoleAttempts(t, rig.database, post, role, carried, failed, answered, pinned, another, expiryWords, otherFailed, replied)
				table, column := deliveryTable(post)
				reply := seedRolePost(t, rig.database, kind.post, role)
				if _, err := rig.database.Pool.Exec(ctx, `update `+table+` set reply_id = $2 where `+column+` = $1 and attempt = 8`, post.ID, reply.ID); err != nil {
					t.Fatalf("record the reply: %v", err)
				}
				const untouchedRole = "kept-delivery-untouched-role"
				untouchedPost := post
				if kind.post == listenerwire.DispatchPostMessage {
					untouchedPost = seedRolePost(t, rig.database, kind.post, untouchedRole)
				}
				untouched := roleAttempt{attempt: 9, delivery: "aside", session: kind.unpinned, envelope: envelope, state: model.DeliveryStateQueued, failure: sqlNull, expiryEnvelope: sqlNull}
				seedRoleAttempts(t, rig.database, untouchedPost, untouchedRole, untouched)
				deps := rig.withIssueMessages(t, rig.deps())
				reader := &unreadForwardNotices{KeptLaneReader: rig.client}
				deps.KeptLanes = reader
				outbox := holding(t, deps)
				expire(t, rig.client, role, otherExpiredCopy)
				passExpiries(t, outbox)
				otherFailed = expiredAttempt(otherFailed, role)
				subscription, unsubscribe := rig.broker.Subscribe()
				defer unsubscribe()
				expireCopy := func() {
					notice := expiryNoticeOf(t, role, kept)
					notice.ForwardUnconfirmed, notice.Cause, notice.Mode = tc.forwardUnconfirmed, tc.cause, tc.mode
					if err := rig.client.PublishKeptCopyExpiry(ctx, notice); err != nil {
						t.Fatalf("store the expiry notice: %v", err)
					}
				}
				if tc.expiryBefore {
					if tc.forwardReadFails {
						forward(t, rig.client, role, holder, kept)
						reader.unread = true
					}
					expireCopy()
					if tc.forwardReadFails {
						if _, failed := outbox.passKeptExpiries(ctx, unfenced{}); !failed {
							t.Fatal("the pass did not report the failed forward read")
						}
						if cursor := forwardCursor(t, rig.database); cursor != 0 {
							t.Fatalf("a failed forward read moved its cursor to %d", cursor)
						}
					} else {
						passExpiries(t, outbox)
					}
					want := []roleAttempt{expiredAttemptWith(carried, tc.failure), failed, expiredAttemptWith(answered, rolesend.UnreadCause), pinned, another, expiryWords, otherFailed, replied}
					if kind.post == listenerwire.DispatchPostComment {
						want = append(want, untouched)
					}
					if got := roleAttempts(t, rig.database, post); !slices.Equal(got, want) {
						t.Fatalf("before confirmation attempts are %+v, want %+v, with the expired public envelope cleared for Retry", got, want)
					}
				}
				if tc.forwardReadFails {
					reader.unread = false
				} else {
					forward(t, rig.client, role, holder, kept)
				}
				notice := lastNotice(t, rig, envoybustest.KeptForwardedSubject(role))

				passExpiries(t, outbox)
				if tc.expiryAfter {
					expireCopy()
					passExpiries(t, outbox)
				}

				sentTo := []roleAttempt{carried}
				if tc.expiryBefore {
					sentTo = append(sentTo, answered)
				}
				want := []roleAttempt{deliveredAttempt(carried, holder), failed, answered, pinned, another, expiryWords, otherFailed, replied}
				if tc.expiryBefore {
					want[2] = deliveredAttempt(answered, holder)
				}
				if kind.post == listenerwire.DispatchPostComment {
					want = append(want, untouched)
				} else if got := roleAttempts(t, rig.database, untouchedPost); !slices.Equal(got, []roleAttempt{untouched}) {
					t.Fatalf("another role's attempts are %+v, want %+v", got, untouched)
				}
				if got := roleAttempts(t, rig.database, post); !slices.Equal(got, want) {
					t.Fatalf("%s %s's attempts are %+v, want %+v", post.Kind, post.ID, got, want)
				}
				receipts := deliveryReceipts(t, rig.database, post)
				if len(receipts) != tc.receipts+1 {
					t.Fatalf("%s %s has %d receipts %+v, want %d for the attempts' state changes", post.Kind, post.ID, len(receipts), receipts, tc.receipts+1)
				}
				receipts = receipts[1:]
				byAttempt := func(a, b model.Event) int { return receiptAttempt(a) - receiptAttempt(b) }
				if tc.expiryBefore {
					expired := slices.SortedFunc(slices.Values(receipts[:2]), byAttempt)
					checkExpiredReceipts(t, expired[:1], post, role, []roleAttempt{carried}, tc.failure)
					checkExpiredReceipts(t, expired[1:], post, role, []roleAttempt{answered}, rolesend.UnreadCause)
				}
				for i, receipt := range slices.SortedFunc(slices.Values(receipts[len(receipts)-len(sentTo):]), byAttempt) {
					wantPayload := deliveredReceipt(post, role, sentTo[i], holder)
					if columnText(receipt.IssueKey) != "T-1" || !reflect.DeepEqual(receipt.Actor, graphWriter) || receipt.Notify ||
						!reflect.DeepEqual(receipt.Payload, wantPayload) {
						t.Fatalf("receipt %d is on %s by %+v, notify %t, with %+v; want one on T-1 by %+v, notifying nobody, with %+v",
							receipt.ID, columnText(receipt.IssueKey), receipt.Actor, receipt.Notify, receipt.Payload, graphWriter, wantPayload)
					}
				}
				if published := publishedReceipts(subscription, receiptTypeOf(post)); !slices.Equal(published, receiptIDs(receipts)) {
					t.Fatalf("the pass published %s receipts %v, want the ones it appended, %v", receiptTypeOf(post), published, receiptIDs(receipts))
				}
				if nodes := sessionNodes(t, rig.database, holder); nodes != 1 {
					t.Fatalf("the graph store holds %d nodes of session %s, want the one a sent attempt reached", nodes, holder)
				}
				if records := forwardRecords(t, rig.database); !reflect.DeepEqual(records, map[string]string{envelope: holder}) {
					t.Fatalf("the forward records are %v, want the copy %s reaching %s", records, envelope, holder)
				}
				if cursor := forwardCursor(t, rig.database); cursor != int64(notice) {
					t.Fatalf("the forward notices' cursor is %d, want it at the notice's sequence %d", cursor, notice)
				}

				if _, err := rig.database.Pool.Exec(ctx, `update outbox_kept_expiry_cursor set sequence = 0, forward_sequence = 0`); err != nil {
					t.Fatalf("set the notice cursors back: %v", err)
				}
				passExpiries(t, outbox)
				if got := roleAttempts(t, rig.database, post); !slices.Equal(got, want) {
					t.Fatalf("after the notice read again %s %s's attempts are %+v, want %+v", post.Kind, post.ID, got, want)
				}
				if again := deliveryReceipts(t, rig.database, post); len(again) != tc.receipts+1 {
					t.Fatalf("after the notices read again %s %s has %d receipts, want still %d", post.Kind, post.ID, len(again), tc.receipts+1)
				}
			})
		}
		t.Run(kind.post+"/notices no attempt carries", func(t *testing.T) {
			rig := newRoleRig(t)
			const holder = "ses_kept_delivery_holder"
			seedIssue(t, rig.database, "T-1", nil)
			post := seedRolePost(t, rig.database, kind.post, role)
			kept := keepDelivery(t, rig, role, post)
			carried := roleAttempt{attempt: 1, delivery: "aside", session: kind.unpinned, envelope: envelopeOf(t, kept).EventID, state: model.DeliveryStateQueued, failure: sqlNull, expiryEnvelope: sqlNull}
			seedRoleAttempts(t, rig.database, post, role, carried)
			outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
			want := []roleAttempt{carried}

			const otherRole = "kept-delivery-other-role"
			otherCopy := keepDelivery(t, rig, otherRole, post)
			forward(t, rig.client, otherRole, holder, otherCopy)
			otherNotice := lastNotice(t, rig, envoybustest.KeptForwardedSubject(otherRole))
			passExpiries(t, outbox)
			if got := roleAttempts(t, rig.database, post); !slices.Equal(got, want) {
				t.Fatalf("after another role's notice %s %s's attempts are %+v, want %+v", post.Kind, post.ID, got, want)
			}
			if records := forwardRecords(t, rig.database); len(records) != 0 {
				t.Fatalf("after another role's notice the forward records are %v, want none", records)
			}
			if cursor := forwardCursor(t, rig.database); cursor != int64(otherNotice) {
				t.Fatalf("the forward notices' cursor is %d, want it past the other role's notice at %d", cursor, otherNotice)
			}
			if receipts := deliveryReceipts(t, rig.database, post); len(receipts) != 0 {
				t.Fatalf("another role's notice appended %d receipts, want none", len(receipts))
			}

			later := keepDelivery(t, rig, role, post)
			forward(t, rig.client, role, holder, later)
			passExpiries(t, outbox)
			if got := roleAttempts(t, rig.database, post); !slices.Equal(got, want) {
				t.Fatalf("after a notice of a copy no attempt carries %s %s's attempts are %+v, want %+v", post.Kind, post.ID, got, want)
			}
			if records := forwardRecords(t, rig.database); !reflect.DeepEqual(records, map[string]string{envelopeOf(t, later).EventID: holder}) {
				t.Fatalf("the forward records are %v, want only the later copy's recorded reaching %s", records, holder)
			}
			if receipts := deliveryReceipts(t, rig.database, post); len(receipts) != 0 {
				t.Fatalf("a notice of a copy no attempt carries appended %d receipts, want none", len(receipts))
			}
		})
	}
}

// TestAKeptDeliverysForwardNoticeLeavesALaterReleasesAttempts holds the settle of a forward notice
// (settleKeptForward) to the rule the settle of an expiry notice keeps (settleKeptDelivery): on a
// post the later release wrote (model.LaterReleasePostSQL), this build records the forward, settles
// no attempt and appends no receipt, and the record outlives the retention by which the prune
// deletes every other post's, so the release that wrote the post reads it and settles its own
// attempts (internal/dispatch/api, keptDeliveryEnded). The settle reads the flag before it asks
// for the post's owner lock, which a direct post of that release has none to give (LockOwners
// refuses a post that names no issue and no artifact), and every role's forward notices share one
// cursor: a notice that cannot be settled would hold all of them where they stand.
func TestAKeptDeliverysForwardNoticeLeavesALaterReleasesAttempts(t *testing.T) {
	t.Parallel()
	const laterRole, ownRole, directRole = "kept-forward-later-release", "kept-forward-this-release", "kept-forward-later-direct"
	const holder = "ses_kept_forward_later_holder"
	rig := newRoleRig(t)
	seedIssue(t, rig.database, "T-1", nil)
	later := seedRolePost(t, rig.database, listenerwire.DispatchPostComment, laterRole)
	laterExec(t, rig.database, "the post the later release carried into comments", `
		insert into messages (id, issue_key, author, body, target)
		select id, issue_key, author, body, $2 from comments where id = $1
	`, later.ID, "role:"+laterRole)
	own := seedRolePost(t, rig.database, listenerwire.DispatchPostComment, ownRole)
	direct := seedRolePost(t, rig.database, listenerwire.DispatchPostComment, directRole)
	laterExec(t, rig.database, "the drop of comments_one_owner_or_session, as this package's release-1 tests drop it",
		`alter table comments drop constraint comments_one_owner_or_session`)
	laterExec(t, rig.database, "the later release's direct post, which names no issue and no artifact",
		`update comments set issue_key = null, artifact_id = null where id = $1`, direct.ID)

	laterKept, ownKept := keepDelivery(t, rig, laterRole, later), keepDelivery(t, rig, ownRole, own)
	directKept := keepDelivery(t, rig, directRole, direct)
	laterQueued := roleAttempt{attempt: 1, delivery: "aside", session: sqlNull, envelope: envelopeOf(t, laterKept).EventID, state: model.DeliveryStateQueued, failure: sqlNull, expiryEnvelope: sqlNull}
	ownQueued := roleAttempt{attempt: 1, delivery: "aside", session: sqlNull, envelope: envelopeOf(t, ownKept).EventID, state: model.DeliveryStateQueued, failure: sqlNull, expiryEnvelope: sqlNull}
	directQueued := roleAttempt{attempt: 1, delivery: "aside", session: sqlNull, envelope: envelopeOf(t, directKept).EventID, state: model.DeliveryStateQueued, failure: sqlNull, expiryEnvelope: sqlNull}
	seedRoleAttempts(t, rig.database, later, laterRole, laterQueued)
	seedRoleAttempts(t, rig.database, own, ownRole, ownQueued)
	seedRoleAttempts(t, rig.database, direct, directRole, directQueued)
	outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
	forward(t, rig.client, laterRole, holder, laterKept)
	forward(t, rig.client, directRole, holder, directKept)
	forward(t, rig.client, ownRole, holder, ownKept)
	last := lastNotice(t, rig, envoybustest.KeptForwardedSubject(ownRole))
	passExpiries(t, outbox)

	if cursor := forwardCursor(t, rig.database); cursor != int64(last) {
		t.Fatalf("the forward notices' cursor is %d, want it past every notice, to %d", cursor, last)
	}
	if got := roleAttempts(t, rig.database, direct); !slices.Equal(got, []roleAttempt{directQueued}) {
		t.Errorf("the later release's direct post has the attempts %+v after its forward notice, want its queued one as it stood, %+v", got, directQueued)
	}
	if got := roleAttempts(t, rig.database, later); !slices.Equal(got, []roleAttempt{laterQueued}) {
		t.Errorf("the later release's post has the attempts %+v after its forward notice, want its queued one as it stood, %+v", got, laterQueued)
	}
	if receipts := deliveryReceipts(t, rig.database, direct); len(receipts) != 0 {
		t.Errorf("the later release's direct post took %d receipts from its forward notice, want none", len(receipts))
	}
	if receipts := deliveryReceipts(t, rig.database, later); len(receipts) != 0 {
		t.Errorf("the later release's post took %d receipts from its forward notice, want none", len(receipts))
	}
	settled := ownQueued
	settled.state, settled.session, settled.failure = model.DeliveryStateSent, holder, sqlNull
	if got := roleAttempts(t, rig.database, own); !slices.Equal(got, []roleAttempt{settled}) {
		t.Errorf("this build's own post has the attempts %+v after its forward notice, want its queued one sent to %s", got, holder)
	}
	records := map[string]string{envelopeOf(t, laterKept).EventID: holder, envelopeOf(t, ownKept).EventID: holder, envelopeOf(t, directKept).EventID: holder}
	if got := forwardRecords(t, rig.database); !reflect.DeepEqual(got, records) {
		t.Fatalf("the forward records are %v, want each copy recorded reaching %s: %v", got, holder, records)
	}

	laterExec(t, rig.database, "the 74 hours since each forward was recorded",
		`update kept_delivery_forwards set recorded_at = recorded_at - interval '74 hours'`)
	if _, err := deleteKeptDeliveryForwards(context.Background(), rig.database.Pool, outbox.instance); err != nil {
		t.Fatalf("prune the records of forwarded kept deliveries: %v", err)
	}
	want := map[string]string{envelopeOf(t, laterKept).EventID: holder, envelopeOf(t, directKept).EventID: holder}
	if got := forwardRecords(t, rig.database); !reflect.DeepEqual(got, want) {
		t.Errorf("the forward records past their retention are %v, want the later release's posts' alone, %v", got, want)
	}
}

// TestAKeptDeliverysForwardSettleTakesTheStoreLockOrder holds the settle of a forward notice
// (settleKeptForward) to the lock order written on api/inbox/inbox_read.go's markInboxReadThreads. It is
// a store write call site graphstoretest's StoreWriteCallSites lists: in the batch that appends
// each attempt's receipt it records the session the
// attempt reached, under that receipt (graphstore.QueueReached over graphstore.LatestEvent), as the
// API's settle of a sent attempt does (completeCommentDelivery, completeMessageDelivery). Its steps
// are that settle's: the receipt's owner lock (events.Broker.LockOwners), then, in the batch, the
// owner's row, which the receipt's append takes before it inserts the receipt, and then the
// session's node row, whose base attributes name the receipt. The receipt is an issue's event, so
// the settle never takes the issue's project's row.
//
// The settle runs as the expiry pass runs it, in the record of the notice (recordKeptForward), on
// a connection of its own, over the forward notice of a copy that one queued attempt of a post on
// issue T-1 carries. The record is a step of the server's own work (inHolderTransaction, through
// store.Pool.InBackground), and the settle runs in that step's opening, where the receipt's append
// only tries the owner's row (store.WriteBatch.QueueLockRows): a row that another transaction
// holds ends the opening, which runs again some milliseconds later. So the settle never waits
// behind T-1's row, and the test holds no such row. The step stands in line at once
// (setStepsStandInLineAtOnce), so that it waits at the owner lock well within the record's time.
// Before the settle runs, each other step is held in a transaction of its own: T-1's owner lock;
// the session's node, written by the store's own writer and not committed; and project TT's row,
// `for update`. The record is followed through them (lockstep.Follow): it must queue behind the
// owner lock, and then behind the node, at the statement that records the session, in that order,
// never behind the project's row, and then commit the attempt sent to the session, with its one
// receipt and the session's node, so the run followed is the one that committed.
//
// The wait at the owner lock cannot show what the settle wrote before it asked for that lock. The
// opening only tries the lock, and on finding it busy its transaction is rolled back; the step then
// stands in line for the lock at the start of a new transaction, before the opening runs again
// (store.Pool.BeginInTurn). So the order is read at each statement instead: a tracer on the
// record's connection (ownerLockWatch) reads, from another connection as each statement or batch
// starts, whether the record's backend holds T-1's owner lock and which of the tables that the
// owner lock's hold lists (lockstep.Hold.Unlocked) it holds a lock on. No statement may start with
// such a lock while the backend lacks the owner lock: a settle that writes the forward's record
// (kept_delivery_forwards) before it asks for the owner lock fails at the try that follows the
// write, in the first transaction. The record must have tried the owner lock while it lacked it,
// so a transaction whose order that lock decides was read, and some statement must start holding
// both the owner lock and a lock on kept_delivery_forwards, so the reading sees the forward's
// record.
//
// On a comment the settle reads events before the owner lock, so that table is left out of the
// comment's list: the attempts query reads there whether a later release wrote the post
// (model.LaterReleasePostSQL, through keptCommentAttempts), which this settle and the expiry
// settle both read before they ask for any lock. The read takes ACCESS SHARE alone, which no row
// write conflicts with. A message's attempts carry no such flag, so its settle reads no events.
func TestAKeptDeliverysForwardSettleTakesTheStoreLockOrder(t *testing.T) {
	t.Parallel()
	for _, kind := range keptDeliveryKinds {
		t.Run(kind.post, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			rig := newRoleRig(t)
			role := "kept-forward-lock-steps-" + kind.post
			const holder = "ses_kept_forward_lock_steps"
			seedIssue(t, rig.database, "T-1", nil)
			post := seedRolePost(t, rig.database, kind.post, role)
			kept := keepDelivery(t, rig, role, post)
			carried := roleAttempt{attempt: 1, delivery: "aside", session: kind.unpinned, envelope: envelopeOf(t, kept).EventID, state: model.DeliveryStateQueued, failure: sqlNull, expiryEnvelope: sqlNull}
			seedRoleAttempts(t, rig.database, post, role, carried)
			forward(t, rig.client, role, holder, kept)
			notice, err := rig.client.LastStoredMessage(ctx, envoybustest.KeptForwardedSubject(role))
			if err != nil {
				t.Fatalf("read the forward notice of role %s's copy back: %v", role, err)
			}
			streamID, err := rig.client.StreamID(ctx)
			if err != nil {
				t.Fatalf("read the stream's identity: %v", err)
			}
			instance := uuid.New()
			holdRow(t, rig.database, instance)
			unlocked := append([]string{"kept_delivery_forwards", "issues", "graph_nodes", "graph_tuples", "outbox_kept_expiry_cursor"}, kind.unlockedBeforeOwner...)
			watch := &ownerLockWatch{database: rig.database, owner: store.IssueOwner("T-1"), tables: unlocked}
			single := storetest.Reopened(t, rig.database, func(config *pgxpool.Config) {
				config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
				config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, watch)
			})
			setStepsStandInLineAtOnce(t, single.Pool)
			var pid uint32
			if err := single.Pool.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
				t.Fatalf("read the backend the record runs on: %v", err)
			}

			owner := lockstep.HoldOwner(t, rig.database, &lockstep.Hold{
				Name: "issue T-1's owner lock", Step: lockstep.StepOwner, Taken: true, Kind: "issue", ID: "T-1",
				Statement: lockstep.OwnerLockStatement, Unlocked: unlocked,
			}, watch.owner)
			node := &lockstep.Hold{
				Name: "the session's node row", Step: lockstep.StepNode, Taken: true,
				Kind: graphstore.KindSession, ID: holder, Statement: "with graph_nodes_written as (",
			}
			holdStoreWrite(t, rig.database, node, []graphstore.Node{graphstore.SessionNode(holder, graphWriter, fixtureTime, graphstore.NoEvent)}, nil)
			project := lockstep.HoldRow(t, rig.database, &lockstep.Hold{Name: "project TT's row", Step: lockstep.StepEvent},
				`select 1 from projects where key = $1 for update`, "TT")

			deps := rig.deps()
			deps.Store = single
			done := make(chan error, 1)
			go func() { done <- recordKeptForward(ctx, deps, instance, notice, streamID) }()
			queued := lockstep.Follow(t, rig.database, "settleKeptForward", pid, done, []*lockstep.Hold{owner, node, project})
			if want := []*lockstep.Hold{owner, node}; !slices.Equal(queued, want) {
				t.Errorf("the settle queued behind %s, want %s: the owner lock, then the session it reached under the receipt",
					lockstep.HoldNames(queued), lockstep.HoldNames(want))
			}
			watch.requireOwnerLockFirst(t, "settleKeptForward")

			if got, want := roleAttempts(t, rig.database, post), []roleAttempt{deliveredAttempt(carried, holder)}; !slices.Equal(got, want) {
				t.Errorf("%s %s's attempts are %+v, want %+v: the run followed is not one that committed", post.Kind, post.ID, got, want)
			}
			if receipts := deliveryReceipts(t, rig.database, post); len(receipts) != 1 {
				t.Errorf("%s %s has %d receipts, want the one the settle appended", post.Kind, post.ID, len(receipts))
			}
			if nodes := sessionNodes(t, rig.database, holder); nodes != 1 {
				t.Errorf("the graph store holds %d nodes of session %s, want the one the settle recorded", nodes, holder)
			}
		})
	}
}

func holdStoreWrite(t *testing.T, database *store.Store, hold *lockstep.Hold, nodes []graphstore.Node, tuples []graphstore.Tuple) {
	t.Helper()
	lockstep.Begin(t, database, hold)
	if err := graphstore.Write(context.Background(), hold.Tx, nodes, tuples); err != nil {
		t.Fatalf("hold %s: %v", hold.Name, err)
	}
}

type ownerLockWatch struct {
	database *store.Store
	owner    store.Owner
	tables   []string

	mu       sync.Mutex
	readings []ownerLockReading
}

type ownerLockReading struct {
	statement string
	owned     bool
	locked    []string
	err       error
}

func (w *ownerLockWatch) read(pid uint32, statement string) {
	reading := ownerLockReading{statement: strings.Join(strings.Fields(statement), " ")}
	reading.err = w.database.Pool.QueryRow(context.Background(), `
		select
			exists (select from pg_locks where pid = $1 and locktype = 'advisory' and objsubid = 2 and granted
				and classid::bigint = $2 and objid::bigint = (pg_catalog.hashtext($3::pg_catalog.text)::bigint & 4294967295)),
			array(select distinct c.relname::text from pg_locks l join pg_class c on c.oid = l.relation
				where l.pid = $1 and c.relname = any($4::text[]) order by 1)`,
		pid, int64(store.OwnerLockNamespace), w.owner.LockKey(), w.tables).Scan(&reading.owned, &reading.locked)
	w.mu.Lock()
	defer w.mu.Unlock()
	w.readings = append(w.readings, reading)
}

func (w *ownerLockWatch) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	w.read(conn.PgConn().PID(), data.SQL)
	return ctx
}

func (w *ownerLockWatch) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (w *ownerLockWatch) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	statements := make([]string, len(data.Batch.QueuedQueries))
	for index, query := range data.Batch.QueuedQueries {
		statements[index] = query.SQL
	}
	w.read(conn.PgConn().PID(), strings.Join(statements, "; "))
	return ctx
}

func (w *ownerLockWatch) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (w *ownerLockWatch) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (w *ownerLockWatch) requireOwnerLockFirst(t *testing.T, run string) {
	t.Helper()
	w.mu.Lock()
	readings := slices.Clone(w.readings)
	w.mu.Unlock()
	shown := func(statement string) string {
		if len(statement) > 160 {
			return statement[:160] + "..."
		}
		return statement
	}
	tried, wrote := 0, 0
	for _, reading := range readings {
		if reading.err != nil {
			t.Errorf("read the locks of %s's backend as it sent %q: %v", run, shown(reading.statement), reading.err)
			continue
		}
		if !reading.owned && len(reading.locked) > 0 {
			t.Errorf("%s sent %q holding locks on %v before it held %s's owner lock: it ran a statement on those tables before it took that lock",
				run, shown(reading.statement), reading.locked, w.owner.LockKey())
		}
		if !reading.owned && strings.Contains(reading.statement, "public.owner_lock('try'") {
			tried++
		}
		if reading.owned && slices.Contains(reading.locked, "kept_delivery_forwards") {
			wrote++
		}
	}
	t.Logf("%s sent %d statements or batches: %d tried %s's owner lock without it, and %d started holding it and a lock on kept_delivery_forwards",
		run, len(readings), tried, w.owner.LockKey(), wrote)
	if tried == 0 {
		t.Errorf("%s never tried %s's owner lock while it lacked it (%d statements read), so no transaction whose order that lock decides was read",
			run, w.owner.LockKey(), len(readings))
	}
	if wrote == 0 {
		t.Errorf("no statement of %s started holding %s's owner lock and a lock on kept_delivery_forwards (%d statements read), so the forward's record was never seen written",
			run, w.owner.LockKey(), len(readings))
	}
}

type keptCursorRow struct {
	sequence        int64
	stream          string
	forwardSequence *int64
	forwardStream   *string
}

func (r keptCursorRow) String() string {
	forward := "no forward place"
	if r.forwardSequence != nil || r.forwardStream != nil {
		forward = fmt.Sprintf("the forward place %s in %s", nullText(r.forwardSequence), nullText(r.forwardStream))
	}
	return fmt.Sprintf("the expiry place %d in %q and %s", r.sequence, r.stream, forward)
}

func nullText[T any](v *T) string {
	if v == nil {
		return "null"
	}
	return fmt.Sprintf("%q", fmt.Sprint(*v))
}

func keptCursor(t *testing.T, database *store.Store) keptCursorRow {
	t.Helper()
	var row keptCursorRow
	if err := database.Pool.QueryRow(context.Background(), `
		select sequence, stream_id, forward_sequence, forward_stream_id from outbox_kept_expiry_cursor
	`).Scan(&row.sequence, &row.stream, &row.forwardSequence, &row.forwardStream); err != nil {
		t.Fatalf("read the kept notices' cursor row: %v", err)
	}
	return row
}

func placedAt(sequence int64, stream string, forwardSequence int64, forwardStream string) keptCursorRow {
	return keptCursorRow{sequence: sequence, stream: stream, forwardSequence: &forwardSequence, forwardStream: &forwardStream}
}

func TestTheForwardPlaceStandsThroughTheExpiryPlacesMovesAndSetBacks(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const role = "kept-forward-place-stands"
	const holder = "ses_kept_forward_place_stands"
	const otherStream = "a-stream-before-this-one"
	seedIssue(t, rig.database, "T-1", nil)
	post := seedRolePost(t, rig.database, listenerwire.DispatchPostComment, role)
	kept := keepDelivery(t, rig, role, post)
	seedRoleAttempts(t, rig.database, post, role, roleAttempt{attempt: 1, delivery: "aside", session: sqlNull, envelope: envelopeOf(t, kept).EventID, state: model.DeliveryStateQueued, failure: sqlNull, expiryEnvelope: sqlNull})
	outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
	streamID, err := rig.client.StreamID(ctx)
	if err != nil || streamID == "" {
		t.Fatalf("the stream's identity is %q (%v), want one", streamID, err)
	}
	forward(t, rig.client, role, holder, kept)
	notice := int64(lastNotice(t, rig, envoybustest.KeptForwardedSubject(role)))

	passExpiries(t, outbox)
	if got, want := keptCursor(t, rig.database), placedAt(0, streamID, notice, streamID); got.String() != want.String() {
		t.Fatalf("after the forward notice alone the cursor row holds %s, want %s", got, want)
	}

	if _, err := rig.database.Pool.Exec(ctx, `
		insert into outbox_kept_expiry_cursor (id, sequence, stream_id) values (true, $1, $2)
		on conflict (id) do update set
			sequence = case when outbox_kept_expiry_cursor.stream_id = excluded.stream_id
				then greatest(outbox_kept_expiry_cursor.sequence, excluded.sequence) else excluded.sequence end,
			stream_id = excluded.stream_id
	`, notice+1000, otherStream); err != nil {
		t.Fatalf("move the expiry place into another stream with the release before's statement: %v", err)
	}
	if got, want := keptCursor(t, rig.database), placedAt(notice+1000, otherStream, notice, streamID); got.String() != want.String() {
		t.Fatalf("after the release before's move of the expiry place the cursor row holds %s, want %s", got, want)
	}
	if _, failed := outbox.readKeptExpiries(ctx, unfenced{}); failed {
		t.Fatal("the expiry read failed")
	}
	if got, want := keptCursor(t, rig.database), placedAt(0, streamID, notice, streamID); got.String() != want.String() {
		t.Fatalf("after the expiry read set its place back to this stream's start the cursor row holds %s, want %s", got, want)
	}

	if _, err := rig.database.Pool.Exec(ctx, `
		update outbox_kept_expiry_cursor set sequence = $1, forward_sequence = $2, forward_stream_id = $3
	`, notice+500, notice+1000, otherStream); err != nil {
		t.Fatalf("name another stream in the forward place: %v", err)
	}
	if _, failed := outbox.readKeptForwards(ctx, unfenced{}); failed {
		t.Fatal("the forward read failed")
	}
	if got, want := keptCursor(t, rig.database), placedAt(notice+500, streamID, notice, streamID); got.String() != want.String() {
		t.Fatalf("after the forward read set its place back to this stream's start the cursor row holds %s, want %s", got, want)
	}
	if records := forwardRecords(t, rig.database); !reflect.DeepEqual(records, map[string]string{envelopeOf(t, kept).EventID: holder}) {
		t.Fatalf("the forward records are %v, want the copy's one reaching %s", records, holder)
	}
}

func TestACursorRowWithNoForwardPlaceReadsTheForwardNoticesFromTheFirst(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const role, expiredRole = "kept-forward-place-missing", "kept-forward-place-expired"
	const holder = "ses_kept_forward_place_missing"
	seedIssue(t, rig.database, "T-1", nil)
	post := seedRolePost(t, rig.database, listenerwire.DispatchPostComment, role)
	kept := keepDelivery(t, rig, role, post)
	expired := keepDelivery(t, rig, expiredRole, post)
	seedRoleAttempts(t, rig.database, post, role, roleAttempt{attempt: 1, delivery: "aside", session: sqlNull, envelope: envelopeOf(t, kept).EventID, state: model.DeliveryStateQueued, failure: sqlNull, expiryEnvelope: sqlNull})
	outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
	streamID, err := rig.client.StreamID(ctx)
	if err != nil || streamID == "" {
		t.Fatalf("the stream's identity is %q (%v), want one", streamID, err)
	}
	forward(t, rig.client, role, holder, kept)
	forwarded := int64(lastNotice(t, rig, envoybustest.KeptForwardedSubject(role)))
	expire(t, rig.client, expiredRole, expired)
	expiry := int64(lastNotice(t, rig, envoybustest.KeptExpiredSubject(expiredRole)))
	if expiry <= forwarded {
		t.Fatalf("the expiry notice is at %d, want it past the forward notice at %d", expiry, forwarded)
	}

	if _, failed := outbox.readKeptExpiries(ctx, unfenced{}); failed {
		t.Fatal("the expiry read failed")
	}
	if got, want := keptCursor(t, rig.database), (keptCursorRow{sequence: expiry, stream: streamID}); got.String() != want.String() {
		t.Fatalf("after the expiry read alone the cursor row holds %s, want %s", got, want)
	}
	if records := forwardRecords(t, rig.database); len(records) != 0 {
		t.Fatalf("the expiry read recorded the forwards %v, want none", records)
	}

	if _, failed := outbox.readKeptForwards(ctx, unfenced{}); failed {
		t.Fatal("the forward read failed")
	}
	if records := forwardRecords(t, rig.database); !reflect.DeepEqual(records, map[string]string{envelopeOf(t, kept).EventID: holder}) {
		t.Fatalf("the forward records are %v, want the copy %s reaching %s, whose notice is below the expiry place", records, envelopeOf(t, kept).EventID, holder)
	}
	if got, want := keptCursor(t, rig.database), placedAt(expiry, streamID, forwarded, streamID); got.String() != want.String() {
		t.Fatalf("after the forward read the cursor row holds %s, want %s", got, want)
	}
}
