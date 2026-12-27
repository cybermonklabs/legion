package rolelease

import (
	"fmt"
	"slices"
)

// StreamRecovery is one recovery record of a stream: a restore, a repair from a surviving copy or an empty
// re-creation gave it StreamID in place of PreviousStreamID, and kept nothing above RestoredThrough. A
// message that the stream holds above that sequence was stored after the recovery.
type StreamRecovery struct {
	PreviousStreamID string
	StreamID         string
	RestoredThrough  uint64
}

// StreamHistory is one stream's present identity and every recovery record in its configuration, in any
// order. The records form a chain back from the present identity, since a restored snapshot keeps the
// earlier ones.
type StreamHistory struct {
	StreamID   string
	Recoveries []StreamRecovery
}

// LowestEnd returns the lowest sequence that a recovery since the identity since left as the stream's
// end, and whether there was one. A chain that does not lead back to since is ErrIncompleteEvidence:
// nobody can then tell what the stream lost.
func (h StreamHistory) LowestEnd(since string) (end uint64, recovered bool, err error) {
	if !isStreamID(h.StreamID) || !isStreamID(since) {
		return 0, false, fmt.Errorf("%w: the history of stream %q is asked for the identity %q", ErrIncompleteEvidence, h.StreamID, since)
	}
	left := slices.Clone(h.Recoveries)
	for at := h.StreamID; at != since; {
		n := slices.IndexFunc(left, func(r StreamRecovery) bool { return r.StreamID == at })
		if n < 0 {
			return 0, false, fmt.Errorf("%w: the recoveries of stream %s lead back to %q and not to %s", ErrIncompleteEvidence, h.StreamID, at, since)
		}
		if !recovered || left[n].RestoredThrough < end {
			end = left[n].RestoredThrough
		}
		recovered, at = true, left[n].PreviousStreamID
		left = slices.Delete(left, n, n+1)
	}
	return end, recovered, nil
}

// After reports whether the message that the stream holds at sequence was stored after fence. The order
// rests on no clock: above the lowest end that a recovery since the fence left, everything is newer than
// the fence, whatever sequence the fence had.
func (h StreamHistory) After(fence StreamPosition, sequence uint64) (bool, error) {
	end, recovered, err := h.LowestEnd(fence.StreamID)
	if err != nil {
		return false, err
	}
	if recovered {
		return sequence > min(fence.Sequence, end), nil
	}
	return sequence > fence.Sequence, nil
}

// Keeps reports whether no recovery took the message that was stored at at. Only the message's own age
// removes it then, since no recovery drops messages and keeps the stream's identity.
func (h StreamHistory) Keeps(at StreamPosition) (bool, error) {
	end, recovered, err := h.LowestEnd(at.StreamID)
	if err != nil {
		return false, err
	}
	return !recovered || at.Sequence <= end, nil
}
