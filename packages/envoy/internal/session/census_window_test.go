package session

import (
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvwatch/kvwatchtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The window of TestAKnownSessionAnotherListenerStoredAsTheReadStartsIsHeldWholeOnceTheReadCompletes
// for the census view, the third copy the known-session store's read fills and sweeps (knownCache)
// in a process whose census runs: another listener's census stores its clock row after this
// store's read made its consumer and before the read began. The read's scan does not deliver the
// row, since nothing was pending when its consumer was made, and every delivery after the scan's
// end is held. A read that completes at its scan's end sweeps the row from the census view, so
// this listener's census reads no clock while the bucket holds one. A read that waits, once its
// scan has ended, for its consumer to deliver the newest record its bucket held then (kvwatch's
// completeRead) completes only once the consumer has delivered the row, so the view holds it.
// Every wait ends on its fact, bounded by the test binary's deadline alone (testwait).
func TestACensusRowAnotherListenerStoredAsTheReadStartsIsHeldOnceTheReadCompletes(t *testing.T) {
	t.Parallel()
	const key = CensusKeyPrefix + "clock"
	value := censusRows[key]
	client := setupNATS(t)
	open := func(whose string) *KnownSessions {
		t.Helper()
		known, err := OpenKnownSessions(t.Context(), client.Conn, WithKnownSessionReplicas(1), WithKnownSessionCensusView(true))
		if err != nil {
			t.Fatalf("open %s known-session store: %v", whose, err)
		}
		t.Cleanup(known.StopWatch)
		testwait.Until(t, whose+" known-session store's first read to complete", func() (bool, bool) {
			opened := known.Opened()
			return opened, opened
		})
		return known
	}
	known := open("this listener's")
	other := open("the other listener's")

	// This store's read under test is its new watcher's, on a handle that holds the read in its
	// window. The watcher is ended rather than the store stopped (StopWatch), which would keep the
	// store from installing another. Only the new watcher counts its scan idle waits on waits.
	base := known.watch()
	base.End(t.Context())
	kv := base.KV()
	window := kvwatchtest.NewWindowWatch(kv.WatchHandle())
	waits := &kvwatchtest.ReadWait{}
	known.openMu.Lock()
	known.watchOptions = append(known.watchOptions, waits.Option())
	known.openMu.Unlock()
	known.startWatch(bus.NewKeyValue(kv.Legacy(), window, kv.Streams()))
	t.Cleanup(window.LetThrough)

	testwait.Receive(t, "the read's consumer to be made", window.Made())
	if _, err := watchHandle(other).Put(key, []byte(value)); err != nil {
		t.Fatalf("store the census clock through the other listener's bucket handle: %v", err)
	}
	viewed := func() (string, bool) {
		var row string
		held := false
		known.EachCensusRow(func(k string, r CensusRow) {
			if k == key {
				row, held = string(r.Value), true
			}
		})
		return row, held
	}
	if _, held := viewed(); held {
		t.Fatal("this store's census view holds the other listener's clock before its read began: the order this row forces did not hold")
	}
	kvwatchtest.FinishHeldRead(t, window, waits, known.watch())
	if !known.Opened() {
		t.Fatal("the store does not answer once its read completed")
	}
	row, held := viewed()
	if !held {
		t.Fatalf("the census view holds no %s once the store's read completed: the read swept a row the bucket holds, and this listener's census reads no clock", key)
	}
	if row != value {
		t.Fatalf("the census view holds %s as %q once the store's read completed, want the value stored, %q", key, row, value)
	}
}
