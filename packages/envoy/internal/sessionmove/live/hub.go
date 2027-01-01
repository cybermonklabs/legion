// Package live gives sessionmove its outside: the stores and the log at the hub, and the sign-in
// service.
package live

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/sessionmove"
	"github.com/sjawhar/envoy/natsconn"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

const requestWait = 5 * time.Second

// Hub is the command's connection. Each of its requests names its answer under
// natsgrant.SessionMoveInbox. The server's refusal of a publish names its subject alone, so a refusal
// of a request's subject while the request is open can be another request's: it makes the request
// uncertain (bus.ErrPublishUncertain). A request that is safe to send twice then goes out again on a
// connection of its own, where a refusal is its own and fails it with sessionmove.ErrDenied.
type Hub struct {
	conn    *nats.Conn
	streams jetstream.JetStream
	clock   clock.Clock
	stop    func()
	dial    bus.DefiniteDial
}

// Open logs in at servers with the token that reader gives, and logs in again before the hub ends
// the login, since a move lasts longer than one.
func Open(servers []string, reader natscred.TokenReader, clk clock.Clock) (*Hub, error) {
	login, keeper := natscred.Service(reader)
	h, err := connect(servers, clk, login)
	if err != nil {
		return nil, err
	}
	ctx, stop := context.WithCancel(context.Background())
	kept := make(chan struct{})
	go func() {
		defer close(kept)
		keeper.Keep(ctx, h.conn)
	}()
	h.stop = func() { stop(); <-kept }
	return h, nil
}

func connect(servers []string, clk clock.Clock, login nats.Option) (*Hub, error) {
	h := &Hub{clock: clk, stop: func() {}}
	conn, err := natsconn.Connect(strings.Join(servers, ","), login,
		nats.Name("envoy-admin session move"), nats.CustomInboxPrefix(natsgrant.SessionMoveInbox),
		nats.IgnoreDiscoveredServers(), nats.Timeout(requestWait), nats.MaxReconnects(-1), nats.ReconnectBufSize(-1),
		nats.ErrorHandler(bus.HearingPublishRefusals(nil)))
	if err != nil {
		return nil, fmt.Errorf("connect to the hub: %s", natsconn.ConnectionClass(err))
	}
	h.conn, h.dial = conn, bus.DialLike(conn)
	if h.streams, err = jetstream.New(conn); err != nil {
		conn.Close()
		return nil, err
	}
	return h, nil
}

// Close ends the connection.
func (h *Hub) Close() {
	h.stop()
	h.conn.Close()
}

// asked runs send, a request of the hub's that publishes to subject, within requestWait, open to
// refusals of subject (bus.RefusedOn). A request that a refusal left uncertain runs again as again,
// the same request on a connection of its own (bus.DefiniteOn), where again is not nil; where that
// connection answers nothing, the uncertain outcome stands.
func asked[T any](ctx context.Context, h *Hub, subject string, send func(ctx context.Context) (T, error), again func(ctx context.Context, conn *nats.Conn) (T, error)) (T, error) {
	ctx, cancel := context.WithTimeout(ctx, requestWait)
	defer cancel()
	value, err := bus.RefusedOn(ctx, h.conn, []string{subject}, send)
	if again != nil && errors.Is(err, bus.ErrPublishUncertain) {
		definite, definiteErr := bus.DefiniteOn(ctx, h.dial, again)
		if !errors.Is(definiteErr, bus.ErrNoDefiniteAnswer) {
			value, err = definite, definiteErr
		}
	}
	if errors.Is(err, bus.ErrPublishDenied) {
		return value, fmt.Errorf("%w: %s", sessionmove.ErrDenied, subject)
	}
	return value, err
}

// Request sends msg and gives its answer. A write of a move's record goes out alone on a connection of
// its own (recordWrite); every other request goes out on the hub's connection (asked).
func (h *Hub) Request(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
	if strings.HasPrefix(msg.Subject, recordSubject) {
		return h.recordWrite(ctx, msg)
	}
	var again func(context.Context, *nats.Conn) (*nats.Msg, error)
	if bus.SendsSafelyTwice(msg) {
		again = func(ctx context.Context, conn *nats.Conn) (*nats.Msg, error) {
			return bus.AskDefinitely(ctx, conn, msg)
		}
	}
	return asked(ctx, h, msg.Subject, func(ctx context.Context) (*nats.Msg, error) { return h.conn.RequestMsgWithContext(ctx, msg) }, again)
}

// recordWrite sends msg, a write of a move's record, once, as the one publish of a connection of its
// own, so a refusal there is the write's own: sessionmove.ErrDenied. The write never goes out twice: a
// second copy could meet another grant after the first was stored. Where the connection answers
// nothing, the write may be stored, and the outcome is no denial, so the move reads the record back.
func (h *Hub) recordWrite(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
	ctx, cancel := context.WithTimeout(ctx, requestWait)
	defer cancel()
	reply, err := bus.DefiniteOn(ctx, h.dial, func(ctx context.Context, conn *nats.Conn) (*nats.Msg, error) {
		return bus.AskDefinitely(ctx, conn, msg)
	})
	if errors.Is(err, bus.ErrPublishDenied) {
		return nil, fmt.Errorf("%w: %s", sessionmove.ErrDenied, msg.Subject)
	}
	return reply, err
}

// RequestWithContext sends data on subject and gives the answer.
func (h *Hub) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	return h.Request(ctx, &nats.Msg{Subject: subject, Data: data})
}

func (h *Hub) api() bus.JetStreamAPI { return bus.JetStreamAPI{Requests: h} }

type bucketName struct {
	nats.KeyValue
	name string
}

func (b bucketName) Bucket() string { return b.name }

func readRow[T any](ctx context.Context, h *Hub, bucket string, read func(ctx context.Context, kv bus.KeyValue) (T, error)) (T, error) {
	return asked(ctx, h, "$JS.API.STREAM.MSG.GET.KV_"+bucket, func(ctx context.Context) (T, error) {
		return read(ctx, bus.NewKeyValue(bucketName{name: bucket}, nil, h.streams))
	}, func(ctx context.Context, conn *nats.Conn) (T, error) {
		streams, err := jetstream.New(conn)
		if err != nil {
			var none T
			return none, err
		}
		return read(ctx, bus.NewKeyValue(bucketName{name: bucket}, nil, streams))
	})
}
