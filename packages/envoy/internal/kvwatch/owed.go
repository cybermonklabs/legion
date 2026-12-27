package kvwatch

import (
	"context"
	"fmt"
	"log/slog"
)

type deliveries struct {
	keys   map[string]struct{}
	owed   map[string]struct{}
	last   uint64
	gapped bool
	settle uint64
}

func newDeliveries() *deliveries { return &deliveries{keys: map[string]struct{}{}} }

func (d *deliveries) take(entry Entry) {
	if d.keys == nil {
		return
	}
	d.gapped = d.gapped || entry.Revision != d.last+1
	d.last = entry.Revision
	d.keys[entry.Key] = struct{}{}
	delete(d.owed, entry.Key)
}

func (d *deliveries) await(settle uint64) {
	if settle == 0 {
		d.end()
		return
	}
	d.settle, d.gapped = settle, false
}

func (d *deliveries) awaiting() bool { return d.settle != 0 }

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

func (w *Watcher) awaitOwed(generation uint64, read Read, idle chan<- struct{}, got *deliveries) {
	switch check, _ := w.streamBeforeCompletion(generation); check {
	case streamReplaced, streamUnread:
		w.endWait(generation)
		got.end()
		return
	case streamMoot:
		w.finishRead(generation, read)
		got.end()
		return
	}
	err := w.oweHeld(got)
	var settle uint64
	if err == nil {
		settle, err = w.settleFor()
	}
	if err != nil {
		w.heldUnread(generation, err)
		got.end()
		return
	}
	w.mu.Lock()
	if len(got.owed) > 0 && settle > w.applied && w.completes(generation) {
		got.settle = settle
		w.armIdle(w.scanIdle, idle)
		w.mu.Unlock()
		return
	}
	w.mu.Unlock()
	w.finishWaitedRead(generation, read)
	got.end()
}

func (w *Watcher) oweHeld(got *deliveries) error {
	w.mu.RLock()
	kv := w.kv
	w.mu.RUnlock()
	held, err := kv.StoredKeys(context.Background(), w.keys, got.last)
	if err != nil {
		return err
	}
	got.owe(held)
	return nil
}

func (w *Watcher) heldUnread(generation uint64, err error) {
	w.logger().Warn(w.name+" could not list the keys its bucket holds once a record was gone before its delivery; its cache is read again",
		slog.String("bucket", w.bucket), slog.String("error", err.Error()))
	w.readIncomplete(generation, heldUnreadCause, err)
}

func (w *Watcher) expireOwed(generation uint64, read Read, got *deliveries) {
	if err := w.oweHeld(got); err != nil {
		w.heldUnread(generation, err)
		return
	}
	if len(got.owed) == 0 {
		w.finishWaitedRead(generation, read)
		return
	}
	w.readIncomplete(generation, unsettledCause, fmt.Errorf("its consumer delivered nothing of %d keys its bucket holds within %s", len(got.owed), w.scanIdle))
}
