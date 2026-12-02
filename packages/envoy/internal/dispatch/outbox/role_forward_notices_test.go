package outbox

import (
	"context"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/listenerwire"
)

// forward stores the forward notice a listener's walk stores once it forwarded the copy kept at
// stored on role's kept lane to session (tellDispatchForwarded in cmd/listener/role_keep.go), under
// the copy's own message id, and answers the notice.
func forward(t *testing.T, client *bus.Client, role, session string, stored bus.StoredMessage) bus.KeptCopyForwarded {
	t.Helper()
	item := envelopeOf(t, stored)
	notice := bus.KeptCopyForwarded{
		EventID: item.EventID, SourceEventID: item.SourceEventID, Role: role, Session: session,
		DedupeKey: item.DedupeKey, Sequence: stored.Sequence, KeptAt: stored.Time.UnixMilli(), ForwardedAt: time.Now().UnixMilli(),
	}
	if err := client.PublishKeptCopyForwarded(context.Background(), notice); err != nil {
		t.Fatalf("store the forward notice of role %s's copy at %d: %v", role, stored.Sequence, err)
	}
	return notice
}

// forwardCursor is the stream sequence the forward notices' cursor stands at, zero for none.
func forwardCursor(t *testing.T, database *store.Store) int64 {
	t.Helper()
	var cursor int64
	if err := database.Pool.QueryRow(context.Background(), `select coalesce(max(sequence), 0) from outbox_kept_forward_cursor`).Scan(&cursor); err != nil {
		t.Fatalf("read the forward notices' cursor: %v", err)
	}
	return cursor
}

// forwardRecords is every kept_delivery_forwards row: each copy's envelope with the session it
// reached.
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

// deliveredAttempt is attempt as settleKeptForward leaves it: sent to session, its envelope kept.
func deliveredAttempt(attempt roleAttempt, session string) roleAttempt {
	attempt.state, attempt.session = model.DeliveryStateSent, session
	return attempt
}

// deliveredReceipt is the payload of the receipt settleKeptForward appends for attempt of post: the
// one the API writes for an attempt to role:<role> the listener sent to session.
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

// sessionNodes is how many nodes of session the graph store holds.
func sessionNodes(t *testing.T, database *store.Store, session string) int {
	t.Helper()
	var nodes int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from graph_nodes where kind = $1 and id = $2`,
		graphstore.KindSession, session).Scan(&nodes); err != nil {
		t.Fatalf("count the nodes of session %s: %v", session, err)
	}
	return nodes
}

// A forward notice - a listener's walk forwarded the copy it kept of Dispatch's delivery of a post
// to the session that holds the role - settles every attempt of the post the copy carried that is
// still queued for the role, naming no session, sent to that session with its envelope kept, and
// appends for each the comment.delivery or message.delivery receipt the API writes for a sent
// attempt, on the post's owner, by the outbox's own actor, published once the record has
// committed, with the session's node in the graph store, which the census holds every sent
// attempt's session to. It records the forward in kept_delivery_forwards and moves the forward
// notices' cursor past it. Beside it, four attempts are left as they are: one already failed, one
// a holder answered, one queued with a session pinned, and one queued under another copy's
// envelope. The same notice read again from the cursor's start settles nothing more and appends
// nothing. A notice stored for another role, whose post holds no delivery to that role, is passed
// over: the cursor moves, and nothing is recorded or settled. A notice whose copy no attempt
// records yet is recorded, for the API's settle to read (keptDeliveryEnded), and settles nothing.
// With readKeptForwards taken away, the outbox reads no forward notice, and the attempt stays
// queued.
func TestAKeptDeliverysForwardNoticeSettlesItsAttemptsDelivered(t *testing.T) {
	for _, kind := range keptDeliveryKinds {
		t.Run(kind.post, func(t *testing.T) {
			ctx := context.Background()
			rig := newRoleRig(t)
			role := "kept-delivery-forwarded-" + kind.post
			const holder = "ses_kept_delivery_holder"
			seedIssue(t, rig.database, "T-1", nil)
			post := seedRolePost(t, rig.database, kind.post, role)
			kept := keepDelivery(t, rig, role, post)
			envelope := envelopeOf(t, kept).EventID
			carried := roleAttempt{attempt: 1, delivery: "aside", session: kind.unpinned, envelope: envelope, state: model.DeliveryStateQueued, failure: sqlNull}
			failed := roleAttempt{attempt: 2, delivery: "aside", session: kind.unpinned, envelope: sqlNull, state: model.DeliveryStateFailed, failure: "an earlier end"}
			answered := roleAttempt{attempt: 3, delivery: "aside", session: "ses_answered", envelope: envelope, state: model.DeliveryStateSent, failure: sqlNull}
			pinned := roleAttempt{attempt: 4, delivery: "aside", session: "ses_pinned", envelope: envelope, state: model.DeliveryStateQueued, failure: sqlNull}
			another := roleAttempt{attempt: 5, delivery: "aside", session: kind.unpinned, envelope: "kept-another-copy", state: model.DeliveryStateQueued, failure: sqlNull}
			seedRoleAttempts(t, rig.database, post, role, carried, failed, answered, pinned, another)
			outbox := holding(t, rig.deps())
			subscription, unsubscribe := rig.broker.Subscribe()
			defer unsubscribe()
			forward(t, rig.client, role, holder, kept)
			notice := lastNotice(t, rig, bus.KeptForwardedSubject(role))

			passExpiries(t, outbox)

			want := []roleAttempt{deliveredAttempt(carried, holder), failed, answered, pinned, another}
			if got := roleAttempts(t, rig.database, post); !slices.Equal(got, want) {
				t.Fatalf("%s %s's attempts are %+v, want %+v", post.Kind, post.ID, got, want)
			}
			receipts := deliveryReceipts(t, rig.database, post)
			if len(receipts) != 1 {
				t.Fatalf("%s %s has %d receipts %+v, want one for the attempt settled", post.Kind, post.ID, len(receipts), receipts)
			}
			wantPayload := deliveredReceipt(post, role, carried, holder)
			if receipt := receipts[0]; columnText(receipt.IssueKey) != "T-1" || !reflect.DeepEqual(receipt.Actor, graphWriter) || receipt.Notify ||
				!reflect.DeepEqual(receipt.Payload, wantPayload) {
				t.Fatalf("receipt %d is on %s by %+v, notify %t, with %+v; want one on T-1 by %+v, notifying nobody, with %+v",
					receipt.ID, columnText(receipt.IssueKey), receipt.Actor, receipt.Notify, receipt.Payload, graphWriter, wantPayload)
			}
			if published := publishedReceipts(subscription, receiptTypeOf(post)); !slices.Equal(published, receiptIDs(receipts)) {
				t.Fatalf("the pass published %s receipts %v, want the one it appended, %v", receiptTypeOf(post), published, receiptIDs(receipts))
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

			// The same notice read again from the cursor's start settles nothing more.
			if _, err := rig.database.Pool.Exec(ctx, `update outbox_kept_forward_cursor set sequence = 0`); err != nil {
				t.Fatalf("set the forward notices' cursor back: %v", err)
			}
			passExpiries(t, outbox)
			if got := roleAttempts(t, rig.database, post); !slices.Equal(got, want) {
				t.Fatalf("after the notice read again %s %s's attempts are %+v, want %+v", post.Kind, post.ID, got, want)
			}
			if again := deliveryReceipts(t, rig.database, post); len(again) != 1 {
				t.Fatalf("after the notice read again %s %s has %d receipts, want still one", post.Kind, post.ID, len(again))
			}

			// A notice stored for another role, which the post holds no delivery to, is passed over.
			const otherRole = "kept-delivery-other-role"
			otherCopy := keepDelivery(t, rig, otherRole, post)
			forward(t, rig.client, otherRole, holder, otherCopy)
			otherNotice := lastNotice(t, rig, bus.KeptForwardedSubject(otherRole))
			passExpiries(t, outbox)
			if got := roleAttempts(t, rig.database, post); !slices.Equal(got, want) {
				t.Fatalf("after another role's notice %s %s's attempts are %+v, want %+v", post.Kind, post.ID, got, want)
			}
			if records := forwardRecords(t, rig.database); len(records) != 1 {
				t.Fatalf("after another role's notice the forward records are %v, want only the first copy's", records)
			}
			if cursor := forwardCursor(t, rig.database); cursor != int64(otherNotice) {
				t.Fatalf("the forward notices' cursor is %d, want it past the other role's notice at %d", cursor, otherNotice)
			}

			// A notice of a copy no attempt records yet is recorded for the API and settles nothing.
			later := keepDelivery(t, rig, role, post)
			forward(t, rig.client, role, holder, later)
			passExpiries(t, outbox)
			if got := roleAttempts(t, rig.database, post); !slices.Equal(got, want) {
				t.Fatalf("after a notice of a copy no attempt carries %s %s's attempts are %+v, want %+v", post.Kind, post.ID, got, want)
			}
			if records := forwardRecords(t, rig.database); records[envelopeOf(t, later).EventID] != holder || len(records) != 2 {
				t.Fatalf("the forward records are %v, want the later copy's recorded reaching %s", records, holder)
			}
		})
	}
}
