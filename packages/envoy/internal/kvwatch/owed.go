package kvwatch

import (
	"context"
	"fmt"
	"log/slog"
	"time"
)

type deliveries struct {
	keys   map[string]struct{}
	owed   map[string]struct{}
	last   uint64
	newest uint64
	settle uint64
	gapped bool
	heard  time.Time
}

func newDeliveries(since time.Time) *deliveries {
	return &deliveries{keys: map[string]struct{}{}, heard: since}
}

func (d *deliveries) take(entry Entry) {
	d.gapped = d.gapped || entry.Revision != d.last+1
	d.last = entry.Revision
	if d.keys != nil {
		d.keys[entry.Key] = struct{}{}
	}
	delete(d.owed, entry.Key)
}

func (d *deliveries) complete() bool {
	if d.last < d.newest {
		return false
	}
	if d.owed != nil {
		return len(d.owed) == 0
	}
	return !d.gapped
}

func (d *deliveries) passed() bool { return d.last >= d.settle }

func (d *deliveries) owes(key string) bool {
	if d.owed != nil {
		_, stands := d.owed[key]
		return stands
	}
	_, came := d.keys[key]
	return !came
}

func (d *deliveries) owe(held []string) {
	owed := map[string]struct{}{}
	for _, key := range held {
		if d.owes(key) {
			owed[key] = struct{}{}
		}
	}
	d.owed, d.keys = owed, nil
}

func (d *deliveries) undelivered(within time.Duration) error {
	if len(d.owed) > 0 {
		return fmt.Errorf("its consumer delivered nothing of %d keys its bucket holds within %s", len(d.owed), within)
	}
	return fmt.Errorf("its consumer delivered no record at or past sequence %d, the newest of its keys when its scan ended, within %s", d.newest, within)
}

func (d *deliveries) end() { *d = deliveries{} }

func (w *Watcher) advanceWait(generation uint64, read Read, idle chan<- struct{}, got *deliveries) (waits bool) {
	switch {
	case got.complete():
		w.finishWaitedRead(generation, read, got)
		return false
	case got.passed():
		return w.awaitOwed(generation, read, idle, got)
	case len(got.owed) == 0:
		w.awaitNewest(generation)
	}
	return true
}

func (w *Watcher) awaitNewest(generation uint64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if generation == w.generation {
		w.waitOwed = false
	}
}

func (w *Watcher) awaitOwed(generation uint64, read Read, idle chan<- struct{}, got *deliveries) (waits bool) {
	switch check, state := w.streamBeforeCompletion(generation); check {
	case streamReplaced, streamUnread:
		w.endWait(generation)
		return false
	case streamSame:
		return w.awaitHeld(generation, read, state.LastSeq, idle, got)
	}
	w.finishRead(generation, read)
	return false
}

func (w *Watcher) awaitHeld(generation uint64, read Read, through uint64, idle chan<- struct{}, got *deliveries) (waits bool) {
	through = max(through, got.last, got.newest)
	if w.endsAtList(generation, read, through, got) {
		return false
	}
	if w.armWait(generation, through, idle, got) {
		return true
	}
	w.finishRead(generation, read)
	return false
}

func (w *Watcher) endsAtList(generation uint64, read Read, through uint64, got *deliveries) bool {
	w.mu.RLock()
	kv := w.kv
	w.mu.RUnlock()
	held, err := kv.StoredKeys(context.Background(), w.keys, through)
	if err != nil {
		w.logger().Warn(w.name+" could not list the keys its bucket holds; its cache is read again",
			slog.String("bucket", w.bucket), slog.String("error", err.Error()))
		w.readIncomplete(generation, heldUnreadCause, err)
		return true
	}
	got.owe(held)
	if !got.complete() {
		return false
	}
	w.finishWaitedRead(generation, read, got)
	return true
}

func (w *Watcher) armWait(generation, settle uint64, idle chan<- struct{}, got *deliveries) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.completes(generation) {
		return false
	}
	got.settle, got.gapped, got.heard = settle, false, w.now()
	if w.waitSince.IsZero() {
		w.waitSince = got.heard
	}
	w.waitOwed = len(got.owed) > 0
	w.armIdle(w.scanIdle, idle)
	return true
}
