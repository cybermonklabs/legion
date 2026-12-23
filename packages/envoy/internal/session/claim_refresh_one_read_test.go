package session

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	envoyclock "github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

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

func TestAClaimRefreshReplacesAServerWrittenRecordWithOneNamingItsKey(t *testing.T) {
	t.Parallel()
	client := setupNATS(t, bus.WithClock(clocktest.TimeoutsAtGiveUp(t, envoyclock.Real())), bus.WithPublishAcknowledgementClock(clocktest.TimeoutsAtGiveUp(t, envoyclock.Real())))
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
	prior, own, _, err := r.PutClearingGap(testwait.Context(t), sessionID, "edge-a", true)
	if err != nil {
		t.Fatalf("PutClearingGap(%s) over the record republished at %d: %v", sessionID, stored, err)
	}
	requireNoOwnRecord(t, prior, own, "over the RePublish")
	requireClearedClaimRefresh(t, r, sessionID, "after the refresh over the RePublish")
}

func TestAServerWriteBetweenAClaimRefreshsReadAndItsWriteMakesItReadAgain(t *testing.T) {
	t.Parallel()
	client := givenUpClient(t)
	r := openBindingRegistry(t, client)
	const sessionID = "ses_refresh_raced_by_server"
	if err := r.Put(sessionID, SessionEntry{MachineID: "edge-a", Projects: []string{"PRIV"}, Title: "own", Delivery: DeliveryConsumer, Epoch: "e1", ConsumerStart: 4}); err != nil {
		t.Fatalf("register %s: %v", sessionID, err)
	}
	var raced uint64
	seam := &raceOnFirstWrite{KeyValue: r.watcher.KV().Legacy(), before: func() {
		raced = testnats.RepublishesKey(t, client.Conn, bus.SessionBucket, sessionID, forgedSessionBody(t, sessionID))
	}}
	rebuildWatcher(t, r, wrappedHandle(r, seam), sessionCache{r})
	if _, _, _, err := r.PutClearingGap(testwait.Context(t), sessionID, "edge-a", true); err != nil {
		t.Fatalf("PutClearingGap(%s): %v", sessionID, err)
	}
	if raced == 0 {
		t.Fatal("the RePublish never landed between the refresh's read and its write, so the row tests nothing")
	}
	if writes := seam.count(); writes != 2 {
		t.Errorf("the refresh sent %d writes, want 2: the one the RePublish at %d made lose, and the one decided again from the leader's read", writes, raced)
	}
	requireClearedClaimRefresh(t, r, sessionID, "after the refresh raced by a RePublish")
	after, own, err := r.StoredByWriter(context.Background(), sessionID)
	if err != nil || !own {
		t.Fatalf("read %s after the refresh: StoredByWriter = %+v, %t, %v; want a writer's record", sessionID, after, own, err)
	}
	if after.Delivery != "" || after.ConsumerStart != 0 {
		t.Errorf("the refresh carried the first read's delivery set over the RePublish it lost to: %+v", after)
	}
}
