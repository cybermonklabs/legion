package live

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/sessionmove"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const (
	writer        = "session-move"
	recordStream  = "KV_" + native.TransfersBucket
	recordSubject = "$KV." + native.TransfersBucket + "."
)

// Records is the records of moves at the hub, read and written at their stream's leader.
func (h *Hub) Records() sessionmove.Records { return records{h} }

type records struct{ hub *Hub }

func (r records) Read(ctx context.Context, sessionID string) (sessionmove.Entry, error) {
	key, err := native.TransferKey(sessionID)
	if err != nil {
		return sessionmove.Entry{}, err
	}
	stored, err := bus.LastValue(ctx, r.hub.api(), recordStream, recordSubject+key, writer)
	switch {
	case err != nil:
		return sessionmove.Entry{}, recordError(err)
	case stored.Seq == 0 || stored.Marker:
		return sessionmove.Entry{}, nil
	}
	return sessionmove.ReadEntry(sessionID, stored.Data, stored.Seq), nil
}

func (r records) Write(ctx context.Context, record native.Transfer, revision uint64) (uint64, error) {
	key, err := native.TransferKey(record.SessionID)
	if err != nil {
		return 0, err
	}
	raw, err := native.EncodeTransfer(record)
	if err != nil {
		return 0, err
	}
	write := func(ctx context.Context, expected uint64) (uint64, error) {
		return r.publish(ctx, recordSubject+key, raw, expected)
	}
	if revision > 0 {
		stored, err := write(ctx, revision)
		return stored, recordError(err)
	}
	stored, err := bus.CreateIfAbsent(ctx, r.hub.api(), recordStream, recordSubject+key, writer, write)
	return stored, recordError(err)
}

func (r records) publish(ctx context.Context, subject string, raw []byte, expected uint64) (uint64, error) {
	msg := &nats.Msg{Subject: subject, Data: raw, Header: nats.Header{}}
	msg.Header.Set(jetstream.ExpectedLastSubjSeqHeader, strconv.FormatUint(expected, 10))
	answer, err := r.hub.Request(ctx, msg)
	if err != nil {
		return 0, fmt.Errorf("write the record: %w", err)
	}
	var ack struct {
		Stream string              `json:"stream"`
		Seq    uint64              `json:"seq"`
		Error  *jetstream.APIError `json:"error"`
	}
	switch err := json.Unmarshal(answer.Data, &ack); {
	case err != nil:
		return 0, fmt.Errorf("read the answer to the write of the record: %w", err)
	case ack.Error != nil:
		return 0, ack.Error
	case ack.Stream != recordStream || ack.Seq == 0:
		return 0, errors.New("the answer to the write of the record names no message of its stream")
	}
	return ack.Seq, nil
}

func recordError(err error) error {
	switch {
	case err == nil:
		return nil
	case hasCode(err, jetstream.JSErrCodeStreamNotFound):
		return fmt.Errorf("%w: %w", sessionmove.ErrNoRecords, err)
	case errors.Is(err, bus.ErrUnreadableSubject):
		return fmt.Errorf("%w: %w", sessionmove.ErrNotReturned, err)
	case errors.Is(err, bus.ErrSubjectExists),
		hasCode(err, jetstream.JSErrCodeStreamWrongLastSequence) && !bus.WrongLastSequenceAtZero(err):
		return fmt.Errorf("%w: %w", sessionmove.ErrRevision, err)
	}
	return err
}

func hasCode(err error, code jetstream.ErrorCode) bool {
	var refusal *jetstream.APIError
	return errors.As(err, &refusal) && refusal.ErrorCode == code
}
