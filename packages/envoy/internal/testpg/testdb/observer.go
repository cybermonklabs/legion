package testdb

import (
	"context"
	"errors"
	"net"

	"github.com/jackc/pgx/v5/pgconn"
)

// PlaintextObserverDial restricts raw PostgreSQL wire observers to TLS-free local fixtures.
func PlaintextObserverDial(config *pgconn.Config) pgconn.DialFunc {
	dial := config.DialFunc
	if dial == nil {
		dial = (&net.Dialer{}).DialContext
	}
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		if config.TLSConfig != nil {
			return nil, errors.New("a raw PostgreSQL wire observer requires a separate local fixture with sslmode=disable")
		}
		for _, fallback := range config.Fallbacks {
			if fallback.TLSConfig != nil {
				return nil, errors.New("a raw PostgreSQL wire observer refuses a TLS-configured fallback; use a separate local fixture with sslmode=disable")
			}
		}
		if network == "unix" {
			return dial(ctx, network, address)
		}
		host, _, err := net.SplitHostPort(address)
		if err != nil || !net.ParseIP(host).IsLoopback() || (network != "tcp" && network != "tcp4" && network != "tcp6") {
			return nil, errors.New("a raw PostgreSQL wire observer requires a loopback TCP or Unix-socket fixture")
		}
		return dial(ctx, network, address)
	}
}
