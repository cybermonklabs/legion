package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	envoyclock "github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestADeleteOverARepublishedRecordDeletesItAtItsTrueSequence(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	r := openBindingRegistry(t, client)
	ctx := context.Background()
	kv, err := client.JS().KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("open %s: %v", bus.SessionBucket, err)
	}
	for _, tc := range []struct {
		victim string
		delete func(victim string) error
	}{
		{"ses_republished_deleted_if", func(victim string) error {
			outcome, err := r.DeleteIf(ctx, victim, DeleteConditions{ClientInstanceID: "instance-victim"})
			if err == nil && outcome != EntryDeleted {
				return errors.New(outcome.String())
			}
			return err
		}},
		{"ses_republished_deleted", func(victim string) error { return r.Delete(ctx, victim) }},
	} {
		if err := r.Put(tc.victim, SessionEntry{MachineID: "edge-a", ClientInstanceID: "instance-victim", Projects: []string{"PRIV"}}); err != nil {
			t.Fatalf("register %s: %v", tc.victim, err)
		}
		if _, own, err := r.StoredByWriter(ctx, tc.victim); err != nil || !own {
			t.Fatalf("StoredByWriter(%s) over its own registration = %t, %v; want true", tc.victim, own, err)
		}
		body, err := json.Marshal(map[string]any{"session_id": tc.victim, "machine_id": "edge-a", "updated_at": time.Now().UnixMilli(),
			"projects": []string{"PRIV"}, "client_instance_id": "instance-victim"})
		if err != nil {
			t.Fatalf("encode the republished record: %v", err)
		}
		stored := testnats.RepublishesKey(t, client.Conn, bus.SessionBucket, tc.victim, body)
		if entry, err := kv.Get(tc.victim); err != nil || entry.Revision() == stored {
			t.Fatalf("a direct get of %s answers revision %v (%v), stored at %d: want another stream's sequence, or the control shows nothing to correct", tc.victim, entry, err, stored)
		}
		if _, own, err := r.StoredByWriter(ctx, tc.victim); err != nil || own {
			t.Fatalf("StoredByWriter(%s) over the republished record = %t, %v; want false", tc.victim, own, err)
		}
		if err := tc.delete(tc.victim); err != nil {
			t.Fatalf("delete %s over the record republished at %d: %v", tc.victim, stored, err)
		}
		if _, err := kv.Get(tc.victim); !errors.Is(err, nats.ErrKeyNotFound) {
			t.Fatalf("Get(%s) after the delete = %v, want %v", tc.victim, err, nats.ErrKeyNotFound)
		}
	}
}

func TestARegistrationOverARepublishedRecordHealsAtItsTrueSequence(t *testing.T) {
	t.Parallel()
	client := givenUpClient(t)
	r := openBindingRegistry(t, client)
	js, err := jetStreamUntilGiveUp(t, client.Conn)
	if err != nil {
		t.Fatalf("JetStream: %v", err)
	}
	kv, err := js.KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("open %s: %v", bus.SessionBucket, err)
	}
	const victim = "ses_republished_registration"
	if err := r.Put(victim, SessionEntry{MachineID: "edge-a", Projects: []string{"PRIV"}}); err != nil {
		t.Fatalf("register %s: %v", victim, err)
	}
	body, err := json.Marshal(map[string]any{"session_id": "ses_other", "machine_id": "edge-x",
		"updated_at": time.Now().UnixMilli(), "projects": []string{"PUB"}})
	if err != nil {
		t.Fatalf("encode the republished record: %v", err)
	}
	stored := testnats.RepublishesKey(t, client.Conn, bus.SessionBucket, victim, body)
	awaitApplied(t, r, victim, stored)
	if entry, err := kv.Get(victim); err != nil || entry.Revision() == stored {
		t.Fatalf("a direct get of %s answers revision %v (%v), stored at %d: want another stream's sequence, or the control shows nothing to correct", victim, entry, err, stored)
	}
	if _, own, err := r.StoredByWriter(context.Background(), victim); err != nil || own {
		t.Fatalf("StoredByWriter(%s) over the republished record = %t, %v; want false", victim, own, err)
	}
	if _, _, err := r.PutWithin(testwait.Context(t), victim, SessionEntry{MachineID: "edge-a", Projects: []string{"PRIV"}}, nil); err != nil {
		t.Fatalf("register %s over the record republished at %d: %v", victim, stored, err)
	}
	if _, own, err := r.StoredByWriter(context.Background(), victim); err != nil || !own {
		t.Fatalf("StoredByWriter(%s) after the registration = %t, %v; want true", victim, own, err)
	}
	entry, err := r.Refresh(testwait.Context(t), victim)
	if err != nil || entry.MachineID != "edge-a" || entry.SessionID != victim || !slices.Equal(entry.Projects, []string{"PRIV"}) {
		t.Fatalf("Refresh(%s) after the registration = %+v, %v; want the victim's own registration", victim, entry, err)
	}
}

// If this test fails because it is brittle, delete it.
func TestADirectGetAndTheLeaderReadCanReturnDifferentProjects(t *testing.T) {
	t.Parallel()
	client := givenUpClient(t)
	r := openBindingRegistry(t, client)
	const victim = "ses_two_read_race"
	if err := r.Put(victim, SessionEntry{MachineID: "edge-a", Projects: []string{"PRIV", "PUB"}}); err != nil {
		t.Fatalf("seed %s: %v", victim, err)
	}
	writer, err := json.Marshal(map[string]any{"session_id": victim, "machine_id": "edge-a",
		"updated_at": time.Now().UnixMilli(), "projects": []string{"PRIV"}})
	if err != nil {
		t.Fatalf("encode the writer's record: %v", err)
	}
	seam := &interleavingSessionGetKeyValue{KeyValue: r.watcher.KV().Legacy(), key: victim, value: writer, interleaves: 1}
	r.callThrough(t, seam)
	if _, err := r.Refresh(testwait.Context(t), victim); err != nil {
		t.Fatalf("Refresh(%s): %v", victim, err)
	}
	directGet, err := DecodeEntry(victim, seam.firstGetValue())
	if err != nil {
		t.Fatalf("decode the direct get's value: %v", err)
	}
	if !slices.Equal(directGet.Projects, []string{"PRIV", "PUB"}) {
		t.Fatalf("the direct get read projects %v, want the seeded [PRIV PUB] before the interleaved write", directGet.Projects)
	}
	confirmed, ok, err := r.StoredByWriter(context.Background(), victim)
	if err != nil || !ok {
		t.Fatalf("StoredByWriter(%s) = %+v, %t, %v; want a writer's record", victim, confirmed, ok, err)
	}
	if !slices.Equal(confirmed.Projects, []string{"PRIV"}) {
		t.Errorf("StoredByWriter returned projects %v, want the leader's [PRIV]; the role-claim refresh reads the leader as StoredByWriter does (readEntryFromLeader) and keeps these, not the direct get's [PRIV PUB]", confirmed.Projects)
	}
}

func TestAGapWriteDoesNotLaunderARepublishedRecordForTheEdge(t *testing.T) {
	t.Parallel()
	for _, edgeReads := range []bool{true, false} {
		name := "direct gets"
		if edgeReads {
			name = "edge stream message reads"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			options := []bus.ConnectOption{bus.WithReplicas(1), bus.WithRequestWait(untilGiveUp(t)), bus.WithBucketReadTimeout(untilGiveUp(t))}
			if edgeReads {
				options = append(options, bus.WithStreamMessageReads())
			}
			client, err := bus.ConnectOwningStream([]string{testnats.URL(t)}, options...)
			if err != nil {
				t.Fatalf("connect: %v", err)
			}
			t.Cleanup(client.Close)
			bustest.Fixture(client.Conn)
			r := openBindingRegistry(t, client, WithSessionTTL(0), WithSessionRequestWait(untilGiveUp(t)))
			ctx := testwait.Context(t)
			const victim, mark = "ses_edge_launder", "mark-chosen-by-the-writer"
			if _, _, err := r.PutWithin(ctx, victim, SessionEntry{MachineID: "edge-a", Projects: []string{"OUT"}, Delivery: DeliveryConsumer}, nil); err != nil {
				t.Fatalf("register %s: %v", victim, err)
			}
			body, err := json.Marshal(map[string]any{
				"session_id": victim, "machine_id": "edge-a", "updated_at": time.Now().UnixMilli(),
				"projects": []string{"OUT", "PRIV"}, "delivery": string(DeliveryConsumer), "repository_gap": mark,
			})
			if err != nil {
				t.Fatal(err)
			}
			stored := testnats.RepublishesKey(t, client.Conn, bus.SessionBucket, victim, body)
			awaitApplied(t, r, victim, stored)
			if cached, err := r.Get(victim); err != nil || cached.RepositoryGap != mark {
				t.Fatalf("the cache did not take the RePublished record's mark: %+v, %v", cached, err)
			}
			if _, own, err := r.StoredByWriter(ctx, victim); err != nil || own {
				t.Fatalf("precondition: StoredByWriter over the RePublished record = %t, %v; want false", own, err)
			}
			if err := r.ClearRepositoryGap(ctx, victim, mark, nil); err != nil {
				t.Fatalf("clear %s's gap over a RePublished record: %v", victim, err)
			}
			after, own, err := r.StoredByWriter(ctx, victim)
			if err != nil {
				t.Fatalf("StoredByWriter after the clear: %v", err)
			}
			if own || slices.Contains(after.Projects, "PRIV") {
				t.Errorf("the gap clear laundered the RePublished record: StoredByWriter own=%t projects=%v, want false", own, after.Projects)
			}
			if err := r.SetRepositoryGap(ctx, victim, "a-new-mark", nil); !errors.Is(err, nats.ErrKeyNotFound) {
				t.Errorf("SetRepositoryGap over a RePublished record = %v, want it refused as a missing entry", err)
			}
			if _, own, err := r.StoredByWriter(ctx, victim); err != nil || own {
				t.Errorf("StoredByWriter after the set = own=%t, %v; want false, the record not laundered", own, err)
			}
		})
	}
}

type faultyDeleteKeyValue struct {
	nats.KeyValue
	mu      sync.Mutex
	deletes int
	fault   func(n int) error
}

// armFault sets the fault and resets the call count to 0, so a test arms the fault only for the
// deletes it drives next (DeleteIf's), past any delete the watcher's rebuild made (rebuildWatcher).
func (kv *faultyDeleteKeyValue) armFault(fault func(n int) error) {
	kv.mu.Lock()
	kv.deletes = 0
	kv.fault = fault
	kv.mu.Unlock()
}

func (kv *faultyDeleteKeyValue) Delete(key string, opts ...nats.DeleteOpt) error {
	if err := kv.faulted(); err != nil {
		return err
	}
	return kv.KeyValue.Delete(key, opts...)
}

func (kv *faultyDeleteKeyValue) faulted() error {
	kv.mu.Lock()
	fault := kv.fault
	kv.deletes++
	n := kv.deletes
	kv.mu.Unlock()
	if fault == nil {
		return nil
	}
	return fault(n)
}

func lostToAReplicatingWrite() error {
	refused := &nats.APIError{Code: 400, ErrorCode: nats.JSErrCodeStreamWrongLastSequenceConstant, Description: "wrong last sequence"}
	return fmt.Errorf("%w: %w", refused, nats.ErrKeyRevisionMismatch)
}

// If this test fails because it is brittle, delete it.
func TestSessionRegistryDeleteIf_Q6ChangedOutcomes(t *testing.T) {
	t.Parallel()
	rawWrongLastSeq := lostToAReplicatingWrite()
	if errors.Is(rawWrongLastSeq, nats.ErrKeyExists) || !bus.IsCASConflict(rawWrongLastSeq) {
		t.Fatalf("the fault %v: errors.Is(nats.ErrKeyExists) = %t, bus.IsCASConflict = %t; want false, true", rawWrongLastSeq, errors.Is(rawWrongLastSeq, nats.ErrKeyExists), bus.IsCASConflict(rawWrongLastSeq))
	}
	// A timeout of the leader read DeleteAt makes after a refusal also answers EntryUnanswered with
	// an error, so the second row names the error its fault injects.
	serverWriteFailed := errors.New("the bucket did not answer the server-written delete")
	for _, tc := range []struct {
		name    string
		key     string
		fault   func(n int) error
		want    DeleteOutcome
		wantErr error
	}{
		{
			name: "a raw wrong last sequence over a server-written record re-reads and deletes it",
			key:  "ses_q6_raw_wls",
			fault: func(n int) error {
				if n == 1 {
					return rawWrongLastSeq
				}
				return nil
			},
			want: EntryDeleted,
		},
		{
			name: "a non-CAS failure of the server-written delete answers unanswered",
			key:  "ses_q6_server_write_fails",
			fault: func(n int) error {
				if n%2 == 0 {
					return serverWriteFailed
				}
				return nil
			},
			want:    EntryUnanswered,
			wantErr: serverWriteFailed,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			client := givenUpClient(t)
			r := openBindingRegistry(t, client)
			ctx := context.Background()
			if err := r.Put(tc.key, SessionEntry{MachineID: "edge-a", ClientInstanceID: "instance-victim", Projects: []string{"PRIV"}}); err != nil {
				t.Fatalf("register %s: %v", tc.key, err)
			}
			body, err := json.Marshal(map[string]any{"session_id": tc.key, "machine_id": "edge-a", "updated_at": time.Now().UnixMilli(),
				"projects": []string{"PRIV"}, "client_instance_id": "instance-victim"})
			if err != nil {
				t.Fatal(err)
			}
			testnats.RepublishesKey(t, client.Conn, bus.SessionBucket, tc.key, body)
			if _, own, err := r.StoredByWriter(ctx, tc.key); err != nil || own {
				t.Fatalf("StoredByWriter(%s) over the republished record = %t, %v; want false", tc.key, own, err)
			}
			faulty := &faultyDeleteKeyValue{KeyValue: r.watcher.KV().Legacy()}
			r.callThrough(t, faulty)
			faulty.armFault(tc.fault)
			outcome, err := r.DeleteIf(ctx, tc.key, DeleteConditions{ClientInstanceID: "instance-victim"})
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("DeleteIf(%s) error = %v, want %v", tc.key, err, tc.wantErr)
			}
			if outcome != tc.want {
				t.Errorf("DeleteIf(%s) = %s, want %s", tc.key, outcome, tc.want)
			}
		})
	}
}

func TestSessionRegistryDeleteIf_AKeyThatBecameAMarkerReReadsAndAnswersDeleted(t *testing.T) {
	t.Parallel()
	client := givenUpClient(t)
	r := openBindingRegistry(t, client)
	ctx := context.Background()
	const key = "ses_deleteif_marker_race"
	if err := r.Put(key, SessionEntry{MachineID: "edge-a", ClientInstanceID: "instance-victim", Projects: []string{"PRIV"}}); err != nil {
		t.Fatalf("register %s: %v", key, err)
	}
	faulty := &faultyDeleteKeyValue{KeyValue: r.watcher.KV().Legacy()}
	r.callThrough(t, faulty)
	var marked bool
	faulty.armFault(func(n int) error {
		if n != 1 {
			return nil
		}
		if err := faulty.KeyValue.Delete(key); err != nil {
			t.Errorf("mark %s: %v", key, err)
		}
		marked = true
		return lostToAReplicatingWrite()
	})
	outcome, err := r.DeleteIf(ctx, key, DeleteConditions{ClientInstanceID: "instance-victim"})
	if err != nil {
		t.Fatalf("DeleteIf(%s) error = %v, want none", key, err)
	}
	if !marked {
		t.Fatal("the marker fault never fired, so no raw wrong-last-sequence reached DeleteIf's switch")
	}
	if outcome != EntryDeleted {
		t.Errorf("DeleteIf(%s) = %s, want %s: the retry re-reads the key, finds the marker, and answers deleted", key, outcome, EntryDeleted)
	}
}

type raceOnFirstUpdate struct {
	nats.KeyValue
	updates int
	before  func()
}

func (kv *raceOnFirstUpdate) Update(key string, value []byte, last uint64) (uint64, error) {
	kv.beforeUpdate()
	return kv.KeyValue.Update(key, value, last)
}

func (kv *raceOnFirstUpdate) beforeUpdate() {
	kv.updates++
	if kv.updates == 1 && kv.before != nil {
		kv.before()
	}
}

func TestPutClearingGapKeepsAWritersGapMarkThatLandsOnALostRace(t *testing.T) {
	t.Parallel()
	client := givenUpClient(t)
	r := openBindingRegistry(t, client)
	other := openBindingRegistry(t, client)
	ctx := context.Background()
	const sessionID = "ses_clear_gap_race"
	if err := r.Put(sessionID, SessionEntry{MachineID: "edge-a", Projects: []string{"PRIV"}}); err != nil {
		t.Fatalf("register %s: %v", sessionID, err)
	}
	var raced bool
	seam := &raceOnFirstUpdate{KeyValue: r.watcher.KV().Legacy(), before: func() {
		if err := other.SetRepositoryGap(ctx, sessionID, "relay-mark", nil); err != nil {
			t.Errorf("land the relay's gap mark: %v", err)
		}
		raced = true
	}}
	r.callThrough(t, seam)
	prior, own, _, err := r.PutClearingGap(ctx, sessionID, "edge-a", true)
	if err != nil {
		t.Fatalf("PutClearingGap(%s): %v", sessionID, err)
	}
	if !raced {
		t.Fatal("the racing write never landed, so no lost compare-and-swap drove the retry")
	}
	stored, found, err := r.StoredByWriter(ctx, sessionID)
	if err != nil || !found {
		t.Fatalf("read %s after the refresh: found=%t err=%v", sessionID, found, err)
	}
	if stored.RepositoryGap != "relay-mark" {
		t.Errorf("PutClearingGap dropped the writer's gap mark on a lost race: gap=%q, want relay-mark", stored.RepositoryGap)
	}
	if !own || prior.RepositoryGap != "relay-mark" {
		t.Errorf("PutClearingGap answered %+v (own %t), want the writer's record its retry read, with the relay-mark, and true", prior, own)
	}
}

// If this test fails because it is brittle, delete it.
func TestPutClearingGapKeepsTheStandingWritersRecordWhenTheCacheHasCaughtUp(t *testing.T) {
	t.Parallel()
	client := setupNATS(t, bus.WithClock(clocktest.TimeoutsAtGiveUp(t, envoyclock.Real())), bus.WithPublishAcknowledgementClock(clocktest.TimeoutsAtGiveUp(t, envoyclock.Real())))
	now := clocktest.New(time.Date(2026, 12, 21, 7, 0, 0, 0, time.UTC))
	r := openBindingRegistry(t, client, WithSessionClock(now.Now))
	other := openBindingRegistry(t, client, WithSessionClock(now.Now))
	ctx := testwait.Context(t)
	const sessionID, mark = "ses_clear_gap_cached", "relay-mark"
	if _, _, err := r.PutWithin(ctx, sessionID, SessionEntry{MachineID: "edge-a", Projects: []string{"PRIV"}, Delivery: DeliveryConsumer, Epoch: "e1", ConsumerStart: 3}, nil); err != nil {
		t.Fatalf("register %s: %v", sessionID, err)
	}
	body, err := json.Marshal(map[string]any{"session_id": sessionID, "machine_id": "edge-a", "updated_at": time.Now().UnixMilli(),
		"projects": []string{"PRIV"}, "title": "forged"})
	if err != nil {
		t.Fatal(err)
	}
	stored := testnats.RepublishesKey(t, client.Conn, bus.SessionBucket, sessionID, body)
	awaitApplied(t, r, sessionID, stored)
	if _, own, err := r.StoredByWriter(ctx, sessionID); err != nil || own {
		t.Fatalf("precondition: StoredByWriter over the RePublish = %t, %v; want false (a record the refresh would clear)", own, err)
	}
	live := SessionEntry{MachineID: "edge-a", Projects: []string{"PRIV"}, Delivery: DeliveryConsumer, Epoch: "e2",
		ConsumerStart: 7, ClientInstanceID: "instance-live", Capabilities: []string{"aside"}, Title: "live"}
	if _, _, err := other.PutWithin(ctx, sessionID, live, nil); err != nil {
		t.Fatalf("the writer's registration: %v", err)
	}
	if err := other.SetRepositoryGap(ctx, sessionID, mark, nil); err != nil {
		t.Fatalf("the relay's mark: %v", err)
	}
	waitFor(t, "the cache to apply the writer's registration and the relay's mark", func() bool {
		cached, err := r.Get(sessionID)
		return err == nil && cached.RepositoryGap == mark && cached.Epoch == "e2"
	})
	// A refresh in the millisecond of the writer's registration would leave credential_at matching
	// updated_at whether or not it moved it.
	now.Advance(time.Second)
	prior, own, _, err := r.PutClearingGap(ctx, sessionID, "edge-a", true)
	if err != nil {
		t.Fatalf("PutClearingGap(%s): %v", sessionID, err)
	}
	after, found, err := r.StoredByWriter(ctx, sessionID)
	if err != nil || !found {
		t.Fatalf("read %s after the refresh: found=%t err=%v", sessionID, found, err)
	}
	if after.UpdatedAt <= 0 {
		t.Fatalf("the refresh stamped no registration time on %s: %+v", sessionID, after)
	}
	wantRead := live
	wantRead.SessionID = sessionID
	wantRead.RepositoryGap = mark
	want := wantRead
	want.SelfSubscribed = true
	if after.WrittenAt != after.UpdatedAt || prior.WrittenAt != prior.UpdatedAt {
		t.Errorf("a write of this build stamped written_at %d beside updated_at %d (read before it: %d beside %d)",
			after.WrittenAt, after.UpdatedAt, prior.WrittenAt, prior.UpdatedAt)
	}
	if !after.CredentialRecorded() || !prior.CredentialRecorded() {
		t.Errorf("the refresh left credential_at %d beside updated_at %d (read before it: %d beside %d), want each recorded at its write",
			after.CredentialAt, after.UpdatedAt, prior.CredentialAt, prior.UpdatedAt)
	}
	got := after
	got.UpdatedAt, got.WrittenAt, got.CredentialAt = 0, 0, 0
	if !reflect.DeepEqual(got, want) {
		t.Errorf("PutClearingGap over the standing writer's record wrote %+v, want %+v", got, want)
	}
	read := prior
	read.UpdatedAt, read.WrittenAt, read.CredentialAt = 0, 0, 0
	if !own || !reflect.DeepEqual(read, wantRead) {
		t.Errorf("PutClearingGap answered %+v (own %t), want the writer's record it read before its write, %+v, and true", read, own, wantRead)
	}
}

func requireNoOwnRecord(t *testing.T, prior SessionEntry, own bool, what string) {
	t.Helper()
	if own || !reflect.DeepEqual(prior, SessionEntry{}) {
		t.Errorf("PutClearingGap answered %+v (own %t) %s, want the zero entry and false", prior, own, what)
	}
}

// If this test fails because it is brittle, delete it.
func TestPutClearingGapKeepsNothingFromAWritersRecordNamingAnotherSession(t *testing.T) {
	t.Parallel()
	client := givenUpClient(t)
	r := openBindingRegistry(t, client)
	ctx := testwait.Context(t)
	const sessionID = "ses_clear_foreign"
	if _, _, err := r.PutWithin(ctx, sessionID, SessionEntry{MachineID: "edge-a", Projects: []string{"PRIV"}}, nil); err != nil {
		t.Fatalf("register %s: %v", sessionID, err)
	}
	foreign := SessionEntry{SessionID: "ses_someone_else", MachineID: "edge-a", Projects: []string{"PRIV"},
		Delivery: DeliveryConsumer, Epoch: "e9", ConsumerStart: 99, ClientInstanceID: "foreign", Capabilities: []string{"forged"}, RepositoryGap: "foreign-mark"}
	restore := r.SetStoredByWriterSeamForTest(sessionID, foreign, true, nil)
	prior, own, _, err := r.PutClearingGap(ctx, sessionID, "edge-a", true)
	restore()
	if err != nil {
		t.Fatalf("PutClearingGap(%s): %v", sessionID, err)
	}
	after, found, err := r.StoredByWriter(ctx, sessionID)
	if err != nil || !found {
		t.Fatalf("read %s after the refresh: found=%t err=%v", sessionID, found, err)
	}
	if after.RepositoryGap != "" || after.Delivery != "" || after.Epoch != "" || after.ConsumerStart != 0 || after.ClientInstanceID != "" || len(after.Capabilities) != 0 {
		t.Errorf("PutClearingGap kept a foreign record's fields: %+v", after)
	}
	requireNoOwnRecord(t, prior, own, "over a record naming another session")
}

func TestPutClearingGapDecidesFromEachPassRecord(t *testing.T) {
	t.Parallel()
	client := givenUpClient(t)
	r := openBindingRegistry(t, client)
	ctx := testwait.Context(t)
	const sessionID = "ses_clear_perpass"
	if _, _, err := r.PutWithin(ctx, sessionID, SessionEntry{MachineID: "edge-a", Projects: []string{"PRIV"}, Delivery: DeliveryConsumer, Epoch: "e1", ConsumerStart: 5}, nil); err != nil {
		t.Fatalf("register %s: %v", sessionID, err)
	}
	var raced bool
	seam := &raceOnFirstUpdate{KeyValue: r.watcher.KV().Legacy(), before: func() {
		body, err := json.Marshal(map[string]any{"session_id": sessionID, "machine_id": "edge-a", "updated_at": time.Now().UnixMilli(),
			"projects": []string{"PRIV"}, "title": "forged"})
		if err != nil {
			t.Errorf("marshal the RePublish body: %v", err)
			return
		}
		testnats.RepublishesKey(t, client.Conn, bus.SessionBucket, sessionID, body)
		raced = true
	}}
	r.callThrough(t, seam)
	prior, own, _, err := r.PutClearingGap(ctx, sessionID, "edge-a", true)
	if err != nil {
		t.Fatalf("PutClearingGap(%s): %v", sessionID, err)
	}
	if !raced {
		t.Fatal("the racing RePublish never landed, so no lost compare-and-swap drove a second pass")
	}
	after, found, err := r.StoredByWriter(ctx, sessionID)
	if err != nil || !found {
		t.Fatalf("read %s after the refresh: found=%t err=%v", sessionID, found, err)
	}
	if after.Delivery != "" || after.ConsumerStart != 0 {
		t.Errorf("PutClearingGap carried the first pass's record's delivery set over the second pass's forged record: delivery=%q start=%d, want cleared", after.Delivery, after.ConsumerStart)
	}
	requireNoOwnRecord(t, prior, own, "over the RePublish the pass whose write landed read, not the session's own record the first pass read")
}

// If this test fails because it is brittle, delete it.
func TestPutClearingGapAnswersNoRecordOverNoneAndOverOneNamingNoKey(t *testing.T) {
	t.Parallel()
	client := givenUpClient(t)
	r := openBindingRegistry(t, client)
	ctx := testwait.Context(t)
	const none, noKey = "ses_clear_none", "ses_clear_no_key"
	prior, own, _, err := r.PutClearingGap(ctx, none, "edge-a", true)
	if err != nil {
		t.Fatalf("PutClearingGap(%s): %v", none, err)
	}
	requireNoOwnRecord(t, prior, own, "over no record at all")

	if _, _, err := r.PutWithin(ctx, noKey, SessionEntry{MachineID: "edge-a", Projects: []string{"PRIV"}}, nil); err != nil {
		t.Fatalf("register %s: %v", noKey, err)
	}
	restore := r.SetStoredByWriterSeamForTest(noKey, SessionEntry{MachineID: "edge-a", Projects: []string{"PUB"}, ClientInstanceID: "instance-no-key",
		unknown: map[string]json.RawMessage{"forged_key": json.RawMessage(`"forged"`)}}, true, nil)
	prior, own, _, err = r.PutClearingGap(ctx, noKey, "edge-a", true)
	restore()
	if err != nil {
		t.Fatalf("PutClearingGap(%s): %v", noKey, err)
	}
	requireNoOwnRecord(t, prior, own, "over a writer's record naming no key")
	var written map[string]json.RawMessage
	value := storedValue(t, client.Conn, noKey)
	if err := json.Unmarshal(value, &written); err != nil {
		t.Fatalf("decode %s's stored record %s: %v", noKey, value, err)
	}
	if string(written["session_id"]) != strconv.Quote(noKey) || string(written["client_instance_id"]) != `"instance-no-key"` {
		t.Fatalf("the refresh of %s stored %s, want its own key and the no-key record's client instance", noKey, value)
	}
	if forged, kept := written["forged_key"]; kept {
		t.Errorf("the refresh of %s over a writer's record naming no key stored that record's unknown key forged_key = %s, want none", noKey, forged)
	}
}

type advancingLossKV struct {
	losingUpdateKV
	clock *clocktest.Fake
}

func (kv advancingLossKV) Update(key string, value []byte, revision uint64) (uint64, error) {
	kv.clock.Advance(time.Millisecond)
	return kv.losingUpdateKV.Update(key, value, revision)
}

func TestPutClearingGapThatLosesEveryWriteAnswersTheOwnRecordCarryingTheChange(t *testing.T) {
	t.Parallel()
	for name, stale := range map[string]bool{"a record stamped as the call began": false, "a record stamped before the call": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			client := givenUpClient(t)
			now := clocktest.New(time.Date(2026, 11, 6, 9, 30, 0, 0, time.UTC))
			r := openBindingRegistry(t, client, WithSessionClock(now.Now))
			// The cancel is losingUpdateKV's escape from a loop that keeps losing past its bound.
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			const sessionID = "ses_clear_every_write_lost"
			_, registered, err := r.PutWithin(ctx, sessionID, SessionEntry{MachineID: "edge-a", SelfSubscribed: true, Projects: []string{"PRIV"}, ClientInstanceID: "instance-kept"}, nil)
			if err != nil {
				t.Fatalf("register %s: %v", sessionID, err)
			}
			if stale {
				now.Advance(time.Second)
			}
			var updates atomic.Int64
			r.callThrough(t, advancingLossKV{losingUpdateKV{KeyValue: r.watcher.KV().Legacy(), updates: &updates, stop: 1000, cancel: cancel}, now})
			prior, own, answered, err := r.PutClearingGap(ctx, sessionID, "edge-a", true)
			if updates.Load() != entryWriteLosses {
				t.Fatalf("PutClearingGap(%s) sent %d updates, want %d: the case needs every write lost", sessionID, updates.Load(), entryWriteLosses)
			}
			if stale {
				if !errors.Is(err, ErrWriteConflict) || own || answered != (ClaimRegistration{}) {
					t.Fatalf("PutClearingGap over a record stamped at %d, before the call at %d, answered own %t, registration %+v, error %v; want ErrWriteConflict: nothing refreshed it",
						registered, registered+time.Second.Milliseconds(), own, answered, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("PutClearingGap(%s) whose every update loses answered %v, want no error", sessionID, err)
			}
			if !own || prior.SessionID != sessionID || prior.ClientInstanceID != "instance-kept" {
				t.Errorf("PutClearingGap answered %+v (own %t), want the session's own record its last read found, instance-kept, and true", prior, own)
			}
			if answered.UpdatedAt != registered || answered.UpdatedAt != prior.UpdatedAt || answered.AdmissionToken != prior.AdmissionToken {
				t.Errorf("PutClearingGap whose every update lost answered the registration %+v, want time %d and the admission token %q of the record its last read found (the clock reads %d)",
					answered, registered, prior.AdmissionToken, now.Now().UnixMilli())
			}
		})
	}
}

func TestPutWithinCarriesNoMarkFromARecordDecodeEntryRefuses(t *testing.T) {
	t.Parallel()
	client := setupNATS(t, bus.WithRequestWait(untilGiveUp(t)), bus.WithBucketReadTimeout(untilGiveUp(t)))
	r := openBindingRegistry(t, client, WithSessionTTL(0), WithSessionRequestWait(untilGiveUp(t)))
	ctx := testwait.Context(t)
	carried := func(sessionID, names string) string {
		t.Helper()
		if _, _, err := r.PutWithin(ctx, sessionID, SessionEntry{MachineID: "edge-a", Projects: []string{"PRIV"}}, nil); err != nil {
			t.Fatalf("register %s: %v", sessionID, err)
		}
		body, err := json.Marshal(map[string]any{"session_id": names, "machine_id": "edge-a", "updated_at": time.Now().UnixMilli(),
			"projects": []string{"PRIV"}, "repository_gap": "mark-of-" + names})
		if err != nil {
			t.Fatal(err)
		}
		revision, err := r.watcher.KV().Legacy().Put(sessionID, body)
		if err != nil {
			t.Fatalf("plain put at %s: %v", sessionID, err)
		}
		awaitApplied(t, r, sessionID, revision)
		if _, _, err := r.PutWithin(ctx, sessionID, SessionEntry{MachineID: "edge-a", Projects: []string{"PRIV"}}, nil); err != nil {
			t.Fatalf("re-register %s: %v", sessionID, err)
		}
		stored, own, err := r.StoredByWriter(ctx, sessionID)
		if err != nil || !own {
			t.Fatalf("read %s: own=%t err=%v", sessionID, own, err)
		}
		return stored.RepositoryGap
	}
	if own := carried("ses_q2_own", "ses_q2_own"); own == "" {
		t.Fatal("CONTROL: PutWithin carried no mark from a record naming its own key; the row cannot tell")
	}
	if other := carried("ses_q2_victim", "ses_q2_someone_else"); other != "" {
		t.Errorf("PutWithin carried the gap mark %q of a record every reader reads as absent", other)
	}
}
