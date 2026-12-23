package session

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A listener built before the KV key check registered sessions under ids this one refuses to write
// (testnats.LegacyKeys). The registry opens over them and serves them from its cache, and removing
// one deletes it whether or not this build can read its key.
func TestASessionRegistryOverKeysAnEarlierListenerStoredServesAndDeletesThem(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	js, err := client.Conn.JetStream()
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	raw, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.SessionBucket, TTL: 10 * time.Second, Storage: natsgo.FileStorage})
	if err != nil {
		t.Fatalf("create session bucket: %v", err)
	}
	readable, unreadable := testnats.LegacyKeys(bus.SessionBucket, "s")
	for _, sessionID := range []string{"ses_ordinary", readable, unreadable} {
		entry, err := json.Marshal(SessionEntry{Port: 13381, MachineID: "earlier", UpdatedAt: time.Now().UnixMilli()})
		if err != nil {
			t.Fatalf("encode entry: %v", err)
		}
		if _, err := raw.Put(sessionID, entry); err != nil {
			t.Fatalf("store the %d-byte session: %v", len(sessionID), err)
		}
	}

	reg, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1), WithSessionTTL(10*time.Second))
	if err != nil {
		t.Fatalf("open over the earlier listener's keys: %v", err)
	}
	t.Cleanup(reg.StopWatch)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := reg.WaitForCacheReady(ctx); err != nil {
		t.Fatalf("wait for the cache: %v", err)
	}
	for _, sessionID := range []string{"ses_ordinary", readable, unreadable} {
		if _, err := reg.Get(sessionID); err != nil {
			t.Fatalf("get the %d-byte session: %v", len(sessionID), err)
		}
	}
	for _, sessionID := range []string{unreadable, readable} {
		if err := reg.Delete(context.Background(), sessionID); err != nil {
			t.Fatalf("delete the %d-byte session: %v", len(sessionID), err)
		}
		if _, err := reg.Get(sessionID); !errors.Is(err, natsgo.ErrKeyNotFound) {
			t.Fatalf("get the deleted %d-byte session = %v, want ErrKeyNotFound", len(sessionID), err)
		}
	}
	copyScope := func(context.Context, Stopping) error {
		t.Error("an unreadable legacy key must not supply a registration to copy")
		return nil
	}
	shared, err := encodeSessionEntry(SessionEntry{MachineID: "earlier", UpdatedAt: time.Now().UnixMilli()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Put(unreadable, shared); err != nil {
		t.Fatalf("store a legacy-length shared entry: %v", err)
	}
	testwait.Until(t, "the registry to observe the shared legacy-length entry", func() (bool, bool) {
		_, err := reg.Get(unreadable)
		return true, err == nil
	})
	if outcome, err := reg.StopWithin(ctx, unreadable, DeleteConditions{}, copyScope); err != nil || outcome != EntryDeleted {
		t.Fatalf("stop a shared legacy-length session: %s, %v", outcome, err)
	}
	// The old key is too long for a leader read, but the cached revision does
	// not authorize deleting a bound record.
	bound, err := encodeSessionEntry(SessionEntry{
		MachineID: "edge", UpdatedAt: time.Now().UnixMilli(), Delivery: DeliveryConsumer,
		Edge: NewEdgeBinding("token", "person", time.Now().UnixMilli()),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Put(unreadable, bound); err != nil {
		t.Fatalf("store a legacy-length bound entry: %v", err)
	}
	testwait.Until(t, "the registry to observe the bound legacy-length entry", func() (bool, bool) {
		stored, err := reg.Get(unreadable)
		return true, err == nil && stored.BoundTo("token")
	})
	if err := reg.Delete(ctx, unreadable); !errors.Is(err, ErrEdgeNotBound) {
		t.Fatalf("delete a bound legacy-length session: %v, want ErrEdgeNotBound", err)
	}
	if outcome, err := reg.StopWithin(ctx, unreadable, DeleteConditions{}, copyScope); err != nil || outcome != EntryKeptNotBound {
		t.Fatalf("stop a bound legacy-length session: %s, %v; want EntryKeptNotBound", outcome, err)
	}
	keys, err := raw.Keys()
	want := []string{"ses_ordinary", unreadable}
	slices.Sort(keys)
	slices.Sort(want)
	if err != nil || !slices.Equal(keys, want) {
		t.Fatalf("the bucket has %d keys after deletion attempts; want the ordinary and bound keys: %v", len(keys), err)
	}
}
