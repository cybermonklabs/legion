// Package kvpublish stores messages by a publish on a NATS connection and a read of the server's
// acknowledgement, so a connection without the JetStream API writes through the same calls: Put,
// Update and Delete write one key, and Batch writes one message or many.
//
// Each write checks all its messages before it sends the first one. The client refuses a bad header
// key and too large a message by itself, but a later message of a batch only after the first has gone
// out, and a batch without its end holds one of the stream's few places for open batches until the
// server drops it. The client exports no check of a header's key, but it gives the size 0 to headers
// that it does not take, and to no others that are not empty. It knows the server's payload limit only
// once it has reached a server, and a write before that is not held to it.
//
// A message is stored under one subject, so no token of it is a wildcard: the server takes the subject
// of a purge as a filter. Each token is a native.ValidSubjectToken, which holds no byte 0x7F: the
// server stores a message on a subject with that byte, and does not find it again.
//
// What has left the process may be stored. So a write is an outage (IsOutage) unless the server's
// answer says what became of it, and an answer that cannot be read does not say it. The first message
// of a batch asks for an answer too, since a server that has too many open batches says so only there.
package kvpublish

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/serverheader"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	operationHeader = "KV-Operation"
	deleteOperation = "DEL"
	purgeOperation  = "PURGE"
)

const defaultTimeout = 5 * time.Second

func Put(ctx context.Context, conn *nats.Conn, subject string, value []byte) (uint64, error) {
	return publish(ctx, conn, &nats.Msg{Subject: subject, Data: value})
}

func Update(ctx context.Context, conn *nats.Conn, subject string, value []byte, revision uint64) (uint64, error) {
	return publish(ctx, conn, &nats.Msg{Subject: subject, Data: value, Header: expectedAt(revision)})
}

func Delete(ctx context.Context, conn *nats.Conn, subject string, revision uint64) error {
	if revision == 0 {
		return fmt.Errorf("delete %s at revision 0: a delete names the revision the caller read", subject)
	}
	header := expectedAt(revision)
	header.Set(operationHeader, deleteOperation)
	_, err := publish(ctx, conn, &nats.Msg{Subject: subject, Header: header})
	return err
}

func expectedAt(revision uint64) nats.Header {
	return nats.Header{jetstream.ExpectedLastSubjSeqHeader: []string{strconv.FormatUint(revision, 10)}}
}

func publish(ctx context.Context, conn *nats.Conn, msg *nats.Msg) (uint64, error) {
	if err := checkSend(conn, msg); err != nil {
		return 0, err
	}
	ctx, cancel := bounded(ctx)
	defer cancel()
	before := conn.LastError()
	reply, err := conn.RequestMsgWithContext(ctx, msg)
	if err != nil {
		return 0, unanswered(conn, before, msg.Subject, []*nats.Msg{msg}, err)
	}
	return acknowledged(msg.Subject, reply.Data, "", 0)
}

func checkSend(conn *nats.Conn, msgs ...*nats.Msg) error {
	var limit int64
	if conn != nil {
		limit = conn.MaxPayload()
	}
	for _, msg := range msgs {
		if !validSubject(msg.Subject) {
			return fmt.Errorf("publish to %q: %w", msg.Subject, nats.ErrBadSubject)
		}
		if err := serverheader.Check(msg.Header); err != nil {
			return fmt.Errorf("publish to %s: %w", msg.Subject, err)
		}
		headers := (&nats.Msg{Header: msg.Header}).Size()
		if headers == 0 && len(msg.Header) > 0 {
			return fmt.Errorf("publish to %s: %w", msg.Subject, nats.ErrBadHeaderMsg)
		}
		if size := int64(headers + len(msg.Data)); limit > 0 && size > limit {
			return fmt.Errorf("publish to %s: %w: %d bytes of headers and data, and the server takes %d", msg.Subject, nats.ErrMaxPayload, size, limit)
		}
	}
	return nil
}

func validSubject(subject string) bool {
	for token := range strings.SplitSeq(subject, ".") {
		if !native.ValidSubjectToken(token) {
			return false
		}
	}
	return true
}

func bounded(ctx context.Context) (context.Context, context.CancelFunc) {
	if _, set := ctx.Deadline(); set {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, defaultTimeout)
}

func unanswered(conn *nats.Conn, before error, subject string, msgs []*nats.Msg, err error) error {
	err = fmt.Errorf("publish to %s: %w", subject, err)
	subjects := make([]string, len(msgs))
	for i, msg := range msgs {
		subjects[i] = msg.Subject
	}
	if violation := GrantRefusal(conn, before, subjects...); violation != nil {
		return fmt.Errorf("%w (%w)", violation, err)
	}
	if errors.Is(err, nats.ErrMaxPayload) || errors.Is(err, nats.ErrHeadersNotSupported) {
		return err
	}
	return &outage{err: err}
}

type pubAck struct {
	Stream   string              `json:"stream"`
	Sequence uint64              `json:"seq"`
	Batch    string              `json:"batch"`
	Count    int                 `json:"count"`
	Error    *jetstream.APIError `json:"error"`
}

func acknowledged(subject string, data []byte, batch string, count int) (uint64, error) {
	var ack pubAck
	if err := json.Unmarshal(data, &ack); err != nil {
		return 0, unreadable(subject, data)
	}
	switch {
	case ack.Error != nil && ack.Error.ErrorCode == 0:
		return 0, unreadable(subject, data)
	case ack.Error != nil && wrongLastSequence(ack.Error.ErrorCode):
		return 0, wrongLast(subject, ack.Error)
	case ack.Error != nil && Unavailable(uint16(ack.Error.ErrorCode)):
		return 0, &outage{err: fmt.Errorf("publish to %s: %w", subject, ack.Error)}
	case ack.Error != nil:
		return 0, fmt.Errorf("publish to %s: %w", subject, ack.Error)
	case ack.Stream == "" || ack.Sequence == 0 || ack.Batch != batch || ack.Count != count:
		return 0, unreadable(subject, data)
	}
	return ack.Sequence, nil
}

func unreadable(subject string, data []byte) error {
	return &outage{err: fmt.Errorf("publish to %s: %w: %q", subject, jetstream.ErrInvalidJSAck, data)}
}

func wrongLastSequence(code jetstream.ErrorCode) bool {
	return code == jetstream.JSErrCodeStreamWrongLastSequence || code == jetstream.JSErrCodeStreamWrongLastSequenceConstant
}

func wrongLast(subject string, refusal *jetstream.APIError) error {
	err := fmt.Errorf("publish to %s: %w: %w", subject, refusal, jetstream.ErrKeyRevisionMismatch)
	if refusal.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequenceConstant {
		return fmt.Errorf("%w: %w", err, ErrWriteUnderWay)
	}
	last, parseErr := strconv.ParseUint(strings.TrimPrefix(refusal.Description, "wrong last sequence: "), 10, 64)
	if parseErr != nil {
		return err
	}
	return &WrongLast{Last: last, err: err}
}

var unavailable = []uint16{10004, 10008, 10009, 10023, 10063, 10077, 10118, 10119, 10163, 10194, 10195}

// Unavailable reports whether an error of the server with this code leaves its request open: a write may
// be stored, and a read says nothing of what the stream holds. The server sends 10063 while it applies a
// write that the copies of the stream have agreed on, and it can store that same write afterwards.
func Unavailable(code uint16) bool {
	return slices.Contains(unavailable, code)
}

func GrantRefusal(conn *nats.Conn, before error, subjects ...string) error {
	if conn == nil {
		return nil
	}
	last := conn.LastError()
	if last == nil || errors.Is(last, before) || !errors.Is(last, nats.ErrPermissionViolation) {
		return nil
	}
	text := last.Error()
	if !slices.ContainsFunc(subjects, func(subject string) bool { return strings.Contains(text, "Publish to "+strconv.Quote(subject)) }) {
		return nil
	}
	return last
}

type outage struct{ err error }

func (e *outage) Error() string { return e.err.Error() }

func (e *outage) Unwrap() error { return e.err }

func IsOutage(err error) bool {
	var o *outage
	return errors.As(err, &o)
}
