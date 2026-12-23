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
// context carries no deadline ends within nats.go's JetStream default timeout (defaultTimeout),
// and one whose connection is lost while it waits for its reply ends at that loss.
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

	"github.com/sjawhar/envoy/internal/bus"
)

// operationHeader is the header that marks a KV delete or purge marker, and deleteOperation the
// value of a delete (nats.go v1.55.0 jetstream/kv.go:497-499).
const (
	operationHeader = "KV-Operation"
	deleteOperation = "DEL"
)

// defaultTimeout bounds a write whose context carries no deadline: the default timeout of nats.go's
// JetStream client (nats.go v1.55.0 jetstream/jetstream.go:460-461), which bounds each of its
// requests made under such a context, presence.ReadSession's among them. A reply that never comes,
// as to a publish whose denial the confirmation could not read, would otherwise never end it.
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

// expectedAt is the header of a publish the stream takes only while its subject's last sequence is
// revision.
func expectedAt(revision uint64) nats.Header {
	return nats.Header{jetstream.ExpectedLastSubjSeqHeader: []string{strconv.FormatUint(revision, 10)}}
}

// publish sends msg on conn as a request under ctx, or within defaultTimeout where ctx carries no
// deadline, and reads its reply as a publish acknowledgement (acknowledged). It sends through
// bus.RequestConfirmedMsgOnConn, since conn is a connection no bus client owns: nats.go's own
// request would wait out its bound through a drop that lost the reply, where this one answers the
// loss as it happens, and it confirms its publish, so a publish conn's grant does not cover, which
// the server drops unanswered and tells conn alone by a permissions violation naming the subject,
// is refused at once (bus.ErrPublishDenied) rather than at the end of the bound. That violation,
// read since before the request (GrantRefusal), makes the failure a refusal too. Otherwise a
// request that ends unanswered - no responders, the end of its bound, the connection lost or
// closed - is an outage, and a message the client itself refuses to send is a refusal.
func publish(ctx context.Context, conn *nats.Conn, msg *nats.Msg) (uint64, error) {
	if _, bounded := ctx.Deadline(); !bounded {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, defaultTimeout)
		defer cancel()
	}
	before := conn.LastError()
	reply, err := bus.RequestConfirmedMsgOnConn(ctx, conn, msg)
	if err != nil {
		err = fmt.Errorf("publish to %s: %w", msg.Subject, err)
		if violation := GrantRefusal(conn, before, msg.Subject); violation != nil {
			return 0, fmt.Errorf("%w (%w)", violation, err)
		}
		if errors.Is(err, bus.ErrPublishDenied) || errors.Is(err, nats.ErrBadSubject) || errors.Is(err, nats.ErrMaxPayload) || errors.Is(err, nats.ErrHeadersNotSupported) {
			return 0, err
		}
		return 0, &outage{err: err}
	}
	return acknowledged(msg.Subject, reply.Data)
}

// pubAck is the reply of a stream to a publish it captured: the stream and the sequence it stored
// the message at, or its refusal of the message.
type pubAck struct {
	Stream   string              `json:"stream"`
	Sequence uint64              `json:"seq"`
	Error    *jetstream.APIError `json:"error"`
}

// acknowledged is the revision data, the reply to a publish to subject, names: the sequence of a
// publish acknowledgement. A refusal whose code is a wrong last sequence is a conflict, which
// wraps jetstream.ErrKeyRevisionMismatch; one whose code is Unavailable is an outage; every other
// refusal, and a reply that is no acknowledgement, is a refusal.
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

// wrongLastSequence reports whether code is the stream's refusal of a publish whose expected last
// subject sequence is not the subject's: 10071, or 10164 from a replicated stream (nats.go v1.55.0
// jetstream/errors.go:59-65).
func wrongLastSequence(code jetstream.ErrorCode) bool {
	return code == jetstream.JSErrCodeStreamWrongLastSequence || code == jetstream.JSErrCodeStreamWrongLastSequenceConstant
}

// unavailable are the JetStream error codes of a server that cannot answer the request now and can
// later (nats-server v2.15.1 server/jetstream_errors_generated.go): incomplete results (10004), the
// system temporarily unavailable (10008), a cluster member that cannot handle the request (10009),
// insufficient resources (10023), a store that failed (10077), a stream or consumer offline (10118,
// 10119, 10194, 10195), and an expected last sequence per subject not ready yet (10163).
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
	// errors.Is compares two errors only where their type is comparable, which == does not check.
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

// outage marks a failure of a write that asking again can clear.
type outage struct{ err error }

func (e *outage) Error() string { return e.err.Error() }

func (e *outage) Unwrap() error { return e.err }

// IsOutage reports whether err, the failure of a write of this package, is one asking again can
// clear: a request no reply answered with no permissions violation of its subject - no
// responders, the end of its context or of defaultTimeout, the connection lost or closed - or a
// stream's refusal whose code is Unavailable. Every other failure is a refusal: a publish the
// connection's grant does not cover, every other code a stream refuses with, a conflict among
// them, a reply that is no acknowledgement, and a write refused before it was sent.
func IsOutage(err error) bool {
	var o *outage
	return errors.As(err, &o)
}
