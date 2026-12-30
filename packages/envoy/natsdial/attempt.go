package natsdial

import (
	"cmp"
	"context"
	"errors"
	"math/rand/v2"
	"net"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
)

var errAbandoned = errors.New("natsdial: the dial was abandoned")

type attempt struct {
	ctx       context.Context
	resolver  Resolver
	dialer    Dialer
	randomize bool
	clock     clock.Timeouts
	bound     time.Duration

	mu     sync.Mutex
	state  attemptState
	open   *handshakeConn
	failed error
}

type attemptState int

const (
	dialling attemptState = iota
	kept
	abandoned
)

var _ nats.CustomDialer = (*attempt)(nil)

// Dial is the dial nats.go asks for each server it tries, address being the host and port the
// server's URL names (SkipHostLookup).
func (a *attempt) Dial(network, address string) (net.Conn, error) {
	a.mu.Lock()
	if a.state == abandoned {
		a.mu.Unlock()
		return nil, errAbandoned
	}
	initial := a.state == dialling
	previous := a.open
	a.open = nil
	a.mu.Unlock()
	if previous != nil {
		_ = previous.Close()
	}
	ctx := a.ctx
	var cancel context.CancelFunc
	if !initial {
		ctx, cancel = a.clock.WithTimeout(context.Background(), a.bound)
	}
	conn, err := a.reach(ctx, network, address)
	if err != nil {
		ctxErr := ctx.Err()
		if cancel != nil {
			cancel()
		}
		a.mu.Lock()
		a.failed = err
		a.mu.Unlock()
		if !initial && errors.Is(ctxErr, context.DeadlineExceeded) {
			return nil, ErrBound
		}
		return nil, err
	}
	wrapped := &handshakeConn{Conn: conn, attempt: a, ctx: ctx, cancel: cancel, initial: initial}
	a.mu.Lock()
	if a.state == abandoned {
		a.mu.Unlock()
		_ = wrapped.Close()
		return nil, errAbandoned
	}
	if err := ctx.Err(); err != nil {
		a.mu.Unlock()
		_ = wrapped.Close()
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, ErrBound
		}
		return nil, err
	}
	wrapped.mu.Lock()
	wrapped.stop = context.AfterFunc(ctx, func() { _ = wrapped.Close() })
	wrapped.mu.Unlock()
	a.open = wrapped
	a.mu.Unlock()
	return wrapped, nil
}

func (a *attempt) reach(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	addrs := []string{host}
	if net.ParseIP(host) == nil {
		resolved, err := a.resolver.LookupHost(ctx, host)
		if err != nil {
			return nil, err
		}
		if len(resolved) == 0 {
			return nil, &net.DNSError{Err: "no address for the host", Name: host, IsNotFound: true}
		}
		addrs = resolved
		if a.randomize {
			addrs = slices.Clone(resolved)
			rand.Shuffle(len(addrs), func(i, j int) { addrs[i], addrs[j] = addrs[j], addrs[i] })
		}
	}
	var last error
	for _, addr := range addrs {
		conn, err := a.dialer.DialContext(ctx, network, net.JoinHostPort(addr, port))
		if err == nil {
			return conn, nil
		}
		last = err
		if ctx.Err() != nil {
			break
		}
	}
	return nil, last
}

func (a *attempt) keep() {
	a.mu.Lock()
	if a.state == dialling {
		a.state = kept
	}
	a.mu.Unlock()
}

func (a *attempt) clearOpen(conn *handshakeConn) {
	a.mu.Lock()
	if a.open == conn {
		a.open = nil
	}
	a.mu.Unlock()
}

func (a *attempt) within(ctx context.Context, options nats.Options) (*nats.Conn, error) {
	bounded, cancel := a.clock.WithTimeout(ctx, a.bound)
	defer cancel()
	a.ctx = bounded
	type connected struct {
		conn *nats.Conn
		err  error
	}
	done := make(chan connected, 1)
	go func() {
		conn, err := a.connect(options)
		done <- connected{conn: conn, err: err}
	}()
	select {
	case got := <-done:
		if got.err != nil {
			a.abandon()
			return nil, cmp.Or(ctx.Err(), a.explained(got.err))
		}
		a.keep()
		return got.conn, nil
	case <-bounded.Done():
		a.abandon()
		go func() {
			if late := <-done; late.conn != nil {
				late.conn.Close()
			}
		}()
		return nil, cmp.Or(ctx.Err(), ErrBound)
	}
}

func (a *attempt) connect(options nats.Options) (*nats.Conn, error) {
	callerConnected := options.ConnectedCB
	options.ConnectedCB = func(conn *nats.Conn) {
		a.keep()
		if callerConnected != nil {
			callerConnected(conn)
		}
	}
	return options.Connect()
}

func (a *attempt) abandon() {
	a.mu.Lock()
	open := a.open
	a.open = nil
	a.state = abandoned
	a.mu.Unlock()
	if open != nil {
		_ = open.Close()
	}
}

const (
	connHandshaking uint32 = iota
	connPostHandshakeInitial
	connSteady
)

type handshakeConn struct {
	net.Conn
	attempt *attempt
	ctx     context.Context
	cancel  context.CancelFunc
	initial bool
	phase   atomic.Uint32

	mu     sync.Mutex
	stop   func() bool
	closed bool
}

func (c *handshakeConn) Read(p []byte) (int, error) {
	phase := c.phase.Load()
	if phase == connSteady {
		return c.Conn.Read(p)
	}
	if phase == connPostHandshakeInitial {
		if c.phase.CompareAndSwap(connPostHandshakeInitial, connSteady) {
			c.attempt.keep()
		}
		return c.Conn.Read(p)
	}
	n, err := c.Conn.Read(p)
	return n, c.handshakeError(err)
}

func (c *handshakeConn) Write(p []byte) (int, error) {
	if c.phase.Load() != connHandshaking {
		return c.Conn.Write(p)
	}
	n, err := c.Conn.Write(p)
	return n, c.handshakeError(err)
}

func (c *handshakeConn) handshakeError(err error) error {
	if err != nil && c.phase.Load() == connHandshaking && errors.Is(c.ctx.Err(), context.DeadlineExceeded) {
		return ErrBound
	}
	return err
}

func (c *handshakeConn) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	stop, cancel := c.stop, c.cancel
	c.stop, c.cancel = nil, nil
	c.mu.Unlock()
	if stop != nil {
		stop()
	}
	c.attempt.clearOpen(c)
	if cancel != nil {
		cancel()
	}
	return c.Conn.Close()
}

func (c *handshakeConn) SetDeadline(at time.Time) error {
	if c.phase.Load() != connHandshaking {
		return c.Conn.SetDeadline(at)
	}
	if !at.IsZero() {
		return nil
	}
	c.mu.Lock()
	if c.phase.Load() != connHandshaking {
		c.mu.Unlock()
		return c.Conn.SetDeadline(at)
	}
	next := connSteady
	if c.initial {
		next = connPostHandshakeInitial
	}
	c.phase.Store(next)
	stop, cancel := c.stop, c.cancel
	c.stop, c.cancel = nil, nil
	c.mu.Unlock()
	if stop != nil {
		stop()
	}
	c.attempt.clearOpen(c)
	if cancel != nil {
		cancel()
	}
	return nil
}

func (c *handshakeConn) SetReadDeadline(at time.Time) error {
	if c.phase.Load() == connHandshaking {
		return nil
	}
	return c.Conn.SetReadDeadline(at)
}

func (c *handshakeConn) SetWriteDeadline(at time.Time) error {
	if c.phase.Load() == connHandshaking {
		return nil
	}
	return c.Conn.SetWriteDeadline(at)
}

func (a *attempt) explained(err error) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if errors.Is(err, nats.ErrNoServers) && a.failed != nil {
		return errors.Join(a.failed, err)
	}
	return err
}
