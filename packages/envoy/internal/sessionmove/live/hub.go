// Package live gives sessionmove its outside: the stores and the log at the hub, and the sign-in
// service.
package live

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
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

var unansweredReads = []error{bus.ErrPublishUncertain, bus.ErrRequestLostWithConnection, context.DeadlineExceeded, nats.ErrTimeout, nats.ErrDisconnected, nats.ErrReconnectBufExceeded}

// Hub is the command's connection. Each of its requests names its answer under
// natsgrant.SessionMoveInbox. A request that is safe to send twice (bus.SendsSafelyTwice) goes out
// again on a connection of its own where it went unanswered, where the hub's connection was lost
// while it waited, or where the hub's connection reported a refusal of its subject while it waited:
// the server names the refused subject alone, so that refusal can be an earlier request's, and it can
// end the first send before it goes out, which changes nothing for such a request. On the connection
// of its own a refusal of its publish or of its reply subscription is the request's own and fails it
// with sessionmove.ErrDenied, and an answer is the request's answer. Any other request has the outcome
// of its one send, and a write of a move's record goes out once, on a connection of its own. The first
// send, and a write of a record, wait at most half of the time that the caller has left, so the caller
// keeps time for the second send or for a read of the record. Where the hub's servers have not answered
// once, each request fails with the reason at once (OpenNewServers).
type Hub struct {
	conn    *nats.Conn
	streams jetstream.JetStream
	clock   clock.Clock
	stop    func()
	dial    bus.DefiniteDial
	life    context.Context
	end     context.CancelFunc
	sending func(ctx context.Context)
	shut    chan nats.Status
	shutMu  sync.Mutex
	gone    bool

	mu        sync.Mutex
	unreached error
}

type unreachedError struct{ error }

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
	h := &Hub{clock: clk, stop: func() {}, unreached: unreached}
	urls := strings.Join(servers, ",")
	settings := []nats.Option{login, nats.Name("envoy-admin session move"), nats.CustomInboxPrefix(natsgrant.SessionMoveInbox),
		nats.IgnoreDiscoveredServers(), nats.Timeout(requestWait), nats.ReconnectBufSize(-1)}
	conn, err := natsconn.Connect(urls, append(slices.Clip(settings), nats.RetryOnFailedConnect(unreached != nil), nats.MaxReconnects(-1),
		nats.ErrorHandler(bus.HearingPublishRefusals(nil)), nats.ConnectHandler(func(*nats.Conn) { h.hears() }))...)
	if err != nil {
		return nil, fmt.Errorf("connect to %s: %s", name, natsconn.ConnectionClass(err))
	}
	h.conn, h.dial = conn, bus.DialWith(urls, settings...)
	h.shut = conn.StatusChanged(nats.CLOSED)
	h.gone = conn.IsClosed()
	if h.streams, err = jetstream.New(conn); err != nil {
		conn.Close()
		return nil, err
	}
	h.life, h.end = context.WithCancel(context.Background())
	return h, nil
}

// Close ends the connection and every call on a connection of its own. A call after Close, or after
// nats.go closed the connection for good, fails with nats.ErrConnectionClosed.
func (h *Hub) Close() {
	h.end()
	h.stop()
	h.conn.Close()
}

func (h *Hub) hears() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.unreached = nil
}

func reached[T any](h *Hub, call func() (T, error)) (T, error) {
	h.mu.Lock()
	err := h.unreached
	h.mu.Unlock()
	var value T
	if err == nil {
		value, err = call()
	}
	if errors.Is(err, nats.ErrReconnectBufExceeded) {
		err = nats.ErrConnectionReconnecting
	}
	return value, err
}

func onItsOwn[T any](ctx context.Context, h *Hub, dial bus.DefiniteDial, call func(ctx context.Context, conn *nats.Conn) (T, error)) (T, error) {
	if h.life.Err() != nil || h.closedForGood() {
		var none T
		return none, nats.ErrConnectionClosed
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(h.life, cancel)()
	return bus.DefiniteOn(ctx, dial, call)
}

func (h *Hub) definite(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
	return onItsOwn(ctx, h, h.dial, func(ctx context.Context, conn *nats.Conn) (*nats.Msg, error) {
		return bus.AskDefinitely(ctx, conn, msg)
	})
}

func leftUnanswered(err error) bool {
	return slices.ContainsFunc(unansweredReads, func(unanswered error) bool { return errors.Is(err, unanswered) })
}

func deniedOnItsOwn(err error) bool {
	return errors.Is(err, bus.ErrPublishDenied) || errors.Is(err, nats.ErrPermissionViolation)
}

func (h *Hub) closedForGood() bool {
	h.shutMu.Lock()
	defer h.shutMu.Unlock()
	select {
	case <-h.shut:
		h.gone = true
	default:
	}
	return h.gone
}

func within(ctx context.Context) (context.Context, context.CancelFunc) {
	wait := requestWait
	if deadline, ok := ctx.Deadline(); ok {
		wait = min(wait, time.Until(deadline)/2)
	}
	return context.WithTimeout(ctx, wait)
}

func (h *Hub) asked(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
	first, cancel := within(ctx)
	defer cancel()
	send := func(ctx context.Context) (*nats.Msg, error) {
		if h.sending != nil {
			h.sending(ctx)
		}
		reply, _, err := bus.Bounded(ctx, nil, func() (*nats.Msg, error) { return h.conn.RequestMsgWithContext(ctx, msg) })
		return reply, err
	}
	if !bus.SendsSafelyTwice(msg) {
		return send(first)
	}
	reply, err := bus.RefusedOn(first, h.conn, []string{msg.Subject}, send)
	if ctx.Err() != nil || !leftUnanswered(err) {
		return reply, err
	}
	again, stop := context.WithTimeout(ctx, requestWait)
	defer stop()
	definite, definiteErr := h.definite(again, msg)
	switch {
	case errors.Is(definiteErr, bus.ErrNoDefiniteAnswer):
		return reply, err
	case deniedOnItsOwn(definiteErr):
		return nil, fmt.Errorf("%w: %s", sessionmove.ErrDenied, msg.Subject)
	}
	return definite, definiteErr
}

// Request sends msg and gives its answer. A write of a move's record goes out once, as the one publish
// of a connection of its own, so a refusal of that publish is the write's own: sessionmove.ErrDenied. It
// never goes out twice, since a second copy could meet another grant after the first was stored; where
// that connection answers nothing, the write may be stored, and the outcome is no denial. Every other
// request goes out as Hub says: on the hub's connection, and a read that is safe to send twice also, or
// only, on a connection of its own.
func (h *Hub) Request(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
	header := maps.Clone(msg.Header)
	for key, values := range header {
		header[key] = slices.Clone(values)
	}
	msg = &nats.Msg{Subject: msg.Subject, Header: header, Data: slices.Clone(msg.Data)}
	return reached(h, func() (*nats.Msg, error) {
		if strings.HasPrefix(msg.Subject, recordSubject) {
			return h.recordWrite(ctx, msg)
		}
		return h.asked(ctx, msg)
	})
}

func (h *Hub) recordWrite(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
	ctx, cancel := within(ctx)
	defer cancel()
	reply, err := h.definite(ctx, msg)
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
	hub  *Hub
}

func (b bucketName) Bucket() string { return b.name }

func (b bucketName) LeaderRequest(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
	return b.hub.Request(ctx, msg)
}

func readRow[T any](ctx context.Context, h *Hub, bucket string, read func(ctx context.Context, kv bus.KeyValue) (T, error)) (T, error) {
	return read(ctx, bus.NewKeyValue(bucketName{name: bucket, hub: h}, nil, h.streams))
}
