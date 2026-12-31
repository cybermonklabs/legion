package outbox

import (
	"fmt"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/roleresolution"
	"github.com/sjawhar/envoy/roleresolution/roleresolutiontest"
	"github.com/sjawhar/envoy/sessiontiming"
	"github.com/sjawhar/envoy/testnatsstream"
	"github.com/sjawhar/envoy/topology"
)

func provisionFeedReceipts(t *testing.T, rig *roleRig) {
	t.Helper()
	testnats.CreateStreamOn(t, rig.conn, natsgo.StreamConfig{
		Name: topology.ControllerFeedReceiptsStream, Subjects: []string{topology.ControllerFeedReceiptSubjects},
		MaxMsgsPerSubject: 1, Storage: natsgo.FileStorage, Replicas: 1,
	})
}

func feedCopiesOn(t *testing.T, rig *roleRig, subject string) map[string]int {
	t.Helper()
	copies := map[string]int{}
	for _, stored := range storedOn(t, rig.client, subject) {
		copies[envelopeOf(t, stored).EventID]++
	}
	return copies
}

func feedForwardsOf(t *testing.T, rig *roleRig, recv *receiver) map[string]int {
	t.Helper()
	forwards := map[string]int{}
	for _, item := range recv.receivedNow(t, rig.client) {
		forwards[item.EventID]++
	}
	return forwards
}

func feedKey(event model.Event) string {
	return fmt.Sprintf("dispatch-%d", event.ID)
}

// TestControllerFeedsCrossTheDeliveryGateOnceEach pins cutover properties 1 and 2 across the
// controller delivery gate (G1): a feed the controller took from the worker that ran with the gate
// off is not sent again by the worker that runs with it on, and a feed still owed when the gate
// turns on reaches the controller exactly once after it.
func TestControllerFeedsCrossTheDeliveryGateOnceEach(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newRoleRig(t)
	seedProject(t, rig.database)
	rig.claim(t, feedRole, feedHolder, roleresolution.SessionEntry{Delivery: roleresolutiontest.DeliveryConsumer})
	recv := rig.receiver(t, feedHolder)
	actor := model.Actor{Kind: "user", ID: "alice"}
	taken := appendFeedCopy(t, rig, actor)
	before := holding(t, rig.deps())
	before.scan(ctx, unfenced{})
	requireOneFeedForward(t, rig, recv, taken)

	rig.claimRegisteredAt(t, feedRole, feedHolder, sessiontiming.LiveWindow+time.Minute)
	owed := appendFeedCopy(t, rig, actor)
	before.scan(ctx, unfenced{})
	if attempts, failure, destinations := eventState(t, rig.database, owed.ID); publishedAt(t, rig.database, owed.ID) != nil ||
		attempts != 1 || len(destinations) != 0 {
		t.Fatalf("feed %d before the gate: attempts %d, error %s, destinations %v, want one pending attempt for the unresponsive holder",
			owed.ID, attempts, publishFailure(failure), destinations)
	}

	gated := holding(t, rig.guardedDeps(t, map[string]string{feedRole: feedHolder}))
	if err := rig.sessions.Put(feedHolder, roleresolution.SessionEntry{MachineID: "test-machine", Delivery: roleresolutiontest.DeliveryConsumer}); err != nil {
		t.Fatalf("refresh the controller after the gate: %v", err)
	}
	dueNow(t, rig.database, owed.ID)
	gated.scan(ctx, unfenced{})
	gated.scan(ctx, unfenced{})
	if _, err := rig.database.Pool.Exec(ctx, `update outbox_controller_feeds set check_at = now()`); err != nil {
		t.Fatalf("make every feed's custody due: %v", err)
	}
	gated.passControllerFeedCustody(ctx, unfenced{})
	passExpiries(t, gated)

	for _, event := range []model.Event{taken, owed} {
		if publishedAt(t, rig.database, event.ID) == nil {
			attempts, failure, _ := eventState(t, rig.database, event.ID)
			t.Errorf("feed %d is not published across the gate: attempts %d, error %s", event.ID, attempts, publishFailure(failure))
		}
	}
	forwards := feedForwardsOf(t, rig, recv)
	copies := feedCopiesOn(t, rig, recv.subject)
	if forwards[feedKey(taken)] != 1 || forwards[feedKey(owed)] != 1 || copies[feedKey(taken)] != 1 || copies[feedKey(owed)] != 1 || len(copies) != 2 {
		t.Fatalf("across the gate the controller got forwards %v and stores %v, want feed %d (taken before the gate) and feed %d (owed at it) once each",
			forwards, copies, taken.ID, owed.ID)
	}
}

// TestAControllerFeedTakenBeforeReceiptsExistIsNotSentAgainOnceTheyDo pins cutover properties 1
// and 2 from the delivery gate (G1) to the receipt step (G2). Before G2 the controller's host
// writes no receipt and its listener stores none, so a feed it took leaves only its publication:
// once receipts exist, neither a new holder nor the loss of the stored copy may bring that feed
// back. A feed still owed at G2 reaches the controller exactly once after it.
func TestAControllerFeedTakenBeforeReceiptsExistIsNotSentAgainOnceTheyDo(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		successor bool
	}{
		{name: "the_role_passes_to_a_successor", successor: true},
		{name: "the_broker_loses_the_taken_copy"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			rig := newRoleRig(t)
			seedProject(t, rig.database)
			registered := roleresolution.SessionEntry{Delivery: roleresolutiontest.DeliveryConsumer}
			const previous = "ses_feed_controller_before_receipts"
			rig.claim(t, feedRole, previous, registered)
			first := rig.receiver(t, previous)
			actor := model.Actor{Kind: "user", ID: "alice"}
			taken := appendFeedCopy(t, rig, actor)
			outbox := holding(t, rig.guardedDeps(t, map[string]string{feedRole: previous}))
			outbox.scan(ctx, unfenced{})
			requireOneFeedForward(t, rig, first, taken)
			takenCopies := storedOn(t, rig.client, first.subject)
			outbox.passControllerFeedCustody(ctx, unfenced{})

			rig.claimRegisteredAt(t, feedRole, previous, sessiontiming.LiveWindow+time.Minute)
			owed := appendFeedCopy(t, rig, actor)
			outbox.scan(ctx, unfenced{})
			if publishedAt(t, rig.database, owed.ID) != nil {
				t.Fatalf("feed %d was published to an unresponsive controller before receipts existed", owed.ID)
			}

			provisionFeedReceipts(t, rig)
			recv := first
			if tc.successor {
				recv = rig.receiver(t, feedHolder)
				rig.claim(t, feedRole, feedHolder, registered)
			} else {
				if err := rig.sessions.Put(previous, roleresolution.SessionEntry{MachineID: "test-machine", Delivery: roleresolutiontest.DeliveryConsumer}); err != nil {
					t.Fatalf("refresh the controller once receipts exist: %v", err)
				}
				if len(takenCopies) != 1 {
					t.Fatalf("the controller's subject stores %d copies of feed %d, want one", len(takenCopies), taken.ID)
				}
				if err := rig.client.JS().DeleteMsg(testnatsstream.NotificationsStream, takenCopies[0].Sequence); err != nil {
					t.Fatalf("let the broker lose the taken copy at %d: %v", takenCopies[0].Sequence, err)
				}
			}
			if _, err := rig.database.Pool.Exec(ctx, `update outbox_controller_feeds set check_at = now()`); err != nil {
				t.Fatalf("make every feed's custody due: %v", err)
			}
			dueNow(t, rig.database, owed.ID)
			outbox.passControllerFeedCustody(ctx, unfenced{})
			outbox.scan(ctx, unfenced{})
			outbox.passControllerFeedCustody(ctx, unfenced{})
			passExpiries(t, outbox)

			wantTaken := 0
			if !tc.successor {
				wantTaken = 1
			}
			forwards := feedForwardsOf(t, rig, recv)
			if forwards[feedKey(taken)] != wantTaken || forwards[feedKey(owed)] != 1 || len(forwards) != wantTaken+1 {
				t.Fatalf("once receipts exist %s was sent %v, want feed %d (taken before receipts) %d times in all and feed %d (owed) once",
					recv.subject, forwards, taken.ID, wantTaken, owed.ID)
			}
			if publishedAt(t, rig.database, owed.ID) == nil {
				t.Fatalf("feed %d owed before receipts is not published once they exist", owed.ID)
			}
			if tc.successor {
				if copies := feedCopiesOn(t, rig, recv.subject); copies[feedKey(taken)] != 0 || copies[feedKey(owed)] != 1 {
					t.Fatalf("the successor stores %v, want only feed %d once", copies, owed.ID)
				}
			}
		})
	}
}

// TestAControllerFeedStoredBeforeItsPublishWasRecordedIsNotStoredAgain pins cutover property 4
// for a worker that stopped after the broker stored a feed and before Postgres recorded the
// publication: the next worker's send is settled against the broker's acknowledgement while the
// duplicate window holds the copy's ID, and against the controller's receipt after that window.
func TestAControllerFeedStoredBeforeItsPublishWasRecordedIsNotStoredAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		receipt bool
	}{
		{name: "inside_the_duplicate_window"},
		{name: "past_the_duplicate_window_with_a_receipt", receipt: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			rig := newRoleRig(t)
			provisionFeedReceipts(t, rig)
			seedProject(t, rig.database)
			rig.claim(t, feedRole, feedHolder, roleresolution.SessionEntry{Delivery: roleresolutiontest.DeliveryConsumer})
			deps := rig.guardedDeps(t, map[string]string{feedRole: feedHolder})
			outbox := holding(t, deps)
			event := appendFeedCopy(t, rig, model.Actor{Kind: "user", ID: "alice"})
			pending, _, _, err := readBatch(ctx, deps, outbox.instance)
			at := slices.IndexFunc(pending, func(row pendingEvent) bool { return row.event.ID == event.ID })
			if err != nil || at < 0 {
				t.Fatalf("read feed %d as the outbox reads it: %d rows without it (%v)", event.ID, len(pending), err)
			}
			item, err := envelope(pending[at].event, pending[at].slug, pending[at].record)
			if err != nil {
				t.Fatalf("encode feed %d: %v", event.ID, err)
			}
			item.Topic = feedTopic
			item.DedupeKey = contracts.RoleForwardDedupeKey(item, feedHolder)
			subject := contracts.LegacyAgentSubject(feedHolder)
			msgID := bus.ForwardMsgID(item.DedupeKey, subject)
			if tc.receipt {
				msgID = "a-copy-the-duplicate-window-no-longer-names"
			}
			if err := rig.client.PublishStoredAs(ctx, subject, item, msgID); err != nil {
				t.Fatalf("store the copy the stopped worker sent: %v", err)
			}
			stored := storedOn(t, rig.client, subject)
			if len(stored) != 1 {
				t.Fatalf("the controller's subject stores %d copies before the retry, want one", len(stored))
			}
			if tc.receipt {
				id, ok := bus.ControllerFeedOf(item)
				if !ok {
					t.Fatalf("the stored copy is no controller feed: %+v", item)
				}
				streamID, err := rig.client.StreamID(ctx)
				if err != nil {
					t.Fatalf("read the notification stream's identity: %v", err)
				}
				if err := rig.client.StoreControllerFeedReceipt(ctx, id, bus.ControllerFeedReceipt{
					Recipient: feedHolder, StreamID: streamID, Sequence: stored[0].Sequence,
				}); err != nil {
					t.Fatalf("store the controller's receipt: %v", err)
				}
			}
			recv := rig.receiver(t, feedHolder)

			outbox.scan(ctx, unfenced{})
			outbox.scan(ctx, unfenced{})

			if publishedAt(t, rig.database, event.ID) == nil {
				attempts, failure, _ := eventState(t, rig.database, event.ID)
				t.Fatalf("feed %d is still owed after the retry: attempts %d, error %s", event.ID, attempts, publishFailure(failure))
			}
			if copies := feedCopiesOn(t, rig, subject); copies[feedKey(event)] != 1 || len(copies) != 1 {
				var kept []bus.ControllerFeedID
				for _, copied := range storedOn(t, rig.client, subject) {
					id, _ := bus.ControllerFeedOf(envelopeOf(t, copied))
					kept = append(kept, id)
				}
				t.Fatalf("after the retry the controller's subject stores %v as %+v, want feed %d once", copies, kept, event.ID)
			}
			if tc.receipt {
				if forwards := feedForwardsOf(t, rig, recv); len(forwards) != 0 {
					t.Fatalf("the retry of an accepted feed sent %v, want nothing", forwards)
				}
			}
		})
	}
}
