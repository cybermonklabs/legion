package session

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
)

// losingUpdateKV is a session bucket whose every conditional update loses, as to writers that keep
// landing first; every other call is the bucket's own. It counts the updates it refused, and once
// it has refused stop of them it ends the writer's context, so a write loop with no bound of its
// own ends there.
type losingUpdateKV struct {
	nats.KeyValue
	updates *atomic.Int64
	stop    int64
	cancel  context.CancelFunc
}

func (kv losingUpdateKV) Update(string, []byte, uint64) (uint64, error) {
	if kv.updates.Add(1) >= kv.stop {
		kv.cancel()
	}
	// What nats.go v1.55.0 answers an Update over a revision another write moved.
	moved := &nats.APIError{Code: 400, ErrorCode: nats.JSErrCodeStreamWrongLastSequence, Description: "wrong last sequence: 1"}
	return 0, fmt.Errorf("%w: %w", moved, nats.ErrKeyRevisionMismatch)
}

// A run of write conflicts must not hold a registration or an edge recheck until
// the caller's context ends. Without the retry bound, the stub would cancel the
// context after a thousand updates instead.
func TestAnEntryWriteStopsAfterABoundOfLostWrites(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	registry, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1))
	if err != nil {
		t.Fatalf("open the registry: %v", err)
	}
	t.Cleanup(registry.StopWatch)
	const sessionID = "ses_lost_writes"
	binding := NewEdgeBinding("tok-lost-writes", "ada", 1_000)
	settleBound(t, registry, sessionID, binding, "PRIV")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var updates atomic.Int64
	useKV(t, registry, losingUpdateKV{KeyValue: registry.watcher.KV().Legacy(), updates: &updates, stop: 1000, cancel: cancel})
	for _, write := range []struct {
		what  string
		write func() error
	}{
		{"a registration (PutWithin)", func() error {
			_, _, err := registry.PutWithin(ctx, sessionID, SessionEntry{
				MachineID: "listener-a", Edge: binding, Projects: []string{"PRIV"}, Delivery: DeliveryConsumer,
			}, nil)
			return err
		}},
		{"an edge recheck (RecheckEdgeWithin)", func() error {
			return registry.RecheckEdgeWithin(ctx, sessionID, NewEdgeBinding(binding.Token(), "ada", 2_000), []string{"PRIV"}, nil)
		}},
	} {
		updates.Store(0)
		err := write.write()
		if !errors.Is(err, ErrWriteConflict) || ctx.Err() != nil || updates.Load() != entryWriteLosses {
			t.Fatalf("%s whose every update loses answered %v after %d updates, with its context ended: %v; want an error once it has lost %d",
				write.what, err, updates.Load(), ctx.Err() != nil, entryWriteLosses)
		}
	}
}

// staleGetKV is a session bucket whose direct get of key answers stale, an entry the bucket has
// since written over, as a copy of a replicated bucket that stays a write behind does; every other
// call is the bucket's own, a read from the stream's leader (bus.KeyValue.GetLatestFromLeader)
// among them, which does not go through this handle.
type staleGetKV struct {
	nats.KeyValue
	key   string
	stale nats.KeyValueEntry
}

func (kv staleGetKV) Get(key string) (nats.KeyValueEntry, error) {
	if key == kv.key {
		return kv.stale, nil
	}
	return kv.KeyValue.Get(key)
}

// A stopped watch and a stale direct GET leave only the stream leader able to
// supply the current revision. A registration reads it after a conflict; an
// edge recheck must read it from the start.
func TestAnEntryWriteReadsTheLeaderAfterALostWrite(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	registry, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1))
	if err != nil {
		t.Fatalf("open the registry: %v", err)
	}
	t.Cleanup(registry.StopWatch)
	const sessionID = "ses_stale_copy"
	const token = "tok-stale-copy"
	binding := NewEdgeBinding(token, "ada", 1_000)
	settleBound(t, registry, sessionID, binding, "BASE")
	original, _ := newestRecord(t, client, sessionID)
	stale, err := registry.watcher.KV().Legacy().Get(sessionID)
	if err != nil {
		t.Fatalf("read %s's entry: %v", sessionID, err)
	}
	useKV(t, registry, staleGetKV{KeyValue: registry.watcher.KV().Legacy(), key: sessionID, stale: stale})
	registry.StopWatch()
	bucket, err := client.JS().KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("open the session bucket: %v", err)
	}
	original.MachineID = "listener-b"
	original.Edge, original.Projects = NewEdgeBinding(token, "ada", 2_000), []string{"NEWER"}
	newer, err := encodeSessionEntry(original)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bucket.Put(sessionID, newer); err != nil {
		t.Fatalf("write %s's entry from another listener: %v", sessionID, err)
	}
	if _, _, err := registry.PutWithin(t.Context(), sessionID, SessionEntry{
		MachineID: "listener-a", Delivery: DeliveryConsumer, Edge: binding, Projects: []string{"BASE"},
	}, nil); err != nil {
		t.Fatalf("register over the stale copy of %s: %v", sessionID, err)
	}
	registered, revision := newestRecord(t, client, sessionID)
	if registered.MachineID != "listener-a" || registered.Edge.CheckedAt() != 2_000 || !slices.Equal(registered.Projects, []string{"NEWER"}) {
		t.Fatalf("registration wrote %+v; want listener-a and the newer answer from the leader", registered)
	}
	if err := registry.RecheckEdgeWithin(t.Context(), sessionID, NewEdgeBinding(token, "ada", 3_000), []string{"RECHECKED"}, nil); err != nil {
		t.Fatalf("recheck %s while direct gets answer a write behind: %v", sessionID, err)
	}
	if stored, after := newestRecord(t, client, sessionID); after <= revision || stored.MachineID != "listener-a" ||
		stored.Edge.CheckedAt() != 3_000 || !slices.Equal(stored.Projects, []string{"RECHECKED"}) {
		t.Fatalf("recheck wrote %+v at revision %d; want listener-a and the rechecked answer after revision %d", stored, after, revision)
	}
}

// A recheck that loses its write to a newer answer must use the leader's new
// record, not retry its original answer at the new revision.
func TestAnEdgeRecheckLeavesANewerAnswerWrittenSinceItsRead(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	edge := openBindingRegistry(t, client)
	other := openBindingRegistry(t, client)
	ctx := t.Context()
	const sessionID, token = "ses_recheck_raced", "tok-recheck-raced"
	settleBound(t, edge, sessionID, NewEdgeBinding(token, "ada", 1_000), "BASE")
	before, beforeRevision := newestRecord(t, client, sessionID)
	if err := edge.RecheckEdgeWithin(ctx, sessionID, NewEdgeBinding(token, "ada", 2_000), []string{"FIRST"}, nil); err != nil {
		t.Fatalf("recheck %s without a competing writer: %v", sessionID, err)
	}
	if stored, revision := newestRecord(t, client, sessionID); revision <= beforeRevision || stored.Edge.CheckedAt() != 2_000 ||
		!slices.Equal(stored.Projects, []string{"FIRST"}) || stored.UpdatedAt != before.UpdatedAt || stored.WrittenAt != before.WrittenAt {
		t.Fatalf("first recheck wrote %+v at revision %d; want the new answer without a heartbeat after revision %d", stored, revision, beforeRevision)
	}

	var winningRevision uint64
	seam := &raceOnFirstUpdate{KeyValue: edge.watcher.KV().Legacy(), before: func() {
		if err := other.RecheckEdgeWithin(ctx, sessionID, NewEdgeBinding(token, "ada", 4_000), []string{"WINNER"}, nil); err != nil {
			t.Fatalf("write the competing answer for %s: %v", sessionID, err)
		}
		_, winningRevision = newestRecord(t, client, sessionID)
	}}
	useKV(t, edge, seam)
	if err := edge.RecheckEdgeWithin(ctx, sessionID, NewEdgeBinding(token, "ada", 3_000), []string{"LOSER"}, nil); err != nil {
		t.Fatalf("recheck %s while a newer answer lands: %v", sessionID, err)
	}
	stored, revision := newestRecord(t, client, sessionID)
	if seam.updates != 1 || winningRevision <= beforeRevision || revision != winningRevision ||
		stored.Edge.CheckedAt() != 4_000 || !slices.Equal(stored.Projects, []string{"WINNER"}) {
		t.Fatalf("recheck attempted %d updates; stored %+v at revision %d; want one lost update and the newer answer at revision %d",
			seam.updates, stored, revision, winningRevision)
	}
}
