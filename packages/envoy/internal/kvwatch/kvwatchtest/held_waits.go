package kvwatchtest

import (
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/kvwatch"
)

// HeldWaits stands in for time.AfterFunc in a watcher (kvwatch.WithAfterFunc). It keeps every wait
// the watcher arms and fires none, and counts the waits of exactly kvwatch.RereadDelay, which a
// watcher with no re-read backoff and no kvwatch.WithRereadDelay arms for its re-reads that wait the
// plain re-read wait (kvwatch's rereadDelay says which). The zero HeldWaits has counted none and is
// ready for use.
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
