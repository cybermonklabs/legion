//go:build odatrace

package session

import (
	"context"
	"errors"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/testnats"
)

// openReplicatedRegistry opens a registry whose bucket holds three copies on a cluster of three,
// on a connection to member 0, and has member 0 lead the bucket. The connection is a fixture's
// (bustest.Connect), so the open creates the bucket, since no listener creates one.
func openReplicatedRegistry(t *testing.T) (*testnats.Cluster, *SessionRegistry) {
	t.Helper()
	cluster := testnats.StartClusterOnMemoryFilesystem(t, 3)
	conn := bustest.Connect(t, cluster.Servers[0].URL())
	t.Cleanup(conn.Close)
	reg, err := OpenSessionRegistry(t.Context(), conn, WithSessionReplicas(3), WithSessionTTL(10*time.Second))
	if err != nil {
		t.Fatalf("OpenSessionRegistry: %v", err)
	}
	t.Cleanup(reg.StopWatch)
	cluster.MoveStreamLeader(t, "KV_"+bus.SessionBucket, 0)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := reg.WaitForCacheReady(ctx); err != nil {
		t.Fatalf("WaitForCacheReady: %v", err)
	}
	return cluster, reg
}

// A conditional delete of a session's registration that loses to a write of that registration
// still being replicated, on a bucket of three copies, is read as the lost compare-and-swap it is,
// as one that loses to a write already stored is: the bucket answers it 10164, which
// nats.ErrKeyExists does not match. DeleteIf runs its read and its delete once more and deletes the
// entry, and the gone-session reaper keeps the registration and reports no error. Before, both
// answered the loss as a failure of the bucket.
func TestForcedOrderASessionDeleteThatLosesToAReplicatingWriteIsALostRace(t *testing.T) {
	// Not parallel: it installs the server's forced-order hook (testnats.Hook), a process-wide
	// CompareAndSwap that refuses a second test hooking the server at once, and holds each race's
	// rewrite at every member's store of it (testnats.Cluster.RaceKeyValue).
	cluster, reg := openReplicatedRegistry(t)
	hooks := testnats.Hook(t)
	const instanceID = "4f1c2a9e8b7d6c5a4f1c2a9e8b7d6c5a"
	// Any copy may answer a read, and the leader answers a write once a quorum holds it, so each
	// read of what a write left waits until every copy holds it.
	replicated := func(t *testing.T) { cluster.AwaitReplicated(t, "KV_"+bus.SessionBucket) }

	t.Run("a conditional delete", func(t *testing.T) {
		const sessionID = "ses_replicated_delete_if"
		putForInstanceDelete(t, reg, sessionID, instanceID)
		replicated(t)
		race := cluster.RaceKeyValue(t, hooks, reg.watcher.KV().Legacy(), 1)
		useKV(t, reg, race)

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
		race := cluster.RaceKeyValue(t, hooks, reg.watcher.KV().Legacy(), 1)
		useKV(t, reg, race)

		deleted, err := reg.deleteGone(context.Background(), goneCandidate{sessionID: sessionID, revision: entry.Revision()}, nil)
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
