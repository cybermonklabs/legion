package positions

import (
	"context"
	"fmt"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/kvpublish"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// UpdateLegacy writes session sid's legacy position under <sid>.legacy only while the key's last
// revision is revision, the one the caller read, 0 for a key whose subject holds nothing, by a
// publish to the key's subject (native.LegacyPositionKeySubject) on conn with revision as its
// Nats-Expected-Last-Subject-Sequence (kvpublish.Update), and returns the revision the bucket
// stored it at. It is the one write of a legacy position: a first write is at revision 0.
func UpdateLegacy(ctx context.Context, conn *nats.Conn, sid string, position native.LegacyPosition, revision uint64) (uint64, error) {
	op := fmt.Sprintf("write the legacy position of %s at revision %d", sid, revision)
	subject, err := native.LegacyPositionKeySubject(sid)
	if err != nil {
		return 0, &Refused{Op: op, Err: err}
	}
	value, err := native.EncodeLegacyPosition(position)
	if err != nil {
		return 0, &Refused{Op: op, Err: err}
	}
	stored, err := kvpublish.Update(ctx, conn, subject, value, revision)
	if err != nil {
		return 0, writeFailure(op, err)
	}
	return stored, nil
}

// DeleteLegacy deletes session sid's legacy position only while the key's last revision is
// revision, the one the caller read, by a delete marker published to the key's subject
// (native.LegacyPositionKeySubject) on conn under KV-Operation: DEL with the revision as its
// Nats-Expected-Last-Subject-Sequence (kvpublish.Delete). A revision of 0 is refused before
// anything is sent: a delete names a revision a key held.
func DeleteLegacy(ctx context.Context, conn *nats.Conn, sid string, revision uint64) error {
	op := fmt.Sprintf("delete the legacy position of %s at revision %d", sid, revision)
	subject, err := native.LegacyPositionKeySubject(sid)
	if err != nil {
		return &Refused{Op: op, Err: err}
	}
	if err := kvpublish.Delete(ctx, conn, subject, revision); err != nil {
		return writeFailure(op, err)
	}
	return nil
}

// UpdateNative writes a native context's position under the key its mailbox subject names,
// <sid>.<ctx>, only while the key's last revision is revision, the one the caller read, 0 for a
// key whose subject holds nothing, by a publish to the key's subject
// (native.NativePositionKeySubject) on conn with revision as its
// Nats-Expected-Last-Subject-Sequence (kvpublish.Update), and returns the revision the bucket
// stored it at. It is the one write of a native position: a first write is at revision 0.
func UpdateNative(ctx context.Context, conn *nats.Conn, position native.NativePosition, revision uint64) (uint64, error) {
	op := fmt.Sprintf("write the native position of %s at revision %d", position.MailboxSubject, revision)
	key, err := position.Key()
	if err != nil {
		return 0, &Refused{Op: op, Err: err}
	}
	// The key is <sid>.<ctx>, and a session id holds no dot.
	sid, contextID, _ := strings.Cut(key, ".")
	subject, err := native.NativePositionKeySubject(sid, contextID)
	if err != nil {
		return 0, &Refused{Op: op, Err: err}
	}
	value, err := native.EncodeNativePosition(position)
	if err != nil {
		return 0, &Refused{Op: op, Err: err}
	}
	stored, err := kvpublish.Update(ctx, conn, subject, value, revision)
	if err != nil {
		return 0, writeFailure(op, err)
	}
	return stored, nil
}
