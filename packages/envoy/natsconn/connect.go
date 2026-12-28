package natsconn

import (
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
// the addresses of a host name. Any other server is dialled as nats.Connect does.
func Connect(urls string, options ...nats.Option) (*nats.Conn, error) {
	return nats.Connect(urls, append(slices.Clip(options), func(o *nats.Options) error {
		if slices.ContainsFunc(o.Servers, func(server string) bool { return strings.HasPrefix(strings.ToLower(server), "wss://") }) {
			o.CustomDialer = WithHandshakeDeadline((&net.Dialer{Timeout: o.Timeout}).DialContext, o.Timeout)
			o.SkipHostLookup = true
		}
		return nil
	})...)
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
