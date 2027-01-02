package programcalls

import (
	"context"
	"errors"
	"log/slog"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
)

var errPathUnread = errors.New("the listener cannot read now which path serves the session")

// onRecord says whether the login service's record of the session's moves names a session that gets its mail
// from the log. The log drops a list three days after its last renewal, and the record stays, so it tells a
// session that stopped long ago from one that never was.
func (f *Front) onRecord(ctx context.Context, sessionID string) (bool, error) {
	ctx, cancel := clock.WithShownTimeout(f.clock, ctx, sessionReadTimeout)
	defer cancel()
	const bucket = native.TransfersBucket
	stored, err := bus.LastValue(ctx, bus.TransferReads(f.client), "KV_"+bucket, "$KV."+bucket+"."+sessionID, "session-path")
	var missing *jetstream.APIError
	switch {
	case errors.As(err, &missing) && missing.ErrorCode == jetstream.JSErrCodeStreamNotFound:
		return false, nil
	case err != nil:
		return false, f.pathUnread(sessionID, err)
	case stored.Seq == 0 || stored.Marker:
		return false, nil
	}
	record, err := native.DecodeTransfer(stored.Data)
	switch {
	case err != nil:
		return false, f.pathUnread(sessionID, err)
	case record.SessionID != sessionID:
		return false, f.pathUnread(sessionID, errors.New("the record names another session"))
	case record.State == native.TransferUnknown, record.State == native.TransferOpen:
		return true, nil
	}
	return record.Change != nil && record.Change.Side != native.SideLegacy, nil
}

func (f *Front) pathUnread(sessionID string, err error) error {
	f.logger.Warn("listener could not read which path serves the recipient of a message",
		slog.String("session_id", sessionID), slog.String("error", err.Error()))
	return errPathUnread
}
