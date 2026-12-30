package kvwatch

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

func WatchOn(w *Watcher, kv bus.KeyValue) error {
	return w.watch(context.Background(), kv, 0, false)
}

func WatchUnder(w *Watcher, run context.Context, kv bus.KeyValue) error {
	return w.watch(run, kv, 0, false)
}

func RereadUnder(w *Watcher, run context.Context, kv bus.KeyValue, generation uint64) error {
	return w.watch(run, kv, generation, false)
}

func Generation(w *Watcher) uint64 {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.generation
}

func RereadOn(w *Watcher, kv bus.KeyValue, generation uint64) error {
	return w.watch(context.Background(), kv, generation, false)
}

func TakeWithinAfter[T any](ctx context.Context, c <-chan T, ended func()) (T, bool) {
	return takeWithinAfter(ctx, c, ended)
}

func SetStreamReads(w *Watcher, n uint64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.streamReads = n
}

// Waiting reports whether w's current read waits for its consumer to deliver the newest record of
// its keys (completeRead's settle): from when the wait is armed until it ends.
func Waiting(w *Watcher) bool {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return !w.waitSince.IsZero()
}

func TestBeginningReplayRetiresLocalReadStampsWithoutDroppingRows(t *testing.T) {
	w := &Watcher{epoch: 1, streamReads: 1}
	cache := NewCopy(Rows[string]{})
	cache.BeginRead(Read{Epoch: 1, StreamRead: 1})
	if got := cache.Put(w, 1, "unchanged", "cached", 1); got != Applied {
		t.Fatalf("seed the cache: %v, want Applied", got)
	}
	cache.CompleteRead()
	SetStreamReads(w, 2)
	if got := cache.Put(w, 1, "new", "written during setup", 2); got != Applied || len(cache.taken) != 1 {
		t.Fatalf("setup left outcome %v and %d stamps, want Applied and one stamp", got, len(cache.taken))
	}
	cache.BeginRead(Read{Epoch: 1, LastSeq: 2, StreamRead: 2, resumeFrom: 2})
	if len(cache.taken) != 0 || cache.Len() != 2 || cache.FenceFor(1, "unchanged") != 1 || cache.marks.active {
		t.Fatalf("resume left %d stamps, %d rows, fence %d, and active sweep %v, want no stamps, two rows, fence 1 and no sweep",
			len(cache.taken), cache.Len(), cache.FenceFor(1, "unchanged"), cache.marks.active)
	}
}

func TestReplayNeedsVerifiedSameStreamWithoutRegression(t *testing.T) {
	created := time.Unix(1, 0)
	baseline := bus.StreamState{Created: created, FirstSeq: 1, LastSeq: 10, Msgs: 9, FromLeader: true, MaxMsgsPerSubject: 1}
	current := bus.StreamState{Created: created, FirstSeq: 2, LastSeq: 12, Msgs: 10, FromLeader: true, MaxMsgsPerSubject: 1}
	if !canReplay(baseline, current, 10) {
		t.Fatal("the leader's matching stream with both new revisions should permit resume")
	}
	for _, tc := range []struct {
		name   string
		change func(*bus.StreamState)
	}{
		{"other stream creation", func(s *bus.StreamState) { s.Created = created.Add(time.Second) }},
		{"sequence regressed", func(s *bus.StreamState) { s.LastSeq = 9 }},
		{"history removed", func(s *bus.StreamState) { s.FirstSeq = 12 }},
		{"not from leader", func(s *bus.StreamState) { s.FromLeader = false }},
		{"multiple messages per subject", func(s *bus.StreamState) { s.MaxMsgsPerSubject = 2 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			observation := current
			tc.change(&observation)
			if canReplay(baseline, observation, 10) {
				t.Fatalf("resume accepted observation %+v with baseline %+v", observation, baseline)
			}
		})
	}
}
