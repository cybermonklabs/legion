package docs

import (
	"sort"
	"strconv"
	"sync/atomic"
	"time"
)

// holdTimingBoundsMs are the upper bounds, in milliseconds, of the store-wait histograms' buckets;
// the last bucket, "inf", takes everything above the largest.
var holdTimingBoundsMs = [...]float64{1, 2, 5, 10, 20, 50, 100, 200, 500, 1000, 2000, 5000, 10000}

// holdTimingParts names the parts of a browser update's wait for the store, and of a held commit
// position's wait for its release, in the order they happen:
//   - queued: from the class's classification (queueUpdateClass) to the start of the room
//     append that stores it (appendRoomTx), the wait for the room's appender;
//   - locked: from that start, or the class's classification if later, to the answer of the
//     append's opening pipeline - a connection of the room-appends pool, the document's advisory
//     lock, begin and the gate's read;
//   - committed: from that answer, or the classification if later, to the commit's answer;
//   - released: once per releaser wait that ends in a release (awaitDeliverable), for the oldest
//     held commit position it waited for: from the last commit of that position's updates that the
//     room's own append stamped to the end of the wait, the releaser's own lag; the later positions
//     let go with it add none, and a wait whose updates carry no stamp (a joined writer stored
//     them) adds none;
//   - held: once per held commit position let go (releaseThroughLocked), from the offer of its
//     first message to its release, the whole wait that position saw. The messages offered at one
//     position share its wait (heldPosition), so a position counts once, however many messages and
//     sockets it held.
var holdTimingParts = [...]string{"queued", "locked", "committed", "released", "held"}

const (
	holdQueued = iota
	holdLocked
	holdCommitted
	holdReleased
	holdHeld
)

// holdTimings is one histogram per part of the store wait, which RoomFigures serves as HoldMs.
type holdTimings struct {
	counts [len(holdTimingParts)][len(holdTimingBoundsMs) + 1]atomic.Uint64
}

// record counts d in part's histogram.
func (h *holdTimings) record(part int, d time.Duration) {
	ms := float64(max(d, 0)) / float64(time.Millisecond)
	h.counts[part][sort.SearchFloat64s(holdTimingBoundsMs[:], ms)].Add(1)
}

// figures is each part's histogram by bucket label: the bucket's upper bound in milliseconds, or
// "inf".
func (h *holdTimings) figures() map[string]map[string]uint64 {
	out := make(map[string]map[string]uint64, len(holdTimingParts))
	for part, name := range holdTimingParts {
		buckets := make(map[string]uint64, len(holdTimingBoundsMs)+1)
		for index := range h.counts[part] {
			label := "inf"
			if index < len(holdTimingBoundsMs) {
				label = strconv.FormatFloat(holdTimingBoundsMs[index], 'f', -1, 64)
			}
			buckets[label] = h.counts[part][index].Load()
		}
		out[name] = buckets
	}
	return out
}

// recordAppendParts counts the queued, locked and committed parts of each class an append took:
// started is when the append began, opened when its opening pipeline answered and committed when
// its commit did.
func (h *holdTimings) recordAppendParts(classes []*queuedClass, started, opened, committed time.Time) {
	for _, class := range classes {
		queued := class.queuedAt
		if queued.IsZero() {
			continue
		}
		h.record(holdQueued, started.Sub(queued))
		h.record(holdLocked, opened.Sub(later(started, queued)))
		h.record(holdCommitted, committed.Sub(later(opened, queued)))
		class.committedAt.Store(committed.UnixNano())
	}
}

func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}
