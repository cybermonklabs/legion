package session

import (
	"context"
	"errors"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	natsgo "github.com/nats-io/nats.go"
)

func openReplicatedRegistry(t *testing.T) (*testnats.Cluster, *SessionRegistry) {
	t.Helper()
	cluster := testnats.StartCluster(t, 3)
	client := bustest.Client(t, cluster.Servers[0].URL(), givenUpWallOptions(t)...)
	conn := bustest.Fixture(client.Conn)
	open := func() *SessionRegistry {
		t.Helper()
		reg, err := OpenSessionRegistry(t.Context(), conn, append(givenUpRegistryOptions(t), WithSessionReplicas(3))...)
		if err != nil {
			t.Fatalf("OpenSessionRegistry: %v", err)
		}
		t.Cleanup(reg.StopWatch)
		return reg
	}
	const stream = "KV_" + bus.SessionBucket
	maker := open()
	if made := testnats.AwaitSettledStream(t, cluster.JetStream(t), stream); made.Config.Replicas != 3 {
		t.Fatalf("a registry opened with 3 replicas made its bucket with %d", made.Config.Replicas)
	}
	maker.EndWatch(testwait.Context(t))
	cluster.MoveStreamLeader(t, stream, 0)
	reg := open()
	cacheReady(t, "the session cache's first read to end", reg)
	return cluster, reg
}

// A conditional delete of a session's registration that loses to a write of that registration
// still being replicated, on a bucket of three copies, is read as the lost compare-and-swap it is,
// as one that loses to a write already stored is: the bucket answers it 10164, which
// nats.ErrKeyExists does not match. DeleteIf runs its read and its delete once more and deletes the
// entry, and the gone-session reaper keeps the registration and reports no error.
// Another registry makes the bucket, so one that ignores WithSessionReplicas fails before the race.
// That registry's watcher ends before the leader moves, since a first read that runs during the move
// can wait for an answer that never comes.
func TestASessionDeleteThatLosesToAReplicatingWriteIsALostRace(t *testing.T) {
	t.Parallel()
	cluster, reg := openReplicatedRegistry(t)
	const instanceID = "4f1c2a9e8b7d6c5a4f1c2a9e8b7d6c5a"
	replicated := func(t *testing.T) { cluster.AwaitReplicated(t, "KV_"+bus.SessionBucket) }

	t.Run("a conditional delete", func(t *testing.T) {
		const sessionID = "ses_replicated_delete_if"
		putForInstanceDelete(t, reg, sessionID, instanceID)
		replicated(t)
		race := cluster.RaceKeyValue(t, reg.watcher.KV().Legacy(), 1)
		reg.callThrough(t, race)

		outcome, err := reg.DeleteIf(context.Background(), sessionID, DeleteConditions{ClientInstanceID: instanceID})
		if err != nil {
			t.Fatalf("DeleteIf: %v", err)
		}
		if outcome != EntryDeleted {
			t.Fatalf("DeleteIf = %s, want %s where a write being replicated lost it one compare-and-swap", outcome, EntryDeleted)
		}
		if race.Lost() != 1 {
			t.Fatalf("%d deletes lost the race, want 1", race.Lost())
		}
		replicated(t)
		if _, err := reg.watcher.KV().Get(sessionID); !errors.Is(err, natsgo.ErrKeyNotFound) {
			t.Fatalf("read the deleted key: %v, want nats.ErrKeyNotFound", err)
		}
	})

	t.Run("the reaper's delete of a gone session", func(t *testing.T) {
		const sessionID = "ses_replicated_gone"
		putForInstanceDelete(t, reg, sessionID, instanceID)
		replicated(t)
		entry, err := reg.watcher.KV().Get(sessionID)
		if err != nil {
			t.Fatalf("read the registration: %v", err)
		}
		race := cluster.RaceKeyValue(t, reg.watcher.KV().Legacy(), 1)
		reg.callThrough(t, race)

		_, deleted, err := reg.deleteGone(context.Background(), goneCandidate{sessionID: sessionID, revision: entry.Revision()}, nil)
		if err != nil || deleted {
			t.Fatalf("deleteGone = %t, %v; want the registration kept and no error", deleted, err)
		}
		if race.Lost() != 1 {
			t.Fatalf("%d deletes lost the race, want 1", race.Lost())
		}
		if _, err := reg.watcher.KV().Get(sessionID); err != nil {
			t.Fatalf("read the kept registration: %v", err)
		}
	})
}
