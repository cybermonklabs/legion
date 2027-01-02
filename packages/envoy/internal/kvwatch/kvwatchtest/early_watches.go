package kvwatchtest

import (
	"context"
	"slices"

	"github.com/nats-io/nats.go/jetstream"
)

// EarlyWatches is a watch handle whose watches can deliver their end marker before a key the bucket
// holds, as a watch does that is made while a write replaces a message. Before, where set, runs as each
// watch is made, with how many were made since End. Stall has them deliver no end marker either, as a
// watch does whose next message lies in a block that the stream's leader cannot open.
type EarlyWatches struct {
	jetstream.KeyValue
	Before func(watch int)
	Stall  bool

	delivered []int
	made      int
}

// End has the next watches end early, one for each number, which is how many entries that watch
// delivers before its end marker. Such a watch then stays open and goes on as the handle's own does.
// The watches after them end as the handle's own do.
func (w *EarlyWatches) End(delivered ...int) { w.delivered, w.made = delivered, 0 }

// Made is how many watches were made since End.
func (w *EarlyWatches) Made() int { return w.made }

// Watch makes a watch of the handle, and moves its end marker where End says so.
func (w *EarlyWatches) Watch(ctx context.Context, keys string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	watch := w.made
	w.made++
	if w.Before != nil {
		w.Before(watch)
	}
	watcher, err := w.KeyValue.Watch(ctx, keys, opts...)
	if err != nil || watch >= len(w.delivered) {
		return watcher, err
	}
	var held []jetstream.KeyValueEntry
	for entry := range watcher.Updates() {
		if entry == nil {
			break
		}
		held = append(held, entry)
	}
	updates := make(chan jetstream.KeyValueEntry, len(held)+1)
	if w.Stall {
		for _, entry := range held[:w.delivered[watch]] {
			updates <- entry
		}
		return earlyWatch{KeyWatcher: watcher, updates: updates}, nil
	}
	for _, entry := range slices.Insert(held, w.delivered[watch], nil) {
		updates <- entry
	}
	go func() {
		defer close(updates)
		for entry := range watcher.Updates() {
			updates <- entry
		}
	}()
	return earlyWatch{KeyWatcher: watcher, updates: updates}, nil
}

type earlyWatch struct {
	jetstream.KeyWatcher
	updates chan jetstream.KeyValueEntry
}

func (w earlyWatch) Updates() <-chan jetstream.KeyValueEntry { return w.updates }
