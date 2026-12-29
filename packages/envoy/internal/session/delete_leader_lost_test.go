package session

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	natsgo "github.com/nats-io/nats.go"
)

func relayedDeletes(t *testing.T, subject, sessionID string, entry SessionEntry) (*testnats.UnansweredRelay, *natsgo.Conn, *SessionRegistry) {
	t.Helper()
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), subject)
	client, err := bus.Connect([]string{relay.URL()}, givenUpOptions(t)...)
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

func requireDeleted(t *testing.T, registry *SessionRegistry, sessionID string) {
	t.Helper()
	if leader, err := registry.watcher.KV().ReadFromLeader(testwait.Context(t), sessionID); err != nil || leader.Kind != bus.LeaderMarker {
		t.Fatalf("the leader's newest message for %s after the delete made again = kind %d, %v; want the delete marker (kind %d)", sessionID, leader.Kind, err, bus.LeaderMarker)
	}
}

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
