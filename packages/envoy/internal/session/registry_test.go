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
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// setupNATS connects t to the package's shared NATS server, in the JetStream account testnats.URL
// hands t, where no earlier test made a session bucket. Its connection is a fixture's
// (bustest.Fixture), so a store opened through it creates the bucket it finds missing.
func setupNATS(t *testing.T, options ...bus.ConnectOption) *bus.Client {
	t.Helper()
	client, err := bus.ConnectOwningStream([]string{testnats.URL(t)}, append([]bus.ConnectOption{bus.WithReplicas(1)}, options...)...)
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

// An entry is JSON in the session bucket, so a place reaches the bucket and comes back whole
// with nothing to migrate. A session in no pane must write no tmux_place key at all, rather than
// a null or an empty place: a cluster whose sessions run outside tmux pays no bytes per entry,
// and a reader never mistakes an empty place for a pane that exists.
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

	// The client sends the other nine members when a finely split window grew the layout past
	// what a registration carries, and the entry must carry that place without an empty layout.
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

func TestSessionRegistry_PutAndGet(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	// No TTL: nothing expires, so the read below finds the write however long the machine takes
	// between the two.
	reg, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1), WithSessionTTL(0))
	if err != nil {
		t.Fatalf("failed to open session registry: %v", err)
	}

	entry := SessionEntry{Port: 13381, MachineID: "test-machine", Dir: "/test"}
	if err := reg.Put("ses_test", entry); err != nil {
		t.Fatalf("put failed: %v", err)
	}

	got, err := reg.Get("ses_test")
	if err != nil {
		t.Fatalf("get failed: %v", err)
	}
	if got.Port != 13381 {
		t.Fatalf("expected port 13381, got %d", got.Port)
	}
	if got.MachineID != "test-machine" {
		t.Fatalf("expected machine_id test-machine, got %s", got.MachineID)
	}
}

// The stored entry keeps the plugin a session registered through and that plugin's build, so the
// session list read back from the bucket names them.
func TestSessionRegistry_PutAndGetKeepsThePluginAndItsVersion(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	// No TTL: nothing expires, so the read below finds the write however long the machine takes
	// between the two.
	reg, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1), WithSessionTTL(0))
	if err != nil {
		t.Fatalf("failed to open session registry: %v", err)
	}

	entry := SessionEntry{MachineID: "test-machine", Plugin: "@sjawhar/claude-envoy", PluginVersion: "afe10b2f3e1b"}
	if err := reg.Put("ses_plugin", entry); err != nil {
		t.Fatalf("put failed: %v", err)
	}

	got, err := reg.Get("ses_plugin")
	if err != nil {
		t.Fatalf("get failed: %v", err)
	}
	if got.Plugin != "@sjawhar/claude-envoy" || got.PluginVersion != "afe10b2f3e1b" {
		t.Fatalf("got %+v, want plugin @sjawhar/claude-envoy at afe10b2f3e1b", got)
	}
}

// The stored entry keeps the client instance that registered the session, so a soft claim naming
// a predecessor can read whose instance that predecessor belongs to.
func TestSessionRegistry_PutAndGetKeepsTheClientInstanceID(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	// No TTL: nothing expires, so the read below finds the write however long the machine takes
	// between the two.
	reg, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1), WithSessionTTL(0))
	if err != nil {
		t.Fatalf("failed to open session registry: %v", err)
	}

	entry := SessionEntry{Port: 13381, MachineID: "test-machine", ClientInstanceID: "4f1c2a9e8b7d6c5a4f1c2a9e8b7d6c5a"}
	if err := reg.Put("ses_instance", entry); err != nil {
		t.Fatalf("put failed: %v", err)
	}

	got, err := reg.Get("ses_instance")
	if err != nil {
		t.Fatalf("get failed: %v", err)
	}
	if got.ClientInstanceID != "4f1c2a9e8b7d6c5a4f1c2a9e8b7d6c5a" {
		t.Fatalf("got %+v, want the registered client instance id", got)
	}
}

// A re-registration carrying no client instance id clears the one stored: the handler builds the
// entry fresh from each subscribe body, so a client that predates the field (or one that stopped
// sending it) leaves the session with the empty id that keeps the old soft-claim rule, rather
// than with another instance's id it no longer belongs to.
func TestSessionRegistry_PutWithoutClientInstanceIDClearsTheStoredOne(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	// No TTL: nothing expires, so the read below finds the writes however long the machine takes
	// between them.
	reg, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1), WithSessionTTL(0))
	if err != nil {
		t.Fatalf("failed to open session registry: %v", err)
	}

	registered := SessionEntry{Port: 13381, MachineID: "test-machine", ClientInstanceID: "4f1c2a9e8b7d6c5a4f1c2a9e8b7d6c5a"}
	if err := reg.Put("ses_instance_cleared", registered); err != nil {
		t.Fatalf("first put failed: %v", err)
	}

	// The same process heartbeating again (same port, so no claim arbitration intervenes),
	// this time with no id in its payload.
	if err := reg.Put("ses_instance_cleared", SessionEntry{Port: 13381, MachineID: "test-machine"}); err != nil {
		t.Fatalf("second put failed: %v", err)
	}

	got, err := reg.Get("ses_instance_cleared")
	if err != nil {
		t.Fatalf("get failed: %v", err)
	}
	if got.ClientInstanceID != "" {
		t.Fatalf("got %+v, want the stored client instance id cleared by a registration without one", got)
	}
}

func TestSessionRegistry_GetNotFound(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	reg, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1), WithSessionTTL(10*time.Second))
	if err != nil {
		t.Fatalf("failed to open session registry: %v", err)
	}

	_, err = reg.Get("ses_nonexistent")
	if err == nil {
		t.Fatal("expected error for missing session")
	}
}

// An entry leaves once its TTL has passed. The bucket has no maximum age of its own
// (agelessSessionBucket) and the registry reads a clock the test holds (heldClock), so the entry
// passes its deadline when the test moves that clock past it, and not after two seconds of a
// loaded machine's real time.
func TestSessionRegistry_TTLExpiry(t *testing.T) {
	t.Parallel()
	const ttl = 2 * time.Second
	clock := &heldClock{now: time.Now()}
	client := setupNATS(t)
	agelessSessionBucket(t, client)
	// recordCreated reads through the registry's legacy handle, so its requests wait until the
	// test's give-up (requestWaitUntilGiveUp), not the registry's 10 s default.
	reg, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1), WithSessionTTL(ttl), WithSessionClock(clock.Now), requestWaitUntilGiveUp(t))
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
// from the two writes, past the first one's deadline and before the second one's, rather than after
// two real sleeps whose sum a loaded machine overruns.
func TestSessionRegistry_PutRefreshesTTL(t *testing.T) {
	t.Parallel()
	const (
		ttl = 2 * time.Second
		id  = "ses_refresh"
	)
	clock := &heldClock{now: time.Now()}
	client := setupNATS(t)
	agelessSessionBucket(t, client)
	// recordCreated reads through the registry's legacy handle, so its requests wait until the
	// test's give-up (requestWaitUntilGiveUp), not the registry's 10 s default.
	reg, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1), WithSessionTTL(ttl), WithSessionClock(clock.Now), requestWaitUntilGiveUp(t))
	if err != nil {
		t.Fatalf("failed to open session registry: %v", err)
	}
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

func TestSessionRegistry_Delete(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	// An expiring entry could hide a delete that removed nothing.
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

// A deregistration that names the instance that registered the session deletes it, as the
// unconditional Delete does: the /clear handoff this guards is a client deregistering its own
// session before it claims that session's role.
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

// The hole this closes: another process resumed the session id and registered under its own
// instance, so the earlier instance's deregistration must leave that live entry alone — and still
// answer, since there is nothing for it to retry.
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

// An entry a client that predates the field registered carries no instance id, and a client that
// names one still deregisters it: that client is the only one that can be deregistering it.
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

// A caller that names no instance id compares nothing, so it deletes whatever is stored, as the
// route does for a client that sends no id of its own.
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

// A key that is not there is already gone, which is what the caller asked for: deleted, no error,
// as Delete is idempotent today.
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

// The deleting instance's own heartbeat lands between the read and the delete, so JetStream
// refuses the delete with wrong last sequence: the sequence runs once more and the entry goes,
// where answering "kept" would leave the predecessor alive and make the claim that follows a 409.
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

// A value this build cannot read names no instance even when its raw JSON carries one:
// json.Unmarshal fills the fields it decoded before the type error, so the id another client
// instance wrote would keep the entry if the half-decoded value were trusted. The branch drops
// it, and the deregistration is not blocked by a record no reader can act on.
func TestSessionRegistryDeleteIf_DeletesAMalformedValueThatNamesAnotherInstance(t *testing.T) {
	t.Parallel()
	var logs logtest.Buffer
	// No TTL: expiry must not hide a broken delete of the malformed value.
	reg := followingRegistry(t, WithSessionTTL(0), WithSessionLogger(slog.New(slog.NewTextHandler(&logs, nil))))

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
		return strings.Contains(logs.String(), "session registry deleting a malformed value under a conditional delete")
	})
}

// Both conditional deletes lose to a write that lands under them, and the answer says only that:
// the entry stayed. It is not the mismatch's outcome, because the write that won the race can be
// this very client instance's heartbeat, and the route's reason for a mismatch would then be
// false.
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

// heartbeatBeforeDeletes rebuilds reg over a handle on its bucket that writes heartbeat under
// sessionID just before each of the first lost deletes through it (faultyDeleteKeyValue), so each
// of those fenced deletes loses its compare-and-swap whichever read reported the revision it is
// fenced on: DeleteIf's first read is a direct get and its retry's the stream leader's
// (readForStop), and a write landed between either and its delete. It returns how many deletes
// the handle has passed, one per DeleteIf attempt.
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

// The condition the daemon's clean stop of a dead role's session carries: the registration under
// that session id was written after the moment the stop belongs to, so it is the relaunched
// process's and the delete must not take it (dispatch://INFRA-392).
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

// The stop's own registration: nothing has been written under that session id since the moment
// the stop belongs to, so the entry goes and the session reads gone at once.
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

// A stop that names both conditions, the client instance and the moment, removes the registration
// only where both hold, as the Legion daemon's clean stop of a role's session names both at once:
// the entry stands where either refuses it, so naming the second condition narrows what the stop
// takes and widens nothing. The instance is compared first, so where neither holds the keep names
// another instance's registration, as the route then words it. Control: a DeleteIf that deletes
// where one of the two holds deletes the entry of the rows where the instance alone or the moment
// alone holds, and those rows fail.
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
		// instance is the client instance the stop names; before is whether the moment it names
		// comes before the registration (else it is the registration's own moment).
		instance string
		before   bool
		want     DeleteOutcome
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
// conditional-delete test reads what it seeded and nothing else. It has no TTL, so nothing the
// test seeded expires however long the machine takes between the seed and the reads after it.
func openRegistryForInstanceDelete(t *testing.T) *SessionRegistry {
	t.Helper()
	client := setupNATS(t)
	reg, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1), WithSessionTTL(0))
	if err != nil {
		t.Fatalf("OpenSessionRegistry: %v", err)
	}
	cacheReady(t, reg)
	return reg
}

// putForInstanceDelete registers sessionID for instanceID, which is empty for a client that
// predates the field. The registration is a fixture's write, sent until a stream takes it
// (testnats.AwaitWrite): on the replicated rows' bucket of three copies, just after the move of its
// leader, a write sent once can draw no answer at all, and Put's context has no deadline. A send
// again registers the same entry over the one a first send that landed unanswered wrote.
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
	// A closed KV handle must remain observable through Ping so /healthz can
	// report the unavailable dependency while NATS reconnects.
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
	client := setupNATS(t, bus.WithRequestWait(untilGiveUp(t)), bus.WithBucketReadTimeout(untilGiveUp(t)))
	// No TTL: nothing expires, so the record written after the rewatch is read however long the
	// machine takes to deliver it.
	registry, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1), WithSessionTTL(0), requestWaitUntilGiveUp(t))
	if err != nil {
		t.Fatalf("open registry: %v", err)
	}
	cacheReady(t, registry)

	url := client.Conn.ConnectedUrl()
	client.Close()
	waitFor(t, "the watcher to stop with the connection", func() bool { return registry.WatchErr() != nil })
	if err := registry.Ping(); err == nil {
		t.Fatal("stopped watcher should make the registry unhealthy")
	}

	// The replacement is a bus client's, so the Rewatch's handle open and stream read and the Ping's
	// stream read wait its bucket read bound, and the new watcher's consumer create its request
	// wait, each until the test's give-up: on a connection no bus client owns, the bus bounds the
	// first three by bus.RequestTimeout's 10 s.
	replacement := bustest.Client(t, url, bus.WithRequestWait(untilGiveUp(t)), bus.WithBucketReadTimeout(untilGiveUp(t)))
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

func TestSessionRegistryWatcherEvictsMalformedValue(t *testing.T) {
	t.Parallel()
	var logs logtest.Buffer
	client := setupNATS(t)
	// No TTL: nothing expires, so only the watcher's eviction of the malformed value empties the
	// cache. With a TTL the entry's own deadline would empty it too, and the wait below, which ends
	// at the test's deadline rather than at a span, would pass with the eviction broken.
	reg, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1), WithSessionTTL(10*time.Second),
		WithSessionLogger(slog.New(slog.NewTextHandler(&logs, nil))))
	if err != nil {
		t.Fatalf("OpenSessionRegistry: %v", err)
	}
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
	client := setupNATS(t)
	// No TTL: nothing expires, so the read at the end finds the remote entry however long the
	// machine takes after its write.
	reg, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1), WithSessionTTL(0))
	if err != nil {
		t.Fatalf("OpenSessionRegistry: %v", err)
	}
	cacheReady(t, reg)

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

func TestSessionRegistryDeleteHistoryFailureSuppressesStaleWatcherUpdate(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	// No TTL: expiry must not hide a stale watcher update that bypassed the revision fence.
	reg, err := OpenSessionRegistry(t.Context(), client.Conn, WithSessionReplicas(1), WithSessionTTL(0))
	if err != nil {
		t.Fatalf("OpenSessionRegistry: %v", err)
	}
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

// useKV rebuilds the registry's watcher over kv, a wrapper of its bucket handle that watches
// through the handle's own jetstream one, so the registry writes through kv from here on. A write
// the registry sends under its caller's context goes through the jetstream handle, so kv's
// jetstream twin is installed there when kv has one (watchHandleFor).
//
// The watcher it replaces is ended rather than stopped before this one takes its place, and the
// field is written under r.mu: the readers of it on other goroutines - a consume's delivery
// through following(), which every scheduled deadline reaches (armExpiryLocked), the expiry
// timers and the reaper - hold that lock. Production assigns the field once at open; a test is
// the only writer there is.
//
// The bucket can already hold records the caller wrote, and a scan the idle timer ended releases
// readiness too (kvwatch.Watcher.WaitReady), so it waits for the rebuilt watcher's completed read.
func useKV(t *testing.T, r *SessionRegistry, kv natsgo.KeyValue) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	r.mu.RLock()
	previous := r.watcher
	r.mu.RUnlock()
	base := previous.KV()
	previous.End(ctx)
	rebuilt := kvwatch.New("session registry", bus.NewKeyValue(kv, watchHandleFor(kv, base.WatchHandle()), base.Streams()), sessionCache{r}, kvwatch.WithRequestWait(previous.RequestWait()))
	r.mu.Lock()
	r.watcher = rebuilt
	r.mu.Unlock()
	rebuilt.Start()
	waitFollowing(t, r)
}

// interleavingSessionWriteKeyValue runs afterFirstWrite once the first write through it (Put, Create
// or Update) has landed, before the registry applies its write-through.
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

// interleavingSessionGetKeyValue writes value under key after each of the first interleaves reads
// of key, so whatever that reader does next loses its compare-and-swap: the revision it read is
// no longer the last one by the time it writes. Reads of any other key, and reads that did not
// answer, pass straight through and are not counted.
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

// reads is how often the key was read through this bucket.
func (kv *interleavingSessionGetKeyValue) reads() int {
	kv.mu.Lock()
	defer kv.mu.Unlock()
	return kv.gets
}

// firstGetValue is the raw record the first read of key returned to its caller, captured before
// this seam wrote value over the key. It is what a reader's direct get actually saw, where Refresh
// re-reads the cache after applying the read and so can answer the newer value this seam wrote.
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

// jetStreamUntilGiveUp is the raw JetStream context through which a row creates, deletes or reads
// its session bucket outside a registry: agelessSessionBucket's create, and a bucket a row deletes
// and creates again under its registry's watcher, whose records recordCreated reads. Each request
// through it, and through a KeyValue it creates, waits until the test's give-up (untilGiveUp)
// rather than nats.go's own five seconds, which a loaded runner can pass.
func jetStreamUntilGiveUp(t testing.TB, conn *natsgo.Conn) (natsgo.JetStreamContext, error) {
	t.Helper()
	return conn.JetStream(natsgo.MaxWait(untilGiveUp(t)))
}

// requestWaitUntilGiveUp is the request wait of each registry whose legacy handle a row reads or
// writes through itself (recordCreated, deliverFiller), or whose watcher a row moves (Rewatch),
// whose lookup and the legacy handle it opens wait it: until the test's give-up (untilGiveUp)
// rather than the registry's own 10 s (WithSessionRequestWait), which a loaded runner can pass.
func requestWaitUntilGiveUp(t testing.TB) SessionRegistryOption {
	t.Helper()
	return WithSessionRequestWait(untilGiveUp(t))
}

// The session registry's watcher keeps kvwatch's production read waits -- a scan that delivers
// nothing for 10 s times out, and the bucket is read again 5 s later -- unless a test build sets
// them: the listener passes WithSessionScanIdleTimeout and WithSessionRereadDelay its build
// variables, which are zero in a release build (cmd/listener, sessionScanIdleBuild), and only the
// refill rig's test build sets them, to 2 s and 500 ms.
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

// TestMain removes the NATS server the package's tests share (testnats.Main). Each test takes a
// JetStream account of its own on that server (setupNATS, testnats.URL), so no test reads another
// test's buckets.
func TestMain(m *testing.M) { os.Exit(testnats.Main(m)) }
