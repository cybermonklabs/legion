package positions

import (
	"context"
	"fmt"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// WriteLegacy writes session sid's legacy position under <sid>.legacy in kv, whatever the key
// holds, and returns the revision the bucket stored it at.
func WriteLegacy(ctx context.Context, kv jetstream.KeyValue, sid string, position native.LegacyPosition) (uint64, error) {
	key, value, err := legacy(sid, position)
	if err != nil {
		return 0, err
	}
	stored, err := kv.Put(ctx, key, value)
	if err != nil {
		return 0, fmt.Errorf("positions: write %s: %w", key, err)
	}
	return stored, nil
}

// UpdateLegacy writes session sid's legacy position under <sid>.legacy in kv only while the key's
// last revision is revision, the one the caller read, 0 for a key whose subject holds nothing, and
// returns the revision the bucket stored it at.
func UpdateLegacy(ctx context.Context, kv jetstream.KeyValue, sid string, position native.LegacyPosition, revision uint64) (uint64, error) {
	key, value, err := legacy(sid, position)
	if err != nil {
		return 0, err
	}
	stored, err := kv.Update(ctx, key, value, revision)
	if err != nil {
		return 0, fmt.Errorf("positions: write %s at revision %d: %w", key, revision, err)
	}
	return stored, nil
}

// DeleteLegacy deletes session sid's legacy position from kv only while the key's last revision is
// revision, the one the caller read, by a delete marker under KV-Operation: DEL with the
// revision as its expected last subject sequence. A revision of 0 is refused before anything is
// sent: a delete names a revision a key held, and nats.go reads 0 as a delete at any revision.
func DeleteLegacy(ctx context.Context, kv jetstream.KeyValue, sid string, revision uint64) error {
	key, err := native.LegacyPositionKey(sid)
	if err != nil {
		return fmt.Errorf("positions: delete the legacy position of %q: %w", sid, err)
	}
	if revision == 0 {
		return fmt.Errorf("positions: delete %s at revision 0: a delete names the revision the caller read", key)
	}
	if err := kv.Delete(ctx, key, jetstream.LastRevision(revision)); err != nil {
		return fmt.Errorf("positions: delete %s at revision %d: %w", key, revision, err)
	}
	return nil
}

// legacy is session sid's legacy position key and position's value.
func legacy(sid string, position native.LegacyPosition) (key string, value []byte, err error) {
	if key, err = native.LegacyPositionKey(sid); err != nil {
		return "", nil, fmt.Errorf("positions: the legacy position of %q: %w", sid, err)
	}
	if value, err = native.EncodeLegacyPosition(position); err != nil {
		return "", nil, fmt.Errorf("positions: the legacy position of %s: %w", sid, err)
	}
	return key, value, nil
}

// WriteNative writes a native context's position under the key its mailbox subject names,
// <sid>.<ctx>, in kv, whatever the key holds, and returns the revision the bucket stored it at.
func WriteNative(ctx context.Context, kv jetstream.KeyValue, position native.NativePosition) (uint64, error) {
	key, err := position.Key()
	if err != nil {
		return 0, fmt.Errorf("positions: the native position of %q: %w", position.MailboxSubject, err)
	}
	value, err := native.EncodeNativePosition(position)
	if err != nil {
		return 0, fmt.Errorf("positions: the native position of %s: %w", key, err)
	}
	stored, err := kv.Put(ctx, key, value)
	if err != nil {
		return 0, fmt.Errorf("positions: write %s: %w", key, err)
	}
	return stored, nil
}
