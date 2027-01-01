package events

import (
	"time"
)

// Gap is what a reader whose read left an observed id above H waits for (Horizon.Gap).
type Gap int

const (
	// GapNone: every observed id is at or below H, and there is nothing to re-read for.
	GapNone Gap = iota
	// GapUnproven: an observed id stands above H, and the newest observation, which saw it, is
	// the only one unproven: the read of the event writers it took proved every observation before
	// it. Observing again at once proves it unless an event writer older than its observer is
	// still open.
	GapUnproven
	// GapHeld: an observation older than the newest is still unproven, so an event writer older
	// than that observation's observer was still open when the newest read ran. Observing again
	// proves nothing until that writer ends.
	GapHeld
)

// Gap reports what a gap above H waits for, as the observations recorded so far leave it: none
// when every observed id is at or below H, GapUnproven when only the newest observation is
// unproven, GapHeld when an older one is too.
func (h *Horizon) Gap() Gap {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.gapLocked()
}

// gapLocked is Gap with h.mu held. The pending list keeps the newest observation whenever its A
// stands above H (thinPending never drops it), so a gap whose list holds that observation alone
// waits on nothing older.
func (h *Horizon) gapLocked() Gap {
	switch {
	case h.newest <= h.safe:
		return GapNone
	case len(h.pending) == 1 && h.pending[0].number == h.recorded:
		return GapUnproven
	}
	return GapHeld
}

// Proven returns H as already proven, running no observation: 0 before any observation has been
// proven safe, and again after a Reset. The proof that set it ran before the call, so every event
// at or below the id it returns was final before the call too. Safe and Await answer an
// observation taken during the call, so an id at or below theirs may have committed during it; a
// reader that must miss nothing committed after the call, and may be sent some of what committed
// just before it, starts at or below Proven instead.
func (h *Horizon) Proven() int64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.safe
}

// ProvenLog returns H and the identity of the log that it is of as one coherent pair, without
// observing. H is 0 before a proof or after Reset, and the identity "" before the first observation.
func (h *Horizon) ProvenLog() (safe int64, log string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.safe, h.logID
}

// ProvenEvent returns H and its event's created_at as one coherent pair, without observing.
// Both are zero before a proof or after Reset. A reader can validate the pair against events
// while holding the log's ACCESS SHARE lock, even after a peer has repaired a shared cursor.
func (h *Horizon) ProvenEvent() (int64, time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.safe, h.safeAt
}

// Lag is how long the oldest observation H has not yet passed has waited, read on the Horizon's
// clock, running no observation: 0 when none is pending. Only a later observation proves a pending
// one, so a caller that reads Lag where no reader observes keeps observing on a cadence of its own
// (Safe), or a writer that has ended would read as holding for ever. Each observation takes a
// transaction id.
func (h *Horizon) Lag() time.Duration {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.pending) == 0 {
		return 0
	}
	return h.clock.Now().Sub(h.pending[0].at)
}

// Newest returns the highest event id this generation's observations have seen committed, 0 before
// the first observation and after a Reset. It is the head the live readers chase: a reader standing
// at or below Proven lags the head by Newest minus its cursor, of which Newest minus the safe
// horizon is the part the horizon itself holds back.
func (h *Horizon) Newest() int64 {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.newest
}

// HeldBack reports whether a reader that read the log up to safe, the H a Safe, Await or
// SafeOrAwait of this Horizon answered it, may have left an event unread: one that committed
// while a lower id was still open, which the reader's pages stopped below. Such a reader asks for
// another pass a gap of its own away: an event writer older than the observation holds H back until
// it ends, and the wake that its end brings (LogWaker, the package documentation's "Cadence"
// section) can come while the reader's pass still runs, or fail to come. A gap rather than at once,
// so a horizon held back costs one pass per gap rather than a loop re-reading as fast as it can. A
// pass that finds nothing new when it comes reads nothing and writes nothing.
//
// Three answers say an id can stand above safe, and the reader needs each: an observation having
// seen an id above H (a Gap other than GapNone); H now proven past safe, which is what Gap reads as
// closed once another reader of the one Horizon - the event relay, the delivery hub - proves that
// observation while this reader's pages run; and no observation recorded since a Reset, by which
// another reader forgot what stood above safe. Without the last two, a reader whose held-back ids
// another reader proved or forgot meanwhile would ask for nothing and leave those events to the next
// wake.
func (h *Horizon) HeldBack(safe int64) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.recorded == 0 || h.gapLocked() != GapNone || h.safe > safe
}
