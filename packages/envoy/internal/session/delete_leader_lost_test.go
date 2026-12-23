package session

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// relayedDeletes dials a client through a relay that drops the sends of subject once armed, opens
// the registry on that client's connection, and registers sessionID with entry, the record each
// row's read reads before the cut and again after it. It returns the relay, the client's
// connection and the registry. The client's reads from the bucket stream's leader
// (bucketReadsUntilGiveUp) and its JetStream requests (requestsUntilGiveUp, which the delete-marker
// read and each write's and delete's acknowledgement wait) end at the test's give-up, and the
// registry's reads (WithSessionRequestWait) wait until it (untilGiveUp), rather than their 10 s
// defaults, which a loaded runner can pass: a call made with no deadline of its own, as each row's
// call made again after the reconnect is under -timeout 0, would otherwise end there. The cut call
// must fail at the drop, before any reconnect (testnats' RequireLost). The registry is opened with
// no expiry (WithSessionTTL(0)): no row tests expiry, and a record that expired during a slow run
// would change what each row reads.
func relayedDeletes(t *testing.T, subject, sessionID string, entry SessionEntry) (*testnats.UnansweredRelay, *natsgo.Conn, *SessionRegistry) {
	t.Helper()
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), subject)
	client, err := bus.Connect([]string{relay.URL()}, bucketReadsUntilGiveUp(t), requestsUntilGiveUp(t))
	if err != nil {
		t.Fatalf("connect through the relay: %v", err)
	}
	t.Cleanup(client.Close)
	bustest.Fixture(client.Conn)
	registry := openBindingRegistry(t, client, WithSessionTTL(0), WithSessionRequestWait(untilGiveUp(t)))
	if err := registry.Put(sessionID, entry); err != nil {
		t.Fatalf("register %s: %v", sessionID, err)
	}
	return relay, client.Connection(), registry
}

// requestsUntilGiveUp is the request wait of a bus client (bus.WithRequestWait's doc names each wait
// it bounds) whose answers a row needs, ending at t's give-up (bus.WithRequestWaitUntil): each wait
// takes the time left to the give-up as the bus arms it, so a request sent long after the client
// connected still ends there. Under -timeout 0 it is untilGiveUp's span.
func requestsUntilGiveUp(t testing.TB) bus.ConnectOption {
	if end, bounded := testwait.GiveUpAt(t); bounded {
		return bus.WithRequestWaitUntil(end)
	}
	return bus.WithRequestWait(untilGiveUp(t))
}

// bucketReadsUntilGiveUp is the bound a bus client arms itself for each read from a bucket stream's
// leader whose caller holds no deadline of its own, ending at t's give-up
// (bus.WithBucketReadTimeoutUntil) in place of bus.RequestTimeout's 10 s. Under -timeout 0 it is
// untilGiveUp's span.
func bucketReadsUntilGiveUp(t testing.TB) bus.ConnectOption {
	if end, bounded := testwait.GiveUpAt(t); bounded {
		return bus.WithBucketReadTimeoutUntil(end)
	}
	return bus.WithBucketReadTimeout(untilGiveUp(t))
}

// requireDeleted requires the leader of the session bucket's stream to hold a delete marker as
// sessionID's newest message: the delete made again read the record registered before the cut and
// deleted it at its revision, where a read that answered the key absent deletes nothing.
func requireDeleted(t *testing.T, registry *SessionRegistry, sessionID string) {
	t.Helper()
	if leader, err := registry.watcher.KV().ReadFromLeader(testwait.Context(t), sessionID); err != nil || leader.Kind != bus.LeaderMarker {
		t.Fatalf("the leader's newest message for %s after the delete made again = kind %d, %v; want the delete marker (kind %d)", sessionID, leader.Kind, err, bus.LeaderMarker)
	}
}

// A delete of a session's entry (SessionRegistry.Delete, DELETE /v1/sessions/<session_id>) whose
// leader read reached the socket and died with it fails with bus.ErrRequestLostWithConnection at
// the drop, rather than waiting out its bound for an answer nothing will send: nats.go fails
// no request its connection drops. The read is bus.KeyValue.DeleteAtRead's, a stream message get,
// `$JS.API.STREAM.MSG.GET.KV_<session bucket>`, on the registry's handle, which is opened on the
// connection of the client that dialled through the relay; the relay drops that request, and the
// cut comes once it is out. The delete must fail before any reconnect (testnats' RequireLost);
// the delete made again on the connection that came back reads the entry and deletes it. Control:
// with Delete's read made without bus.BoundedOn, it waits out its bound and the row fails.
func TestASessionDeleteLostWithItsConnectionFailsAtTheDropNotAtItsBound(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_delete_leader_lost"
	relay, conn, registry := relayedDeletes(t, "$JS.API.STREAM.MSG.GET.KV_"+bus.SessionBucket, sessionID,
		SessionEntry{Port: 13381, MachineID: "test-machine"})

	relay.RequireLost(t, conn, "the delete of "+sessionID, bus.ErrRequestLostWithConnection, func(ctx context.Context) error {
		return registry.Delete(ctx, sessionID)
	})

	if err := registry.Delete(testwait.Context(t), sessionID); err != nil {
		t.Fatalf("the delete of %s again after the reconnect: %v", sessionID, err)
	}
	requireDeleted(t, registry, sessionID)
}

// A conditional delete of a session's entry (SessionRegistry.DeleteIf, the stop that names a
// client instance or a moment) whose first read of the entry (readForStop) reached the socket and
// died with it fails with bus.ErrRequestLostWithConnection at the drop, rather than waiting
// out its bound. The entry the stop reads is there and is the stopping instance's, so that read is
// bus.KeyValue.ReadStored's direct get alone,
// `$JS.API.DIRECT.GET.KV_<session bucket>.$KV.<session bucket>.<session id>`, which the relay
// drops before the cut. The stop must fail before any reconnect (testnats' RequireLost); the
// stop made again on the connection that came back reads the entry and deletes it. Control: with
// DeleteIf's read made without bus.BoundedOn, it waits out its bound and the row fails.
func TestAConditionalDeleteLostWithItsConnectionAtItsFirstReadFailsAtTheDropNotAtItsBound(t *testing.T) {
	t.Parallel()
	const (
		sessionID = "ses_delete_if_first_read_lost"
		instance  = "instance-stopping"
	)
	relay, conn, registry := relayedDeletes(t, "$JS.API.DIRECT.GET.KV_"+bus.SessionBucket+".$KV."+bus.SessionBucket+"."+sessionID, sessionID,
		SessionEntry{Port: 13381, MachineID: "test-machine", ClientInstanceID: instance})
	stop := DeleteConditions{ClientInstanceID: instance}

	relay.RequireLost(t, conn, "the conditional delete of "+sessionID, bus.ErrRequestLostWithConnection, func(ctx context.Context) error {
		_, err := registry.DeleteIf(ctx, sessionID, stop)
		return err
	})

	if outcome, err := registry.DeleteIf(testwait.Context(t), sessionID, stop); err != nil || outcome != EntryDeleted {
		t.Fatalf("the conditional delete of %s again after the reconnect = %s, %v; want %s", sessionID, outcome, err, EntryDeleted)
	}
	requireDeleted(t, registry, sessionID)
}

// A conditional delete whose read of the entry from the bucket stream's leader (readForStop with
// fromLeader, GetFromLeader) reached the socket and died with it fails with
// bus.ErrRequestLostWithConnection at the drop, rather than waiting out its bound. The stored
// entry is another client instance's, so the stop's first read, a direct get, answers a keep, and
// the stop reads the entry again from the leader before it answers that keep: a stream message
// get, `$JS.API.STREAM.MSG.GET.KV_<session bucket>`, which the relay drops before the cut. That
// read is a bus.BoundedOn wait of its own, the second the stop makes: the keep runs DeleteIf's
// loop again (`continue`) with fromLeader set, and the loop's read is bounded anew, as the direct
// get's was. The stop must fail before any reconnect (testnats' RequireLost); the stop made
// again on the connection that came back reads the entry and keeps it for its instance. Control:
// with DeleteIf's read made without bus.BoundedOn, it waits out its bound and the row fails.
func TestAConditionalDeleteLostWithItsConnectionAtItsLeaderReadFailsAtTheDropNotAtItsBound(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_delete_if_leader_read_lost"
	relay, conn, registry := relayedDeletes(t, "$JS.API.STREAM.MSG.GET.KV_"+bus.SessionBucket, sessionID,
		SessionEntry{Port: 13381, MachineID: "test-machine", ClientInstanceID: "instance-live"})
	stop := DeleteConditions{ClientInstanceID: "instance-stopping"}

	relay.RequireLost(t, conn, "the conditional delete of "+sessionID, bus.ErrRequestLostWithConnection, func(ctx context.Context) error {
		_, err := registry.DeleteIf(ctx, sessionID, stop)
		return err
	})

	if outcome, err := registry.DeleteIf(testwait.Context(t), sessionID, stop); err != nil || outcome != EntryKeptForAnotherInstance {
		t.Fatalf("the conditional delete of %s again after the reconnect = %s, %v; want %s", sessionID, outcome, err, EntryKeptForAnotherInstance)
	}
}

// A conditional delete whose fenced delete lost its compare-and-swap, and whose read of the entry
// from the bucket stream's leader after that loss (bus.KeyValue.DeleteAt's ReadFromLeader) reached
// the socket and died with it, fails with bus.ErrRequestLostWithConnection at the drop,
// rather than waiting out its bound. That read is the fenced delete's, inside the bus.BoundedOn
// wait DeleteIf makes for kv.DeleteAt, the second of the stop after the one its read of the entry
// answered in. The entry is the stopping instance's, so the stop's first read, a direct get,
// admits it, and the stop deletes it fenced on that read's revision; a heartbeat of the same
// instance lands between the read and the delete (heartbeatBeforeDeletes, the loss
// TestSessionRegistryDeleteIf_RetriesOnceAfterALostCompareAndSwap arranges), so the bucket refuses
// the delete and DeleteAt reads the entry from the leader: a stream message get,
// `$JS.API.STREAM.MSG.GET.KV_<session bucket>`, the first the stop sends, which the relay drops
// before the cut. The stop must fail before any reconnect (testnats' RequireLost); the stop
// made again on the connection that came back reads the heartbeat and deletes it. Control: with
// DeleteIf's fenced delete made without bus.BoundedOn, it waits out its bound and the row fails.
func TestAConditionalDeleteLostWithItsConnectionAtItsFencedDeletesLeaderReadFailsAtTheDropNotAtItsBound(t *testing.T) {
	t.Parallel()
	const (
		sessionID = "ses_delete_if_fenced_read_lost"
		instance  = "instance-stopping"
	)
	entry := SessionEntry{Port: 13381, MachineID: "test-machine", ClientInstanceID: instance}
	relay, conn, registry := relayedDeletes(t, "$JS.API.STREAM.MSG.GET.KV_"+bus.SessionBucket, sessionID, entry)
	entry.UpdatedAt = time.Now().UnixMilli()
	heartbeat, err := json.Marshal(entry)
	if err != nil {
		t.Fatalf("encode the interleaved heartbeat: %v", err)
	}
	deletes := heartbeatBeforeDeletes(t, registry, sessionID, heartbeat, 1)
	stop := DeleteConditions{ClientInstanceID: instance}

	relay.RequireLost(t, conn, "the conditional delete of "+sessionID, bus.ErrRequestLostWithConnection, func(ctx context.Context) error {
		_, err := registry.DeleteIf(ctx, sessionID, stop)
		return err
	})
	if got := deletes(); got != 1 {
		t.Fatalf("the stop cut under its fenced delete's leader read made %d fenced deletes, want the one the heartbeat beat (1)", got)
	}

	if outcome, err := registry.DeleteIf(testwait.Context(t), sessionID, stop); err != nil || outcome != EntryDeleted {
		t.Fatalf("the conditional delete of %s again after the reconnect = %s, %v; want %s", sessionID, outcome, err, EntryDeleted)
	}
	requireDeleted(t, registry, sessionID)
}
