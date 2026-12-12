package presence

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/listenerwire/native"
)

// Outage is a failure of an operation that asking again can clear: NATS down or the connection
// closed, a request no answer reached within its context, a stream or consumer with no leader or
// offline, and a publish no stream answered while a read of the bucket's stream does not show the
// bucket gone.
type Outage struct {
	// Op is the operation and the step of it that failed.
	Op  string
	Err error
}

func (e *Outage) Error() string { return "presence: " + e.Op + ": " + e.Err.Error() }

func (e *Outage) Unwrap() error { return e.Err }

// Refused is a failure of an operation that asking again cannot clear: a request the connection's
// grant does not cover, which the server drops and reports to the connection as a permissions
// violation; a request the server answers with a refusal, the bucket missing among them; and a
// request this package refuses before sending it, such as a record the codec refuses.
type Refused struct {
	// Op is the operation and the step of it that failed.
	Op  string
	Err error
}

func (e *Refused) Error() string { return "presence: " + e.Op + ": refused: " + e.Err.Error() }

func (e *Refused) Unwrap() error { return e.Err }

// unavailable are the JetStream error codes of a server that cannot answer the request now and can
// later (nats-server v2.15.1 server/jetstream_errors_generated.go): incomplete results (10004), the
// system temporarily unavailable (10008), a cluster member that cannot handle the request (10009),
// insufficient resources (10023), a store that failed (10077), a stream or consumer offline (10118,
// 10119, 10194, 10195), and an expected last sequence per subject not ready yet (10163). Every
// other code is the server's refusal of the request.
var unavailable = []uint16{10004, 10008, 10009, 10023, 10077, 10118, 10119, 10163, 10194, 10195}

// grantRefusal is the permissions violation the server sent conn since before, the asynchronous
// error conn held when the operation began, when it names a subject of the presence bucket: the
// server's answer to a request the grant does not cover, which it drops unanswered, so the request
// itself ends only as its context does. It is nil when conn is nil or holds no such violation.
func grantRefusal(conn *nats.Conn, before error) error {
	if conn == nil {
		return nil
	}
	// errors.Is compares two errors only where their type is comparable, which == does not check.
	last := conn.LastError()
	if last == nil || errors.Is(last, before) || !errors.Is(last, nats.ErrPermissionViolation) {
		return nil
	}
	text := last.Error()
	if !strings.Contains(text, "KV_"+native.PresenceBucket) && !strings.Contains(text, "$KV."+native.PresenceBucket+".") {
		return nil
	}
	return last
}

// serverRefused reports whether err is a JetStream API error, of nats.go's jetstream package or of
// its legacy JetStream context, whose code is not one of unavailable.
func serverRefused(err error) bool {
	var apiErr *jetstream.APIError
	if errors.As(err, &apiErr) {
		return !slices.Contains(unavailable, uint16(apiErr.ErrorCode))
	}
	var legacy *nats.APIError
	if errors.As(err, &legacy) {
		return !slices.Contains(unavailable, uint16(legacy.ErrorCode))
	}
	return false
}

// failure is err, the failure of op, as the *Outage or *Refused it is. conn is the connection op's
// requests went out on, nil where the caller handed op none, and before the asynchronous error it
// held when op began (grantRefusal). An err that is already one of the two is returned as it is.
func failure(op string, err error, conn *nats.Conn, before error) error {
	var outage *Outage
	var refused *Refused
	switch {
	case errors.As(err, &outage), errors.As(err, &refused):
		return err
	}
	if violation := grantRefusal(conn, before); violation != nil {
		return &Refused{Op: op, Err: fmt.Errorf("%w (%w)", violation, err)}
	}
	if serverRefused(err) || errors.Is(err, jetstream.ErrBucketNotFound) || errors.Is(err, jetstream.ErrInvalidKey) {
		return &Refused{Op: op, Err: err}
	}
	return &Outage{Op: op, Err: err}
}

// publishFailure is failure for a publish to a key of the presence bucket. A publish no stream
// answered is a refusal when readStream, a read of the bucket's stream, shows the bucket gone,
// since no stream then captures the key, and an outage otherwise: a stream electing a leader
// answers no publish either.
func publishFailure(ctx context.Context, op string, err error, conn *nats.Conn, before error, readStream func(context.Context) error) error {
	if errors.Is(err, jetstream.ErrNoStreamResponse) && grantRefusal(conn, before) == nil {
		if streamErr := readStream(ctx); errors.Is(streamErr, jetstream.ErrStreamNotFound) {
			return &Refused{Op: op, Err: fmt.Errorf("%w: the bucket's stream is gone: %w", err, streamErr)}
		}
	}
	return failure(op, err, conn, before)
}
