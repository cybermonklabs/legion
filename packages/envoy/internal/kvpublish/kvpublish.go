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
)

const (
	operationHeader = "KV-Operation"
	deleteOperation = "DEL"
)

const defaultTimeout = 5 * time.Second

func Put(ctx context.Context, conn *nats.Conn, subject string, value []byte) (uint64, error) {
	return publish(ctx, conn, &nats.Msg{Subject: subject, Data: value}, 0)
}

func Update(ctx context.Context, conn *nats.Conn, subject string, value []byte, revision uint64) (uint64, error) {
	return publish(ctx, conn, &nats.Msg{Subject: subject, Data: value, Header: expectedAt(revision)}, revision)
}

// UpdateHeaders conditionally stores value and the writer's headers. Headers in the server's Nats-
// namespace and KV-Operation are refused, so they cannot replace the condition or remove another key.
func UpdateHeaders(ctx context.Context, conn *nats.Conn, subject string, value []byte, fields map[string][]string, revision uint64) (uint64, error) {
	header := expectedAt(revision)
	for name, values := range fields {
		if strings.HasPrefix(strings.ToLower(name), "nats-") || strings.EqualFold(name, operationHeader) {
			return 0, fmt.Errorf("publish to %s: header %s is reserved for the store", subject, name)
		}
		header[name] = slices.Clone(values)
	}
	return publish(ctx, conn, &nats.Msg{Subject: subject, Data: value, Header: header}, revision)
}

// UpdateExpiring is Update for a value that the stream removes once ttl, whole seconds, has passed.
func UpdateExpiring(ctx context.Context, conn *nats.Conn, subject string, value []byte, revision uint64, ttl time.Duration) (uint64, error) {
	header := expectedAt(revision)
	header.Set(jetstream.MsgTTLHeader, strconv.FormatInt(int64(ttl/time.Second), 10)+"s")
	return publish(ctx, conn, &nats.Msg{Subject: subject, Data: value, Header: header}, revision)
}

func Delete(ctx context.Context, conn *nats.Conn, subject string, revision uint64) error {
	if revision == 0 {
		return fmt.Errorf("delete %s at revision 0: a delete names the revision the caller read", subject)
	}
	header := expectedAt(revision)
	header.Set(operationHeader, deleteOperation)
	_, err := publish(ctx, conn, &nats.Msg{Subject: subject, Header: header}, revision)
	return err
}

func Remove(ctx context.Context, conn *nats.Conn, subject string) error {
	_, err := publish(ctx, conn, &nats.Msg{Subject: subject, Header: nats.Header{operationHeader: []string{deleteOperation}}}, 0)
	return err
}

func expectedAt(revision uint64) nats.Header {
	return nats.Header{jetstream.ExpectedLastSubjSeqHeader: []string{strconv.FormatUint(revision, 10)}}
}

func publish(ctx context.Context, conn *nats.Conn, msg *nats.Msg, read uint64) (uint64, error) {
	if _, bounded := ctx.Deadline(); !bounded {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, defaultTimeout)
		defer cancel()
	}
	before := conn.LastError()
	reply, err := conn.RequestMsgWithContext(ctx, msg)
	if err != nil {
		err = fmt.Errorf("publish to %s: %w", msg.Subject, err)
		if violation := GrantRefusal(conn, before, msg.Subject); violation != nil {
			return 0, fmt.Errorf("%w (%w)", violation, err)
		}
		if errors.Is(err, nats.ErrBadSubject) || errors.Is(err, nats.ErrMaxPayload) || errors.Is(err, nats.ErrHeadersNotSupported) {
			return 0, err
		}
		return 0, &outage{err: err}
	}
	return acknowledged(msg.Subject, read, reply.Data)
}

type pubAck struct {
	Stream   string              `json:"stream"`
	Sequence uint64              `json:"seq"`
	Error    *jetstream.APIError `json:"error"`
}

func acknowledged(subject string, read uint64, data []byte) (uint64, error) {
	var ack pubAck
	if err := json.Unmarshal(data, &ack); err != nil {
		return 0, fmt.Errorf("publish to %s: %w: %w", subject, jetstream.ErrInvalidJSAck, err)
	}
	older := ack.Error == nil && ack.Sequence > 0 && ack.Sequence <= read
	stream, bucket := streamOf(subject)
	switch {
	case ack.Stream != "" && (bucket && ack.Stream != stream || older):
		return 0, &outage{err: fmt.Errorf("publish to %s after revision %d: the answer belongs to another write: %q", subject, read, data)}
	case ack.Error != nil && wrongLastSequence(ack.Error.ErrorCode):
		return 0, fmt.Errorf("publish to %s: %w: %w", subject, ack.Error, jetstream.ErrKeyRevisionMismatch)
	case ack.Error != nil && Unavailable(uint16(ack.Error.ErrorCode)):
		return 0, &outage{err: fmt.Errorf("publish to %s: %w", subject, ack.Error)}
	case ack.Error != nil:
		return 0, fmt.Errorf("publish to %s: %w", subject, ack.Error)
	case ack.Stream == "" || ack.Sequence == 0:
		return 0, fmt.Errorf("publish to %s: %w: %q", subject, jetstream.ErrInvalidJSAck, data)
	}
	return ack.Sequence, nil
}

func streamOf(subject string) (stream string, bucket bool) {
	key, bucket := strings.CutPrefix(subject, "$KV.")
	name, _, _ := strings.Cut(key, ".")
	return "KV_" + name, bucket
}

func wrongLastSequence(code jetstream.ErrorCode) bool {
	return code == jetstream.JSErrCodeStreamWrongLastSequence || code == jetstream.JSErrCodeStreamWrongLastSequenceConstant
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
