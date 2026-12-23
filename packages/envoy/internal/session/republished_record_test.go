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
		{"ses_republished_stopped", func(victim string) error {
			var inspected bool
			outcome, err := r.StopWithin(ctx, victim, DeleteConditions{}, func(_ context.Context, stopping Stopping) error {
				inspected = true
				if stopping.Record {
					return errors.New("a server-written value reached the stop as a registration")
				}
				return nil
			})
			if err == nil && (outcome != EntryDeleted || !inspected) {
				return fmt.Errorf("stop returned %s, inspected %t; want deleted after inspecting the server-written revision", outcome, inspected)
			}
			return err
		}},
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
	client := setupNATS(t)
	r := openBindingRegistry(t, client)
	kv, err := client.JS().KeyValue(bus.SessionBucket)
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
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, _, err := r.PutWithin(ctx, victim, SessionEntry{MachineID: "edge-a", Projects: []string{"PRIV"}}, nil); err != nil {
		t.Fatalf("register %s over the record republished at %d: %v", victim, stored, err)
	}
	if _, own, err := r.StoredByWriter(context.Background(), victim); err != nil || !own {
		t.Fatalf("StoredByWriter(%s) after the registration = %t, %v; want true", victim, own, err)
	}
	entry, err := r.Refresh(context.Background(), victim)
	if err != nil || entry.MachineID != "edge-a" || entry.SessionID != victim || !slices.Equal(entry.Projects, []string{"PRIV"}) {
		t.Fatalf("Refresh(%s) after the registration = %+v, %v; want the victim's own registration", victim, entry, err)
	}
}

// If this test fails because it is brittle, delete it.
func TestADirectGetAndTheLeaderReadCanReturnDifferentProjects(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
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
	useKV(t, r, seam)
	if _, err := r.Refresh(context.Background(), victim); err != nil {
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

func TestAnEdgeRecheckDoesNotRewriteARepublishedRecord(t *testing.T) {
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
			const victim, token = "ses_edge_launder", "tok-republished"
			settleBound(t, r, victim, NewEdgeBinding(token, "ada", 1_000), "OUT")
			answer := NewEdgeBinding(token, "ada", 2_000)
			if err := r.RecheckEdgeWithin(ctx, victim, answer, []string{"CHECKED"}, nil); err != nil {
				t.Fatalf("recheck the writer's record for %s: %v", victim, err)
			}
			live, _ := newestRecord(t, client, victim)
			if live.Edge.CheckedAt() != 2_000 || !slices.Equal(live.Projects, []string{"CHECKED"}) {
				t.Fatalf("the control did not recheck the writer's record: %+v", live)
			}
			live.Edge, live.Projects = NewEdgeBinding(token, "ada", 1_000), []string{"OUT", "PRIV"}
			body, err := encodeSessionEntry(live)
			if err != nil {
				t.Fatal(err)
			}
			stored := testnats.RepublishesKey(t, client.Conn, bus.SessionBucket, victim, body)
			awaitApplied(t, r, victim, stored)
			if cached, err := r.Get(victim); err != nil || !cached.BoundTo(token) ||
				cached.Edge.CheckedAt() != 1_000 || !slices.Contains(cached.Projects, "PRIV") {
				t.Fatalf("the cache did not take the RePublished record: %+v, %v", cached, err)
			}
			if _, own, err := r.StoredByWriter(ctx, victim); err != nil || own {
				t.Fatalf("precondition: StoredByWriter over the RePublished record = %t, %v; want false", own, err)
			}
			if err := r.RecheckEdgeWithin(ctx, victim, answer, []string{"CHECKED"}, nil); !errors.Is(err, nats.ErrKeyNotFound) {
				t.Fatalf("recheck over a RePublished record = %v, want an error matching nats.ErrKeyNotFound", err)
			}
			if _, revision := newestRecord(t, client, victim); revision != stored {
				t.Errorf("the recheck moved the server-written record from revision %d to %d", stored, revision)
			}
			if _, own, err := r.StoredByWriter(ctx, victim); err != nil || own {
				t.Errorf("StoredByWriter after the recheck = own=%t, %v; want false, the record still server-written", own, err)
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
	for _, tc := range []struct {
		name      string
		key       string
		fault     func(n int) error
		want      DeleteOutcome
		wantError bool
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
					return errors.New("the bucket did not answer the server-written delete")
				}
				return nil
			},
			want:      EntryUnanswered,
			wantError: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			client := setupNATS(t)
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
			useKV(t, r, faulty)
			faulty.armFault(tc.fault)
			outcome, err := r.DeleteIf(ctx, tc.key, DeleteConditions{ClientInstanceID: "instance-victim"})
			if tc.wantError != (err != nil) {
				t.Fatalf("DeleteIf(%s) error = %v, want an error: %t", tc.key, err, tc.wantError)
			}
			if outcome != tc.want {
				t.Errorf("DeleteIf(%s) = %s, want %s", tc.key, outcome, tc.want)
			}
		})
	}
}

func TestSessionRegistryDeleteIf_AKeyThatBecameAMarkerReReadsAndAnswersDeleted(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	r := openBindingRegistry(t, client)
	ctx := context.Background()
	const key = "ses_deleteif_marker_race"
	if err := r.Put(key, SessionEntry{MachineID: "edge-a", ClientInstanceID: "instance-victim", Projects: []string{"PRIV"}}); err != nil {
		t.Fatalf("register %s: %v", key, err)
	}
	faulty := &faultyDeleteKeyValue{KeyValue: r.watcher.KV().Legacy()}
	useKV(t, r, faulty)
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

func TestPutClaimRefreshKeepsARegistrationThatWinsTheRace(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	r := openBindingRegistry(t, client)
	other := openBindingRegistry(t, client)
	ctx := context.Background()
	const sessionID = "ses_claim_refresh_race"
	if err := r.Put(sessionID, SessionEntry{MachineID: "edge-a", Projects: []string{"PRIV"}}); err != nil {
		t.Fatalf("register %s: %v", sessionID, err)
	}
	seam := &raceOnFirstUpdate{KeyValue: r.watcher.KV().Legacy(), before: func() {
		if _, _, err := other.PutWithin(ctx, sessionID, SessionEntry{MachineID: "edge-a", Projects: []string{"PRIV"}, Title: "new registration"}, nil); err != nil {
			t.Fatalf("land the competing registration: %v", err)
		}
	}}
	useKV(t, r, seam)
	prior, own, _, err := r.PutClaimRefresh(ctx, sessionID, "edge-a", true, nil, nil)
	if err != nil {
		t.Fatalf("PutClaimRefresh(%s): %v", sessionID, err)
	}
	if seam.updates != 2 {
		t.Fatalf("PutClaimRefresh attempted %d updates, want a lost write and a retry", seam.updates)
	}
	stored, found, err := r.StoredByWriter(ctx, sessionID)
	if err != nil || !found {
		t.Fatalf("read %s after the refresh: found=%t err=%v", sessionID, found, err)
	}
	if stored.Title != "new registration" || !stored.SelfSubscribed {
		t.Errorf("PutClaimRefresh wrote %+v, want the competing registration with self-subscription", stored)
	}
	if !own || prior.Title != "new registration" || prior.SelfSubscribed {
		t.Errorf("PutClaimRefresh answered %+v (own %t), want the competing registration before refresh", prior, own)
	}
}

// If this test fails because it is brittle, delete it.
func TestPutClaimRefreshKeepsTheStandingWritersRecordWhenTheCacheHasCaughtUp(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	r := openBindingRegistry(t, client)
	other := openBindingRegistry(t, client)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	const sessionID = "ses_claim_refresh_cached"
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
	waitFor(t, 5*time.Second, func() bool {
		cached, err := r.Get(sessionID)
		return err == nil && cached.Epoch == "e2"
	})
	prior, own, _, err := r.PutClaimRefresh(ctx, sessionID, "edge-a", true, nil, nil)
	if err != nil {
		t.Fatalf("PutClaimRefresh(%s): %v", sessionID, err)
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
		t.Errorf("PutClaimRefresh over the standing writer's record wrote %+v, want %+v", got, want)
	}
	read := prior
	read.UpdatedAt, read.WrittenAt, read.CredentialAt = 0, 0, 0
	if !own || !reflect.DeepEqual(read, wantRead) {
		t.Errorf("PutClaimRefresh answered %+v (own %t), want the writer's record it read before its write, %+v, and true", read, own, wantRead)
	}
}

func requireNoOwnRecord(t *testing.T, prior SessionEntry, own bool, what string) {
	t.Helper()
	if own || !reflect.DeepEqual(prior, SessionEntry{}) {
		t.Errorf("PutClaimRefresh answered %+v (own %t) %s, want the zero entry and false", prior, own, what)
	}
}

// If this test fails because it is brittle, delete it.
func TestPutClaimRefreshKeepsNothingFromAWritersRecordNamingAnotherSession(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	r := openBindingRegistry(t, client)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	const sessionID = "ses_clear_foreign"
	if _, _, err := r.PutWithin(ctx, sessionID, SessionEntry{MachineID: "edge-a", Projects: []string{"PRIV"}}, nil); err != nil {
		t.Fatalf("register %s: %v", sessionID, err)
	}
	foreign := SessionEntry{SessionID: "ses_someone_else", MachineID: "edge-a", Projects: []string{"PRIV"},
		Delivery: DeliveryConsumer, Epoch: "e9", ConsumerStart: 99, ClientInstanceID: "foreign", Capabilities: []string{"forged"}}
	restore := r.SetStoredByWriterSeamForTest(sessionID, foreign, true, nil)
	prior, own, _, err := r.PutClaimRefresh(ctx, sessionID, "edge-a", true, nil, nil)
	restore()
	if err != nil {
		t.Fatalf("PutClaimRefresh(%s): %v", sessionID, err)
	}
	after, found, err := r.StoredByWriter(ctx, sessionID)
	if err != nil || !found {
		t.Fatalf("read %s after the refresh: found=%t err=%v", sessionID, found, err)
	}
	if after.Delivery != "" || after.Epoch != "" || after.ConsumerStart != 0 || after.ClientInstanceID != "" || len(after.Capabilities) != 0 {
		t.Errorf("PutClaimRefresh kept a foreign record's fields: %+v", after)
	}
	requireNoOwnRecord(t, prior, own, "over a record naming another session")
}

func TestPutClaimRefreshDecidesFromEachPassRecord(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	r := openBindingRegistry(t, client)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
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
	useKV(t, r, seam)
	prior, own, _, err := r.PutClaimRefresh(ctx, sessionID, "edge-a", true, nil, nil)
	if err != nil {
		t.Fatalf("PutClaimRefresh(%s): %v", sessionID, err)
	}
	if !raced {
		t.Fatal("the racing RePublish never landed, so no lost compare-and-swap drove a second pass")
	}
	after, found, err := r.StoredByWriter(ctx, sessionID)
	if err != nil || !found {
		t.Fatalf("read %s after the refresh: found=%t err=%v", sessionID, found, err)
	}
	if after.Delivery != "" || after.ConsumerStart != 0 {
		t.Errorf("PutClaimRefresh carried the first pass's record's delivery set over the second pass's forged record: delivery=%q start=%d, want cleared", after.Delivery, after.ConsumerStart)
	}
	requireNoOwnRecord(t, prior, own, "over the RePublish the pass whose write landed read, not the session's own record the first pass read")
}

// If this test fails because it is brittle, delete it.
func TestPutClaimRefreshAnswersNoRecordOverNoneAndOverOneNamingNoKey(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	r := openBindingRegistry(t, client)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	const none, noKey = "ses_clear_none", "ses_clear_no_key"
	prior, own, _, err := r.PutClaimRefresh(ctx, none, "edge-a", true, nil, nil)
	if err != nil {
		t.Fatalf("PutClaimRefresh(%s): %v", none, err)
	}
	requireNoOwnRecord(t, prior, own, "over no record at all")

	if _, _, err := r.PutWithin(ctx, noKey, SessionEntry{MachineID: "edge-a", Projects: []string{"PRIV"}}, nil); err != nil {
		t.Fatalf("register %s: %v", noKey, err)
	}
	restore := r.SetStoredByWriterSeamForTest(noKey, SessionEntry{MachineID: "edge-a", Projects: []string{"PUB"}, ClientInstanceID: "instance-no-key",
		unknown: map[string]json.RawMessage{"forged_key": json.RawMessage(`"forged"`)}}, true, nil)
	prior, own, _, err = r.PutClaimRefresh(ctx, noKey, "edge-a", true, nil, nil)
	restore()
	if err != nil {
		t.Fatalf("PutClaimRefresh(%s): %v", noKey, err)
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

func TestPutClaimRefreshThatLosesEveryWriteAnswersTheOwnRecordCarryingTheChange(t *testing.T) {
	t.Parallel()
	for name, stale := range map[string]bool{"a record stamped as the call began": false, "a record stamped before the call": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			client := setupNATS(t)
			now := clocktest.New(time.Date(2026, 11, 6, 9, 30, 0, 0, time.UTC))
			r := openBindingRegistry(t, client, WithSessionClock(now.Now))
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			const sessionID = "ses_clear_every_write_lost"
			_, registered, err := r.PutWithin(ctx, sessionID, SessionEntry{MachineID: "edge-a", SelfSubscribed: true, Projects: []string{"PRIV"}, ClientInstanceID: "instance-kept", AdmissionToken: "admission-kept"}, nil)
			if err != nil {
				t.Fatalf("register %s: %v", sessionID, err)
			}
			if stale {
				now.Advance(time.Second)
			}
			var updates atomic.Int64
			useKV(t, r, advancingLossKV{losingUpdateKV{KeyValue: r.watcher.KV().Legacy(), updates: &updates, stop: 1000, cancel: cancel}, now})
			prior, own, answered, err := r.PutClaimRefresh(ctx, sessionID, "edge-a", true, nil, nil)
			if updates.Load() != entryWriteLosses {
				t.Fatalf("PutClaimRefresh(%s) sent %d updates, want %d: the case needs every write lost", sessionID, updates.Load(), entryWriteLosses)
			}
			if stale {
				if !errors.Is(err, ErrWriteConflict) || own || answered != (ClaimRegistration{}) {
					t.Fatalf("PutClaimRefresh over a record stamped at %d, before the call at %d, answered own %t, registration %+v, error %v; want ErrWriteConflict: nothing refreshed it",
						registered, registered+time.Second.Milliseconds(), own, answered, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("PutClaimRefresh(%s) whose every update loses answered %v, want no error", sessionID, err)
			}
			if !own || prior.SessionID != sessionID || prior.ClientInstanceID != "instance-kept" {
				t.Errorf("PutClaimRefresh answered %+v (own %t), want the session's own record its last read found, instance-kept, and true", prior, own)
			}
			if answered.UpdatedAt != registered || answered.UpdatedAt != prior.UpdatedAt || answered.AdmissionToken != "admission-kept" || answered.AdmissionToken != prior.AdmissionToken {
				t.Errorf("PutClaimRefresh whose every update lost answered the registration %+v, want time %d and the admission token %q of the record its last read found (the clock reads %d)",
					answered, registered, prior.AdmissionToken, now.Now().UnixMilli())
			}
		})
	}
}

func TestPutWithinCarriesUnknownFieldsOnlyFromItsOwnRecord(t *testing.T) {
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
			"projects": []string{"PRIV"}, "later_key": "value-of-" + names})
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
		return string(stored.unknown["later_key"])
	}
	if own := carried("ses_q2_own", "ses_q2_own"); own != `"value-of-ses_q2_own"` {
		t.Fatalf("PutWithin carried later_key=%s from its own record, want %s", own, `"value-of-ses_q2_own"`)
	}
	if other := carried("ses_q2_victim", "ses_q2_someone_else"); other != "" {
		t.Errorf("PutWithin carried later_key=%s from another session's record", other)
	}
}
