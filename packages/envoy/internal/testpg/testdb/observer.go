package testdb

import (
	"context"
	"errors"
	"net"

	"github.com/jackc/pgx/v5/pgconn"
)

// PlaintextObserverEndpoint snapshots a TLS-free local fixture and pins localhost to its resolved loopback addresses.
// It validates the primary and every fallback before returning a dial for the original primary.
func PlaintextObserverEndpoint(ctx context.Context, config *pgconn.Config) (func(context.Context) (net.Conn, error), error) {
	if err := plaintextObserverPolicy(config); err != nil {
		return nil, err
	}
	if err := plaintextObserverHost(config.Host, config.Port); err != nil {
		return nil, err
	}
	for _, fallback := range config.Fallbacks {
		if err := plaintextObserverHost(fallback.Host, fallback.Port); err != nil {
			return nil, err
		}
	}
	config = config.Copy()
	network, addresses, err := plaintextObserverEndpoint(ctx, config, config.Host, config.Port)
	if err != nil {
		return nil, err
	}
	for _, fallback := range config.Fallbacks {
		if _, _, err := plaintextObserverEndpoint(ctx, config, fallback.Host, fallback.Port); err != nil {
			return nil, err
		}
	}
	dial := PlaintextObserverDial(config)
	return func(ctx context.Context) (net.Conn, error) {
		var firstErr error
		for _, address := range addresses {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			conn, err := dial(ctx, network, address)
			if err == nil {
				return conn, nil
			}
			if firstErr == nil {
				firstErr = err
			}
		}
		return nil, firstErr
	}, nil
}

// PlaintextObserverDial restricts raw PostgreSQL wire observers to TLS-free local fixtures.
func PlaintextObserverDial(config *pgconn.Config) pgconn.DialFunc {
	dial := config.DialFunc
	if dial == nil {
		dial = (&net.Dialer{}).DialContext
	}
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		if err := plaintextObserverPolicy(config); err != nil {
			return nil, err
		}
		if err := plaintextObserverAddress(network, address); err != nil {
			return nil, err
		}
		return dial(ctx, network, address)
	}
}

func plaintextObserverPolicy(config *pgconn.Config) error {
	if config.TLSConfig != nil {
		return errors.New("a raw PostgreSQL wire observer requires a separate local fixture with sslmode=disable")
	}
	for _, fallback := range config.Fallbacks {
		if fallback.TLSConfig != nil {
			return errors.New("a raw PostgreSQL wire observer refuses a TLS-configured fallback; use a separate local fixture with sslmode=disable")
		}
	}
	return nil
}

func plaintextObserverAddress(network, address string) error {
	if network == "unix" {
		return nil
	}
	host, _, err := net.SplitHostPort(address)
	if err != nil || !net.ParseIP(host).IsLoopback() || (network != "tcp" && network != "tcp4" && network != "tcp6") {
		return errors.New("a raw PostgreSQL wire observer requires a loopback TCP or Unix-socket fixture")
	}
	return nil
}

func plaintextObserverHost(host string, port uint16) error {
	if host == "localhost" {
		return nil
	}
	return plaintextObserverAddress(pgconn.NetworkAddress(host, port))
}

func plaintextObserverEndpoint(ctx context.Context, config *pgconn.Config, host string, port uint16) (string, []string, error) {
	network, address := pgconn.NetworkAddress(host, port)
	if network != "unix" && host == "localhost" {
		hosts, err := config.LookupFunc(ctx, host)
		if err != nil {
			return "", nil, err
		}
		if len(hosts) == 0 {
			return "", nil, errors.New("a raw PostgreSQL wire observer requires localhost to resolve to loopback addresses")
		}
		_, resolvedPort, _ := net.SplitHostPort(address)
		addresses := make([]string, len(hosts))
		for i, host := range hosts {
			address := net.JoinHostPort(host, resolvedPort)
			if err := plaintextObserverAddress(network, address); err != nil {
				return "", nil, err
			}
			addresses[i] = address
		}
		return network, addresses, nil
	}
	if err := plaintextObserverAddress(network, address); err != nil {
		return "", nil, err
	}
	return network, []string{address}, nil
}
