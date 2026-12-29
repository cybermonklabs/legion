package natsconn

import (
	"cmp"
	"context"
	"errors"
	"net"
	"slices"
	"strings"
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
// the addresses of a host name, or with the caller's own, which must leave the handshake to
// nats.go. Any other server is dialled as nats.Connect does.
func Connect(urls string, options ...nats.Option) (*nats.Conn, error) {
	return nats.Connect(urls, append(slices.Clip(options), endHandshakes)...)
}

var errOwnHandshake = errors.New("natsconn: a dialer that makes the TLS handshake itself cannot reach a wss:// server, since nats.go then never reads from the connection")

func endHandshakes(o *nats.Options) error {
	if !overTLSWebSocket(o.Url) && !slices.ContainsFunc(o.Servers, overTLSWebSocket) {
		return nil
	}
	timeout := cmp.Or(o.Timeout, nats.DefaultTimeout)
	if custom := o.CustomDialer; custom != nil {
		if own, ok := custom.(interface{ SkipTLSHandshake() bool }); ok && own.SkipTLSHandshake() {
			return errOwnHandshake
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
	return strings.HasPrefix(strings.ToLower(server), "wss://")
}

// WithHandshakeDeadline is dial with a deadline of timeout on each connection it makes. nats.go
// sets its own once the TLS handshake of a wss:// connection has ended, and clears it once the
// client is connected.
//
// nats.go never closes a wss:// connection whose TLS handshake or WebSocket upgrade failed, and
// dials the next one beside it. So until nats.go calls SetDeadline, which it does once both have
// come through, a read that fails closes the connection. A refused certificate or upgrade fails no
// read. Each of the two steps has timeout at most, so a connection that still waits three times as
// long after its dial has failed, and closes then.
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
		return &handshakeConn{Conn: conn, failed: time.AfterFunc(3*timeout, func() { _ = conn.Close() })}, nil
	}
}

type handshakeConn struct {
	net.Conn
	failed *time.Timer
}

func (c *handshakeConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	if err != nil && c.failed.Stop() {
		_ = c.Conn.Close()
	}
	return n, err
}

func (c *handshakeConn) SetDeadline(at time.Time) error {
	c.failed.Stop()
	return c.Conn.SetDeadline(at)
}
