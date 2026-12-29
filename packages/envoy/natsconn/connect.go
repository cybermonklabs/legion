package natsconn

import (
	"cmp"
	"context"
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
		return conn, nil
	}
}
