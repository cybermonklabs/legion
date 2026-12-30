package testdb

import (
	"context"
	"errors"
	"net"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

const plaintextObserverLookupBound = 5 * time.Second

// PlaintextPeer is one approved destination of a local plaintext fixture.
type PlaintextPeer struct {
	Network string
	Address string
}

// PlaintextEndpoint holds the peers and lookup answers of one original fixture, validated before any dial.
type PlaintextEndpoint struct {
	primary []PlaintextPeer
	peers   map[PlaintextPeer]struct{}
	lookups map[string][]string
	dial    pgconn.DialFunc
}

// PlaintextObserverEndpoint snapshots a TLS-free local fixture: it refuses the primary, any fallback
// and any resolution that is protected or not local before it dials anything, and pins what it approved.
// A later change to the given config, such as the proxy's rewrite of the host it carries, does not reach it.
func PlaintextObserverEndpoint(ctx context.Context, config *pgconn.Config) (*PlaintextEndpoint, error) {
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
	lookup := config.LookupFunc
	if lookup == nil {
		lookup = net.DefaultResolver.LookupHost
	}
	bound := config.ConnectTimeout
	if bound <= 0 {
		bound = plaintextObserverLookupBound
	}
	ctx, cancel := context.WithTimeout(ctx, bound)
	defer cancel()
	endpoint := &PlaintextEndpoint{
		peers:   make(map[PlaintextPeer]struct{}),
		lookups: make(map[string][]string),
		dial:    config.DialFunc,
	}
	if endpoint.dial == nil {
		endpoint.dial = (&net.Dialer{}).DialContext
	}
	primary, err := endpoint.approve(ctx, lookup, config.Host, config.Port)
	if err != nil {
		return nil, err
	}
	endpoint.primary = primary
	for _, fallback := range config.Fallbacks {
		if _, err := endpoint.approve(ctx, lookup, fallback.Host, fallback.Port); err != nil {
			return nil, err
		}
	}
	return endpoint, nil
}

// Dial connects to the original primary's approved addresses in order and returns the peer it reached.
func (endpoint *PlaintextEndpoint) Dial(ctx context.Context) (net.Conn, PlaintextPeer, error) {
	var first error
	for _, candidate := range endpoint.primary {
		conn, peer, err := endpoint.dialApproved(ctx, candidate)
		if err == nil {
			return conn, peer, nil
		}
		if first == nil {
			first = err
		}
		if err := ctx.Err(); err != nil {
			return nil, PlaintextPeer{}, err
		}
	}
	return nil, PlaintextPeer{}, first
}

// DialPeer connects to that approved peer alone; it never restarts the primary's address list.
func (endpoint *PlaintextEndpoint) DialPeer(ctx context.Context, peer PlaintextPeer) (net.Conn, error) {
	conn, reached, err := endpoint.dialApproved(ctx, peer)
	if err != nil {
		return nil, err
	}
	if reached != plaintextObserverPeer(peer) {
		conn.Close()
		return nil, errors.New("a raw PostgreSQL wire observer reached a peer other than the one it was given")
	}
	return conn, nil
}

// Lookup answers with the resolution this endpoint approved, and refuses every other host.
// pgx looks up a numeric host too, so each approved address answers itself.
func (endpoint *PlaintextEndpoint) Lookup(_ context.Context, host string) ([]string, error) {
	hosts, ok := endpoint.lookups[host]
	if !ok {
		return nil, errors.New("a raw PostgreSQL wire observer refuses a host its original fixture did not approve")
	}
	return slices.Clone(hosts), nil
}

// PlaintextObserverDial restricts raw PostgreSQL wire observers to TLS-free local fixtures.
// It also replaces the config's LookupFunc with the pinned answers of the snapshot it takes of the
// config as it is given, so a pool resolves and dials only what the whole original fixture approved.
// Both callbacks read the live TLS policy again and refuse the whole fixture once validation has failed.
//
// An observer wraps the socket because pgconn.ExecBatch writes past Frontend.Trace. Under TLS that
// socket carries ciphertext, and a wrapper above TLS is no way out, since pgx reads the concrete
// *tls.Conn for SCRAM channel binding, so the observer needs a fixture without TLS.
func PlaintextObserverDial(config *pgconn.Config) pgconn.DialFunc {
	original := config.Copy()
	var mu sync.Mutex
	var endpoint *PlaintextEndpoint
	var refused error
	prepare := func(ctx context.Context) (*PlaintextEndpoint, error) {
		if err := plaintextObserverPolicy(config); err != nil {
			return nil, err
		}
		mu.Lock()
		defer mu.Unlock()
		switch {
		case endpoint != nil:
			return endpoint, nil
		case refused != nil:
			return nil, refused
		}
		prepared, err := PlaintextObserverEndpoint(ctx, original)
		if err != nil {
			if ctx.Err() == nil {
				refused = err
			}
			return nil, err
		}
		endpoint = prepared
		return endpoint, nil
	}
	config.LookupFunc = func(ctx context.Context, host string) ([]string, error) {
		endpoint, err := prepare(ctx)
		if err != nil {
			return nil, err
		}
		return endpoint.Lookup(ctx, host)
	}
	return func(ctx context.Context, network, address string) (net.Conn, error) {
		endpoint, err := prepare(ctx)
		if err != nil {
			return nil, err
		}
		return endpoint.DialPeer(ctx, PlaintextPeer{Network: network, Address: address})
	}
}

func (endpoint *PlaintextEndpoint) approve(ctx context.Context, lookup pgconn.LookupFunc, host string, port uint16) ([]PlaintextPeer, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if network, address := pgconn.NetworkAddress(host, port); network == "unix" {
		peer := PlaintextPeer{Network: network, Address: address}
		endpoint.peers[peer] = struct{}{}
		return []PlaintextPeer{peer}, nil
	}
	hosts, approved := endpoint.lookups[host]
	if !approved {
		hosts = []string{host}
		if host == "localhost" {
			resolved, err := lookup(ctx, host)
			if err != nil {
				return nil, err
			}
			hosts = slices.Clone(resolved)
		}
		if len(hosts) == 0 {
			return nil, errors.New("a raw PostgreSQL wire observer requires localhost to resolve to loopback addresses")
		}
		for _, resolved := range hosts {
			if !net.ParseIP(resolved).IsLoopback() {
				return nil, errors.New("a raw PostgreSQL wire observer requires every resolution of its fixture to be a loopback address")
			}
			endpoint.lookups[resolved] = []string{resolved}
		}
		endpoint.lookups[host] = hosts
	}
	peers := make([]PlaintextPeer, len(hosts))
	for i, resolved := range hosts {
		network, address := pgconn.NetworkAddress(resolved, port)
		peers[i] = plaintextObserverPeer(PlaintextPeer{Network: network, Address: address})
		endpoint.peers[peers[i]] = struct{}{}
	}
	return peers, nil
}

func (endpoint *PlaintextEndpoint) dialApproved(ctx context.Context, peer PlaintextPeer) (net.Conn, PlaintextPeer, error) {
	if err := ctx.Err(); err != nil {
		return nil, PlaintextPeer{}, err
	}
	if err := plaintextObserverAddress(peer.Network, peer.Address); err != nil {
		return nil, PlaintextPeer{}, err
	}
	approved := plaintextObserverPeer(peer)
	if _, ok := endpoint.peers[approved]; !ok {
		return nil, PlaintextPeer{}, errors.New("a raw PostgreSQL wire observer refuses a peer its original fixture did not approve")
	}
	conn, err := endpoint.dial(ctx, peer.Network, peer.Address)
	if err != nil {
		return nil, PlaintextPeer{}, err
	}
	reached, err := endpoint.reached(conn, approved)
	if err != nil {
		conn.Close()
		return nil, PlaintextPeer{}, err
	}
	return conn, reached, nil
}

func (endpoint *PlaintextEndpoint) reached(conn net.Conn, approved PlaintextPeer) (PlaintextPeer, error) {
	remote := conn.RemoteAddr()
	if remote == nil {
		return PlaintextPeer{}, errors.New("a raw PostgreSQL wire observer refuses a connection that names no peer")
	}
	if approved.Network == "unix" && remote.Network() == "unix" {
		return approved, nil
	}
	reached := plaintextObserverPeer(PlaintextPeer{Network: remote.Network(), Address: remote.String()})
	if _, ok := endpoint.peers[reached]; !ok || plaintextObserverAddress(reached.Network, reached.Address) != nil {
		return PlaintextPeer{}, errors.New("a raw PostgreSQL wire observer reached a peer its original fixture did not approve")
	}
	return reached, nil
}

func plaintextObserverPeer(peer PlaintextPeer) PlaintextPeer {
	host, port, err := net.SplitHostPort(peer.Address)
	if err != nil || (peer.Network != "tcp" && peer.Network != "tcp4" && peer.Network != "tcp6") {
		return peer
	}
	return PlaintextPeer{Network: "tcp", Address: net.JoinHostPort(net.ParseIP(host).String(), port)}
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
	if network == "unix" && filepath.IsAbs(address) {
		return nil
	}
	host, _, err := net.SplitHostPort(address)
	if err != nil || !net.ParseIP(host).IsLoopback() || (network != "tcp" && network != "tcp4" && network != "tcp6") {
		return errors.New("a raw PostgreSQL wire observer requires a loopback TCP or absolute Unix-socket fixture")
	}
	return nil
}

func plaintextObserverHost(host string, port uint16) error {
	if host == "localhost" {
		return nil
	}
	return plaintextObserverAddress(pgconn.NetworkAddress(host, port))
}
