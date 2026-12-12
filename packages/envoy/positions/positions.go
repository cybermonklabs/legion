package positions

import (
	"context"
	"fmt"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/kvpublish"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// WriteLegacy writes session sid's legacy position under <sid>.legacy, whatever the key holds, by
// a publish to the key's subject on conn (kvpublish.Put), and returns the revision the bucket
// stored it at.
func WriteLegacy(ctx context.Context, conn *nats.Conn, sid string, position native.LegacyPosition) (uint64, error) {
	op := "write the legacy position of " + sid
	key, value, err := legacy(sid, position)
	if err != nil {
		return 0, &Refused{Op: op, Err: err}
	}
	stored, err := kvpublish.Put(ctx, conn, native.PositionsBucket, key, value)
	if err != nil {
		return 0, writeFailure(op, err)
	}
	return stored, nil
}

// UpdateLegacy writes session sid's legacy position under <sid>.legacy only while the key's last
// revision is revision, the one the caller read, 0 for a key whose subject holds nothing, by a
// publish to the key's subject on conn with revision as its Nats-Expected-Last-Subject-Sequence
// (kvpublish.Update), and returns the revision the bucket stored it at.
func UpdateLegacy(ctx context.Context, conn *nats.Conn, sid string, position native.LegacyPosition, revision uint64) (uint64, error) {
	op := fmt.Sprintf("write the legacy position of %s at revision %d", sid, revision)
	key, value, err := legacy(sid, position)
	if err != nil {
		return 0, &Refused{Op: op, Err: err}
	}
	stored, err := kvpublish.Update(ctx, conn, native.PositionsBucket, key, value, revision)
	if err != nil {
		return 0, writeFailure(op, err)
	}
	return stored, nil
}

// DeleteLegacy deletes session sid's legacy position only while the key's last revision is
// revision, the one the caller read, by a delete marker published to the key's subject on conn
// under KV-Operation: DEL with the revision as its Nats-Expected-Last-Subject-Sequence
// (kvpublish.Delete). A revision of 0 is refused before anything is sent: a delete names a
// revision a key held.
func DeleteLegacy(ctx context.Context, conn *nats.Conn, sid string, revision uint64) error {
	op := fmt.Sprintf("delete the legacy position of %s at revision %d", sid, revision)
	key, err := native.LegacyPositionKey(sid)
	if err != nil {
		return &Refused{Op: op, Err: err}
	}
	if err := kvpublish.Delete(ctx, conn, native.PositionsBucket, key, revision); err != nil {
		return writeFailure(op, err)
	}
	return nil
}

// legacy is session sid's legacy position key and position's value.
func legacy(sid string, position native.LegacyPosition) (key string, value []byte, err error) {
	if key, err = native.LegacyPositionKey(sid); err != nil {
		return "", nil, err
	}
	if value, err = native.EncodeLegacyPosition(position); err != nil {
		return "", nil, err
	}
	return key, value, nil
}

// WriteNative writes a native context's position under the key its mailbox subject names,
// <sid>.<ctx>, whatever the key holds, by a publish to the key's subject on conn (kvpublish.Put),
// and returns the revision the bucket stored it at.
func WriteNative(ctx context.Context, conn *nats.Conn, position native.NativePosition) (uint64, error) {
	op := "write the native position of " + position.MailboxSubject
	key, err := position.Key()
	if err != nil {
		return 0, &Refused{Op: op, Err: err}
	}
	value, err := native.EncodeNativePosition(position)
	if err != nil {
		return 0, &Refused{Op: op, Err: err}
	}
	stored, err := kvpublish.Put(ctx, conn, native.PositionsBucket, key, value)
	if err != nil {
		return 0, writeFailure(op, err)
	}
	return stored, nil
}
