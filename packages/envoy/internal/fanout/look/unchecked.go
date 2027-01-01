package look

import (
	"slices"
	"time"
)

// Asked is a gap that something asks for: the since that it must reach back to, and when what asks for it was
// last written. Both are in milliseconds since 1970, rounded down, as a gap stores its own since.
type Asked struct{ Since, Written uint64 }

// And is the one gap that answers both: it begins at the earlier since and is stored after the later write.
func (a Asked) And(b Asked) Asked {
	return Asked{Since: min(a.Since, b.Since), Written: max(a.Written, b.Written)}
}

// Unchecked says whether a slice's place has gone without a write for so long that a loss of the log can hide
// behind it, and which gap every session is then owed. written is when each place was last written, the zero time
// for one that is missing or cannot be read, which counts as just old enough.
func Unchecked(written []time.Time, now time.Time) (Asked, bool) {
	oldest := slices.MinFunc(written, func(a, b time.Time) int { return lastWrite(a, now).Compare(lastWrite(b, now)) })
	at := lastWrite(oldest, now)
	return Asked{Since: uint64(at.Add(-PlaceAgeSince).UnixMilli()), Written: uint64(at.UnixMilli())}, now.Sub(at) >= PlaceUnchecked
}

func lastWrite(written, now time.Time) time.Time {
	if written.IsZero() {
		return now.Add(-PlaceUnchecked)
	}
	return written
}

// Spares says whether a gap that stands in a session's mailbox already tells what asked asks for. since is the
// gap's own, in milliseconds since 1970, and at is when it was stored.
func Spares(since uint64, at time.Time, asked Asked, now time.Time) bool {
	return since <= asked.Since && now.Sub(at) < GapSpares && uint64(at.UnixMilli()) >= asked.Written+uint64(LossMargin.Milliseconds())
}
