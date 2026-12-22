package senderbudget

import (
	"context"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
)

// SetBeforeWrite makes b call hook before each conditional write of a record, after the read the
// write is conditional on, with the record's sender and the last sequence the write names
// (Budget.beforeWrite). A test sets it before it reserves or settles on b.
func SetBeforeWrite(b *Budget, hook func(ctx context.Context, sender string, last uint64)) {
	b.beforeWrite = hook
}

// SetAfterRead makes b call hook after each read of a record that a reservation decides on,
// before it decides, with the record's sender and the last sequence the read found
// (Budget.afterRead). A test sets it before it reserves on b.
func SetAfterRead(b *Budget, hook func(ctx context.Context, sender string, last uint64)) {
	b.afterRead = hook
}

// LastBySubject is the leader read the budget makes of a key (bus.Client.LastBySubject), made on
// the connection of js, for a test that reads a record as the budget reads it, with its headers.
func LastBySubject(ctx context.Context, js jetstream.JetStream, stream, subject string) (*jetstream.RawStreamMsg, error) {
	msg, err := (&bus.Client{Conn: js.Conn()}).LastBySubject(ctx, stream, subject)
	if err != nil {
		return nil, err
	}
	return &jetstream.RawStreamMsg{Subject: msg.Subject, Sequence: msg.Sequence, Header: msg.Header, Data: msg.Data, Time: msg.Time}, nil
}
