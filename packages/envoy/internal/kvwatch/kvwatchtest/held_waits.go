package kvwatchtest

import (
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/kvwatch"
)

// HeldWaits stands in for time.AfterFunc in a watcher (kvwatch.WithAfterFunc). It keeps every wait
// the watcher arms and fires none, and counts the waits of exactly kvwatch.RereadDelay: with no
// re-read backoff and no kvwatch.WithRereadDelay, the re-reads that wait the watcher's re-read wait
// as it is, among them the first read of a run that counts toward ReadErr; each later read of such
// a run waits longer and is not counted. The zero HeldWaits has counted none and is ready for use.
type HeldWaits struct {
	rereads atomic.Int32
}

// After is the AfterFunc the watcher arms its waits through (kvwatch.WithAfterFunc).
func (h *HeldWaits) After(d time.Duration, _ func()) kvwatch.Timer {
	if d == kvwatch.RereadDelay {
		h.rereads.Add(1)
	}
	return heldWait{}
}

// Rereads is how many waits of exactly kvwatch.RereadDelay the watcher has armed.
func (h *HeldWaits) Rereads() int { return int(h.rereads.Load()) }

// heldWait is a wait HeldWaits keeps, which never fires.
type heldWait struct{}

func (heldWait) Stop() bool { return true }
