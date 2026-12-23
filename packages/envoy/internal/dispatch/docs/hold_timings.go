package docs

import (
	"sort"
	"strconv"
	"sync/atomic"
	"time"
)

var holdTimingBoundsMs = [...]float64{1, 2, 5, 10, 20, 50, 100, 200, 500, 1000, 2000, 5000, 10000}

var holdTimingParts = [...]string{"queued", "locked", "committed", "released", "held"}

const (
	holdQueued = iota
	holdLocked
	holdCommitted
	holdReleased
	holdHeld
)

type holdTimings struct {
	counts [len(holdTimingParts)][len(holdTimingBoundsMs) + 1]atomic.Uint64
}

func (h *holdTimings) record(part int, d time.Duration) {
	ms := float64(max(d, 0)) / float64(time.Millisecond)
	h.counts[part][sort.SearchFloat64s(holdTimingBoundsMs[:], ms)].Add(1)
}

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
