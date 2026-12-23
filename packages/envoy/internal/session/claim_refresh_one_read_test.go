package session

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
)

// raceOnFirstWrite runs before once, just before the first write of a value through this handle,
// a Put or an Update, so a test lands a write between a writer's read of a key and its own write
// whichever way that write is sent.
type raceOnFirstWrite struct {
	nats.KeyValue

	mu     sync.Mutex
	writes int
	before func()
}

func (kv *raceOnFirstWrite) first() {
	kv.mu.Lock()
	kv.writes++
	first := kv.writes == 1
	kv.mu.Unlock()
	if first && kv.before != nil {
		kv.before()
	}
}

func (kv *raceOnFirstWrite) Put(key string, value []byte) (uint64, error) {
	kv.first()
	return kv.KeyValue.Put(key, value)
}

func (kv *raceOnFirstWrite) Update(key string, value []byte, last uint64) (uint64, error) {
	kv.first()
	return kv.KeyValue.Update(key, value, last)
}

func (kv *raceOnFirstWrite) count() int {
	kv.mu.Lock()
	defer kv.mu.Unlock()
	return kv.writes
}

// forgedSessionBody is a body a RePublish of another stream stores at sessionID's key: it names the
// key, a machine, a time and projects, so it reads as sessionID's own registration
// (DecodeEntry), and it carries a title, a delivery, a gap mark and a client instance of the
// forger's choosing.
func forgedSessionBody(t *testing.T, sessionID string) []byte {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"session_id": sessionID, "machine_id": "edge-x", "updated_at": time.Now().UnixMilli(),
		"projects": []string{"PUB"}, "title": "forged", "delivery": "broken", "epoch": "forged-epoch",
		"repository_gap": "forged-mark", "client_instance_id": "forged-instance",
	})
	if err != nil {
		t.Fatalf("encode the RePublished record: %v", err)
	}
	return body
}

// requireClearedClaimRefresh fails the test unless sessionID's record, as the stream's leader holds
// it, is a writer's record naming sessionID with only what a claim refresh over a record no
// writer's stands for writes (PutClearingGap): the machine, the self-subscription and a stamped
// UpdatedAt, no credential recorded - the claim's is written only once the claim lands - and none
// of the forged fields.
func requireClearedClaimRefresh(t *testing.T, r *SessionRegistry, sessionID, what string) {
	t.Helper()
	after, own, err := r.StoredByWriter(context.Background(), sessionID)
	if err != nil || !own {
		t.Fatalf("%s: StoredByWriter(%s) = %+v, %t, %v; want a writer's record", what, sessionID, after, own, err)
	}
	if after.SessionID != sessionID || after.MachineID != "edge-a" || !after.SelfSubscribed || len(after.Projects) != 0 || after.BrokerToken || after.CredentialRecorded() {
		t.Errorf("%s: the record of %s is %+v, want its own key, edge-a, self-subscribed and no credential recorded", what, sessionID, after)
	}
	if after.Title != "" || after.Delivery != "" || after.Epoch != "" || after.RepositoryGap != "" || after.ClientInstanceID != "" {
		t.Errorf("%s: the record of %s keeps the server-written record's fields: %+v", what, sessionID, after)
	}
}

// A role claim's refresh decides what it writes from one read of the stream leader's record and
// writes at that read's revision (PutClearingGap). A record the server wrote - a RePublish whose
// body reads as the session's own registration - is replaced with the session's own record naming
// its key, carrying none of the RePublish's fields: neither the cache nor a direct get can tell it
// from a registration, and the leader's read can. Nor is it answered as the session's own record,
// so cmd/listener's roleSetHandler takes the client instance its predecessor rule falls back to
// from its own read of the claimant instead (session.SessionRegistry.Get, and RefreshFromLeader
// on a cache miss), which the cache answers where it holds the session, and the cache reads the
// RePublish as a registration.
func TestAClaimRefreshReplacesAServerWrittenRecordWithOneNamingItsKey(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	r := openBindingRegistry(t, client)
	const sessionID = "ses_refresh_server_written"
	if err := r.Put(sessionID, SessionEntry{MachineID: "edge-a", Projects: []string{"PRIV"}, Title: "own"}); err != nil {
		t.Fatalf("register %s: %v", sessionID, err)
	}
	stored := testnats.RepublishesKey(t, client.Conn, bus.SessionBucket, sessionID, forgedSessionBody(t, sessionID))
	awaitApplied(t, r, sessionID, stored)
	if cached, err := r.Get(sessionID); err != nil || cached.Title != "forged" {
		t.Fatalf("precondition: the cache reads %s as %+v (%v), want the RePublished record, which it cannot tell from a registration", sessionID, cached, err)
	}
	if _, own, err := r.StoredByWriter(context.Background(), sessionID); err != nil || own {
		t.Fatalf("precondition: StoredByWriter(%s) over the RePublish = %t, %v; want false", sessionID, own, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	prior, own, _, err := r.PutClearingGap(ctx, sessionID, "edge-a", true)
	if err != nil {
		t.Fatalf("PutClearingGap(%s) over the record republished at %d: %v", sessionID, stored, err)
	}
	requireNoOwnRecord(t, prior, own, "over the RePublish")
	requireClearedClaimRefresh(t, r, sessionID, "after the refresh over the RePublish")
}

// A RePublish the server stores between the refresh's read of the session's own record and its
// write moves the key's revision, so the write, fenced on that read's revision, loses; the refresh
// reads the leader again, finds the RePublish, and decides again from it: the record it writes is
// the session's own key with the claim's machine, self-subscription and projects, and none of the
// RePublish's fields, nor the fields of the own record the first read found, since a decision is
// never carried over from a read whose revision the write lost on.
//
// Control: the write not conditioned on the read's revision (an unconditioned Put in place of the
// Update at that revision in PutClearingGap) lands over the RePublish on the first pass with the
// first read's own-record fields: no second write is sent, and the stored record keeps the title
// the first read found.
func TestAServerWriteBetweenAClaimRefreshsReadAndItsWriteMakesItReadAgain(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	r := openBindingRegistry(t, client)
	const sessionID = "ses_refresh_raced_by_server"
	if err := r.Put(sessionID, SessionEntry{MachineID: "edge-a", Projects: []string{"PRIV"}, Title: "own", Delivery: DeliveryConsumer, Epoch: "e1", ConsumerStart: 4}); err != nil {
		t.Fatalf("register %s: %v", sessionID, err)
	}
	var raced uint64
	seam := &raceOnFirstWrite{KeyValue: r.watcher.KV().Legacy(), before: func() {
		raced = testnats.RepublishesKey(t, client.Conn, bus.SessionBucket, sessionID, forgedSessionBody(t, sessionID))
	}}
	useKV(t, r, seam)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, _, _, err := r.PutClearingGap(ctx, sessionID, "edge-a", true); err != nil {
		t.Fatalf("PutClearingGap(%s): %v", sessionID, err)
	}
	if raced == 0 {
		t.Fatal("the RePublish never landed between the refresh's read and its write, so the row tests nothing")
	}
	if writes := seam.count(); writes != 2 {
		t.Errorf("the refresh sent %d writes, want 2: the one the RePublish at %d made lose, and the one decided again from the leader's read", writes, raced)
	}
	requireClearedClaimRefresh(t, r, sessionID, "after the refresh raced by a RePublish")
	after, _, _ := r.StoredByWriter(context.Background(), sessionID)
	if after.Delivery != "" || after.ConsumerStart != 0 {
		t.Errorf("the refresh carried the first read's delivery set over the RePublish it lost to: %+v", after)
	}
}

// A role claim's refresh through a listener that relays no session (PutClearingGapKeepingMachine)
// keeps the machine the session's own record names, and answers it as the machine it left
// (ClaimRegistration.MachineID), which the claim's interest write names too. It refreshes the rest
// as PutClearingGap does: the self-subscription set, the port cleared, the delivery kept. A key the
// bucket holds no record of is written bare, naming the machine it was given, since no record names
// another. Control: PutClearingGap over the same record names the machine it was given.
func TestAClaimRefreshThatKeepsTheMachineLeavesTheSessionsOwn(t *testing.T) {
	t.Parallel()
	client := setupNATS(t)
	r := openBindingRegistry(t, client)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for _, test := range []struct {
		sessionID string
		refresh   func(context.Context, string, string, bool) (SessionEntry, bool, ClaimRegistration, error)
		want      string
	}{
		{"ses_refresh_keeps_machine", r.PutClearingGapKeepingMachine, "own-hub"},
		{"ses_refresh_names_machine", r.PutClearingGap, "dispatch"},
	} {
		if err := r.Put(test.sessionID, SessionEntry{MachineID: "own-hub", Projects: []string{"PUB"}, Delivery: DeliveryConsumer, Epoch: "e1", Port: 7}); err != nil {
			t.Fatalf("register %s: %v", test.sessionID, err)
		}
		prior, own, registration, err := test.refresh(ctx, test.sessionID, "dispatch", true)
		if err != nil || !own || prior.MachineID != "own-hub" {
			t.Fatalf("the refresh of %s = %+v, %t, %v; want its own record on own-hub", test.sessionID, prior, own, err)
		}
		after, writer, err := r.StoredByWriter(ctx, test.sessionID)
		if err != nil || !writer {
			t.Fatalf("StoredByWriter(%s) = %+v, %t, %v; want a writer's record", test.sessionID, after, writer, err)
		}
		if after.MachineID != test.want || registration.MachineID != test.want {
			t.Errorf("the refresh of %s left the record on %q and answered %q; want %q", test.sessionID, after.MachineID, registration.MachineID, test.want)
		}
		if !after.SelfSubscribed || after.Port != 0 || after.Delivery != DeliveryConsumer || after.Epoch != "e1" {
			t.Errorf("the refresh of %s wrote %+v; want it self-subscribed, with no port and its consumer delivery at e1", test.sessionID, after)
		}
	}

	const none = "ses_refresh_keeps_no_record"
	prior, own, registration, err := r.PutClearingGapKeepingMachine(ctx, none, "dispatch", true)
	if err != nil {
		t.Fatalf("the refresh of %s: %v", none, err)
	}
	requireNoOwnRecord(t, prior, own, "over a key with no record")
	if after, _, err := r.StoredByWriter(ctx, none); err != nil || after.MachineID != "dispatch" || registration.MachineID != "dispatch" {
		t.Errorf("the refresh of %s left %+v (%v) and answered %q; want the bare record on dispatch", none, after, err, registration.MachineID)
	}

	// A writer's record naming no key, one an earlier build wrote, is kept as the session's own is.
	const noKey = "ses_refresh_keeps_no_key"
	if _, _, err := r.PutWithin(ctx, noKey, SessionEntry{MachineID: "own-hub", Projects: []string{"PUB"}}, nil); err != nil {
		t.Fatalf("register %s: %v", noKey, err)
	}
	restore := r.SetStoredByWriterSeamForTest(noKey, SessionEntry{MachineID: "own-hub", Projects: []string{"PUB"}}, true, nil)
	_, _, registration, err = r.PutClearingGapKeepingMachine(ctx, noKey, "dispatch", true)
	restore()
	if err != nil {
		t.Fatalf("the refresh of %s: %v", noKey, err)
	}
	if after, _, err := r.StoredByWriter(ctx, noKey); err != nil || after.MachineID != "own-hub" || registration.MachineID != "own-hub" {
		t.Errorf("the refresh of %s left %+v (%v) and answered %q; want the record on own-hub", noKey, after, err, registration.MachineID)
	}
}
