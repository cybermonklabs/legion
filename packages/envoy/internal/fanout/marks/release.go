package marks

import (
	"slices"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// ReleasedBy is whether a context whose authority is auth goes by the absence rule beside rec, and
// from when: every context of an ended record, from its end's at; beside a standing mark, only a
// context whose decoded owner and binding match a retained end (b) in prior_ends, from that end's
// at, whatever its binding generation.
func ReleasedBy(rec native.MarkRecord, auth Authority) (from time.Time, released bool) {
	if rec.Ended != nil {
		return rec.Ended.At, true
	}
	d, ok := auth.(Decoded)
	if !ok {
		return time.Time{}, false
	}
	for _, e := range slices.Backward(rec.PriorEnds) {
		if e.Case == native.MarkEndCaseB && e.Owner == d.Owner() && e.BindingGeneration == d.BindingGeneration() {
			return e.At, true
		}
	}
	return time.Time{}, false
}

// AbsenceFrom is when a released context's absence starts: the later of the end's application and
// the context's last presence.
func AbsenceFrom(endApplied, lastPresence time.Time) time.Time {
	if lastPresence.After(endApplied) {
		return lastPresence
	}
	return endApplied
}
