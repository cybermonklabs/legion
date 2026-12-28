package session

import (
	"log/slog"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus/kvrecords"
	"github.com/sjawhar/envoy/internal/logtest"
)

// holdBarrierID is the hold id a held command's bucket barrier stores as the plain value of the
// barrier key (holdrecord.Barrier).
const holdBarrierID = "hold-123"

// A held command puts the bucket barrier's key, hold.barrier, into the session bucket with its hold
// id as the plain value (holdrecord.Barrier). The registry's watcher keeps no row of it, so List
// never names it, and logs no undecodable value for it. An unreadable value stored after the
// barrier is the control: the watcher delivers in order, so once its warning is logged the barrier
// was delivered before it.
func TestTheHoldBarrierKeyIsNoSession(t *testing.T) {
	t.Parallel()
	var logs logtest.Buffer
	reg := openBindingRegistry(t, setupNATS(t), WithSessionLogger(slog.New(slog.NewTextHandler(&logs, nil))))
	kv := reg.watcher.KV()
	if _, err := kv.Put(kvrecords.HoldBarrierKey, []byte(holdBarrierID)); err != nil {
		t.Fatalf("put the barrier key: %v", err)
	}
	if _, err := kv.Put("ses_unreadable", []byte("{")); err != nil {
		t.Fatalf("put the control's unreadable value: %v", err)
	}
	logtest.AwaitLogged(t, &logs, "the watcher's warning for the control's unreadable value",
		"session registry watcher evicted malformed value", "key=ses_unreadable")

	entries, err := reg.List(IncludeUnresponsive())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	for _, entry := range entries {
		if entry.SessionID == kvrecords.HoldBarrierKey {
			t.Fatalf("List names %s: %+v", kvrecords.HoldBarrierKey, entry)
		}
	}
	reg.mu.RLock()
	_, held := reg.cache.Get(kvrecords.HoldBarrierKey)
	reg.mu.RUnlock()
	if held {
		t.Fatalf("the session cache holds a row of %s", kvrecords.HoldBarrierKey)
	}
	if lines := logs.Lines(kvrecords.HoldBarrierKey); lines != "" {
		t.Fatalf("the registry logged the barrier key:\n%s", lines)
	}
}

// The known-session bucket is copied too, so a held command puts the barrier key into it as well.
// The store's watcher keeps no record of it and logs no undecodable value for it; an unreadable
// value stored after the barrier is the control, as in TestTheHoldBarrierKeyIsNoSession.
func TestTheHoldBarrierKeyIsNoKnownSession(t *testing.T) {
	t.Parallel()
	var logs logtest.Buffer
	client := setupNATS(t)
	known := openKnownOn(t, client.Conn, time.Now, WithKnownSessionLogger(slog.New(slog.NewTextHandler(&logs, nil))))
	raw := rawKnown(t, client.Conn)
	if _, err := raw.Put(kvrecords.HoldBarrierKey, []byte(holdBarrierID)); err != nil {
		t.Fatalf("put the barrier key: %v", err)
	}
	if _, err := raw.Put("ses_unreadable", []byte("{")); err != nil {
		t.Fatalf("put the control's unreadable value: %v", err)
	}
	logtest.AwaitLogged(t, &logs, "the watcher's warning for the control's unreadable value",
		"known session store evicted a malformed record", "key=ses_unreadable")

	known.mu.RLock()
	_, held := known.records.Get(kvrecords.HoldBarrierKey)
	known.mu.RUnlock()
	if held {
		t.Fatalf("the known-session store holds a record of %s", kvrecords.HoldBarrierKey)
	}
	if lines := logs.Lines(kvrecords.HoldBarrierKey); lines != "" {
		t.Fatalf("the known-session store logged the barrier key:\n%s", lines)
	}
}
