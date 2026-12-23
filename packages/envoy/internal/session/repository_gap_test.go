package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
)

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
	moved := &nats.APIError{Code: 400, ErrorCode: nats.JSErrCodeStreamWrongLastSequence, Description: "wrong last sequence: 1"}
	return 0, fmt.Errorf("%w: %w", moved, nats.ErrKeyRevisionMismatch)
}

// If this test fails because it is brittle, delete it.
func TestAnEntryWriteStopsAfterABoundOfLostWrites(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	registry, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1))
	if err != nil {
		t.Fatalf("open the registry: %v", err)
	}
	t.Cleanup(registry.StopWatch)
	const sessionID = "ses_lost_writes"
	if err := registry.Put(sessionID, SessionEntry{MachineID: "listener-a"}); err != nil {
		t.Fatalf("register %s: %v", sessionID, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var updates atomic.Int64
	useKV(t, registry, losingUpdateKV{KeyValue: registry.watcher.KV().Legacy(), updates: &updates, stop: 1000, cancel: cancel})
	for _, write := range []struct {
		what  string
		write func() error
	}{
		{"a registration (PutWithin)", func() error {
			_, _, err := registry.PutWithin(ctx, sessionID, SessionEntry{MachineID: "listener-a"}, nil)
			return err
		}},
		{"a gap mark (SetRepositoryGap)", func() error { return registry.SetRepositoryGap(ctx, sessionID, "a-mark", nil) }},
	} {
		updates.Store(0)
		err := write.write()
		if err == nil || ctx.Err() != nil || updates.Load() != entryWriteLosses {
			t.Fatalf("%s whose every update loses answered %v after %d updates, with its context ended: %v; want an error once it has lost %d",
				write.what, err, updates.Load(), ctx.Err() != nil, entryWriteLosses)
		}
	}
}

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

func TestAnEntryWriteReadsTheLeaderAfterALostWrite(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	registry, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1))
	if err != nil {
		t.Fatalf("open the registry: %v", err)
	}
	t.Cleanup(registry.StopWatch)
	const sessionID = "ses_stale_copy"
	if err := registry.Put(sessionID, SessionEntry{MachineID: "listener-a"}); err != nil {
		t.Fatalf("register %s: %v", sessionID, err)
	}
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
	if _, err := bucket.Put(sessionID, []byte(`{"machine_id":"listener-b"}`)); err != nil {
		t.Fatalf("write %s's entry from another listener: %v", sessionID, err)
	}
	for _, write := range []struct {
		what  string
		write func() error
	}{
		{"a registration over the stale copy (PutWithin)", func() error {
			_, _, err := registry.PutWithin(t.Context(), sessionID, SessionEntry{MachineID: "listener-a"}, nil)
			return err
		}},
		{"a gap mark (SetRepositoryGap)", func() error { return registry.SetRepositoryGap(t.Context(), sessionID, "a-mark", nil) }},
	} {
		if err := write.write(); err != nil {
			t.Fatalf("%s while the bucket's direct get answers a write behind: %v; want it written at the revision the leader holds", write.what, err)
		}
	}
	value, err := bucket.Get(sessionID)
	if err != nil {
		t.Fatalf("read %s's entry: %v", sessionID, err)
	}
	var entry SessionEntry
	if err := json.Unmarshal(value.Value(), &entry); err != nil || entry.MachineID != "listener-a" || entry.RepositoryGap != "a-mark" {
		t.Fatalf("%s's entry is %s (%v), want listener-a's registration with the mark a-mark", sessionID, value.Value(), err)
	}
}

func TestAnEntryWriteCarriesTheGapMarkOfTheEntryItReplaces(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	writer, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1))
	if err != nil {
		t.Fatalf("open the writing registry: %v", err)
	}
	marker, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1))
	if err != nil {
		t.Fatalf("open the marking registry: %v", err)
	}
	t.Cleanup(marker.StopWatch)
	ctx := t.Context()
	stored := func(sessionID string) SessionEntry {
		t.Helper()
		entry, err := marker.Refresh(ctx, sessionID)
		if err != nil {
			t.Fatalf("read %s's entry from the bucket: %v", sessionID, err)
		}
		return entry
	}
	const known, unknown = "ses_gap_known", "ses_gap_unknown"
	if err := writer.Put(known, SessionEntry{MachineID: "listener-a", Title: "registered"}); err != nil {
		t.Fatalf("register %s: %v", known, err)
	}
	writer.StopWatch()

	if err := marker.SetRepositoryGap(ctx, known, "mark-1", nil); err != nil {
		t.Fatalf("mark %s: %v", known, err)
	}
	if cached, err := writer.Get(known); err != nil || cached.RepositoryGap != "" {
		t.Fatalf("UNKNOWN: the writer's copy of %s reads %+v (%v), not the entry without the mark", known, cached, err)
	}
	if _, _, err := writer.PutWithin(ctx, known, SessionEntry{MachineID: "listener-a", Title: "renewed"}, nil); err != nil {
		t.Fatalf("renew %s over the writer's stale copy: %v", known, err)
	}
	if got := stored(known); got.Title != "renewed" || got.RepositoryGap != "mark-1" {
		t.Fatalf("after a write over a copy that lacks the mark %s's stored entry is %+v, want the write's title and the mark another listener set", known, got)
	}

	if err := marker.ClearRepositoryGap(ctx, known, "mark-1", nil); err != nil {
		t.Fatalf("clear %s's mark: %v", known, err)
	}
	if cached, err := writer.Get(known); err != nil || cached.RepositoryGap != "mark-1" {
		t.Fatalf("UNKNOWN: the writer's copy of %s reads %+v (%v), not the entry with the mark", known, cached, err)
	}
	if _, _, err := writer.PutWithin(ctx, known, SessionEntry{MachineID: "listener-a", Title: "renewed again", RepositoryGap: "mark-1"}, nil); err != nil {
		t.Fatalf("renew %s over the writer's stale copy: %v", known, err)
	}
	if got := stored(known); got.Title != "renewed again" || got.RepositoryGap != "" {
		t.Fatalf("after a write over a copy that holds a cleared mark %s's stored entry is %+v, want the write's title and no mark", known, got)
	}

	if err := marker.Put(unknown, SessionEntry{MachineID: "listener-b"}); err != nil {
		t.Fatalf("register %s on the other listener: %v", unknown, err)
	}
	if err := marker.SetRepositoryGap(ctx, unknown, "mark-2", nil); err != nil {
		t.Fatalf("mark %s: %v", unknown, err)
	}
	if _, err := writer.Get(unknown); err == nil {
		t.Fatalf("UNKNOWN: the writer's copy holds %s, so its write is not made over a copy that lacks the entry", unknown)
	}
	if _, _, err := writer.PutWithin(ctx, unknown, SessionEntry{MachineID: "listener-a"}, nil); err != nil {
		t.Fatalf("register %s on the writer's listener: %v", unknown, err)
	}
	if got := stored(unknown); got.MachineID != "listener-a" || got.RepositoryGap != "mark-2" {
		t.Fatalf("after the writer's first write of %s its stored entry is %+v, want the writer's machine and the mark the other listener set", unknown, got)
	}
}

func TestAGapMarkClearLeavesAMarkAnotherRelaySetSince(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	ctx := t.Context()
	relays := make([]*SessionRegistry, 2)
	for i := range relays {
		registry, err := OpenSessionRegistry(ctx, client.Conn, WithSessionReplicas(1))
		if err != nil {
			t.Fatalf("open relay %d's registry: %v", i, err)
		}
		t.Cleanup(registry.StopWatch)
		relays[i] = registry
	}
	first, second := relays[0], relays[1]
	stored := func() string {
		t.Helper()
		entry, err := second.Refresh(ctx, "ses_gap_handover")
		if err != nil {
			t.Fatalf("read ses_gap_handover's entry from the bucket: %v", err)
		}
		return entry.RepositoryGap
	}
	if err := first.Put("ses_gap_handover", SessionEntry{MachineID: "listener-a"}); err != nil {
		t.Fatalf("register ses_gap_handover: %v", err)
	}
	if err := first.SetRepositoryGap(ctx, "ses_gap_handover", "first-relays-mark", nil); err != nil {
		t.Fatalf("the first relay's mark: %v", err)
	}
	if err := second.SetRepositoryGap(ctx, "ses_gap_handover", "second-relays-mark", nil); err != nil {
		t.Fatalf("the second relay's mark: %v", err)
	}
	if got := stored(); got != "second-relays-mark" {
		t.Fatalf("UNKNOWN: the entry carries mark %q after the second relay's, want second-relays-mark", got)
	}
	if err := first.ClearRepositoryGap(ctx, "ses_gap_handover", "first-relays-mark", nil); err != nil {
		t.Fatalf("the first relay's clear: %v", err)
	}
	if got := stored(); got != "second-relays-mark" {
		t.Fatalf("after the first relay cleared the mark its frame carried the entry carries mark %q: the second relay's mark, which no frame has carried, is lost", got)
	}
	if err := second.ClearRepositoryGap(ctx, "ses_gap_handover", "second-relays-mark", nil); err != nil {
		t.Fatalf("the second relay's clear: %v", err)
	}
	if got := stored(); got != "" {
		t.Fatalf("after the second relay cleared its own mark the entry carries mark %q, want none", got)
	}
	err := first.SetRepositoryGap(ctx, "ses_gap_gone", "first-relays-mark", nil)
	if !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("a mark of a session the bucket holds no entry of answered %v, want an error naming the missing entry: the relay would acknowledge the event while no entry carries its mark", err)
	}
}

func TestARenewalLeavesAnEntryWrittenSinceItsRead(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	ctx := t.Context()
	edge, err := OpenSessionRegistry(ctx, client.Conn, WithSessionReplicas(1))
	if err != nil {
		t.Fatalf("open the edge's registry: %v", err)
	}
	t.Cleanup(edge.StopWatch)
	other, err := OpenSessionRegistry(ctx, client.Conn, WithSessionReplicas(1))
	if err != nil {
		t.Fatalf("open the other listener's registry: %v", err)
	}
	t.Cleanup(other.StopWatch)
	const sessionID = "ses_renewal_raced"
	read := func() (SessionEntry, uint64) {
		t.Helper()
		bucket, err := client.JS().KeyValue(bus.SessionBucket)
		if err != nil {
			t.Fatalf("open the session bucket: %v", err)
		}
		value, err := bucket.Get(sessionID)
		if err != nil {
			t.Fatalf("read %s's entry: %v", sessionID, err)
		}
		var entry SessionEntry
		if err := json.Unmarshal(value.Value(), &entry); err != nil {
			t.Fatalf("decode %s's entry: %v", sessionID, err)
		}
		return entry, value.Revision()
	}
	ours := func(entry SessionEntry) bool { return entry.MachineID == "edge-a" }
	if err := edge.Put(sessionID, SessionEntry{MachineID: "edge-a", Title: "edge-a's", Projects: []string{"PRIV"}}); err != nil {
		t.Fatalf("register %s at the edge: %v", sessionID, err)
	}
	if err := other.SetRepositoryGap(ctx, sessionID, "a-mark", nil); err != nil {
		t.Fatalf("mark %s: %v", sessionID, err)
	}
	before, beforeRevision := read()
	if err := edge.RenewWithin(ctx, sessionID, ours, nil); err != nil {
		t.Fatalf("renew %s: %v", sessionID, err)
	}
	if renewed, revision := read(); revision <= beforeRevision || renewed.Title != "edge-a's" || renewed.RepositoryGap != "a-mark" || renewed.UpdatedAt < before.UpdatedAt {
		t.Fatalf("after a renewal no write raced %s's entry is %+v at revision %d, want edge-a's, its mark, past revision %d", sessionID, renewed, revision, beforeRevision)
	}

	var asked []SessionEntry
	err = edge.RenewWithin(ctx, sessionID, func(entry SessionEntry) bool {
		asked = append(asked, entry)
		if len(asked) == 1 {
			if _, _, err := other.PutWithin(ctx, sessionID, SessionEntry{MachineID: "edge-b", Title: "edge-b's", Projects: []string{"PRIV"}}, nil); err != nil {
				t.Errorf("register %s at the other listener: %v", sessionID, err)
			}
		}
		return ours(entry)
	}, nil)
	if err != nil {
		t.Fatalf("renew %s while the other listener registers it: %v", sessionID, err)
	}
	if got, _ := read(); got.MachineID != "edge-b" || got.Title != "edge-b's" {
		t.Fatalf("after the renewal %s's entry is %+v: the other listener's registration, written after the renewal's read, is overwritten with the entry it read", sessionID, got)
	}
	if len(asked) != 2 || asked[1].MachineID != "edge-b" {
		t.Fatalf("the renewal asked its check of %d entries (%+v), want two: the entry it first read, then the other listener's, read again after its write lost", len(asked), asked)
	}
}
