// Package live gives sessionmove its outside: the stores and the log at the hub, and the sign-in
// service.
package live

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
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
// natsgrant.SessionMoveInbox, and one that the hub refuses fails at once with sessionmove.ErrDenied. So
// does each one where the login may not hear the answers, until the hub has admitted the next login.
type Hub struct {
	conn    *nats.Conn
	streams jetstream.JetStream
	clock   clock.Clock
	stop    func()

	mu      sync.Mutex
	waiting map[*request]struct{}
	deaf    bool

	unreached error
}

type unreachedError struct{ error }

type request struct {
	subject string
	cancel  context.CancelFunc
	refused string
}

// Open logs in at servers with the token that reader gives, and logs in again before the hub ends
// the login, since a move lasts longer than one.
func Open(servers []string, reader natscred.TokenReader, clk clock.Clock) (*Hub, error) {
	return openKept("the hub", servers, reader, clk, nil)
}

// OpenNewServers is Open for the native path's own servers. Until they have answered once, each request fails with
// the reason and the connection is tried again, since a session can go back to the old path without them.
func OpenNewServers(servers []string, reader natscred.TokenReader, clk clock.Clock) (*Hub, error) {
	const name = "the native path's servers"
	h, err := openKept(name, servers, reader, clk, nil)
	if err != nil {
		return openKept(name, servers, reader, clk, unreachedError{err})
	}
	return h, nil
}

func openKept(name string, servers []string, reader natscred.TokenReader, clk clock.Clock, unreached error) (*Hub, error) {
	login, keeper := natscred.Service(reader)
	h, err := connect(name, servers, clk, login, unreached)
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

func connect(name string, servers []string, clk clock.Clock, login nats.Option, unreached error) (*Hub, error) {
	h := &Hub{clock: clk, stop: func() {}, waiting: map[*request]struct{}{}, unreached: unreached}
	conn, err := natsconn.Connect(strings.Join(servers, ","), login, nats.RetryOnFailedConnect(unreached != nil),
		nats.Name("envoy-admin session move"), nats.CustomInboxPrefix(natsgrant.SessionMoveInbox),
		nats.IgnoreDiscoveredServers(), nats.Timeout(requestWait), nats.MaxReconnects(-1), nats.ReconnectBufSize(-1),
		nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) { h.refused(err) }),
		nats.ConnectHandler(func(*nats.Conn) { h.hears() }), nats.ReconnectHandler(func(*nats.Conn) { h.hears() }))
	if err != nil {
		return nil, fmt.Errorf("connect to %s: %s", name, natsconn.ConnectionClass(err))
	}
	h.conn = conn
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

const answers = natsgrant.SessionMoveInbox + ".>"

func (h *Hub) refused(err error) {
	subject, publish := bus.RefusedPublishSubject(err)
	deaf := !publish && errors.Is(err, nats.ErrPermissionViolation)
	h.mu.Lock()
	defer h.mu.Unlock()
	h.deaf = h.deaf || deaf
	for r := range h.waiting {
		switch {
		case deaf:
			r.refuse(answers)
		case publish && r.subject == subject:
			r.refuse(subject)
		}
	}
}

func (h *Hub) hears() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.deaf, h.unreached = false, nil
}

func (r *request) refuse(subject string) {
	r.refused = subject
	r.cancel()
}

func asked[T any](ctx context.Context, h *Hub, subject string, call func(ctx context.Context) (T, error)) (T, error) {
	return askedWithin(ctx, requestWait, h, subject, call)
}

func askedWithin[T any](ctx context.Context, wait time.Duration, h *Hub, subject string, call func(ctx context.Context) (T, error)) (T, error) {
	ctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	r := &request{subject: subject, cancel: cancel}
	h.mu.Lock()
	h.waiting[r] = struct{}{}
	if h.deaf {
		r.refuse(answers)
	}
	unreached := h.unreached
	h.mu.Unlock()
	var value T
	err := unreached
	if err == nil {
		value, err = call(ctx)
	}
	h.mu.Lock()
	delete(h.waiting, r)
	refused := r.refused
	h.mu.Unlock()
	if err != nil && refused != "" {
		return value, fmt.Errorf("%w: %s", sessionmove.ErrDenied, refused)
	}
	if errors.Is(err, nats.ErrReconnectBufExceeded) {
		err = nats.ErrConnectionReconnecting
	}
	return value, err
}

// Request sends msg and gives its answer.
func (h *Hub) Request(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
	return asked(ctx, h, msg.Subject, func(ctx context.Context) (*nats.Msg, error) { return h.conn.RequestMsgWithContext(ctx, msg) })
}

// RequestWithContext sends data on subject and gives the answer.
func (h *Hub) RequestWithContext(ctx context.Context, subject string, data []byte) (*nats.Msg, error) {
	return h.Request(ctx, &nats.Msg{Subject: subject, Data: data})
}

// CreateIfAbsent makes Hub a consumernames.Requester. The command reads that store's records and
// creates none. Where the hub refuses one of its requests, it fails only at the end of its wait.
func (h *Hub) CreateIfAbsent(ctx context.Context, stream, subject, writer string, write func(ctx context.Context, expected uint64) (uint64, error)) (uint64, error) {
	return bus.ConnRequester{Conn: h.conn}.CreateIfAbsent(ctx, stream, subject, writer, write)
}

func (h *Hub) api() bus.JetStreamAPI { return bus.JetStreamAPI{Requests: h} }

type bucketName struct {
	nats.KeyValue
	name string
}

func (b bucketName) Bucket() string { return b.name }

func readRow[T any](ctx context.Context, h *Hub, bucket string, read func(ctx context.Context, kv bus.KeyValue) (T, error)) (T, error) {
	kv := bus.NewKeyValue(bucketName{name: bucket}, nil, h.streams)
	return asked(ctx, h, "$JS.API.STREAM.MSG.GET.KV_"+bucket, func(ctx context.Context) (T, error) { return read(ctx, kv) })
}
