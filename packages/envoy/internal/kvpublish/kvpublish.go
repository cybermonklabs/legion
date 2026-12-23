// Package kvpublish writes the entries of a NATS KV bucket by a publish to each key's subject,
// $KV.<bucket>.<key>, which the caller builds and passes, on a NATS connection, as a request, and
// reads the JetStream publish acknowledgement the bucket's stream answers it with. It opens no
// bucket handle and sends no $JS.API subject, so a connection that may publish the key's subject
// and subscribe its reply inbox is all a write needs: one in an account without JetStream that
// imports the bucket's key subjects as a service from the account that holds the bucket writes the
// same way, and the same bytes, as one in that account.
//
// A write carries no Nats-Msg-Id: a key-value write takes no publication id, which only a stream
// publish carries. The stream would answer a second publish of one id within its duplicate window
// as a duplicate and store nothing, so a key written A, then B, then A again would keep B.
//
// A write fails as an outage, which asking again can clear (IsOutage), or as a refusal, which
// asking again cannot. Among the refusals, a conditional write whose revision is not the key's is
// a conflict, for which errors.Is(err, jetstream.ErrKeyRevisionMismatch) holds. A write whose
// context carries no deadline ends within nats.go's JetStream default timeout (defaultTimeout).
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

// Put publishes value as the entry of the key whose subject is subject, $KV.<bucket>.<key>,
// whatever the key holds, and returns the revision the bucket's stream stored it at.
func Put(ctx context.Context, conn *nats.Conn, subject string, value []byte) (uint64, error) {
	return publish(ctx, conn, &nats.Msg{Subject: subject, Data: value})
}

// Update publishes value as the entry of the key whose subject is subject, $KV.<bucket>.<key>,
// only while the key's last revision is revision, 0 for a key whose subject holds nothing, and
// returns the revision the bucket's stream stored it at. The publish carries revision as its
// Nats-Expected-Last-Subject-Sequence, which the stream compares with the last sequence of the
// key's subject.
func Update(ctx context.Context, conn *nats.Conn, subject string, value []byte, revision uint64) (uint64, error) {
	return publish(ctx, conn, &nats.Msg{Subject: subject, Data: value, Header: expectedAt(revision)})
}

// Delete publishes a delete marker of the key whose subject is subject, $KV.<bucket>.<key>, a
// header-only message under KV-Operation: DEL, only while the key's last revision is revision. A
// revision of 0 is refused before anything is sent: a delete names a revision the key held, and 0
// would name a key whose subject holds nothing.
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
	return acknowledged(msg.Subject, reply.Data)
}

type pubAck struct {
	Stream   string              `json:"stream"`
	Sequence uint64              `json:"seq"`
	Error    *jetstream.APIError `json:"error"`
}

func acknowledged(subject string, data []byte) (uint64, error) {
	var ack pubAck
	if err := json.Unmarshal(data, &ack); err != nil {
		return 0, fmt.Errorf("publish to %s: %w: %w", subject, jetstream.ErrInvalidJSAck, err)
	}
	switch {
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

func wrongLastSequence(code jetstream.ErrorCode) bool {
	return code == jetstream.JSErrCodeStreamWrongLastSequence || code == jetstream.JSErrCodeStreamWrongLastSequenceConstant
}

var unavailable = []uint16{10004, 10008, 10009, 10023, 10077, 10118, 10119, 10163, 10194, 10195}

// Unavailable reports whether code, a JetStream error code, is a server's that cannot answer the
// request now and can later. Every other code is the server's refusal of the request.
func Unavailable(code uint16) bool {
	return slices.Contains(unavailable, code)
}

// GrantRefusal is the permissions violation the server sent conn since before, the asynchronous
// error conn held when the operation began, when it names a publish to one of subjects, each a
// subject the operation sent a request to: the server's answer to a request conn's grant does not
// cover, which it drops unanswered. A violation of any other subject is another request's, made
// on the same connection, and says nothing of the operation's. It is nil when conn is nil or holds
// no such violation.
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

// IsOutage reports whether err, the failure of a write of this package, is one asking again can
// clear: a request no reply answered with no permissions violation of its subject - no
// responders, the end of its context or of defaultTimeout, the connection closed - or a stream's
// refusal whose code is Unavailable. Every other failure is a refusal: a publish the connection's
// grant does not cover, every other code a stream refuses with, a conflict among them, a reply
// that is no acknowledgement, and a write refused before it was sent.
func IsOutage(err error) bool {
	var o *outage
	return errors.As(err, &o)
}
