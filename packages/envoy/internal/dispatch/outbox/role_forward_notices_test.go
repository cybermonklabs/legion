package outbox

import (
	"context"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/sjawhar/envoy/listenerwire"
)

// forward stores the forward notice a listener's walk stores once it forwarded the copy kept at
// stored on role's kept lane to session (tellDispatchForwarded in cmd/listener/role_keep.go), under
// the copy's own message id, and answers the notice.
func forward(t *testing.T, client *bus.Client, role, session string, stored bus.StoredMessage) bus.KeptCopyForwarded {
	t.Helper()
	item := envelopeOf(t, stored)
	notice := bus.KeptCopyForwarded{
		NoticedCopy: bus.NoticedCopy{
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

type unreadForwardNotices struct {
	KeptLaneReader
	unread bool
}

func (r *unreadForwardNotices) NextStoredMessage(ctx context.Context, subject string, seq uint64) (bus.StoredMessage, error) {
	if r.unread && subject == keptForwardNotices {
		return bus.StoredMessage{}, bus.ErrUnavailable
	}
	return r.KeptLaneReader.NextStoredMessage(ctx, subject, seq)
}

// The notices can commit in separate passes, so a confirmed copy must recover only its own
// expiry failures without removing Retry while confirmation is still unavailable.
func TestAKeptDeliverysForwardNoticeSettlesItsAttemptsDelivered(t *testing.T) {
	for _, kind := range keptDeliveryKinds {
		for _, order := range []string{"forward only", "expiry then forward", "forward then expiry", "forward read fails after expiry"} {
			t.Run(kind.post+"/"+order, func(t *testing.T) {
				ctx := context.Background()
				rig := newRoleRig(t)
				role := "kept-delivery-forwarded-" + kind.post
				const holder = "ses_kept_delivery_holder"
				seedIssue(t, rig.database, "T-1", nil)
				post := seedRolePost(t, rig.database, kind.post, role)
				kept := keepDelivery(t, rig, role, post)
				otherExpiredCopy := keepDelivery(t, rig, role, post)
				envelope := envelopeOf(t, kept).EventID
				carried := roleAttempt{attempt: 1, delivery: "aside", session: kind.unpinned, envelope: envelope, state: model.DeliveryStateQueued, failure: sqlNull}
				failed := roleAttempt{attempt: 2, delivery: "aside", session: kind.unpinned, envelope: envelope, state: model.DeliveryStateFailed, failure: "an unrelated failure"}
				answered := roleAttempt{attempt: 3, delivery: "aside", session: "ses_answered", envelope: envelope, state: model.DeliveryStateSent, failure: sqlNull}
				pinned := roleAttempt{attempt: 4, delivery: "aside", session: "ses_pinned", envelope: envelope, state: model.DeliveryStateQueued, failure: sqlNull}
				another := roleAttempt{attempt: 5, delivery: "aside", session: kind.unpinned, envelope: "kept-another-copy", state: model.DeliveryStateQueued, failure: sqlNull}
				expiryWords := roleAttempt{attempt: 6, delivery: "aside", session: kind.unpinned, envelope: sqlNull, state: model.DeliveryStateFailed, failure: hourEndedFailure(role)}
				otherFailed := roleAttempt{attempt: 7, delivery: "aside", session: kind.unpinned, envelope: envelopeOf(t, otherExpiredCopy).EventID, state: model.DeliveryStateQueued, failure: sqlNull}
				replied := roleAttempt{attempt: 8, delivery: "aside", session: kind.unpinned, envelope: envelope, state: model.DeliveryStateQueued, failure: sqlNull}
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
				untouched := roleAttempt{attempt: 9, delivery: "aside", session: kind.unpinned, envelope: envelope, state: model.DeliveryStateQueued, failure: sqlNull}
				seedRoleAttempts(t, rig.database, untouchedPost, untouchedRole, untouched)
				deps := rig.deps()
				reader := &unreadForwardNotices{KeptLaneReader: rig.client}
				deps.KeptLanes = reader
				outbox := holding(t, deps)
				expire(t, rig.client, role, otherExpiredCopy)
				passExpiries(t, outbox)
				otherFailed = expiredAttempt(otherFailed, role)
				subscription, unsubscribe := rig.broker.Subscribe()
				defer unsubscribe()
				readFailure := order == "forward read fails after expiry"
				if order == "expiry then forward" || readFailure {
					if readFailure {
						forward(t, rig.client, role, holder, kept)
						reader.unread = true
					}
					expire(t, rig.client, role, kept)
					if readFailure {
						if _, failed := outbox.passKeptExpiries(ctx, unfenced{}); !failed {
							t.Fatal("the pass did not report the failed forward read")
						}
						if cursor := forwardCursor(t, rig.database); cursor != 0 {
							t.Fatalf("a failed forward read moved its cursor to %d", cursor)
						}
					} else {
						passExpiries(t, outbox)
					}
					want := []roleAttempt{expiredAttempt(carried, role), failed, answered, pinned, another, expiryWords, otherFailed, replied}
					if kind.post == listenerwire.DispatchPostComment {
						want = append(want, untouched)
					}
					if got := roleAttempts(t, rig.database, post); !slices.Equal(got, want) {
						t.Fatalf("before confirmation attempts are %+v, want %+v, with the expired public envelope cleared for Retry", got, want)
					}
				}
				if readFailure {
					reader.unread = false
				} else {
					forward(t, rig.client, role, holder, kept)
				}
				notice := lastNotice(t, rig, bus.KeptForwardedSubject(role))

				passExpiries(t, outbox)
				if order == "forward then expiry" {
					expire(t, rig.client, role, kept)
					passExpiries(t, outbox)
				}

				want := []roleAttempt{deliveredAttempt(carried, holder), failed, answered, pinned, another, expiryWords, otherFailed, replied}
				if kind.post == listenerwire.DispatchPostComment {
					want = append(want, untouched)
				} else if got := roleAttempts(t, rig.database, untouchedPost); !slices.Equal(got, []roleAttempt{untouched}) {
					t.Fatalf("another role's attempts are %+v, want %+v", got, untouched)
				}
				if got := roleAttempts(t, rig.database, post); !slices.Equal(got, want) {
					t.Fatalf("%s %s's attempts are %+v, want %+v", post.Kind, post.ID, got, want)
				}
				receipts := deliveryReceipts(t, rig.database, post)
				wantReceipts := 1
				if order == "expiry then forward" || readFailure {
					wantReceipts = 2
				}
				if len(receipts) != wantReceipts+1 {
					t.Fatalf("%s %s has %d receipts %+v, want %d for the attempts' state changes", post.Kind, post.ID, len(receipts), receipts, wantReceipts+1)
				}
				receipts = receipts[1:]
				wantPayload := deliveredReceipt(post, role, carried, holder)
				if receipt := receipts[len(receipts)-1]; columnText(receipt.IssueKey) != "T-1" || !reflect.DeepEqual(receipt.Actor, graphWriter) || receipt.Notify ||
					!reflect.DeepEqual(receipt.Payload, wantPayload) {
					t.Fatalf("receipt %d is on %s by %+v, notify %t, with %+v; want one on T-1 by %+v, notifying nobody, with %+v",
						receipt.ID, columnText(receipt.IssueKey), receipt.Actor, receipt.Notify, receipt.Payload, graphWriter, wantPayload)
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

				if _, err := rig.database.Pool.Exec(ctx, `update outbox_kept_forward_cursor set sequence = 0; update outbox_kept_expiry_cursor set sequence = 0`); err != nil {
					t.Fatalf("set the notice cursors back: %v", err)
				}
				passExpiries(t, outbox)
				if got := roleAttempts(t, rig.database, post); !slices.Equal(got, want) {
					t.Fatalf("after the notice read again %s %s's attempts are %+v, want %+v", post.Kind, post.ID, got, want)
				}
				if again := deliveryReceipts(t, rig.database, post); len(again) != wantReceipts+1 {
					t.Fatalf("after the notices read again %s %s has %d receipts, want still %d", post.Kind, post.ID, len(again), wantReceipts+1)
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
}

// TestAKeptDeliverysForwardSettleTakesTheStoreLockOrder holds the settle of a forward notice
// (settleKeptForward) to the lock order written on api/inbox_read.go's markInboxReadThreads. It is
// a store write call site graphstore's TestEveryStoreWriteCallSiteIsListed lists: in the batch
// that appends each attempt's receipt it records the session the attempt reached, under that
// receipt (graphstore.QueueReached over graphstore.LatestEvent), as the API's settle of a sent
// attempt does (completeCommentDelivery, completeMessageDelivery). Its steps are that settle's:
// the receipt's owner lock (events.Broker.LockOwners), then, in the batch, the owner's row, which
// the receipt's append takes before it inserts the receipt, and then the session's node row,
// whose base attributes name the receipt. The receipt is an issue's event, so the settle never
// takes the issue's project's row.
//
// The settle runs as the expiry pass runs it, in the record of the notice (recordKeptForward), on
// a connection of its own, over the forward notice of a copy that one queued attempt of a post on
// issue T-1 carries. Before it runs, each of those rows is held in a transaction of its own: T-1's
// owner lock; T-1's row, `for update`; the session's node, written by the store's own writer and
// not committed; and project TT's row, `for update`. The record is followed through them
// (lockstep.Follow): it must queue behind the owner lock before it has written the forward's
// record, the receipt or the node, then behind T-1's row, at the receipt's append, and then behind
// the node, at the statement that records the session, in that order, never behind the project's
// row, and then commit the attempt sent to the session, with its one receipt and the session's
// node, so the run followed is the one that committed.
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
			carried := roleAttempt{attempt: 1, delivery: "aside", session: kind.unpinned, envelope: envelopeOf(t, kept).EventID, state: model.DeliveryStateQueued, failure: sqlNull}
			seedRoleAttempts(t, rig.database, post, role, carried)
			forward(t, rig.client, role, holder, kept)
			notice, err := rig.client.LastStoredMessage(ctx, bus.KeptForwardedSubject(role))
			if err != nil {
				t.Fatalf("read the forward notice of role %s's copy back: %v", role, err)
			}
			streamID, err := rig.client.StreamID(ctx)
			if err != nil {
				t.Fatalf("read the stream's identity: %v", err)
			}
			instance := uuid.New()
			holdRow(t, rig.database, instance)
			single := storetest.SingleConnection(t, rig.database)
			var pid uint32
			if err := single.Pool.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
				t.Fatalf("read the backend the record runs on: %v", err)
			}

			owner := lockstep.HoldOwner(t, rig.database, &lockstep.Hold{
				Name: "issue T-1's owner lock", Step: lockstep.StepOwner, Taken: true, Kind: "issue", ID: "T-1",
				Statement: lockstep.OwnerLockStatement,
				Unlocked:  []string{"kept_delivery_forwards", "issues", "events", "graph_nodes", "graph_tuples", "outbox_kept_forward_cursor"},
			}, store.IssueOwner("T-1"))
			row := lockstep.HoldRow(t, rig.database, &lockstep.Hold{
				Name: "issue T-1's row", Step: lockstep.StepOwner, Taken: true, Kind: "issue", ID: "T-1",
				Statement: "select project_key, pg_current_xact_id() from issues",
			}, `select 1 from issues where key = $1 for update`, "T-1")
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
			queued := lockstep.Follow(t, rig.database, "settleKeptForward", pid, done, []*lockstep.Hold{owner, row, node, project})
			if want := []*lockstep.Hold{owner, row, node}; !slices.Equal(queued, want) {
				t.Errorf("the settle queued behind %s, want %s: the owner lock, then the receipt's append, then the session it reached under the receipt",
					lockstep.HoldNames(queued), lockstep.HoldNames(want))
			}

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
