// Package natsdial opens the NATS connection of Envoy's native session library. Connect is one dial
// over every server that the caller names and every address that each host resolves to, under one
// bound on the caller's clock. Whether and when to dial again is the caller's choice. Like natsconn
// and natsurl, it is a public package, so that a program in another module can dial with it too.
//
// # One bound
//
// nats.go bounds no dial as a whole: it looks a host up without a deadline, divides a wall-clock
// timeout over the host's addresses, and gives each server's handshake a deadline of its own. So this
// package looks the hosts up and dials their addresses itself, under one context armed on
// Options.Clock. The sockets ignore the deadlines that nats.go sets during a handshake, and the
// context's end closes them. A dial that passes its bound fails with ErrBound, and the end of the
// caller's context ends it at once.
//
// A lookup or an address's dial that ignores its context can outlive Connect. A connection that it
// still brings is closed.
//
// A server that closes early fails at once, and the dial goes on with the next server, not with the
// next address of the same host. Once a server connects, its socket alone is open.
//
// # The error
//
// A dial that connects no server fails with "could not connect to NATS at the server: <class>", or "at
// the N servers" for a list of N. The class is natsconn.ConnectionClass's of the failure, or ErrBound's
// own words. No part of a URL prints, since a URL can carry a credential and its host can be a piece of
// one. The failure stays beneath the words for errors.Is and errors.As. Where the last server refused
// the TCP connection, nats.go says nats.ErrNoServers alone, so the refusal is joined to it.
//
// # Reconnects
//
// The connection does not reconnect by itself, unless an option of the caller sets
// nats.Options.AllowReconnect. Each try of a reconnect is then bounded as the dial was, by a bound of
// its own from its start.
package natsdial

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"net"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/natsconn"
	"github.com/sjawhar/envoy/natsurl"
)

// Resolver looks a server's host up, as *net.Resolver does. It must end its lookup once ctx ends:
// ctx carries the dial's bound.
type Resolver interface {
	LookupHost(ctx context.Context, host string) (addrs []string, err error)
}

// Dialer dials one address, as *net.Dialer does. It must end its dial once ctx ends: ctx carries
// the dial's bound.
type Dialer interface {
	DialContext(ctx context.Context, network, address string) (net.Conn, error)
}

// Options are what Connect dials with. Each zero value is the real one: the wall clock
// (clock.Real), net.DefaultResolver and a zero net.Dialer.
type Options struct {
	Clock    clock.Timeouts
	Resolver Resolver
	Dialer   Dialer
	// NATS are the caller's options for the connection, applied after nats.NoReconnect and before
	// the options that the bound needs, which replace what they set: the dialer
	// (nats.SetCustomDialer; a caller's own dialer goes in Dialer), nats.SkipHostLookup, the
	// servers, RetryOnFailedConnect off, and nats.Timeout, set to the longest Duration: nats.go arms
	// each handshake deadline Timeout ahead on the wall clock and puts 2s in place of a zero Timeout,
	// so only the bound on Options.Clock ends a dial (handshake sockets ignore those deadlines too).
	NATS []nats.Option
}

// ErrBound is the failure of a dial that did not connect within its bound. Connect's error prints
// these words whole.
var ErrBound = errors.New("the dial did not connect within its bound")

// Connect dials servers, NATS server URLs, once and returns the first connection that connects, with
// opts.NATS applied to it. The bound covers every lookup, every address and every server's handshake
// together. Connect refuses a bound that is not positive, a list with no server in it, and a URL
// nats.go would read other than as written (natsurl.CheckEntries), by its position, before it dials.
func Connect(ctx context.Context, servers []string, bound time.Duration, opts Options) (*nats.Conn, error) {
	if bound <= 0 {
		return nil, fmt.Errorf("natsdial: the dial's bound is %s; it must be positive", bound)
	}
	dialled, position, why := natsurl.CheckEntries(servers)
	if why != "" {
		return nil, fmt.Errorf("natsdial: NATS server URL %d of %d cannot be read: %s", position, len(servers), why)
	}
	if len(dialled) == 0 {
		return nil, errors.New("natsdial: no NATS server URL to dial")
	}
	options := nats.GetDefaultOptions()
	options.AllowReconnect = false
	for _, option := range opts.NATS {
		if option == nil {
			continue
		}
		if err := option(&options); err != nil {
			return nil, fmt.Errorf("natsdial: a NATS option failed: %w", natsconn.ConnectionError(err))
		}
	}
	a := &attempt{
		clock: cmp.Or[clock.Timeouts](opts.Clock, clock.Real()), bound: bound, randomize: !options.NoRandomize,
		resolver: cmp.Or[Resolver](opts.Resolver, net.DefaultResolver), dialer: cmp.Or[Dialer](opts.Dialer, &net.Dialer{}),
	}
	options.Url = ""
	options.Servers = dialled
	options.SkipHostLookup = true
	options.RetryOnFailedConnect = false
	options.Timeout = math.MaxInt64
	options.CustomDialer = a
	conn, err := a.within(ctx, options)
	if err != nil {
		return nil, failure(len(dialled), err)
	}
	return conn, nil
}

func failure(servers int, err error) error {
	at := "the server"
	if servers > 1 {
		at = fmt.Sprintf("the %d servers", servers)
	}
	if !errors.Is(err, ErrBound) {
		err = natsconn.ConnectionError(err)
	}
	return fmt.Errorf("could not connect to NATS at %s: %w", at, err)
}
