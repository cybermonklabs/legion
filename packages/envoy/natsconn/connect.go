package natsconn

import (
	"cmp"
	"context"
	"net"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
)

type DialFunc func(ctx context.Context, network, address string) (net.Conn, error)

func (d DialFunc) Dial(network, address string) (net.Conn, error) {
	return d(context.Background(), network, address)
}

// Connect is nats.Connect whose connect timeout also ends a TLS handshake that a wss:// server
// never answers, at the first connect and at each reconnect: nats.go waits for that one without
// end. A wss:// server is dialled with a dialer of this package, which shares the timeout between
// the addresses of a host name, or with the caller's own. Any other server is dialled as
// nats.Connect does.
func Connect(urls string, options ...nats.Option) (*nats.Conn, error) {
	return nats.Connect(urls, append(slices.Clip(options), endHandshakes)...)
}

func endHandshakes(o *nats.Options) error {
	if !overTLSWebSocket(o.Url) && !slices.ContainsFunc(o.Servers, overTLSWebSocket) {
		return nil
	}
	timeout := cmp.Or(o.Timeout, nats.DefaultTimeout)
	if custom := o.CustomDialer; custom != nil {
		// nats.go makes no handshake on the connections of a dialer that says it does its own.
		if own, ok := custom.(interface{ SkipTLSHandshake() bool }); ok && own.SkipTLSHandshake() {
			return nil
		}
		o.CustomDialer = WithHandshakeDeadline(func(_ context.Context, network, address string) (net.Conn, error) {
			return custom.Dial(network, address)
		}, timeout)
		return nil
	}
	dialer := cmp.Or(o.Dialer, &net.Dialer{Timeout: timeout})
	o.CustomDialer = WithHandshakeDeadline(dialer.DialContext, timeout)
	o.SkipHostLookup = true
	return nil
}

func overTLSWebSocket(server string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(server)), "wss://")
}

// WithHandshakeDeadline is dial with a deadline of timeout on each connection it makes. nats.go
// sets its own once the TLS handshake of a wss:// connection has ended, and clears it once the
// client is connected.
//
// nats.go never closes a wss:// connection whose TLS handshake or WebSocket upgrade failed, and
// dials its next one beside it. So the connection closes by itself once timeout has passed since
// the dial, or since nats.go last set its read deadline, which it does around the upgrade. The
// first SetDeadline ends that for good: nats.go calls it when both have come through, and closes
// the connection itself from then on.
func WithHandshakeDeadline(dial DialFunc, timeout time.Duration) DialFunc {
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		conn, err := dial(ctx, network, address)
		if err != nil {
			return nil, err
		}
		if err := conn.SetDeadline(time.Now().Add(timeout)); err != nil {
			_ = conn.Close()
			return nil, err
		}
		handshake := &handshakeConn{Conn: conn, timeout: timeout}
		handshake.expiry = time.AfterFunc(timeout, func() {
			handshake.expired.Store(true)
			_ = conn.Close()
		})
		return handshake, nil
	}
}

type handshakeConn struct {
	net.Conn
	timeout time.Duration
	expiry  *time.Timer
	expired atomic.Bool
}

func (c *handshakeConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	if err != nil && c.expired.Load() {
		err = os.ErrDeadlineExceeded
	}
	return n, err
}

func (c *handshakeConn) SetReadDeadline(at time.Time) error {
	if c.expiry.Stop() {
		c.expiry.Reset(c.timeout)
	}
	return c.Conn.SetReadDeadline(at)
}

func (c *handshakeConn) SetDeadline(at time.Time) error {
	c.expiry.Stop()
	return c.Conn.SetDeadline(at)
}
