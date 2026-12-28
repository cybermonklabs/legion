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
)

const (
	operationHeader = "KV-Operation"
	deleteOperation = "DEL"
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

// publish is the one way out of the package, so no write passes by the checks that it begins with.
// More messages than one are a batch, and carry its headers.
//
// The client refuses a bad subject, a bad header key and too large a message by itself, but a later
// message of a batch only after the first has gone out, and a batch that does not end holds one of the
// stream's few places for open batches until the server drops it.
func publish(ctx context.Context, conn *nats.Conn, msgs ...*nats.Msg) (uint64, error) {
	last := msgs[len(msgs)-1]
	batch := last.Header.Get(batchIDHeader)
	// The limit is 0 until the connection has reached a server for the first time.
	limit := conn.MaxPayload()
	for _, msg := range msgs {
		if msg.Subject == "" || strings.ContainsAny(msg.Subject, " \t\r\n") {
			return 0, fmt.Errorf("publish to %q: %w", msg.Subject, nats.ErrBadSubject)
		}
		if err := serverheader.Check(msg.Header); err != nil {
			return 0, fmt.Errorf("publish to %s: %w", msg.Subject, err)
		}
		// The client exports no check of a header's key, but it gives headers that it does not take the
		// size 0, and no others that are not empty.
		headers := (&nats.Msg{Header: msg.Header}).Size()
		if headers == 0 && len(msg.Header) > 0 {
			return 0, fmt.Errorf("publish to %s: %w", msg.Subject, nats.ErrBadHeaderMsg)
		}
		if size := int64(headers + len(msg.Data)); limit > 0 && size > limit {
			return 0, fmt.Errorf("publish to %s: %w: %d bytes of headers and data, and the server takes %d", msg.Subject, nats.ErrMaxPayload, size, limit)
		}
	}
	if _, bounded := ctx.Deadline(); !bounded {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, defaultTimeout)
		defer cancel()
	}
	before := conn.LastError()
	for i, msg := range msgs[:len(msgs)-1] {
		if i > 0 {
			if err := conn.PublishMsg(msg); err != nil {
				return 0, unanswered(conn, before, msg.Subject, msgs, err)
			}
			continue
		}
		// A server with too many open batches refuses a further one here, and only in an answer.
		reply, err := conn.RequestMsgWithContext(ctx, msg)
		if err != nil {
			return 0, unanswered(conn, before, msg.Subject, msgs, err)
		}
		if len(reply.Data) > 0 {
			if _, err := acknowledged(msg.Subject, reply.Data, batch, len(msgs)); err != nil {
				return 0, err
			}
			return 0, fmt.Errorf("publish to %s: %w: %q to the first message of a batch", msg.Subject, jetstream.ErrInvalidJSAck, reply.Data)
		}
	}
	reply, err := conn.RequestMsgWithContext(ctx, last)
	if err != nil {
		return 0, unanswered(conn, before, last.Subject, msgs, err)
	}
	return acknowledged(last.Subject, reply.Data, batch, len(msgs))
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
		return 0, fmt.Errorf("publish to %s: %w: %w", subject, jetstream.ErrInvalidJSAck, err)
	}
	switch {
	case ack.Error != nil && wrongLastSequence(ack.Error.ErrorCode):
		return 0, wrongLast(subject, ack.Error)
	case ack.Error != nil && Unavailable(uint16(ack.Error.ErrorCode)):
		return 0, &outage{err: fmt.Errorf("publish to %s: %w", subject, ack.Error)}
	case ack.Error != nil:
		return 0, fmt.Errorf("publish to %s: %w", subject, ack.Error)
	case ack.Stream == "" || ack.Sequence == 0 || ack.Batch != batch || (batch != "" && ack.Count != count):
		return 0, fmt.Errorf("publish to %s: %w: %q", subject, jetstream.ErrInvalidJSAck, data)
	}
	return ack.Sequence, nil
}

func wrongLastSequence(code jetstream.ErrorCode) bool {
	return code == jetstream.JSErrCodeStreamWrongLastSequence || code == jetstream.JSErrCodeStreamWrongLastSequenceConstant
}

func wrongLast(subject string, refusal *jetstream.APIError) error {
	err := fmt.Errorf("publish to %s: %w: %w", subject, refusal, jetstream.ErrKeyRevisionMismatch)
	if number, named := strings.CutPrefix(refusal.Description, "wrong last sequence: "); named {
		if last, parseErr := strconv.ParseUint(number, 10, 64); parseErr == nil {
			return &WrongLast{Last: last, err: err}
		}
	}
	return fmt.Errorf("%w: %w", err, ErrWriteUnderWay)
}

var unavailable = []uint16{10004, 10008, 10009, 10023, 10077, 10118, 10119, 10163, 10194, 10195}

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
	if !slices.ContainsFunc(subjects, func(subject string) bool { return strings.Contains(text, `Publish to "`+subject+`"`) }) {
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
