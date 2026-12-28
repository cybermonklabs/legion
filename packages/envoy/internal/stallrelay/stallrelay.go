//go:build unix

// Package stallrelay is a relay in front of a NATS server that can stall the connections it
// relays as a link that has stalled does (Relay). It holds no test's state, so a test kit
// (internal/testnats's StallRelay) and a harness that runs outside a test both drive it.
package stallrelay

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"slices"
	"sync"
	"syscall"

	"github.com/sjawhar/envoy/internal/natsstream"
)

// Relay relays each TCP connection a client makes to a NATS server, and reads what the client
// sends through a socket whose receive buffer is the smallest the kernel allows (about a kilobyte of
// window on loopback). Stall stops it reading what the clients of the connections it relays now send:
// once the relay's window is full, everything those clients write stays in their own kernel send
// queues, unacknowledged, where nothing in user space has read it, as on a link that has stalled.
// What the server sends a stalled connection is read and dropped from then on, so a client's kernel
// is never handed bytes for a socket it has closed, which it would answer with a reset of its own.
// Connections the clients make after Stall are relayed as usual. Move reads the stalled connections
// again: a socket its client closed normally then sends everything its kernel still held, and one it
// reset sends nothing more. A stalled connection is for a client that gives it up; Move does not
// make it whole again. Freeze stalls a connection the client keeps: it holds what the server sends
// rather than dropping it, so after Move the connection carries on, both ways, as a link that
// recovered does.
//
// The relay forwards to the server only whole operations. It reads the client's stream as the
// server's parser reads it (natsstream.Stream), and keeps the bytes of an operation it has not read to
// its end until the rest comes. So a stall that stops the relay's reader part-way through an
// operation, such as a large PUB, leaves the server between two operations: a Reload of a server
// that holds each of its clients at the end of an operation (internal/testnats's relay.hold), and
// with it every other client of that server, never waits on the stalled connection. The part of an
// operation a stall leaves in the relay goes out with its rest once Move has the relay read it, and
// is dropped if the client's side ends first.
type Relay struct {
	listener net.Listener
	target   string
	url      string

	mu       sync.Mutex
	conns    []*conn
	accepted int
}

type conn struct {
	client, server net.Conn
	gate           chan struct{}
	stalled        bool
	dropServer     bool
	parked         chan struct{}
	parkOnce       *sync.Once
	readSince      bytes.Buffer
	readerEnded    bool
	ended          chan struct{}
}

// Start relays to the NATS server at target, a client URL such as nats://user:pass@host:port, on a
// loopback port of its own, until Close. URL is the same server through the relay.
func Start(target string) (*Relay, error) {
	server, err := url.Parse(target)
	if err != nil {
		return nil, fmt.Errorf("read the NATS URL %q the stall relay relays to: %w", target, err)
	}
	if server.Host == "" {
		return nil, fmt.Errorf("read the NATS URL %q the stall relay relays to: it names no host", target)
	}
	config := net.ListenConfig{Control: func(_, _ string, raw syscall.RawConn) error {
		var set error
		if err := raw.Control(func(fd uintptr) {
			set = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_RCVBUF, 1)
		}); err != nil {
			return err
		}
		return set
	}}
	listener, err := config.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listen for the stall relay: %w", err)
	}
	relayed := *server
	relayed.Host = listener.Addr().String()
	r := &Relay{listener: listener, target: server.Host, url: relayed.String()}
	go r.serve()
	return r, nil
}

// URL is the NATS URL of the relay: the target's, credentials included, with the relay's host and
// port.
func (r *Relay) URL() string { return r.url }

// Accepted is how many connections the relay has accepted from its clients.
func (r *Relay) Accepted() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.accepted
}

// Connection is one connection the relay relays: Client is the client's address, and Upstream is the
// relay's own address on its connection to the server, the one the server's connection listing gives
// that client.
type Connection struct{ Client, Upstream net.Addr }

// Connections lists every connection the relay has relayed, in the order it accepted them.
func (r *Relay) Connections() []Connection {
	r.mu.Lock()
	defer r.mu.Unlock()
	connections := make([]Connection, len(r.conns))
	for i, c := range r.conns {
		connections[i] = Connection{Client: c.client.RemoteAddr(), Upstream: c.server.LocalAddr()}
	}
	return connections
}

// Stall stops the relay reading what the clients of every connection it relays now send, and drops
// what the server sends them from now on.
func (r *Relay) Stall() { r.stall(true) }

// Freeze stops the relay reading what the clients of every connection it relays now send, and holds
// what the server sends them until Move, which then relays both again.
func (r *Relay) Freeze() { r.stall(false) }

func (r *Relay) stall(dropServer bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, c := range r.conns {
		if c.gate == nil {
			c.gate, c.parked, c.parkOnce = make(chan struct{}), make(chan struct{}), new(sync.Once)
			if c.readerEnded {
				c.parkOnce.Do(func() { close(c.parked) })
			}
		}
		c.stalled = true
		c.dropServer = dropServer
	}
}

// Stalled is one connection a stall stopped (Stall or Freeze), as a wait on it reads it.
type Stalled struct {
	Client net.Addr
	Parked <-chan struct{}
	Ended  <-chan struct{}
}

// Stalled lists every connection a stall stopped, in the order the relay accepted them, for a
// caller that waits on each with a bound and a report of its own.
func (r *Relay) Stalled() []Stalled {
	r.mu.Lock()
	defer r.mu.Unlock()
	var stalled []Stalled
	for _, c := range r.conns {
		if c.stalled {
			stalled = append(stalled, Stalled{Client: c.client.RemoteAddr(), Parked: c.parked, Ended: c.ended})
		}
	}
	return stalled
}

// ReadByRelay is what the relay read from stalled connections' clients after their stall began,
// forwarded or kept as the part of an operation whose end has not come (toServer), and what their
// sockets' kernel receive queues hold now, which the relay has acknowledged and not read (peeked,
// so the relay still reads it after Move); a connection whose reader has ended has no queue the
// relay reads. A client's byte in neither is in its own kernel's send queue, or still in its process.
func (r *Relay) ReadByRelay() ([]byte, error) { return r.readBy(r.stalledConns()) }

// ReadFromClient is ReadByRelay of the one stalled connection whose client has that address, such as
// 127.0.0.1:43210, and nothing where the relay stalled none.
func (r *Relay) ReadFromClient(client string) ([]byte, error) {
	return r.readBy(slices.DeleteFunc(r.stalledConns(), func(c *conn) bool { return c.client.RemoteAddr().String() != client }))
}

func (r *Relay) readBy(conns []*conn) ([]byte, error) {
	var read bytes.Buffer
	var peek []byte
	for _, c := range conns {
		r.mu.Lock()
		read.Write(c.readSince.Bytes())
		ended := c.readerEnded
		r.mu.Unlock()
		if ended {
			continue
		}
		raw, err := c.client.(*net.TCPConn).SyscallConn()
		if err != nil {
			return nil, fmt.Errorf("reach a stalled connection's socket: %w", err)
		}
		if peek == nil {
			peek = make([]byte, 1<<20)
		}
		var n int
		var peekErr error
		if err := raw.Control(func(fd uintptr) {
			n, _, peekErr = syscall.Recvfrom(int(fd), peek, syscall.MSG_PEEK|syscall.MSG_DONTWAIT)
		}); err != nil {
			return nil, fmt.Errorf("peek a stalled connection's socket: %w", err)
		}
		if peekErr != nil && !errors.Is(peekErr, syscall.EAGAIN) && !errors.Is(peekErr, syscall.ECONNRESET) {
			return nil, fmt.Errorf("peek a stalled connection's socket: %w", peekErr)
		}
		if n > 0 {
			read.Write(peek[:n])
		}
	}
	return read.Bytes(), nil
}

// Move reads the stalled connections' clients again: the part of an operation a stall left in the
// relay goes out once the relay has read the rest of it.
func (r *Relay) Move() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, c := range r.conns {
		if c.gate != nil {
			close(c.gate)
			c.gate = nil
		}
	}
}

// Close stops listening, ends every stall and closes every connection. It returns the error of
// closing the listener.
func (r *Relay) Close() error {
	err := r.listener.Close()
	r.Move()
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, c := range r.conns {
		_ = c.client.Close()
		_ = c.server.Close()
	}
	return err
}

func (r *Relay) stalledConns() []*conn {
	r.mu.Lock()
	defer r.mu.Unlock()
	var stalled []*conn
	for _, c := range r.conns {
		if c.stalled {
			stalled = append(stalled, c)
		}
	}
	return stalled
}

func (r *Relay) serve() {
	for {
		client, err := r.listener.Accept()
		if err != nil {
			return
		}
		if err := client.(*net.TCPConn).SetReadBuffer(1); err != nil {
			_ = client.Close()
			continue
		}
		server, err := net.Dial("tcp", r.target)
		if err != nil {
			_ = client.Close()
			continue
		}
		c := &conn{client: client, server: server, ended: make(chan struct{})}
		r.mu.Lock()
		r.conns = append(r.conns, c)
		r.accepted++
		r.mu.Unlock()
		go r.toServer(c)
		go r.toClient(c)
	}
}

const stallReadBuffer = 512

func (r *Relay) toServer(c *conn) {
	var read natsstream.Stream
	var kept []byte
	for {
		r.mu.Lock()
		gate, parkOnce, parked := c.gate, c.parkOnce, c.parked
		r.mu.Unlock()
		if gate != nil {
			parkOnce.Do(func() { close(parked) })
			<-gate
		}
		kept = slices.Grow(kept, stallReadBuffer)
		start := len(kept)
		n, err := c.client.Read(kept[start : start+stallReadBuffer])
		if n > 0 {
			kept = kept[:start+n]
			r.mu.Lock()
			if c.stalled {
				c.readSince.Write(kept[start:])
			}
			r.mu.Unlock()
			if whole := wholeOperations(&read, kept, start); whole > 0 {
				if _, err := c.server.Write(kept[:whole]); err != nil {
					break
				}
				kept = kept[:copy(kept, kept[whole:])]
			}
		}
		if err != nil {
			break
		}
	}
	r.mu.Lock()
	c.readerEnded = true
	gate, parkOnce, parked := c.gate, c.parkOnce, c.parked
	r.mu.Unlock()
	if gate != nil {
		parkOnce.Do(func() { close(parked) })
	}
	_ = c.server.(*net.TCPConn).CloseWrite()
}

func wholeOperations(stream *natsstream.Stream, kept []byte, from int) int {
	whole := 0
	for at := from; at < len(kept) && stream.Broken == nil; {
		step := stream.ToBoundary(kept[at:])
		stream.Wrote(kept[at : at+step])
		at += step
		if stream.AtBoundary() {
			whole = at
		}
	}
	if stream.Broken != nil {
		return len(kept)
	}
	return whole
}

func (r *Relay) toClient(c *conn) {
	defer close(c.ended)
	defer c.client.Close()
	defer c.server.Close()
	buffer := make([]byte, 32<<10)
	alive := true
	for {
		r.mu.Lock()
		gate, dropServer := c.gate, c.dropServer
		r.mu.Unlock()
		if gate != nil && !dropServer {
			<-gate
		}
		n, err := c.server.Read(buffer)
		r.mu.Lock()
		dropServer = c.dropServer
		r.mu.Unlock()
		if n > 0 && alive && !dropServer {
			if _, err := c.client.Write(buffer[:n]); err != nil {
				alive = false
			}
		}
		if err != nil {
			return
		}
	}
}
