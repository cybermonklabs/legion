package kvwatch

import (
	"context"
	"fmt"
	"log/slog"
	"time"
)

type deliveries struct {
	keys    map[string]struct{}
	owed    map[string]struct{}
	last    uint64
	settle  uint64
	waits   bool
	gapped  bool
	removed bool
	heard   time.Time
}

func newDeliveries(since time.Time) *deliveries {
	return &deliveries{keys: map[string]struct{}{}, heard: since}
}

func (d *deliveries) take(entry Entry) {
	if d.keys == nil {
		return
	}
	d.gapped = d.gapped || entry.Revision != d.last+1
	d.removed = d.removed || entry.Op != OpPut
	d.last = entry.Revision
	d.keys[entry.Key] = struct{}{}
	delete(d.owed, entry.Key)
}

func (d *deliveries) complete() bool {
	if d.owed != nil {
		return len(d.owed) == 0
	}
	return d.passed() && !d.gapped
}

func (d *deliveries) passed() bool { return d.last >= d.settle }

func (d *deliveries) owe(held []string) {
	owed := map[string]struct{}{}
	for _, key := range held {
		_, came := d.keys[key]
		_, stands := d.owed[key]
		if !came && (stands || d.owed == nil) {
			owed[key] = struct{}{}
		}
	}
	d.owed = owed
}

func (d *deliveries) end() { *d = deliveries{} }

func (w *Watcher) advanceWait(generation uint64, read Read, idle chan<- struct{}, got *deliveries) (waits bool) {
	switch {
	case got.complete():
		w.finishWaitedRead(generation, read, got)
		return false
	case got.passed():
		return w.awaitOwed(generation, read, idle, got)
	}
	return true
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
	through = max(through, got.last)
	if err := w.oweHeld(got, through); err != nil {
		w.heldUnread(generation, err)
		return false
	}
	if len(got.owed) > 0 && w.armWait(generation, through, idle, got) {
		return true
	}
	w.finishWaitedRead(generation, read, got)
	return false
}

func (w *Watcher) armWait(generation, settle uint64, idle chan<- struct{}, got *deliveries) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.completes(generation) {
		return false
	}
	got.settle, got.gapped, got.heard = settle, false, w.now()
	got.waits = true
	if w.waitSince.IsZero() {
		w.waitSince = got.heard
	}
	w.waitOwed = got.owed != nil
	w.armIdle(w.scanIdle, idle)
	return true
}

func (w *Watcher) oweHeld(got *deliveries, through uint64) error {
	w.mu.RLock()
	kv := w.kv
	w.mu.RUnlock()
	held, err := kv.StoredKeys(context.Background(), w.keys, through)
	if err != nil {
		return err
	}
	got.owe(held)
	return nil
}

func (w *Watcher) heldUnread(generation uint64, err error) {
	w.logger().Warn(w.name+" could not list the keys its bucket holds; its cache is read again",
		slog.String("bucket", w.bucket), slog.String("error", err.Error()))
	w.readIncomplete(generation, heldUnreadCause, err)
}

func (w *Watcher) expireOwed(generation uint64, read Read, got *deliveries) {
	if err := w.oweHeld(got, max(got.settle, got.last)); err != nil {
		w.heldUnread(generation, err)
		return
	}
	if len(got.owed) == 0 {
		w.finishWaitedRead(generation, read, got)
		return
	}
	w.readIncomplete(generation, unsettledCause, fmt.Errorf("its consumer delivered nothing of %d keys its bucket holds within %s", len(got.owed), w.scanIdle))
}
