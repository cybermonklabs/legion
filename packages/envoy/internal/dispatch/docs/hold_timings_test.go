package docs

import (
	"testing"
	"time"
)

// Each part of the store wait counts a duration in the first bucket whose upper bound holds it,
// "inf" past the last, and figures serves every part with every bucket, an empty one as 0.
func TestHoldTimingsCountEachDurationInItsBucket(t *testing.T) {
	t.Parallel()
	var h holdTimings
	h.record(holdQueued, 0)
	h.record(holdQueued, time.Millisecond)
	h.record(holdQueued, 150*time.Millisecond)
	h.record(holdQueued, 20*time.Second)
	h.record(holdReleased, -time.Second)
	figures := h.figures()
	if len(figures) != len(holdTimingParts) {
		t.Fatalf("figures serve %d parts, want %d", len(figures), len(holdTimingParts))
	}
	queued := figures["queued"]
	for label, want := range map[string]uint64{"1": 2, "200": 1, "inf": 1, "100": 0, "10000": 0} {
		if got := queued[label]; got != want {
			t.Errorf("queued[%q] = %d, want %d (all %v)", label, got, want, queued)
		}
	}
	if got := figures["released"]["1"]; got != 1 {
		t.Errorf("a negative release lag counts as %d in the first bucket, want 1", got)
	}
	if len(figures["held"]) != len(holdTimingBoundsMs)+1 {
		t.Errorf("held serves %d buckets, want every bucket", len(figures["held"]))
	}
}

// An append counts each class it stored in three parts: queued until the append started, locked
// until its opening pipeline answered, committed until its commit did. A class classified after
// the append started counts no queued time and its locked part from its classification, and each
// class takes the commit's time as its committedAt, which the release lag reads.
func TestAnAppendCountsEachClassInThreeParts(t *testing.T) {
	t.Parallel()
	started := time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)
	opened, committed := started.Add(30*time.Millisecond), started.Add(40*time.Millisecond)
	early := &queuedClass{queuedAt: started.Add(-100 * time.Millisecond)}
	late := &queuedClass{queuedAt: started.Add(10 * time.Millisecond)}
	unstamped := &queuedClass{}
	var h holdTimings
	h.recordAppendParts([]*queuedClass{early, late, unstamped}, started, opened, committed)
	figures := h.figures()
	for _, c := range []struct {
		part  string
		label string
		want  uint64
	}{
		{"queued", "100", 1}, {"queued", "1", 1},
		{"locked", "50", 1}, {"locked", "20", 1},
		{"committed", "10", 2},
	} {
		if got := figures[c.part][c.label]; got != c.want {
			t.Errorf("%s[%q] = %d, want %d (all %v)", c.part, c.label, got, c.want, figures[c.part])
		}
	}
	for _, class := range []*queuedClass{early, late} {
		if got := class.committedAt.Load(); got != committed.UnixNano() {
			t.Errorf("a stored class's committedAt is %d, want the commit's %d", got, committed.UnixNano())
		}
	}
	if unstamped.committedAt.Load() != 0 {
		t.Error("a class with no classification time was counted and stamped")
	}
}
