package kvwatch

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
)

type deliveries struct {
	keys   map[string]struct{}
	owed   map[string]bool
	unread *unreadKeys
	last   uint64
	newest uint64
	settle uint64
	gapped bool
	heard  time.Time
}

type unreadKeys struct{ keys []string }

func (u *unreadKeys) list() []string {
	if u == nil {
		return nil
	}
	return slices.Clone(u.keys)
}

func (u *unreadKeys) has(key string) bool { return u != nil && slices.Contains(u.keys, key) }

func (u *unreadKeys) forget(key string) {
	if u != nil {
		u.keys = slices.DeleteFunc(u.keys, func(unread string) bool { return unread == key })
	}
}

func newDeliveries(since time.Time, unread *unreadKeys) *deliveries {
	return &deliveries{keys: map[string]struct{}{}, unread: unread, heard: since}
}

func (d *deliveries) take(entry Entry) {
	d.gapped = d.gapped || entry.Revision != d.last+1
	d.last = entry.Revision
	if d.keys != nil {
		d.keys[entry.Key] = struct{}{}
	}
	delete(d.owed, entry.Key)
	d.unread.forget(entry.Key)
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
	owed := map[string]bool{}
	for _, key := range held {
		if d.owes(key) {
			owed[key] = d.owed[key]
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
	again := got.owed != nil
	got.owe(held)
	if again {
		w.settleUnread(kv, got)
	}
	if !got.complete() {
		return false
	}
	w.finishWaitedRead(generation, read, got)
	return true
}

func (w *Watcher) settleUnread(kv bus.KeyValue, got *deliveries) {
	for key, answered := range got.owed {
		if answered {
			continue
		}
		_, err := kv.GetListedFromLeader(context.Background(), key)
		switch {
		case errors.Is(err, bus.ErrUnreadableSubject):
			if !w.UnreadKey(key) {
				w.logger().Warn(w.name+" waits no longer for a record that its bucket's leader lists and cannot read; a row that the cache holds for it stays",
					slog.String("bucket", w.bucket), slog.String("key", key))
			}
			delete(got.owed, key)
			got.unread.keys = append(got.unread.keys, key)
		case err == nil || errors.Is(err, nats.ErrKeyNotFound):
			got.owed[key] = true
		default:
			return
		}
	}
}

func (w *Watcher) endsAtUnread(generation uint64, read Read, got *deliveries) bool {
	w.mu.RLock()
	kv, completes := w.kv, w.completes(generation)
	w.mu.RUnlock()
	if !completes {
		return false
	}
	newest, err := kv.LastRevisionFromLeader(context.Background(), w.keys)
	if errors.Is(err, bus.ErrUnreadableSubject) {
		newest, err = nextReadable(context.Background(), kv, w.keys, got.last)
	}
	if err != nil || got.last < newest {
		return false
	}
	held, err := kv.StoredKeys(context.Background(), w.keys, got.last)
	if err != nil {
		return false
	}
	got.owe(held)
	w.settleUnread(kv, got)
	if !got.complete() || len(got.unread.keys) == 0 {
		return false
	}
	w.tellScanEnded(generation, read)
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
