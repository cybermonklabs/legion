//go:build natslive

package scan_test

import (
	"bytes"
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/marks"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// A crash after held.<sid>'s delete and before markheld.<sid>'s purge, or after a delete whose
// answer was lost, leaves the restart what both leave: markheld.<sid> standing under its stored
// change, no held.<sid>, and the session's record and copy readable and matching. The restart's
// reconcile settles the session by its stored change, finds held.<sid> gone, purges
// markheld.<sid> once, and counts the session settled.
func TestACrashBetweenHeldDeleteAndMarkheldPurge(t *testing.T) {
	t.Parallel()
	w := startMarksWorld(t, fanouttest.Options{})
	sid := w.sessionIn(t, "ses_held_crash", 0)
	rec := w.listedRecord(t, sid)
	now := native.MarkIdentities{Marks: w.streamIdentity(t, "KV_"+native.MarksBucket), Fanout: w.streamIdentity(t, "KV_"+native.FanoutBucket)}
	before := now
	before.Fanout = "fanout-before-the-restore"
	value, err := native.EncodeMarkHeld(native.MarkHeld{Changed: native.MarkHeldChangeFanout, FanoutRecord: native.MarkFanoutRecordFound, Before: before, After: now})
	if err != nil {
		t.Fatalf("encode markheld.%s: %v", sid, err)
	}
	w.put(t, native.FanoutBucket, native.MarkHeldKeyPrefix+sid, value)

	// A purge rolls the subject up, so the stream keeps one marker however many purges landed: the
	// purges are counted as the owner sends them.
	var sent *testnats.RecordedPublishes
	p, _ := w.startVia(t, w.marksConfig("fanout-a", marksOn()), func(proxy *testnats.Proxy) {
		sent = proxy.RecordPublishes("$KV." + native.FanoutBucket + "." + native.MarkHeldKeyPrefix + sid)
	})
	awaitGate(t, p)
	testwait.Until(t, "the restart to purge markheld."+sid, func() (bool, bool) {
		_, ok := w.fanoutKey(t, native.MarkHeldKeyPrefix+sid)
		return ok, !ok
	})
	testwait.Until(t, "the session counted settled", func() (string, bool) {
		pending, held := p.MarkPending(sid), p.MarkStats().Held
		return fmt.Sprintf("MarkPending %T, held count %d", pending, held), pending == (marks.NotPending{}) && held == 0
	})
	purges := 0
	for _, publish := range sent.Publishes() {
		if bytes.Contains(publish.Header, []byte("KV-Operation: PURGE")) {
			purges++
		}
	}
	if purges != 1 {
		t.Errorf("markheld.%s was purged %d times, want once", sid, purges)
	}
	if _, ok := w.marksKey(t, native.HeldKeyPrefix+sid); ok {
		t.Errorf("held.%s stands after the restart's settle", sid)
	}
	if got, _, ok := w.record(t, sid); !ok || got.Version != rec.Version || got.Ended != nil {
		t.Errorf("the record reads %+v (found %t), want it standing as it was", got, ok)
	}
}
