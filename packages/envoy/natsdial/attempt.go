package natsdial

import (
	"context"
	"errors"
	"math/rand/v2"
	"net"
	"slices"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
)

// errAbandoned is the attempt's answer to a dial nats.go asks for once the dial was abandoned.
var errAbandoned = errors.New("natsdial: the dial was abandoned")

// attempt is the nats.CustomDialer of one dial (pass.dial). Until the dial ends it resolves and
// dials under ctx, the dial's bound, and keeps every socket it hands nats.go, so that abandon can
// close them. Once the dial has connected (keep) it serves the reconnects of the connection it
// made, each under a bound of its own; once it was abandoned (abandon) it refuses every dial, and
// closes a socket a dial in progress still returns.
type attempt struct {
	ctx       context.Context
	resolver  Resolver
	dialer    Dialer
	randomize bool
	// clock and bound arm the bound of each reconnect's dial.
	clock Clock
	bound time.Duration

	mu    sync.Mutex
	state attemptState
	open  []net.Conn
	// failed is the last error a dial of this attempt returned, which explains nats.go's
	// ErrNoServers (explained).
	failed error
}

// attemptState is where an attempt stands: dialling until the dial connects or is abandoned.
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
	state := a.state
	a.mu.Unlock()
	switch state {
	case abandoned:
		return nil, errAbandoned
	case kept:
		// A reconnect of the connection the dial returned, which nats.go makes only when the
		// caller's options allow it: the dial's own bound has ended, so it has one of its own.
		ctx, cancel := a.clock.WithTimeout(context.Background(), a.bound)
		defer cancel()
		return a.reach(ctx, network, address)
	}
	conn, err := a.reach(a.ctx, network, address)
	a.mu.Lock()
	defer a.mu.Unlock()
	if err != nil {
		a.failed = err
		return nil, err
	}
	if a.state == abandoned {
		// The dial was abandoned while this dial ran, and a dialer that ignored the bound's end
		// returned a connection after it.
		_ = conn.Close()
		return nil, errAbandoned
	}
	a.open = append(a.open, conn)
	return conn, nil
}

// reach connects to address, a host and a port: the host itself when it is an IP address, else
// each address the resolver gives for it in turn, shuffled unless the caller's options say
// nats.DontRandomize, as nats.go shuffles the addresses it resolves itself (createConn,
// nats.go:2533), until one accepts or ctx ends. It returns the last dial's error.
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
			// The resolver's slice stays as it gave it: the shuffle works on a copy.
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

// keep marks the dial connected: the sockets it handed out are the connection's now, and a later
// dial is a reconnect's.
func (a *attempt) keep() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.state = kept
	a.open = nil
}

// abandon ends the dial: it closes every socket the dial handed nats.go, which ends a handshake in
// progress, and refuses every later dial.
func (a *attempt) abandon() {
	a.mu.Lock()
	open := a.open
	a.open = nil
	a.state = abandoned
	a.mu.Unlock()
	for _, conn := range open {
		_ = conn.Close()
	}
}

// explained is err, a failed nats.Connect's error, joined with the last error this attempt's dials
// returned when err is nats.ErrNoServers: nats.go drops a refused TCP connection's error and
// reports a dial whose every server refused as that error alone (connect, nats.go:3031-3041).
func (a *attempt) explained(err error) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if errors.Is(err, nats.ErrNoServers) && a.failed != nil {
		return errors.Join(a.failed, err)
	}
	return err
}
