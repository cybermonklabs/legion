package kvwatch

import (
	"context"
	"errors"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
)

// ReadListed reads a key that a listing of kv's bucket named (bus.KeyValue.StoredKeys) from the
// stream's leader. It answers nats.ErrKeyNotFound where the key's newest message is a deletion, or
// where the leader lists the key no longer. A leader that cannot open the block that holds a message
// still lists its key and finds no message there, so a key that it lists again after a second read
// found none answers bus.ErrUnreadableSubject.
func ReadListed(ctx context.Context, kv bus.KeyValue, key string) (nats.KeyValueEntry, error) {
	entry, err := kv.NewestFromLeader(ctx, key)
	for reread := false; errors.Is(err, nats.ErrKeyNotFound); reread = true {
		listed, listErr := kv.StoredKeys(ctx, key, 0)
		switch {
		case listErr != nil:
			return nil, listErr
		case len(listed) == 0:
			return nil, nats.ErrKeyNotFound
		case reread:
			return nil, unreadable(kv, key)
		}
		entry, err = kv.NewestFromLeader(ctx, key)
	}
	if err != nil {
		return nil, err
	}
	if entry.Operation() != nats.KeyValuePut {
		return nil, nats.ErrKeyNotFound
	}
	return entry, nil
}

func unreadable(kv bus.KeyValue, keys string) error {
	return &bus.UnreadableSubjectError{Stream: "KV_" + kv.Bucket(), Subject: "$KV." + kv.Bucket() + "." + keys}
}
