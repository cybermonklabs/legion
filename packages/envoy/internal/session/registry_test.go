package session

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func setupNATS(t *testing.T, options ...bus.ConnectOption) *bus.Client {
	t.Helper()
	return setupSessionBus(t, testnats.URL(t), options...)
}

func setupSessionBus(t *testing.T, uri string, options ...bus.ConnectOption) *bus.Client {
	t.Helper()
	client, err := bus.ConnectOwningStream([]string{uri}, append([]bus.ConnectOption{bus.WithReplicas(1)}, options...)...)
	if err != nil {
		t.Fatalf("failed to connect bus: %v", err)
	}
	bustest.Fixture(client.Conn)
	t.Cleanup(client.Close)
	return client
}

// agelessSessionBucket creates the test's session bucket with no maximum age before a registry
// opens it, so the server drops no record while the test runs. A registry opened on it keeps the
// bucket as it is (bus.EnsureKeyValue) and, finding no TTL there, expires its rows by the TTL it
// was opened with (WithSessionTTL), measured on its own clock alone: a test that holds that clock
// (heldClock) decides when a row passes its deadline, and the server's real time decides nothing.
// It returns the bucket, for a test that writes to it before a registry opens it. The create and
// every request through the bucket it returns wait until the test's give-up
// (jetStreamUntilGiveUp), not nats.go's own five seconds.
func agelessSessionBucket(t *testing.T, client *bus.Client) natsgo.KeyValue {
	t.Helper()
	js, err := jetStreamUntilGiveUp(t, client.Conn)
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	kv, err := js.CreateKeyValue(&natsgo.KeyValueConfig{Bucket: bus.SessionBucket, Replicas: 1, Storage: natsgo.FileStorage})
	if err != nil {
		t.Fatalf("create the session bucket with no maximum age: %v", err)
	}
	return kv
}

// recordCreated is the moment the server stored key's latest record in kv, which a registry
// measures that record's deadline from once its watcher delivers it (expiryFor). The server stamps
// it in real time and no registry clock moves it, so a test that moves a held clock past a
// deadline moves it to a moment computed from here.
func recordCreated(t *testing.T, kv natsgo.KeyValue, key string) time.Time {
	t.Helper()
	entry, err := kv.Get(key)
	if err != nil {
		t.Fatalf("read %s's record: %v", key, err)
	}
	return entry.Created()
}

func TestSessionEntry_HostOrMachine(t *testing.T) {
	t.Parallel()
	reported := SessionEntry{MachineID: "example-listener", Host: "example-host-b"}
	if got := reported.HostOrMachine(); got != "example-host-b" {
		t.Fatalf("HostOrMachine() = %q, want the reported host", got)
	}

	legacy := SessionEntry{MachineID: "example-listener"}
	if got := legacy.HostOrMachine(); got != "example-listener" {
		t.Fatalf("HostOrMachine() = %q, want the fallback to MachineID for a session with no reported host", got)
	}
}

// If this test fails because it is brittle, delete it.
func TestSessionEntryTmuxPlaceSurvivesTheBucketAndIsOmittedWhenNil(t *testing.T) {
	t.Parallel()
	placed := SessionEntry{MachineID: "example-listener", TmuxPlace: &TmuxPlace{
		Socket:      "/tmp/tmux-1000/default",
		ServerPID:   "4242",
		SessionName: "legion",
		WindowID:    "@7",
		WindowIndex: 3,
		WindowName:  "infra-883",
		PaneID:      "%12",
		PaneIndex:   1,
		Layout:      "a1b2,180x44,0,0,7",
		Zoomed:      true,
	}}
	stored, err := json.Marshal(placed)
	if err != nil {
		t.Fatalf("encode the placed entry: %v", err)
	}
	var read SessionEntry
	if err := json.Unmarshal(stored, &read); err != nil {
		t.Fatalf("decode the placed entry: %v", err)
	}
	if read.TmuxPlace == nil || *read.TmuxPlace != *placed.TmuxPlace {
		t.Fatalf("place read back = %+v, want %+v", read.TmuxPlace, placed.TmuxPlace)
	}

	outside, err := json.Marshal(SessionEntry{MachineID: "example-listener"})
	if err != nil {
		t.Fatalf("encode the entry of a session outside tmux: %v", err)
	}
	if bytes.Contains(outside, []byte("tmux_place")) {
		t.Fatalf("entry of a session outside tmux = %s, want no tmux_place key", outside)
	}

	dropped := *placed.TmuxPlace
	dropped.Layout = ""
	encoded, err := json.Marshal(dropped)
	if err != nil {
		t.Fatalf("encode the place whose layout the client dropped: %v", err)
	}
	if bytes.Contains(encoded, []byte("layout")) {
		t.Fatalf("place with no layout = %s, want no layout key", encoded)
	}
}

func TestSessionRegistryRoundTripsRegistrationMetadata(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	reg, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1))
	if err != nil {
		t.Fatalf("failed to open session registry: %v", err)
	}

	entry := SessionEntry{
		Port:             13381,
		MachineID:        "test-machine",
		Plugin:           "@sjawhar/claude-envoy",
		PluginVersion:    "afe10b2f3e1b",
		ClientInstanceID: "4f1c2a9e8b7d6c5a4f1c2a9e8b7d6c5a",
	}
	if err := reg.Put("ses_test", entry); err != nil {
		t.Fatalf("put failed: %v", err)
	}

	got, err := reg.RefreshFromLeader(t.Context(), "ses_test")
	if err != nil {
		t.Fatalf("read registration from the bucket leader: %v", err)
	}
	if got.Port != entry.Port || got.MachineID != entry.MachineID ||
		got.Plugin != entry.Plugin || got.PluginVersion != entry.PluginVersion ||
		got.ClientInstanceID != entry.ClientInstanceID {
		t.Fatalf("stored registration = %+v, want the metadata from %+v", got, entry)
	}

	entry.ClientInstanceID = ""
	if err := reg.Put("ses_test", entry); err != nil {
		t.Fatalf("put without client instance ID: %v", err)
	}
	got, err = reg.RefreshFromLeader(t.Context(), "ses_test")
	if err != nil || got.ClientInstanceID != "" || got.Plugin != entry.Plugin || got.PluginVersion != entry.PluginVersion {
		t.Fatalf("stored registration after refresh = %+v, %v; want the same plugin and no client instance ID", got, err)
	}
}

// An entry leaves once its TTL has passed. The bucket has no maximum age of its own
// (agelessSessionBucket) and the registry reads a clock the test holds (heldClock), so the entry
// passes its deadline when the test moves that clock past it.
func TestSessionRegistry_TTLExpiry(t *testing.T) {
	t.Parallel()
	const ttl = 2 * time.Second
	clock := &heldClock{now: time.Now()}
	client := givenUpClient(t)
	agelessSessionBucket(t, client)
	reg := givenUpRegistry(t, client, WithSessionTTL(ttl), WithSessionClock(clock.Now))

	entry := SessionEntry{Port: 13381, MachineID: "test-machine", Dir: "/test"}
	if err := reg.Put("ses_expiry", entry); err != nil {
		t.Fatalf("put failed: %v", err)
	}

	if _, err := reg.Get("ses_expiry"); err != nil {
		t.Fatalf("expected entry to exist immediately: %v", err)
	}

	// The row's deadline is one TTL past the write's own UpdatedAt (the held clock) until the
	// watcher delivers its record, and one TTL past the record's Created after that. Created is
	// the later of the two, so a moment past it is past the deadline either way.
	clock.moveTo(recordCreated(t, reg.watcher.KV().Legacy(), "ses_expiry").Add(ttl + time.Millisecond))
	if _, err := reg.Get("ses_expiry"); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("Get(ses_expiry) past its TTL = %v, want %v", err, natsgo.ErrKeyNotFound)
	}
}

// A second write moves the entry's deadline past the first one's. The bucket has no maximum age of
// its own and the registry reads a clock the test holds, so the entry is read at a moment computed
// from the two writes, past the first one's deadline and before the second one's.
// If this test fails because it is brittle, delete it.
func TestSessionRegistry_PutRefreshesTTL(t *testing.T) {
	t.Parallel()
	const (
		ttl = 2 * time.Second
		id  = "ses_refresh"
	)
	clock := &heldClock{now: time.Now()}
	client := givenUpClient(t)
	agelessSessionBucket(t, client)
	reg := givenUpRegistry(t, client, WithSessionTTL(ttl), WithSessionClock(clock.Now))
	kv := reg.watcher.KV().Legacy()

	entry := SessionEntry{Port: 13381, MachineID: "test-machine", Dir: "/test"}
	if err := reg.Put(id, entry); err != nil {
		t.Fatalf("put failed: %v", err)
	}
	first := recordCreated(t, kv, id)
	// The refresh is stamped past the first record's Created: Put writes the held clock's whole
	// milliseconds as UpdatedAt.
	clock.moveTo(first.Add(2 * time.Millisecond))
	written := time.UnixMilli(clock.Now().UnixMilli())
	if err := reg.Put(id, entry); err != nil {
		t.Fatalf("refresh put failed: %v", err)
	}
	second := recordCreated(t, kv, id)
	// The row holds the refresh at its revision in one of two forms, whichever reached the copy
	// last, since the copy refuses only lower revisions: Put's own write, due one TTL past its
	// UpdatedAt, or the watcher's delivery, due one TTL past its Created. The first record's
	// deadline is one TTL past its Created at the latest. So a moment past that and short of the
	// earlier of the refresh's two deadlines answers the same whichever form the row holds.
	refreshed := second
	if written.Before(refreshed) {
		refreshed = written
	}
	if !refreshed.After(first) {
		t.Fatalf("the refresh was written at %v and stored at %v, not both after the first record's %v, so no moment lies between their deadlines", written, second, first)
	}
	clock.moveTo(first.Add(ttl).Add(refreshed.Sub(first) / 2))
	if _, err := reg.Get(id); err != nil {
		t.Fatalf("expected entry to still exist after TTL refresh, got: %v", err)
	}
}

// If this test fails because it is brittle, delete it.
func TestSessionRegistry_Delete(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	reg, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1), WithSessionTTL(0))
	if err != nil {
		t.Fatalf("failed to open session registry: %v", err)
	}

	entry := SessionEntry{Port: 13381, MachineID: "test-machine", Dir: "/test"}
	if err := reg.Put("ses_del", entry); err != nil {
		t.Fatalf("seed ses_del: %v", err)
	}

	if err := reg.Delete(context.Background(), "ses_del"); err != nil {
		t.Fatalf("delete failed: %v", err)
	}

	_, err = reg.Get("ses_del")
	if err == nil {
		t.Fatal("expected error after delete")
	}
}

func TestSessionRegistryDeleteIf_DeletesTheSameInstancesEntry(t *testing.T) {
	t.Parallel()
	reg := openRegistryForInstanceDelete(t)
	const sessionID = "ses_instance_same"
	putForInstanceDelete(t, reg, sessionID, "4f1c2a9e8b7d6c5a4f1c2a9e8b7d6c5a")

	outcome, err := reg.DeleteIf(context.Background(), sessionID, DeleteConditions{ClientInstanceID: "4f1c2a9e8b7d6c5a4f1c2a9e8b7d6c5a"})
	if err != nil {
		t.Fatalf("DeleteIf: %v", err)
	}
	if outcome != EntryDeleted {
		t.Fatalf("DeleteIf = %s, want %s for an entry its own client instance deregistered", outcome, EntryDeleted)
	}
	if _, err := reg.watcher.KV().Get(sessionID); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("read the deleted key: %v, want nats.ErrKeyNotFound", err)
	}
	if _, err := reg.Get(sessionID); err == nil {
		t.Fatal("the cache still answers with the deleted entry")
	}
}

func TestSessionRegistryDeleteIf_KeepsAnotherInstancesEntry(t *testing.T) {
	t.Parallel()
	reg := openRegistryForInstanceDelete(t)
	const sessionID = "ses_instance_other"
	putForInstanceDelete(t, reg, sessionID, "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2")

	outcome, err := reg.DeleteIf(context.Background(), sessionID, DeleteConditions{ClientInstanceID: "4f1c2a9e8b7d6c5a4f1c2a9e8b7d6c5a"})
	if err != nil {
		t.Fatalf("DeleteIf: %v", err)
	}
	if outcome != EntryKeptForAnotherInstance {
		t.Fatalf("DeleteIf = %s, want %s for another client instance's live entry", outcome, EntryKeptForAnotherInstance)
	}
	stored, err := reg.Get(sessionID)
	if err != nil {
		t.Fatalf("Get the kept entry: %v", err)
	}
	if stored.ClientInstanceID != "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2" {
		t.Fatalf("got %+v, want the other client instance's entry kept as it was", stored)
	}
}

func TestSessionRegistryDeleteIf_DeletesAnEntryThatNamesNoInstance(t *testing.T) {
	t.Parallel()
	reg := openRegistryForInstanceDelete(t)
	const sessionID = "ses_instance_absent_stored"
	putForInstanceDelete(t, reg, sessionID, "")

	outcome, err := reg.DeleteIf(context.Background(), sessionID, DeleteConditions{ClientInstanceID: "4f1c2a9e8b7d6c5a4f1c2a9e8b7d6c5a"})
	if err != nil {
		t.Fatalf("DeleteIf: %v", err)
	}
	if outcome != EntryDeleted {
		t.Fatalf("DeleteIf = %s, want %s for an entry that carries no client instance id", outcome, EntryDeleted)
	}
	if _, err := reg.Get(sessionID); err == nil {
		t.Fatal("the cache still answers with the deleted entry")
	}
}

func TestSessionRegistryDeleteIf_WithNoInstanceIDDeletesWhateverIsStored(t *testing.T) {
	t.Parallel()
	reg := openRegistryForInstanceDelete(t)
	const sessionID = "ses_instance_absent_requested"
	putForInstanceDelete(t, reg, sessionID, "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2")

	outcome, err := reg.DeleteIf(context.Background(), sessionID, DeleteConditions{})
	if err != nil {
		t.Fatalf("DeleteIf: %v", err)
	}
	if outcome != EntryDeleted {
		t.Fatalf("DeleteIf = %s, want %s for a request naming no client instance id", outcome, EntryDeleted)
	}
	if _, err := reg.Get(sessionID); err == nil {
		t.Fatal("the cache still answers with the deleted entry")
	}
}

// If this test fails because it is brittle, delete it.
func TestSessionRegistryDeleteIf_AbsentKeyAnswersDeleted(t *testing.T) {
	t.Parallel()
	reg := openRegistryForInstanceDelete(t)

	outcome, err := reg.DeleteIf(context.Background(), "ses_instance_missing", DeleteConditions{ClientInstanceID: "4f1c2a9e8b7d6c5a4f1c2a9e8b7d6c5a"})
	if err != nil {
		t.Fatalf("DeleteIf: %v", err)
	}
	if outcome != EntryDeleted {
		t.Fatalf("DeleteIf = %s, want %s for an absent key", outcome, EntryDeleted)
	}
}

func TestSessionRegistryDeleteIf_RetriesOnceAfterALostCompareAndSwap(t *testing.T) {
	t.Parallel()
	reg := openRegistryForInstanceDelete(t)
	const (
		sessionID  = "ses_instance_race"
		instanceID = "4f1c2a9e8b7d6c5a4f1c2a9e8b7d6c5a"
	)
	putForInstanceDelete(t, reg, sessionID, instanceID)
	heartbeat, err := json.Marshal(SessionEntry{
		Port:             13381,
		MachineID:        "test-machine",
		ClientInstanceID: instanceID,
		UpdatedAt:        time.Now().UnixMilli(),
	})
	if err != nil {
		t.Fatalf("encode the interleaved heartbeat: %v", err)
	}
	deletes := heartbeatBeforeDeletes(t, reg, sessionID, heartbeat, 1)

	outcome, err := reg.DeleteIf(context.Background(), sessionID, DeleteConditions{ClientInstanceID: instanceID})
	if err != nil {
		t.Fatalf("DeleteIf: %v", err)
	}
	if outcome != EntryDeleted {
		t.Fatalf("DeleteIf = %s, want %s where its own heartbeat only lost it one compare-and-swap", outcome, EntryDeleted)
	}
	if got := deletes(); got != 2 {
		t.Fatalf("made %d fenced deletes, want the one retry (2)", got)
	}
	if _, err := reg.watcher.KV().Get(sessionID); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("read the deleted key: %v, want nats.ErrKeyNotFound", err)
	}
	if _, err := reg.Get(sessionID); err == nil {
		t.Fatal("the cache still answers with the deleted entry")
	}
}

// If this test fails because it is brittle, delete it.
func TestSessionRegistryDeleteIf_DeletesAMalformedValueThatNamesAnotherInstance(t *testing.T) {
	t.Parallel()
	var logs logtest.Buffer
	// No TTL: expiry must not hide a broken delete of the malformed value.
	reg := givenUpRegistry(t, givenUpClient(t), WithSessionLogger(slog.New(slog.NewTextHandler(&logs, nil))))
	waitFollowing(t, reg)

	const sessionID = "ses_instance_malformed"
	if _, err := reg.watcher.KV().Put(sessionID, []byte(`{"client_instance_id":"b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2","port":"not a port"}`)); err != nil {
		t.Fatalf("put the malformed value: %v", err)
	}

	outcome, err := reg.DeleteIf(context.Background(), sessionID, DeleteConditions{ClientInstanceID: "4f1c2a9e8b7d6c5a4f1c2a9e8b7d6c5a"})
	if err != nil {
		t.Fatalf("DeleteIf: %v", err)
	}
	if outcome != EntryDeleted {
		t.Fatalf("DeleteIf = %s, want %s for a value this build cannot read", outcome, EntryDeleted)
	}
	if _, err := reg.watcher.KV().Get(sessionID); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("read the deleted key: %v, want nats.ErrKeyNotFound", err)
	}
	waitFor(t, "the conditional delete's warning about the malformed value", func() bool {
		return strings.Contains(logs.String(), "session registry deleting a malformed value under a stop or a conditional delete")
	})
}

func TestSessionRegistryDeleteIf_KeepsTheEntryAfterTwoLostCompareAndSwaps(t *testing.T) {
	t.Parallel()
	reg := openRegistryForInstanceDelete(t)
	const (
		sessionID  = "ses_instance_race_lost"
		instanceID = "4f1c2a9e8b7d6c5a4f1c2a9e8b7d6c5a"
	)
	putForInstanceDelete(t, reg, sessionID, instanceID)
	heartbeat, err := json.Marshal(SessionEntry{
		Port:             13381,
		MachineID:        "test-machine",
		ClientInstanceID: instanceID,
		UpdatedAt:        time.Now().UnixMilli(),
	})
	if err != nil {
		t.Fatalf("encode the interleaved heartbeat: %v", err)
	}
	deletes := heartbeatBeforeDeletes(t, reg, sessionID, heartbeat, 2)

	outcome, err := reg.DeleteIf(context.Background(), sessionID, DeleteConditions{ClientInstanceID: instanceID})
	if err != nil {
		t.Fatalf("DeleteIf: %v", err)
	}
	if outcome != EntryKeptAfterLostRace {
		t.Fatalf("DeleteIf = %s, want %s after both compare-and-swaps lost", outcome, EntryKeptAfterLostRace)
	}
	if got := deletes(); got != 2 {
		t.Fatalf("made %d fenced deletes, want the one retry (2)", got)
	}
	if _, err := reg.watcher.KV().Get(sessionID); err != nil {
		t.Fatalf("read the entry that stayed: %v, want it still stored", err)
	}
}

func heartbeatBeforeDeletes(t *testing.T, reg *SessionRegistry, sessionID string, heartbeat []byte, lost int) func() int {
	t.Helper()
	race := &faultyDeleteKeyValue{KeyValue: reg.watcher.KV().Legacy()}
	rebuildWatcher(t, reg, wrappedHandle(reg, race), sessionCache{reg})
	race.armFault(func(n int) error {
		if n > lost {
			return nil
		}
		_, err := race.KeyValue.Put(sessionID, heartbeat)
		return err
	})
	return func() int {
		race.mu.Lock()
		defer race.mu.Unlock()
		return race.deletes
	}
}

func TestSessionRegistryDeleteIf_KeepsARegistrationWrittenAfterTheMoment(t *testing.T) {
	t.Parallel()
	reg := openRegistryForInstanceDelete(t)
	const sessionID = "ses_registered_again"
	putForInstanceDelete(t, reg, sessionID, "")
	stored, err := reg.Get(sessionID)
	if err != nil {
		t.Fatalf("read the registration back: %v", err)
	}

	outcome, err := reg.DeleteIf(context.Background(), sessionID, DeleteConditions{NotRegisteredAfter: stored.UpdatedAt - 1})
	if err != nil {
		t.Fatalf("DeleteIf: %v", err)
	}
	if outcome != EntryKeptForALaterRegistration {
		t.Fatalf("DeleteIf = %s, want %s for a registration newer than the stop", outcome, EntryKeptForALaterRegistration)
	}
	kept, err := reg.watcher.KV().Get(sessionID)
	if err != nil {
		t.Fatalf("read the registration that stayed: %v, want it still stored", err)
	}
	if _, err := reg.Get(sessionID); err != nil {
		t.Fatalf("the cache dropped the registration that stayed: %v (revision %d)", err, kept.Revision())
	}
}

func TestSessionRegistryDeleteIf_DeletesARegistrationNoNewerThanTheMoment(t *testing.T) {
	t.Parallel()
	reg := openRegistryForInstanceDelete(t)
	const sessionID = "ses_still_the_dead_launchs"
	putForInstanceDelete(t, reg, sessionID, "")
	stored, err := reg.Get(sessionID)
	if err != nil {
		t.Fatalf("read the registration back: %v", err)
	}

	outcome, err := reg.DeleteIf(context.Background(), sessionID, DeleteConditions{NotRegisteredAfter: stored.UpdatedAt})
	if err != nil {
		t.Fatalf("DeleteIf: %v", err)
	}
	if outcome != EntryDeleted {
		t.Fatalf("DeleteIf = %s, want %s for the registration the stop belongs to", outcome, EntryDeleted)
	}
	if _, err := reg.watcher.KV().Get(sessionID); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("read the deleted key: %v, want nats.ErrKeyNotFound", err)
	}
}

func TestSessionRegistryDeleteIf_KeepsTheEntryUnlessBothConditionsHold(t *testing.T) {
	t.Parallel()
	reg := openRegistryForInstanceDelete(t)
	const (
		registered = "4f1c2a9e8b7d6c5a4f1c2a9e8b7d6c5a"
		another    = "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2"
	)
	for _, tc := range []struct {
		name      string
		sessionID string
		instance  string
		before    bool
		want      DeleteOutcome
	}{
		{"both hold", "ses_both_hold", registered, false, EntryDeleted},
		{"the instance alone holds", "ses_instance_alone", registered, true, EntryKeptForALaterRegistration},
		{"the moment alone holds", "ses_moment_alone", another, false, EntryKeptForAnotherInstance},
		{"neither holds", "ses_neither", another, true, EntryKeptForAnotherInstance},
	} {
		t.Run(tc.name, func(t *testing.T) {
			putForInstanceDelete(t, reg, tc.sessionID, registered)
			stored, err := reg.Get(tc.sessionID)
			if err != nil {
				t.Fatalf("read the registration back: %v", err)
			}
			moment := stored.UpdatedAt
			if tc.before {
				moment--
			}

			outcome, err := reg.DeleteIf(context.Background(), tc.sessionID, DeleteConditions{ClientInstanceID: tc.instance, NotRegisteredAfter: moment})
			if err != nil {
				t.Fatalf("DeleteIf: %v", err)
			}
			if outcome != tc.want {
				t.Fatalf("DeleteIf naming instance %s and moment %d over a registration of %s at %d = %s, want %s",
					tc.instance, moment, registered, stored.UpdatedAt, outcome, tc.want)
			}
			bucket, err := reg.watcher.KV().Get(tc.sessionID)
			if tc.want == EntryDeleted {
				if !errors.Is(err, natsgo.ErrKeyNotFound) {
					t.Fatalf("read the deleted key: %v, want nats.ErrKeyNotFound", err)
				}
				if _, err := reg.Get(tc.sessionID); err == nil {
					t.Fatal("the cache still answers with the deleted entry")
				}
				return
			}
			if err != nil {
				t.Fatalf("read the registration that stayed: %v, want it still stored", err)
			}
			kept, err := DecodeEntry(tc.sessionID, bucket.Value())
			if err != nil || kept.ClientInstanceID != registered || kept.UpdatedAt != stored.UpdatedAt {
				t.Fatalf("the bucket holds %+v (%v), want the registration of %s at %d as it was", kept, err, registered, stored.UpdatedAt)
			}
			if cached, err := reg.Get(tc.sessionID); err != nil || cached.UpdatedAt != stored.UpdatedAt {
				t.Fatalf("the cache answers %+v (%v), want the registration that stayed", cached, err)
			}
		})
	}
}

// openRegistryForInstanceDelete opens a registry whose cache has caught up with its bucket, so a
// conditional-delete test reads what it seeded and nothing else. The registry fixture has no TTL,
// so nothing the test seeded expires however long the machine takes between the seed and the
// reads after it.
func openRegistryForInstanceDelete(t *testing.T) *SessionRegistry {
	t.Helper()
	reg := givenUpRegistry(t, givenUpClient(t))
	cacheReady(t, reg)
	return reg
}

func putForInstanceDelete(t *testing.T, reg *SessionRegistry, sessionID, instanceID string) {
	t.Helper()
	entry := SessionEntry{Port: 13381, MachineID: "test-machine", Dir: "/test", ClientInstanceID: instanceID}
	if err := testnats.AwaitWrite(t, "the registration of "+sessionID, func(ctx context.Context) error {
		_, _, err := reg.PutWithin(ctx, sessionID, entry, nil)
		return err
	}); err != nil {
		t.Fatalf("Put %s: %v", sessionID, err)
	}
}

func TestSessionRegistry_Ping_ClosedConnReturnsError(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	reg, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1), WithSessionTTL(10*time.Second))
	if err != nil {
		t.Fatalf("failed to open: %v", err)
	}
	if err := reg.Ping(); err != nil {
		t.Fatalf("sanity: Ping before close: %v", err)
	}

	client.Close()

	if err := reg.Ping(); err == nil {
		t.Fatal("Ping after conn close should return error")
	}
}

func TestSessionRegistry_RewatchRestartsStoppedWatcher(t *testing.T) {
	t.Parallel()
	client := givenUpClient(t)
	// No TTL: nothing expires, so the record written after the rewatch is read however long the
	// machine takes to deliver it.
	held := &heldClock{now: time.Now()}
	registry, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1), WithSessionTTL(0), WithSessionClock(held.Now), withSessionTimerClock(clocktest.New(held.Now())))
	if err != nil {
		t.Fatalf("open session registry: %v", err)
	}
	t.Cleanup(registry.StopWatch)
	cacheReady(t, registry)

	url := client.Conn.ConnectedUrl()
	client.Close()
	waitFor(t, "the watcher to stop with the connection", func() bool { return registry.WatchErr() != nil })
	if err := registry.Ping(); err == nil {
		t.Fatal("stopped watcher should make the registry unhealthy")
	}

	// The replacement is a bus client's, with the client fixture's bounds, so the Rewatch's handle
	// open and stream read, the Ping's stream read and the new watcher's consumer create each end at
	// the test's give-up: on a connection no bus client owns, the bus bounds the first three by
	// bus.RequestTimeout's 10 s.
	replacement := bustest.Client(t, url, givenUpOptions(t)...)
	if err := registry.Rewatch(testwait.Context(t), replacement.Conn); err != nil {
		t.Fatalf("rewatch registry: %v", err)
	}
	if err := registry.Ping(); err != nil {
		t.Fatalf("ping after rewatch: %v", err)
	}

	js, err := jetStreamUntilGiveUp(t, replacement.Conn)
	if err != nil {
		t.Fatalf("open replacement JetStream: %v", err)
	}
	kv, err := js.KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("open replacement session bucket: %v", err)
	}
	entry := SessionEntry{Port: 13381, MachineID: "replacement", Dir: "/replacement"}
	value, err := json.Marshal(entry)
	if err != nil {
		t.Fatalf("marshal replacement entry: %v", err)
	}
	if _, err := kv.Put("ses_after_rewatch", value); err != nil {
		t.Fatalf("put replacement entry: %v", err)
	}
	waitFor(t, "the rewatched cache to take ses_after_rewatch", func() bool {
		got, err := registry.Get("ses_after_rewatch")
		return err == nil && reflect.DeepEqual(got, entry)
	})
}

// If this test fails because it is brittle, delete it.
func TestSessionRegistryWatcherEvictsMalformedValue(t *testing.T) {
	t.Parallel()
	var logs logtest.Buffer
	client := givenUpClient(t)
	// No TTL: nothing expires, so only the watcher's eviction of the malformed value empties the
	// cache. With a TTL the entry's own deadline would empty it too, and the wait below, which ends
	// at the test's deadline rather than at a span, would pass with the eviction broken.
	reg := givenUpRegistry(t, client, WithSessionLogger(slog.New(slog.NewTextHandler(&logs, nil))))
	cacheReady(t, reg)

	const sessionID = "ses_malformed"
	if err := reg.Put(sessionID, SessionEntry{Port: 13381, MachineID: "example-host", Dir: "/example"}); err != nil {
		t.Fatalf("Put: %v", err)
	}
	revision, err := reg.watcher.KV().Put(sessionID, []byte("{"))
	if err != nil {
		t.Fatalf("put malformed value: %v", err)
	}
	waitForSessionEviction(t, reg, sessionID)

	for _, want := range []string{
		"level=WARN",
		"key=" + sessionID,
		"revision=" + strconv.FormatUint(revision, 10),
	} {
		waitFor(t, "the watcher's warning to carry "+want, func() bool {
			return strings.Contains(logs.String(), want)
		})
	}
	t.Logf("session watcher malformed-value warning: %s", strings.TrimSpace(logs.String()))
}

func TestSessionRegistryPutDoesNotOverwriteNewerWatcherValue(t *testing.T) {
	t.Parallel()
	client := givenUpClient(t)
	// No TTL: nothing expires, so the read at the end finds the remote entry however long the
	// machine takes after its write.
	reg := givenUpRegistry(t, client)
	cacheReady(t, reg)

	const sessionID = "ses_revision"
	raw := reg.watcher.KV()
	rebuildWatcher(t, reg, wrappedHandle(reg, &interleavingSessionWriteKeyValue{
		KeyValue: raw.Legacy(),
		afterFirstWrite: func() {
			remote := SessionEntry{Port: 13382, MachineID: "remote-host", Dir: "/remote"}
			buf, err := json.Marshal(remote)
			if err != nil {
				t.Fatalf("marshal remote entry: %v", err)
			}
			if _, err := raw.Put(sessionID, buf); err != nil {
				t.Fatalf("put remote entry: %v", err)
			}
			waitFor(t, "the watcher to deliver the remote entry", func() bool {
				got, err := reg.Get(sessionID)
				return err == nil && got.Port == remote.Port
			})
		},
	}), sessionCache{reg})
	if err := reg.Put(sessionID, SessionEntry{Port: 13381, MachineID: "local-host", Dir: "/local"}); err != nil {
		t.Fatalf("Put: %v", err)
	}

	got, err := reg.Get(sessionID)
	if err != nil {
		t.Fatalf("Get after interleaving: %v", err)
	}
	if got.Port != 13382 || got.MachineID != "remote-host" {
		t.Fatalf("older write-through restored local entry: %+v", got)
	}
}

// If this test fails because it is brittle, delete it.
func TestSessionRegistryDeleteHistoryFailureSuppressesStaleWatcherUpdate(t *testing.T) {
	t.Parallel()
	client := givenUpClient(t)
	// No TTL: expiry must not hide a stale watcher update that bypassed the revision fence.
	reg := givenUpRegistry(t, client)
	cacheReady(t, reg)

	const sessionID = "ses_delete"
	item := SessionEntry{Port: 13381, MachineID: "example-host", Dir: "/example"}
	if err := reg.Put(sessionID, item); err != nil {
		t.Fatalf("Put: %v", err)
	}
	entry, err := reg.watcher.KV().Get(sessionID)
	if err != nil {
		t.Fatalf("Get seeded entry: %v", err)
	}
	base := reg.watch().KV()
	history := &historyFailSessionJS{KeyValue: base.WatchHandle(), key: sessionID, err: errors.New("injected history failure")}
	held := &holdingCache{Cache: sessionCache{reg}}
	rebuildWatcher(t, reg, bus.NewKeyValue(base.Legacy(), history, base.Streams()), held)
	// The delete's own marker, delivered, would fence the stale update by itself, so its delivery
	// waits until the row has read the copy: the fence the row reads is the one the delete leaves.
	held.holdApply(t, sessionID)
	if err := reg.Delete(context.Background(), sessionID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if history.failed.Load() == 0 {
		t.Fatal("the injected history failure never reached Delete's read of the key's history; the row says nothing about a history read that failed")
	}

	sessionCache{reg}.Apply(kvwatch.LegacyEntry(entry), kvwatch.Read{})
	if _, err := reg.Get(sessionID); err == nil {
		t.Fatal("Get returned a session restored by a stale watcher update")
	}
}

// wrappedHandle is r's bucket handle with kv, a wrapper of its legacy handle that watches through
// the handle's own jetstream one, in that legacy handle's place: a watcher rebuilt over it
// (rebuildWatcher) has the registry write through kv from then on. A write the registry sends under
// its caller's context goes through the jetstream handle, so kv's jetstream twin is installed
// there when kv has one (watchHandleFor).
func wrappedHandle(r *SessionRegistry, kv natsgo.KeyValue) bus.KeyValue {
	base := r.watch().KV()
	return bus.NewKeyValue(kv, watchHandleFor(kv, base.WatchHandle()), base.Streams())
}

type interleavingSessionWriteKeyValue struct {
	natsgo.KeyValue

	writes          int
	afterFirstWrite func()
}

func (kv *interleavingSessionWriteKeyValue) wrote(revision uint64, err error) (uint64, error) {
	if err != nil {
		return 0, err
	}
	kv.writes++
	if kv.writes == 1 {
		kv.afterFirstWrite()
	}
	return revision, nil
}

func (kv *interleavingSessionWriteKeyValue) Put(key string, value []byte) (uint64, error) {
	return kv.wrote(kv.KeyValue.Put(key, value))
}

func (kv *interleavingSessionWriteKeyValue) Create(key string, value []byte) (uint64, error) {
	return kv.wrote(kv.KeyValue.Create(key, value))
}

func (kv *interleavingSessionWriteKeyValue) Update(key string, value []byte, last uint64) (uint64, error) {
	return kv.wrote(kv.KeyValue.Update(key, value, last))
}

type interleavingSessionGetKeyValue struct {
	natsgo.KeyValue

	key         string
	value       []byte
	interleaves int

	mu       sync.Mutex
	gets     int
	firstGot []byte
}

func (kv *interleavingSessionGetKeyValue) Get(key string) (natsgo.KeyValueEntry, error) {
	entry, err := kv.KeyValue.Get(key)
	if key != kv.key || err != nil {
		return entry, err
	}
	kv.mu.Lock()
	defer kv.mu.Unlock()
	kv.gets++
	if kv.firstGot == nil {
		kv.firstGot = append([]byte(nil), entry.Value()...)
	}
	if kv.gets > kv.interleaves {
		return entry, nil
	}
	if _, err := kv.KeyValue.Put(key, kv.value); err != nil {
		return nil, err
	}
	return entry, nil
}

func (kv *interleavingSessionGetKeyValue) reads() int {
	kv.mu.Lock()
	defer kv.mu.Unlock()
	return kv.gets
}

func (kv *interleavingSessionGetKeyValue) firstGetValue() []byte {
	kv.mu.Lock()
	defer kv.mu.Unlock()
	return kv.firstGot
}

// historyFailSessionJS is a bucket's jetstream handle whose watch of key alone fails with err,
// counted in failed: that watch is the read of key's history (bus.KeyValue.ReadHistory) a delete
// makes as it reconciles its copy (reconcileDeleted). A watch of any other keys, the watcher's own
// of the whole bucket among them, is the handle's.
type historyFailSessionJS struct {
	jetstream.KeyValue

	key    string
	err    error
	failed atomic.Int32
}

func (kv *historyFailSessionJS) Watch(ctx context.Context, keys string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	if keys != kv.key {
		return kv.KeyValue.Watch(ctx, keys, opts...)
	}
	kv.failed.Add(1)
	return nil, kv.err
}

// waitFor waits until condition holds, and fails the test naming what when it never does. Its one
// bound is the test binary's deadline (testwait.Until): a loaded machine that is slow to bring the
// state about is not a failure.
func waitFor(t testing.TB, what string, condition func() bool) {
	t.Helper()
	testwait.Until(t, what, func() (bool, bool) {
		held := condition()
		return held, held
	})
}

func waitForSessionEviction(t *testing.T, reg *SessionRegistry, sessionID string) {
	t.Helper()
	waitFor(t, "the watcher to evict "+sessionID, func() bool {
		_, getErr := reg.Get(sessionID)
		entries, listErr := reg.List()
		return getErr != nil && listErr == nil && len(entries) == 0
	})
}

// TestMain removes the NATS server the package's tests share (testnats.Main). Each test takes a
// JetStream account of its own on that server (setupNATS, testnats.URL), so no test reads another
// test's buckets.
func TestMain(m *testing.M) { os.Exit(testnats.Main(m)) }
