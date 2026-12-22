package kvwatchtest

import (
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/kvwatch"
)

// HeldWaits stands in for time.AfterFunc in a watcher (kvwatch.WithAfterFunc). It keeps every wait
// the watcher arms and fires none, and counts the re-reads among them that wait kvwatch.RereadDelay:
// those a watcher with no re-read backoff and no kvwatch.WithRereadDelay arms after a read that
// completed nothing, which is the first read of a run that counts toward ReadErr, and not the later
// reads of the run, whose waits are doubled. The zero HeldWaits has counted none and is ready for
// use.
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

// Rereads is how many re-reads of kvwatch.RereadDelay the watcher has armed.
func (h *HeldWaits) Rereads() int { return int(h.rereads.Load()) }

// heldWait is a wait HeldWaits keeps, which never fires.
type heldWait struct{}

func (heldWait) Stop() bool { return true }
