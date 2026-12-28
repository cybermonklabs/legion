package positions

import (
	"context"
	"fmt"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/kvpublish"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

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

func UpdateNative(ctx context.Context, conn *nats.Conn, position native.NativePosition, revision uint64) (uint64, error) {
	op := fmt.Sprintf("write the native position of %s at revision %d", position.MailboxSubject, revision)
	subject, err := position.KeySubject()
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
