package session

import (
	"reflect"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/kvwatch/kvwatchtest"
)

// Every call of a copy's local results in this package has its row in the table "The callers of a
// copy's local results": whether it can carry a result for a key the copy holds no entry for, and
// the forced-order row that proves such a result at or below the revision the copy is complete
// through changes nothing. A read of the fence for a key the copy holds, or for a delete about to
// be sent, carries none.
func TestEveryLocalResultOfACopyIsHeldToTheForgottenKeyRule(t *testing.T) {
	t.Parallel()
	const (
		put   = "kvwatch.TestAPutBelowTheCompleteThroughRevisionForAForgottenKeyStoresNothing"
		apply = "kvwatch.TestAnApplyBelowTheCompleteThroughRevisionForAForgottenKeyStoresNothing"
		evict = "kvwatch.TestAnEvictBelowTheCompleteThroughRevisionForAForgottenKeySetsNoFence"
	)
	kvwatchtest.RequireLocalResultRows(t, "github.com/sjawhar/envoy/internal/session", []kvwatchtest.LocalResultRow{
		{Call: kvwatchtest.LocalResult{File: "delete.go", Function: "SessionRegistry.Delete", Method: "FenceFor"}},
		{Call: kvwatchtest.LocalResult{File: "delete.go", Function: "SessionRegistry.DeleteIf", Method: "FenceFor"}},
		{Call: kvwatchtest.LocalResult{File: "delete.go", Function: "SessionRegistry.reconcileDeleted", Method: "Apply"}, Carries: true, Proof: apply},
		{Call: kvwatchtest.LocalResult{File: "delete.go", Function: "SessionRegistry.reconcileDeleted", Method: "Evict"}, Carries: true, Proof: evict},
		{Call: kvwatchtest.LocalResult{File: "known.go", Function: "KnownSessions.writeRecord", Method: "Put"}, Carries: true, Proof: put},
		{Call: kvwatchtest.LocalResult{File: "reaper.go", Function: "SessionRegistry.deleteGone", Method: "Evict"}, Carries: true, Proof: evict},
		{Call: kvwatchtest.LocalResult{File: "reaper.go", Function: "SessionRegistry.goneCandidates", Method: "FenceFor"}},
		{Call: kvwatchtest.LocalResult{File: "registry.go", Function: "SessionRegistry.applyRead", Method: "Apply"}, Carries: true, Proof: apply},
		{Call: kvwatchtest.LocalResult{File: "registry.go", Function: "SessionRegistry.cachedEntry", Method: "FenceFor"}},
		{Call: kvwatchtest.LocalResult{File: "registry.go", Function: "SessionRegistry.readStored", Method: "Apply"}, Carries: true,
			Proof: "TestADelayedReadResultBelowAForgottenMarkerDoesNotRestoreTheSession"},
		{Call: kvwatchtest.LocalResult{File: "registry.go", Function: "SessionRegistry.writeEntryAt", Method: "Put"}, Carries: true, Proof: put},
	}, reflect.TypeFor[*kvchunk.Chunks]())
}

// answeredBefore is a legacy handle whose Get answers answer, a read the server answered before
// the key changed, so a test hands a read's result to the copy after later records of its key, in
// the order a slow answer reaches it.
type answeredBefore struct {
	natsgo.KeyValue
	answer natsgo.KeyValueEntry
}

func (k answeredBefore) Get(string) (natsgo.KeyValueEntry, error) { return k.answer, nil }

// A read's result delayed past the delete of its key does not restore the session. The session is
// registered at R and the copy holds it; a read of it is answered at R; the session is deleted at
// R+1, and the copy, complete through R+1, forgets the key. The read's answer then reaches the
// copy through readStored: its record is at or below the revision the copy is complete through,
// for a key it forgot, so the copy holds no entry and no fence for the session, while readStored
// still answers what the read found.
func TestADelayedReadResultBelowAForgottenMarkerDoesNotRestoreTheSession(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_delayed_read"
	r := followingRegistry(t)
	raw := r.watcher.KV().Legacy()
	written := putRaw(t, raw, sessionID, SessionEntry{Port: 1, MachineID: "m1", Title: "read", UpdatedAt: time.Now().UnixMilli()})
	waitFor(t, 10*time.Second, func() bool {
		_, err := r.Get(sessionID)
		return err == nil
	})
	answer, err := raw.Get(sessionID)
	if err != nil {
		t.Fatalf("read %s: %v", sessionID, err)
	}
	if answer.Revision() != written {
		t.Fatalf("read %s at revision %d, want its record at %d", sessionID, answer.Revision(), written)
	}
	if err := raw.Delete(sessionID); err != nil {
		t.Fatalf("delete %s: %v", sessionID, err)
	}
	kv, epoch := r.watcher.Handle()
	waitFor(t, 10*time.Second, func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		_, held := r.cache.Get(sessionID)
		return !held && r.cache.FenceFor(epoch, sessionID) == 0 && r.watcher.ReadPoint().Through > written
	})

	delayed := bus.NewKeyValue(answeredBefore{KeyValue: kv.Legacy(), answer: answer}, kv.WatchHandle(), kv.Streams())
	item, revision, found, err := r.readStored(t.Context(), delayed, epoch, sessionID, false)
	if err != nil || !found || revision != written || item.Title != "read" {
		t.Fatalf("readStored of the delayed answer = %+v at %d, found %v, %v; want the session it read, at %d", item, revision, found, err, written)
	}
	r.mu.Lock()
	_, held := r.cache.Get(sessionID)
	fence := r.cache.FenceFor(epoch, sessionID)
	r.mu.Unlock()
	if held || fence != 0 {
		t.Fatalf("after the delayed read's result the copy holds %s: %v, with the fence at %d; want no entry and no fence", sessionID, held, fence)
	}
}
