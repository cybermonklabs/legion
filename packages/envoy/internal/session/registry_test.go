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
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

func setupNATS(t *testing.T, options ...bus.ConnectOption) *bus.Client {
	t.Helper()
	return setupSessionBus(t, testnats.URL(t), options...)
}

func setupSessionBus(t *testing.T, uri string, options ...bus.ConnectOption) *bus.Client {
	t.Helper()
	defaults := append(givenUpOptions(t), bus.WithReplicas(1))
	client, err := bus.ConnectOwningStream([]string{uri}, append(defaults, options...)...)
	if err != nil {
		t.Fatalf("failed to connect bus: %v", err)
	}
	bustest.Fixture(client.Conn)
	t.Cleanup(client.Close)
	return client
}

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

func TestTheConsumersCreationTimeSurvivesTheBucketAndIsAbsentWhereUnknown(t *testing.T) {
	t.Parallel()
	const sessionID, field = "ses_consumer_created", "consumer_created_at"
	created := time.Date(2026, 12, 29, 4, 5, 6, 123456789, time.UTC)
	named := SessionEntry{SessionID: sessionID, MachineID: "example-listener", UpdatedAt: created.UnixMilli(), Projects: []string{}, ConsumerStart: 3, ConsumerCreatedAt: created}
	stored, err := encodeSessionEntry(named)
	if err != nil {
		t.Fatalf("encode the entry: %v", err)
	}
	if read, err := DecodeEntry(sessionID, stored); err != nil || !read.ConsumerCreatedAt.Equal(created) {
		t.Fatalf("DecodeEntry(%s) = %+v, %v; want the consumer created at %v", stored, read, err, created)
	}

	unknown := named
	unknown.ConsumerCreatedAt = time.Time{}
	without, err := encodeSessionEntry(unknown)
	if err != nil {
		t.Fatalf("encode the entry with no creation time: %v", err)
	}
	if bytes.Contains(without, []byte(field)) {
		t.Fatalf("an entry with no creation time encodes as %s, want no %s key", without, field)
	}
	if read, err := DecodeEntry(sessionID, without); err != nil || !read.ConsumerCreatedAt.IsZero() {
		t.Fatalf("DecodeEntry(%s) = %+v, %v; want no creation time", without, read, err)
	}

	type earlierEntry struct {
		SessionID     string   `json:"session_id"`
		MachineID     string   `json:"machine_id"`
		Title         string   `json:"title"`
		UpdatedAt     int64    `json:"updated_at"`
		ConsumerStart uint64   `json:"consumer_start"`
		Projects      []string `json:"projects"`
	}
	var earlier earlierEntry
	kept, err := store.DecodeKeeping(stored, &earlier, store.JSONKeys(reflect.TypeFor[earlierEntry]()))
	if err != nil || earlier.SessionID != sessionID || earlier.ConsumerStart != named.ConsumerStart {
		t.Fatalf("an earlier release reads %s as %+v, %v; want its record", stored, earlier, err)
	}
	earlier.Title = "an earlier release's heartbeat"
	rewritten, err := store.EncodeKeeping(earlier, kept)
	if err != nil {
		t.Fatalf("an earlier release writes the entry back: %v", err)
	}
	if back, err := DecodeEntry(sessionID, rewritten); err != nil || back.Title != earlier.Title || !back.ConsumerCreatedAt.Equal(created) {
		t.Fatalf("the earlier release's write %s reads as %+v, %v; want its title and the consumer created at %v", rewritten, back, err, created)
	}
}

func promisedEntry(token string, start uint64) SessionEntry {
	entry := SessionEntry{MachineID: "example-listener", AdmissionToken: token, Delivery: DeliveryConsumer, ConsumerStart: start, Projects: []string{}}
	entry.MarkConsumerUnconfirmed()
	return entry
}

func TestARegistrationKeepsAnEarlierStartThatTheRecordItReplacesPromised(t *testing.T) {
	t.Parallel()
	reg := givenUpRegistry(t, setupNATS(t))
	created := time.Date(2026, 12, 30, 4, 5, 6, 0, time.UTC)
	unmarked, anotherToken, anotherStart, anotherStay := promisedEntry("before", 3), promisedEntry("before", 3), promisedEntry("before", 2), promisedEntry("before", 3)
	unmarked.ConsumerUnconfirmed, anotherToken.AdmissionToken, anotherStart.ConsumerStart, anotherStay.ConsumerStay = "", "between", 3, 2
	for _, row := range []struct {
		name, sessionID string
		before          SessionEntry
		promised        uint64
	}{
		{"it promised an earlier start", "ses_promised_earlier", promisedEntry("before", 3), 3},
		{"it promised a later start", "ses_promised_later", promisedEntry("before", 9), 0},
		{"it holds no mark", "ses_not_marked", unmarked, 0},
		{"its mark names another registration", "ses_marked_before_another", anotherToken, 0},
		{"its mark names another start", "ses_marked_at_another_start", anotherStart, 0},
		{"it promised an earlier start in another stay", "ses_promised_in_another_stay", anotherStay, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			if err := reg.Put(row.sessionID, row.before); err != nil {
				t.Fatalf("write the record before: %v", err)
			}
			next := SessionEntry{MachineID: "example-listener", AdmissionToken: "after", Delivery: DeliveryConsumer, ConsumerStart: 7, ConsumerCreatedAt: created, Projects: []string{}}
			if _, err := reg.PutWithin(t.Context(), row.sessionID, next, nil); err != nil {
				t.Fatalf("write the registration: %v", err)
			}
			stored, err := reg.RefreshFromLeader(t.Context(), row.sessionID)
			if err != nil {
				t.Fatalf("read the registration: %v", err)
			}
			wantStart, wantCreated := next.ConsumerStart, created
			if row.promised > 0 {
				wantStart, wantCreated = row.promised, time.Time{}
			}
			if stored.PromisedStart() != row.promised || stored.ConsumerStart != wantStart || !stored.ConsumerCreatedAt.Equal(wantCreated) {
				t.Errorf("the registration promises the start %d, with the start %d and the consumer created at %v; want %d, %d and %v",
					stored.PromisedStart(), stored.ConsumerStart, stored.ConsumerCreatedAt, row.promised, wantStart, wantCreated)
			}
		})
	}
}

func TestAMarkThatAnEarlierBuildCarriesOverCountsOnlyForTheRegistrationItNames(t *testing.T) {
	t.Parallel()
	type earlierEntry struct {
		SessionID      string   `json:"session_id"`
		MachineID      string   `json:"machine_id"`
		UpdatedAt      int64    `json:"updated_at"`
		AdmissionToken string   `json:"admission_token"`
		Delivery       string   `json:"delivery"`
		ConsumerStart  uint64   `json:"consumer_start"`
		Projects       []string `json:"projects"`
	}
	const sessionID = "ses_marked_before_an_earlier_build"
	marked := promisedEntry("before", 3)
	marked.SessionID, marked.UpdatedAt = sessionID, 1
	stored, err := encodeSessionEntry(marked)
	if err != nil {
		t.Fatalf("encode the entry: %v", err)
	}
	for _, row := range []struct {
		name     string
		write    func(*earlierEntry)
		promised uint64
	}{
		{"it renews the registration", func(entry *earlierEntry) { entry.UpdatedAt = 2 }, 3},
		{"it registers the session", func(entry *earlierEntry) { entry.AdmissionToken = "after" }, 0},
		{"it writes a start of its own and does not know the token", func(entry *earlierEntry) { entry.ConsumerStart = 2 }, 0},
	} {
		var earlier earlierEntry
		kept, err := store.DecodeKeeping(stored, &earlier, store.JSONKeys(reflect.TypeFor[earlierEntry]()))
		if err != nil {
			t.Fatalf("%s: read %s: %v", row.name, stored, err)
		}
		row.write(&earlier)
		rewritten, err := store.EncodeKeeping(earlier, kept)
		if err != nil {
			t.Fatalf("%s: write the entry: %v", row.name, err)
		}
		back, err := DecodeEntry(sessionID, rewritten)
		if err != nil || back.ConsumerUnconfirmed != marked.ConsumerUnconfirmed {
			t.Fatalf("%s: control: DecodeEntry(%s) = %+v, %v; want the mark carried over", row.name, rewritten, back, err)
		}
		if promised := back.PromisedStart(); promised != row.promised {
			t.Errorf("%s: the record promises the start %d, want %d", row.name, promised, row.promised)
		}
	}
}

func TestSessionRegistryRoundTripsRegistrationMetadata(t *testing.T) {
	t.Parallel()
	reg := givenUpRegistry(t, setupNATS(t))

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
// (agelessSessionBucket) and the registry reads a clock the test holds, so the entry passes its
// deadline when the test moves that clock past it. The expiry timer's own clock stands still
// (givenUpRegistryOptions), so the row is still in the cache and only Get's check of its deadline
// can answer that it is gone.
func TestSessionRegistry_TTLExpiry(t *testing.T) {
	t.Parallel()
	const ttl = 2 * time.Second
	clock := clocktest.New(time.Now())
	client := setupNATS(t)
	agelessSessionBucket(t, client)
	reg := givenUpRegistry(t, client, WithSessionTTL(ttl), WithSessionClock(clock.Now))

	entry := SessionEntry{Port: 13381, MachineID: "test-machine", Dir: "/test"}
	if err := reg.Put("ses_expiry", entry); err != nil {
		t.Fatalf("put failed: %v", err)
	}

	if _, err := reg.Get("ses_expiry"); err != nil {
		t.Fatalf("expected entry to exist immediately: %v", err)
	}

	clock.Set(recordCreated(t, reg.watcher.KV().Legacy(), "ses_expiry").Add(ttl + time.Millisecond))
	if _, err := reg.Get("ses_expiry"); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("Get(ses_expiry) past its TTL = %v, want %v", err, natsgo.ErrKeyNotFound)
	}
}

// A second write moves the entry's deadline past the first one's. The bucket has no maximum age of
// its own and the registry reads a clock the test holds, so the entry is read at a moment computed
// from the two writes, past the first one's deadline and before the second one's. The expiry timer
// runs on that clock too, so it fires for the first deadline before the read, and a refresh that
// left that deadline in force loses the entry. The timer removes nothing until the registry follows
// its bucket (expireDue), so the test waits for that first. The watcher delivers each write as well,
// before or after Put has applied it itself. A delivery after the removal would put the entry back,
// so the test waits for both deliveries before it moves the clock to the read.
// If this test fails because it is brittle, delete it.
func TestSessionRegistry_PutRefreshesTTL(t *testing.T) {
	t.Parallel()
	const (
		ttl = 2 * time.Second
		id  = "ses_refresh"
	)
	clock := clocktest.New(time.Now())
	client := setupNATS(t)
	agelessSessionBucket(t, client)
	reg := givenUpRegistry(t, client, WithSessionTTL(ttl), withSessionFakeClock(clock))
	waitFollowing(t, reg)
	kv := reg.watcher.KV().Legacy()

	entry := SessionEntry{Port: 13381, MachineID: "test-machine", Dir: "/test"}
	if err := reg.Put(id, entry); err != nil {
		t.Fatalf("put failed: %v", err)
	}
	first := recordCreated(t, kv, id)
	clock.Set(first.Add(2 * time.Millisecond))
	written := time.UnixMilli(clock.Now().UnixMilli())
	if err := reg.Put(id, entry); err != nil {
		t.Fatalf("refresh put failed: %v", err)
	}
	second := recordCreated(t, kv, id)
	refreshed := second
	if written.Before(refreshed) {
		refreshed = written
	}
	if !refreshed.After(first) {
		t.Fatalf("the refresh was written at %v and stored at %v, not both after the first record's %v, so no moment lies between their deadlines", written, second, first)
	}
	waitCaughtUp(t, "the watcher to apply both writes of "+id, reg)
	clock.Set(first.Add(ttl).Add(refreshed.Sub(first) / 2))
	if _, err := reg.Get(id); err != nil {
		t.Fatalf("expected entry to still exist after TTL refresh, got: %v", err)
	}
}

// If this test fails because it is brittle, delete it.
func TestSessionRegistry_Delete(t *testing.T) {
	t.Parallel()
	reg := givenUpRegistry(t, setupNATS(t), WithSessionTTL(0))

	entry := SessionEntry{Port: 13381, MachineID: "test-machine", Dir: "/test"}
	if err := reg.Put("ses_del", entry); err != nil {
		t.Fatalf("seed ses_del: %v", err)
	}

	if err := reg.Delete(context.Background(), "ses_del"); err != nil {
		t.Fatalf("delete failed: %v", err)
	}

	if _, err := reg.Get("ses_del"); err == nil {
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
	reg := givenUpRegistry(t, setupNATS(t), WithSessionLogger(slog.New(slog.NewTextHandler(&logs, nil))))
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
	reg.callThrough(t, race)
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
	reg := givenUpRegistry(t, setupNATS(t))
	cacheReady(t, "the session cache's first read to end", reg)
	waitFollowing(t, reg)
	return reg
}

func putForInstanceDelete(t *testing.T, reg *SessionRegistry, sessionID, instanceID string) {
	t.Helper()
	entry := SessionEntry{Port: 13381, MachineID: "test-machine", Dir: "/test", ClientInstanceID: instanceID}
	if err := testnats.AwaitWrite(t, "the registration of "+sessionID, func(ctx context.Context) error {
		_, err := reg.PutWithin(ctx, sessionID, entry, nil)
		return err
	}); err != nil {
		t.Fatalf("Put %s: %v", sessionID, err)
	}
}

func TestSessionRegistry_Ping_ClosedConnReturnsError(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	reg := givenUpRegistry(t, client)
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
	registry := givenUpRegistry(t, client)
	cacheReady(t, "the session cache's first read to end", registry)
	waitFollowing(t, registry)

	url := client.Conn.ConnectedUrl()
	client.Close()
	waitFor(t, "the watcher to stop with the connection", func() bool { return registry.WatchErr() != nil })
	if err := registry.Ping(); err == nil {
		t.Fatal("stopped watcher should make the registry unhealthy")
	}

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
	client := setupNATS(t)
	reg := givenUpRegistry(t, client, WithSessionLogger(slog.New(slog.NewTextHandler(&logs, nil))))
	cacheReady(t, "the session cache's first read to end", reg)
	waitFollowing(t, reg)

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
	client := setupNATS(t)
	reg := givenUpRegistry(t, client)
	cacheReady(t, "the session cache's first read to end", reg)

	const sessionID = "ses_revision"
	raw := reg.watcher.KV()
	reg.callThrough(t, &interleavingSessionWriteKeyValue{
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
	const sessionID = "ses_delete"
	history := &historyFailSessionJS{key: sessionID, err: errors.New("injected history failure")}
	reg, late := deleteWithTheWatcherHeld(t, sessionID, func(kv bus.KeyValue) bus.KeyValue {
		history.KeyValue = kv.WatchHandle()
		return bus.NewKeyValue(kv.Legacy(), history, kv.Streams())
	})
	if history.failed.Load() == 0 {
		t.Fatal("the injected history failure never reached Delete's read of the key's history; the row says nothing about a history read that failed")
	}
	requireALateUpdateRestoresNothing(t, reg, late)
}

// A delete whose read of the key's history answers takes the row out by the marker that it read. The
// watcher is held, since its own delivery of the marker would take the row out too. A history read
// that gives up on a stalled machine leaves the same answer: the delete then takes the row out itself.
func TestSessionRegistryDeleteWhoseHistoryAnswersSuppressesStaleWatcherUpdate(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_delete_answered"
	reg, late := deleteWithTheWatcherHeld(t, sessionID, func(kv bus.KeyValue) bus.KeyValue { return kv })
	if _, err := reg.Get(sessionID); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("Get after the delete = %v, want no session", err)
	}
	requireALateUpdateRestoresNothing(t, reg, late)
}

func deleteWithTheWatcherHeld(t *testing.T, sessionID string, through func(bus.KeyValue) bus.KeyValue) (*SessionRegistry, natsgo.KeyValueEntry) {
	t.Helper()
	reg := givenUpRegistry(t, setupNATS(t))
	waitFollowing(t, reg)
	if err := reg.Put(sessionID, SessionEntry{Port: 13381, MachineID: "example-host", Dir: "/example"}); err != nil {
		t.Fatalf("Put: %v", err)
	}
	kv := reg.watch().KV()
	registered, err := kv.Get(sessionID)
	if err != nil {
		t.Fatalf("Get seeded entry: %v", err)
	}
	held := &holdingCache{Cache: sessionCache{reg}}
	rebuildWatcher(t, reg, through(kv), held)
	held.holdApply(t, sessionID)
	if err := reg.Delete(context.Background(), sessionID); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	return reg, registered
}

func requireALateUpdateRestoresNothing(t *testing.T, reg *SessionRegistry, late natsgo.KeyValueEntry) {
	t.Helper()
	sessionCache{reg}.Apply(kvwatch.LegacyEntry(late), kvwatch.Read{})
	if _, err := reg.Get(late.Key()); err == nil {
		t.Fatal("Get returned a session restored by a stale watcher update")
	}
}

func (r *SessionRegistry) callThrough(t *testing.T, kv natsgo.KeyValue) {
	t.Helper()
	base := r.watch().KV()
	rebuildWatcher(t, r, bus.NewKeyValue(kv, watchHandleFor(kv, base.WatchHandle()), base.Streams()), sessionCache{r})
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

func TestMain(m *testing.M) { os.Exit(testwait.Run(m)) }

func TestASessionsConsumerHoldsEachStoredMessageFromItsRecordedStartOn(t *testing.T) {
	t.Parallel()
	const start = 7
	entry, item := SessionEntry{Delivery: DeliveryConsumer, ConsumerStart: start}, contracts.Envelope{Topic: "notifications.team.held-from.mention"}
	for _, row := range []struct {
		name string
		seq  uint64
		want error
	}{
		{"the message before the start", start - 1, ErrBeforeConsumerStart},
		{"the message at the start", start, nil},
		{"the message after the start", start + 1, nil},
		{"a copy that names no stored message", 0, nil},
	} {
		if got := Resolve(item, "ses_held_from", &entry, row.seq, true); !errors.Is(got, row.want) {
			t.Errorf("%s: at %d, with a consumer from %d, resolves to %v, want %v", row.name, row.seq, start, got, row.want)
		}
	}
}
