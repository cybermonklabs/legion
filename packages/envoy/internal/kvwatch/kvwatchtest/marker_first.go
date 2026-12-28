package kvwatchtest

import (
	"context"
	"errors"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
)

// MarkerFirst is kv's watch handle for a test whose watch opens with nothing stored under its keys
// and needs the end of its scan before any record. nats.go queues that marker before Watch returns,
// unless it was replacing the watch's consumer then, as it does once a stalled machine has heard
// nothing from the consumer for 10 s; such a watch gets its marker only after its first record. Watch
// makes a watch that lost its marker again, and returns a watch of keys that hold a record as it is.
func MarkerFirst(kv bus.KeyValue) jetstream.KeyValue {
	return markerFirst{KeyValue: kv.WatchHandle(), bucket: kv}
}

type markerFirst struct {
	jetstream.KeyValue
	bucket bus.KeyValue
}

func (k markerFirst) Watch(ctx context.Context, keys string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	for {
		watcher, err := k.KeyValue.Watch(ctx, keys, opts...)
		if err != nil {
			return nil, err
		}
		if len(watcher.Updates()) > 0 {
			return watcher, nil
		}
		stored, err := k.bucket.StoredKeys(ctx, keys, 0)
		if len(stored) > 0 {
			return watcher, nil
		}
		if err := errors.Join(err, watcher.Stop()); err != nil {
			return nil, err
		}
	}
}
