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
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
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

func TestSessionRegistry_TTLExpiry(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	fake := clocktest.Held()
	reg, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1), WithSessionTTL(2*time.Second), withSessionFakeClock(fake))
	if err != nil {
		t.Fatalf("failed to open session registry: %v", err)
	}

	entry := SessionEntry{Port: 13381, MachineID: "test-machine", Dir: "/test"}
	if err := reg.Put("ses_expiry", entry); err != nil {
		t.Fatalf("put failed: %v", err)
	}

	if _, err := reg.Get("ses_expiry"); err != nil {
		t.Fatalf("expected entry to exist immediately: %v", err)
	}

	fake.Advance(3 * time.Second)
	if _, err := reg.Get("ses_expiry"); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("session entry did not expire 3s after its put (TTL was 2s): Get answered %v", err)
	}
}

// If this test fails because it is brittle, delete it.
func TestSessionRegistry_PutRefreshesTTL(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	fake := clocktest.Held()
	reg, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1), WithSessionTTL(2*time.Second), withSessionFakeClock(fake))
	if err != nil {
		t.Fatalf("failed to open session registry: %v", err)
	}

	entry := SessionEntry{Port: 13381, MachineID: "test-machine", Dir: "/test"}
	if err := reg.Put("ses_refresh", entry); err != nil {
		t.Fatalf("put failed: %v", err)
	}

	time.Sleep(1500 * time.Millisecond)
	if err := reg.Put("ses_refresh", entry); err != nil {
		t.Fatalf("refresh put failed: %v", err)
	}

	fake.Advance(1500 * time.Millisecond)

	if _, err := reg.Get("ses_refresh"); err != nil {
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
	reg := followingRegistry(t, WithSessionTTL(10*time.Second), WithSessionLogger(slog.New(slog.NewTextHandler(&logs, nil))))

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
	waitFor(t, 5*time.Second, func() bool {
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
	useKV(t, reg, race)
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

func openRegistryForInstanceDelete(t *testing.T) *SessionRegistry {
	t.Helper()
	client := setupNATS(t)
	reg, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1), WithSessionTTL(10*time.Second))
	if err != nil {
		t.Fatalf("OpenSessionRegistry: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := reg.WaitForCacheReady(ctx); err != nil {
		t.Fatalf("WaitForCacheReady: %v", err)
	}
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
	client := setupNATS(t)
	registry, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1), WithSessionTTL(time.Minute))
	if err != nil {
		t.Fatalf("open registry: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := registry.WaitForCacheReady(ctx); err != nil {
		t.Fatalf("wait for initial cache: %v", err)
	}

	url := client.Conn.ConnectedUrl()
	client.Close()
	waitFor(t, 5*time.Second, func() bool { return registry.WatchErr() != nil })
	if err := registry.Ping(); err == nil {
		t.Fatal("stopped watcher should make the registry unhealthy")
	}

	replacement, err := natsgo.Connect(url)
	if err != nil {
		t.Fatalf("connect replacement: %v", err)
	}
	defer replacement.Close()
	if err := registry.Rewatch(context.Background(), replacement); err != nil {
		t.Fatalf("rewatch registry: %v", err)
	}
	if err := registry.Ping(); err != nil {
		t.Fatalf("ping after rewatch: %v", err)
	}

	js, err := replacement.JetStream()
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
	waitFor(t, 5*time.Second, func() bool {
		got, err := registry.Get("ses_after_rewatch")
		return err == nil && reflect.DeepEqual(got, entry)
	})
}

// If this test fails because it is brittle, delete it.
func TestSessionRegistryWatcherEvictsMalformedValue(t *testing.T) {
	t.Parallel()
	var logs logtest.Buffer
	client := setupNATS(t)
	reg, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1), WithSessionTTL(10*time.Second),
		WithSessionLogger(slog.New(slog.NewTextHandler(&logs, nil))))
	if err != nil {
		t.Fatalf("OpenSessionRegistry: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := reg.WaitForCacheReady(ctx); err != nil {
		t.Fatalf("WaitForCacheReady: %v", err)
	}

	const sessionID = "ses_malformed"
	if err := reg.Put(sessionID, SessionEntry{Port: 13381, MachineID: "example-host", Dir: "/example"}); err != nil {
		t.Fatalf("Put: %v", err)
	}
	revision, err := reg.watcher.KV().Put(sessionID, []byte("{"))
	if err != nil {
		t.Fatalf("put malformed value: %v", err)
	}
	waitForSessionEviction(t, reg, sessionID, 5*time.Second)

	for _, want := range []string{
		"level=WARN",
		"key=" + sessionID,
		"revision=" + strconv.FormatUint(revision, 10),
	} {
		waitFor(t, 5*time.Second, func() bool {
			return strings.Contains(logs.String(), want)
		})
	}
	t.Logf("session watcher malformed-value warning: %s", strings.TrimSpace(logs.String()))
}

func TestSessionRegistryPutDoesNotOverwriteNewerWatcherValue(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	reg, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1), WithSessionTTL(10*time.Second))
	if err != nil {
		t.Fatalf("OpenSessionRegistry: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := reg.WaitForCacheReady(ctx); err != nil {
		t.Fatalf("WaitForCacheReady: %v", err)
	}

	const sessionID = "ses_revision"
	raw := reg.watcher.KV()
	useKV(t, reg, &interleavingSessionWriteKeyValue{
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
			waitFor(t, 5*time.Second, func() bool {
				got, err := reg.Get(sessionID)
				return err == nil && got.Port == remote.Port
			})
		},
	})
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
	client := setupNATS(t)
	reg, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1), WithSessionTTL(10*time.Second))
	if err != nil {
		t.Fatalf("OpenSessionRegistry: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := reg.WaitForCacheReady(ctx); err != nil {
		t.Fatalf("WaitForCacheReady: %v", err)
	}

	const sessionID = "ses_delete"
	item := SessionEntry{Port: 13381, MachineID: "example-host", Dir: "/example"}
	if err := reg.Put(sessionID, item); err != nil {
		t.Fatalf("Put: %v", err)
	}
	entry, err := reg.watcher.KV().Get(sessionID)
	if err != nil {
		t.Fatalf("Get seeded entry: %v", err)
	}
	useKV(t, reg, &historyFailSessionKeyValue{
		KeyValue: reg.watcher.KV().Legacy(),
		err:      errors.New("injected history failure"),
	})
	if err := reg.Delete(context.Background(), sessionID); err != nil {
		t.Fatalf("Delete: %v", err)
	}

	sessionCache{reg}.Apply(kvwatch.LegacyEntry(entry), kvwatch.Read{})
	if _, err := reg.Get(sessionID); err == nil {
		t.Fatal("Get returned a session restored by a stale watcher update")
	}
}

func useKV(t *testing.T, r *SessionRegistry, kv natsgo.KeyValue) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	r.mu.RLock()
	previous := r.watcher
	r.mu.RUnlock()
	base := previous.KV()
	previous.End(ctx)
	rebuilt := kvwatch.New("session registry", bus.NewKeyValue(kv, watchHandleFor(kv, base.WatchHandle()), base.Streams()), sessionCache{r})
	r.mu.Lock()
	r.watcher = rebuilt
	r.mu.Unlock()
	rebuilt.Start()
	if err := r.WaitForCacheReady(ctx); err != nil {
		t.Fatalf("wait for the rebuilt watcher: %v", err)
	}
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

type historyFailSessionKeyValue struct {
	natsgo.KeyValue

	err error
}

func (kv *historyFailSessionKeyValue) History(string, ...natsgo.WatchOpt) ([]natsgo.KeyValueEntry, error) {
	return nil, kv.err
}

func waitFor(t *testing.T, timeout time.Duration, condition func() bool) {
	t.Helper()
	testwait.WithinPolling(t, timeout, testwait.Poll, "observable state", condition)
}

func waitForSessionEviction(t *testing.T, reg *SessionRegistry, sessionID string, timeout time.Duration) {
	t.Helper()
	waitFor(t, timeout, func() bool {
		_, getErr := reg.Get(sessionID)
		entries, listErr := reg.List()
		return getErr != nil && listErr == nil && len(entries) == 0
	})
}

// If this test fails because it is brittle, delete it.
func TestTheSessionRegistryKeepsTheProductionReadWaitsUnlessATestBuildSetsThem(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name       string
		options    []SessionRegistryOption
		idle, read time.Duration
	}{
		{"no wait options", nil, 10 * time.Second, 5 * time.Second},
		{"the release build's zero values", []SessionRegistryOption{WithSessionScanIdleTimeout(0), WithSessionRereadDelay(0)}, 10 * time.Second, 5 * time.Second},
		{"the refill rig's test build", []SessionRegistryOption{WithSessionScanIdleTimeout(2 * time.Second), WithSessionRereadDelay(500 * time.Millisecond)}, 2 * time.Second, 500 * time.Millisecond},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			client := setupNATS(t)
			reg, err := OpenSessionRegistry(t.Context(), client.Conn, append([]SessionRegistryOption{WithSessionReplicas(1)}, c.options...)...)
			if err != nil {
				t.Fatalf("open the session registry: %v", err)
			}
			t.Cleanup(reg.StopWatch)
			if idle, read := reg.watcher.ReadWaits(); idle != c.idle || read != c.read {
				t.Fatalf("scan idle %v, re-read %v; want %v and %v", idle, read, c.idle, c.read)
			}
		})
	}
}

func TestMain(m *testing.M) { os.Exit(testnats.Main(m)) }
