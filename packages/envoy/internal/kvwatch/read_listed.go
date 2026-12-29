package kvwatch

import (
	"context"
	"errors"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
)

// ReadListed reads a key that a listing of kv's bucket named (bus.KeyValue.StoredKeys) from the
// stream's leader. It answers nats.ErrKeyNotFound where the key's newest message is a deletion, or
// where the leader lists the key no longer. A leader that cannot open the block that holds a message
// still lists its key and finds no message there, so a key that it lists again after a second read
// found none answers bus.ErrUnreadableSubject.
func ReadListed(ctx context.Context, kv bus.KeyValue, key string) (nats.KeyValueEntry, error) {
	entry, err := pastMiss(ctx, kv, key, func() (nats.KeyValueEntry, error) { return kv.NewestFromLeader(ctx, key) })
	if err != nil {
		return nil, err
	}
	if entry.Operation() != nats.KeyValuePut {
		return nil, nats.ErrKeyNotFound
	}
	return entry, nil
}

func newestRevision(ctx context.Context, kv bus.KeyValue, keys string) (uint64, error) {
	newest, err := pastMiss(ctx, kv, keys, func() (uint64, error) {
		newest, err := kv.LastRevisionFromLeader(ctx, keys)
		if err == nil && newest == 0 {
			return 0, nats.ErrKeyNotFound
		}
		return newest, err
	})
	if errors.Is(err, nats.ErrKeyNotFound) {
		return 0, nil
	}
	return newest, err
}

func pastMiss[T any](ctx context.Context, kv bus.KeyValue, keys string, read func() (T, error)) (T, error) {
	var none T
	got, err := read()
	for reread := false; errors.Is(err, nats.ErrKeyNotFound); reread = true {
		listed, listErr := kv.StoredKeys(ctx, keys, 0)
		switch {
		case listErr != nil:
			return none, listErr
		case len(listed) == 0:
			return none, err
		case reread:
			return none, unreadable(kv, keys)
		}
		got, err = read()
	}
	return got, err
}

func unreadable(kv bus.KeyValue, keys string) error {
	return &bus.UnreadableSubjectError{Stream: "KV_" + kv.Bucket(), Subject: "$KV." + kv.Bucket() + "." + keys}
}
