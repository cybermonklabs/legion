// Package natsdial opens the NATS connection of Envoy's native session library: a pass of dials,
// each one nats.Connect over every server URL the caller names and every address each host
// resolves to, under one bound on the caller's clock; a dial is made again within the pass's budget
// after a failure that dialling again can cure, and the pass fails with an error that names NATS,
// and the servers by their count alone. Like natsconn and natsurl, it is a public package, so a
// caller in another module, which Go's internal rule keeps out of this module's internal packages,
// can dial with it too.
//
// # One bound per dial
//
// nats.go bounds no two steps of a dial together (nats.go v1.55.0): it resolves a server's host
// with net.LookupHost, which takes no deadline, unless SkipHostLookup is set (createConn,
// nats.go:2508); it splits its Dialer's Timeout over the addresses it resolved (nats.go:2526); and
// it sets a fresh deadline of its Timeout, on the wall clock, on each server's handshake
// (processConnectInit, nats.go:2944). So a dial over two servers whose hosts resolve to two
// addresses each can take a lookup with no end, then its Timeout again for each server.
//
// A dial here is one nats.Connect whose CustomDialer is this package's (createConn uses it in
// place of its own dialer, nats.go:2522), with SkipHostLookup set, so that nats.go hands it the
// host and port a URL names and it resolves the host through Options.Resolver itself. The dial's
// bound is a context armed on Options.Clock as the dial starts: every lookup and every address's
// dial runs under it, and when it ends Connect closes every socket the dial handed nats.go, which
// ends a handshake nats.go reads under its connection lock, and returns ErrBound at once. A
// lookup or dial that ignores its context, and the nats.Connect still running when the dial was
// abandoned, end on their own goroutine: a connection made after the abandonment is closed, never
// returned. nats.go's Timeout is set to the plan's DialBound, so its own deadline on a handshake
// never comes before the bound does, and the bound is never that deadline: a test that drives a
// clocktest.Fake sees the dial end at the move that reaches the bound, and not before.
//
// A server that closes the connection during its handshake, after its INFO and before its PONG
// among other moments, fails it with the read's error at once, and nats.go moves on to the next
// server in the same dial (connect, nats.go:3007): nothing waits for the bound. nats.go dials a
// host's addresses until one accepts the TCP connection, then handshakes on that one alone, and so
// does this package's dialer: a handshake that fails moves the dial on to the next server, not to
// that host's next address.
//
// # The pass
//
// Connect is one pass: it dials, and after a failure that dialling again can cure (curable) it
// waits Plan.RedialWait on the clock and dials again, all of it inside Plan.PassBudget, measured on
// the clock from the pass's start. A dial starts only while budget is left, and its bound is the
// lower of Plan.DialBound and the budget left. A failure dialling again cannot cure, and the end of
// the caller's context, end the pass at once, and so does a failure after which no budget would be
// left once the wait was over.
//
// # The error
//
// A pass that connects no server fails with "could not connect to NATS at the server: <class>", or
// "the N servers" for a list of N: the class is natsconn.ConnectionClass's of the last failure, or
// ErrBound's own words for a dial that passed its bound. No part of a URL prints, since a URL can
// carry a credential and its host can be a piece of one (natsconn.ConnectionClass). The failure
// stays beneath the words for errors.Is and errors.As (natsconn.ConnectionError). nats.go reports a
// dial whose every server refused the TCP connection as nats.ErrNoServers alone (connect,
// nats.go:3031-3041), so the pass joins it with the last error this package's dialer saw, the
// refusal, which names the class and decides that dialling again can cure it.
//
// # Reconnects
//
// The connection Connect returns does not reconnect by itself: AllowReconnect is off, as
// nats.NoReconnect sets it, before the caller's options apply, so a connection that loses its
// server closes, and its owner recovers on its own period. A caller option that sets
// nats.Options.AllowReconnect has nats.go reconnect it instead (nats.go has no stock option that
// sets it, and a nats.Option is a func(*nats.Options) error); each reconnect then dials through
// this package's dialer under a DialBound of its own on the clock, and nats.go bounds its
// handshake by its Timeout, DialBound.
package natsdial

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"syscall"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/natsconn"
	"github.com/sjawhar/envoy/natsurl"
)

// Plan is how long a pass may dial: the bound of each dial, the budget of the whole pass, and the
// wait between a failed dial and the next.
type Plan struct {
	// DialBound bounds one dial: every lookup, every TCP dial and the NATS handshake of every
	// server it tries, together. It must be positive.
	DialBound time.Duration
	// PassBudget bounds the whole pass, every dial and every wait in it, from the pass's start. It
	// must be at least DialBound, so a pass's first dial has its whole bound.
	PassBudget time.Duration
	// RedialWait is the wait after a dial whose failure dialling again can cure, before the next
	// dial. It must be positive: a server that refuses at once would otherwise be dialled as fast as
	// it refuses for the whole budget. A wait at least as long as PassBudget makes a pass of one dial.
	RedialWait time.Duration
}

// check refuses a plan whose bounds Connect cannot keep.
func (p Plan) check() error {
	switch {
	case p.DialBound <= 0:
		return fmt.Errorf("natsdial: the plan's DialBound is %s; it must be positive", p.DialBound)
	case p.PassBudget < p.DialBound:
		return fmt.Errorf("natsdial: the plan's PassBudget is %s, less than its DialBound of %s", p.PassBudget, p.DialBound)
	case p.RedialWait <= 0:
		return fmt.Errorf("natsdial: the plan's RedialWait is %s; it must be positive", p.RedialWait)
	}
	return nil
}

// Clock is the part of the module's clock (internal/clock) a pass reads and waits on, with that
// interface's signatures, so its Real and a test's clocktest.Fake both fit: Now reads the pass's
// budget, Sleep waits between two dials, and WithTimeout arms each dial's bound.
type Clock interface {
	Now() time.Time
	Sleep(ctx context.Context, d time.Duration) error
	WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc)
}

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

// Options are what a pass dials with. Each zero value is the real one: the wall clock
// (clock.Real), net.DefaultResolver and a zero net.Dialer.
type Options struct {
	Clock    Clock
	Resolver Resolver
	Dialer   Dialer
	// NATS are the caller's options for the connection, applied after nats.NoReconnect and before
	// the options a dial's bound needs, which replace what they set: the dialer
	// (nats.SetCustomDialer; a caller's own dialer goes in Dialer), nats.SkipHostLookup, the
	// servers, RetryOnFailedConnect off, and nats.Timeout, set to the plan's DialBound.
	NATS []nats.Option
}

// ErrBound is the failure of a dial that did not connect within its bound: this package's words,
// which the pass's error prints whole, and a failure dialling again can cure.
var ErrBound = errors.New("the dial did not connect within its bound")

// Connect dials servers, NATS server URLs, as plan says (the package's doc), and returns the first
// connection that connects, with opts.NATS applied to it. It refuses a plan whose bounds it cannot
// keep, a list with no server in it, and a URL nats.go would read other than as written
// (natsurl.CheckEntries), by its position, before it dials.
func Connect(ctx context.Context, servers []string, plan Plan, opts Options) (*nats.Conn, error) {
	if err := plan.check(); err != nil {
		return nil, err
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
	options.Url = ""
	options.Servers = dialled
	options.SkipHostLookup = true
	options.RetryOnFailedConnect = false
	options.Timeout = plan.DialBound
	p := pass{plan: plan, options: options, servers: len(dialled), clock: opts.Clock, resolver: opts.Resolver, dialer: opts.Dialer}
	if p.clock == nil {
		p.clock = clock.Real()
	}
	if p.resolver == nil {
		p.resolver = net.DefaultResolver
	}
	if p.dialer == nil {
		p.dialer = &net.Dialer{}
	}
	return p.run(ctx)
}

// pass is one Connect's dials: the plan, the nats.Options every dial starts from, and how many
// servers they name.
type pass struct {
	plan     Plan
	options  nats.Options
	servers  int
	clock    Clock
	resolver Resolver
	dialer   Dialer
}

// run dials until a dial connects, the budget leaves no room for another, a failure dialling again
// cannot cure comes, or ctx ends.
func (p pass) run(ctx context.Context) (*nats.Conn, error) {
	end := p.clock.Now().Add(p.plan.PassBudget)
	for {
		if err := ctx.Err(); err != nil {
			return nil, p.failure(err)
		}
		conn, err := p.dial(ctx, min(p.plan.DialBound, end.Sub(p.clock.Now())))
		if err == nil {
			return conn, nil
		}
		if ctx.Err() != nil {
			return nil, p.failure(ctx.Err())
		}
		if !curable(err) || end.Sub(p.clock.Now()) <= p.plan.RedialWait {
			return nil, p.failure(err)
		}
		if waited := p.clock.Sleep(ctx, p.plan.RedialWait); waited != nil {
			return nil, p.failure(waited)
		}
		if end.Sub(p.clock.Now()) <= 0 {
			// The wait ran past what the budget left, as a wait on the wall clock can: a dial
			// starts only while budget is left.
			return nil, p.failure(err)
		}
	}
}

// connected is what one nats.Connect returned.
type connected struct {
	conn *nats.Conn
	err  error
}

// dial is one dial under bound: nats.Connect through an attempt of its own, on a goroutine of its
// own so that the bound, or the end of ctx, abandons it at once.
func (p pass) dial(ctx context.Context, bound time.Duration) (*nats.Conn, error) {
	bounded, cancel := p.clock.WithTimeout(ctx, bound)
	defer cancel()
	a := &attempt{ctx: bounded, resolver: p.resolver, dialer: p.dialer, randomize: !p.options.NoRandomize, clock: p.clock, bound: p.plan.DialBound}
	options := p.options
	options.CustomDialer = a
	done := make(chan connected, 1)
	go func() {
		conn, err := options.Connect()
		done <- connected{conn: conn, err: err}
	}()
	select {
	case result := <-done:
		if result.err != nil {
			// A socket nats.go dropped without closing it (a websocket handshake that failed
			// leaves one) closes here too.
			a.abandon()
			return nil, a.explained(result.err)
		}
		a.keep()
		return result.conn, nil
	case <-bounded.Done():
		a.abandon()
		go closeLate(done)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return nil, ErrBound
	}
}

// closeLate closes the connection an abandoned dial's nats.Connect still returns.
func closeLate(done <-chan connected) {
	if result := <-done; result.conn != nil {
		result.conn.Close()
	}
}

// failure is the pass's error for its last failure, err: NATS, the servers by their count, and
// err's class (the package's doc), with err beneath it.
func (p pass) failure(err error) error {
	at := "the server"
	if p.servers > 1 {
		at = fmt.Sprintf("the %d servers", p.servers)
	}
	if !errors.Is(err, ErrBound) {
		err = natsconn.ConnectionError(err)
	}
	return fmt.Errorf("could not connect to NATS at %s: %w", at, err)
}

// curable reports whether dialling again can cure err, a dial's failure: a dial that passed its
// bound; a failure of the network under the connection, which the next dial may not meet - a
// lookup's, a failed call of the system's on the socket (refused, reset, unreachable), the server's
// close (EOF), a time out. A TLS failure is not, whatever failed beneath it, and nor is anything
// else: a refusal the server sent (an authorization violation, an expired credential), an error of
// the client's own options or credential, a URL nats.go refuses, a protocol error, each of which
// the next dial meets again.
func curable(err error) bool {
	if errors.Is(err, ErrBound) {
		return true
	}
	if errors.Is(err, nats.ErrTLS) {
		return false
	}
	var dns *net.DNSError
	var errno syscall.Errno
	var timeout interface{ Timeout() bool }
	switch {
	case errors.As(err, &dns), errors.As(err, &errno):
		return true
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return true
	case errors.As(err, &timeout) && timeout.Timeout():
		return true
	}
	return false
}
