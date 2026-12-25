package store

import (
	"context"
	"errors"
	"fmt"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// FirstWaitingCopy is the first data copy on mailbox, a session context's mailbox subject of
// ENVOY_MAILBOXES, above after, its handled position: it reads the stream's last sequence at its
// leader once, its tail, then walks the subject forward from after + 1 to that tail
// (bus.Client.NextBySubject), frames each message as catch-up frames a stored message, passes over
// every frame that is not a copy (a term, registration, rebuild or gap marker), and answers the
// first copy's sequence and stored time, or NoneWaiting at the tail. A copy stored past the tail is
// left for the next read. Catch-up walks the same way for a reader (internal/catchup's observed.go).
func FirstWaitingCopy(ctx context.Context, conn *bus.Client, mailbox string, after uint64) (protocol.OldestWaiting, error) {
	status, err := conn.StreamStatus(ctx, native.MailboxStream, "")
	if err != nil {
		return nil, fmt.Errorf("store: read %s's last sequence: %w", native.MailboxStream, err)
	}
	for next := after + 1; next <= status.LastSequence; {
		msg, err := conn.NextBySubject(ctx, native.MailboxStream, mailbox, next)
		if errors.Is(err, bus.ErrNoMessage) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("store: read %s from %d: %w", mailbox, next, err)
		}
		if msg.Sequence > status.LastSequence {
			break
		}
		next = msg.Sequence + 1
		frame, err := mailboxFrame(msg, status.ID)
		if err != nil {
			return nil, fmt.Errorf("store: frame %s at %d: %w", mailbox, msg.Sequence, err)
		}
		if frame.Item.Type == native.ItemTypeCopy {
			return protocol.WaitingCopy{Seq: msg.Sequence, StoredAt: msg.Time}, nil
		}
	}
	return protocol.NoneWaiting{}, nil
}

// mailboxReadRequest is the catch-up request id mailboxFrame frames with: the codec requires one,
// and the read takes from the frame only its item's type.
const mailboxReadRequest = "00000000000000000000000000000000"

// mailboxFrame is msg, a stored message of ENVOY_MAILBOXES under identity, as catch-up frames it
// (its private storedFrame); native takes no bus type, so the store keeps its own copy.
func mailboxFrame(msg bus.SubjectMessage, identity string) (native.Frame, error) {
	headers, err := native.BuildServiceFrame(native.ServiceFrame{
		Kind:         native.FrameKindCatchup,
		Stored:       native.StoredCopy{Subject: msg.Subject, Sequence: msg.Sequence, StoredAt: msg.Time, Headers: msg.Header},
		ReadStreamID: identity,
		RequestID:    mailboxReadRequest,
	})
	if err != nil {
		return native.Frame{}, err
	}
	return native.DecodeFrame(headers.Map(), msg.Data)
}
