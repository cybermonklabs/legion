//go:build unix

package testnats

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
	"testing"
)

// StallRelay relays each TCP connection a client makes to a NATS server, and reads what the client
// sends through a socket whose receive buffer is the smallest the kernel allows (about a kilobyte of
// window on loopback) and never grows (keepSmallestReceiveBuffer). Stall stops it reading what the
// clients of the connections it relays now send: once the relay's window is full, everything those
// clients write stays in their own kernel send queues, unacknowledged, where nothing in user space
// has read it, as on a link that has stalled.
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
// relay of a server this package runs reads it (protocolStream), and keeps the bytes of an
// operation it has not read to its end until the rest comes. So a stall that stops the relay's
// reader part-way through an operation, such as a large PUB, leaves the server between two
// operations, where a Reload of a server this package runs holds each of its clients (relay.hold):
// the Reload, and with it every other client of the server, never waits on the stalled connection.
// The part of an operation a stall leaves in the relay goes out with its rest once Move has the
// relay read it, and is dropped if the client's side ends first.
type StallRelay struct {
	listener net.Listener
	target   string
	url      string

	mu       sync.Mutex
	conns    []*stallConn
	accepted int
}

// stallConn is one connection the relay relays, with the state of its stall.
type stallConn struct {
	client, server net.Conn
	// gate is nil while the relay reads the client, and open from Stall or Freeze until Move.
	gate chan struct{}
	// stalled is set by Stall and Freeze and never cleared; dropServer is set by Stall alone: the
	// server's bytes are dropped from then on, where a frozen connection holds them until Move.
	stalled    bool
	dropServer bool
	// parked is closed once the reader has stopped at the gate Stall set, so it reads nothing more.
	parked    chan struct{}
	parkOnce  *sync.Once
	readSince bytes.Buffer
	// ended is closed once the client's side has ended and the server has closed its side after it,
	// so the server has read and handled every byte the relay forwarded.
	ended chan struct{}
}

// StartStallRelay relays to the NATS server at target, a client URL such as URL returns, on a
// loopback port of its own, until the test ends. URL is the same server through the relay.
func StartStallRelay(t testing.TB, target string) *StallRelay {
	t.Helper()
	server, err := url.Parse(target)
	if err != nil || server.Host == "" {
		t.Fatalf("read the NATS URL %q the stall relay relays to: %v", target, err)
	}
	config := net.ListenConfig{Control: func(_, _ string, raw syscall.RawConn) error {
		return smallestReceiveBuffer(raw)
	}}
	listener, err := config.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for the stall relay: %v", err)
	}
	relayed := *server
	relayed.Host = listener.Addr().String()
	r := &StallRelay{listener: listener, target: server.Host, url: relayed.String()}
	t.Cleanup(r.close)
	go r.serve()
	return r
}

// URL is the NATS URL of the relay: the target's, credentials included, with the relay's host and
// port.
func (r *StallRelay) URL() string { return r.url }

// Accepted is how many connections the relay has accepted from its clients.
func (r *StallRelay) Accepted() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.accepted
}

// Stall stops the relay reading what the clients of every connection it relays now send, and drops
// what the server sends them from now on.
func (r *StallRelay) Stall() { r.stall(true) }

// Freeze stops the relay reading what the clients of every connection it relays now send, and holds
// what the server sends them until Move, which then relays both again.
func (r *StallRelay) Freeze() { r.stall(false) }

func (r *StallRelay) stall(dropServer bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, c := range r.conns {
		if c.gate == nil {
			c.gate, c.parked, c.parkOnce = make(chan struct{}), make(chan struct{}), new(sync.Once)
		}
		c.stalled = true
		c.dropServer = dropServer
	}
}

// AwaitParked waits until the reader of every stalled connection has stopped at its stall, and fails
// the test, naming the connection whose reader had not, at the end of a wait on a server's own fact
// (receive, testDeadline, read once for every connection). A reader waiting inside a read as the
// stall began reads what its client sends next, at most stallReadBuffer bytes, forwards the
// operations those bytes end and keeps the rest (toServer), and stops after it; a client that
// sends nothing keeps it there.
func (r *StallRelay) AwaitParked(t testing.TB) {
	t.Helper()
	end := boundOf(t)
	conns := r.stalledConns()
	for i, c := range conns {
		r.mu.Lock()
		parked := c.parked
		r.mu.Unlock()
		receive(t, end, fmt.Sprintf("the relay's reader of stalled connection %d of %d, from client %s, to stop at its stall, "+
			"which a reader inside a read as the stall began does only once its client sends again", i+1, len(conns), c.client.RemoteAddr()), parked)
	}
}

// ReadByRelay is what the relay read from stalled connections' clients after their stall began,
// forwarded or kept as the part of an operation whose end has not come (toServer), and what their
// sockets' kernel receive queues hold now, which the relay has acknowledged and not read (peeked,
// so the relay still reads it after Move). A client's byte in neither is in its own kernel's send
// queue, or still in its process.
func (r *StallRelay) ReadByRelay(t testing.TB) []byte {
	t.Helper()
	var read bytes.Buffer
	for _, c := range r.stalledConns() {
		r.mu.Lock()
		read.Write(c.readSince.Bytes())
		r.mu.Unlock()
		raw, err := c.client.(*net.TCPConn).SyscallConn()
		if err != nil {
			t.Fatalf("reach a stalled connection's socket: %v", err)
		}
		peek := make([]byte, 1<<20)
		var n int
		var peekErr error
		if err := raw.Control(func(fd uintptr) {
			n, _, peekErr = syscall.Recvfrom(int(fd), peek, syscall.MSG_PEEK|syscall.MSG_DONTWAIT)
		}); err != nil {
			t.Fatalf("peek a stalled connection's socket: %v", err)
		}
		// A socket its client reset answers ECONNRESET once its queue is empty.
		if peekErr != nil && !errors.Is(peekErr, syscall.EAGAIN) && !errors.Is(peekErr, syscall.ECONNRESET) {
			t.Fatalf("peek a stalled connection's socket: %v", peekErr)
		}
		if n > 0 {
			read.Write(peek[:n])
		}
	}
	return read.Bytes()
}

// Move reads the stalled connections' clients again: the part of an operation a stall left in the
// relay goes out once the relay has read the rest of it.
func (r *StallRelay) Move() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, c := range r.conns {
		if c.gate != nil {
			close(c.gate)
			c.gate = nil
		}
	}
}

// AwaitEnded waits until every stalled connection has ended at both ends: its client's side has
// ended -- a normal close once the relay has read everything it sent, or a reset -- and the server has
// closed its side after reading everything the relay forwarded, which it handles before it closes. It
// fails the test, naming the connection that had not ended, at the end of a wait on a server's own
// fact (receive, testDeadline, read once for every connection).
func (r *StallRelay) AwaitEnded(t testing.TB) {
	t.Helper()
	conns := r.stalledConns()
	if len(conns) == 0 {
		t.Fatal("control: the stall relay stalled no connection")
	}
	end := boundOf(t)
	for i, c := range conns {
		receive(t, end, fmt.Sprintf("stalled connection %d of %d, from client %s, to end at both ends once the relay moved: "+
			"its client's side ended and the server's side closed after it", i+1, len(conns), c.client.RemoteAddr()), c.ended)
	}
}

func (r *StallRelay) stalledConns() []*stallConn {
	r.mu.Lock()
	defer r.mu.Unlock()
	var stalled []*stallConn
	for _, c := range r.conns {
		if c.stalled {
			stalled = append(stalled, c)
		}
	}
	return stalled
}

func (r *StallRelay) serve() {
	for {
		client, err := r.listener.Accept()
		if err != nil {
			return
		}
		if err := keepSmallestReceiveBuffer(client); err != nil {
			_ = client.Close()
			continue
		}
		server, err := net.Dial("tcp", r.target)
		if err != nil {
			_ = client.Close()
			continue
		}
		c := &stallConn{client: client, server: server, ended: make(chan struct{})}
		r.mu.Lock()
		r.conns = append(r.conns, c)
		r.accepted++
		r.mu.Unlock()
		go r.toServer(c)
		go r.toClient(c)
	}
}

// smallestReceiveBuffer sets the receive buffer of raw's socket to the smallest the kernel allows,
// which it raises 1 to. Set on the listener, it is the window the handshake of each socket the
// listener accepts offers.
func smallestReceiveBuffer(raw syscall.RawConn) error {
	var set error
	if err := raw.Control(func(fd uintptr) {
		set = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_RCVBUF, 1)
	}); err != nil {
		return err
	}
	return set
}

// keepSmallestReceiveBuffer sets the smallest receive buffer on client, a socket the listener
// accepted, before the relay reads it. A kernel that tunes a socket's receive buffer to what its
// reader takes grows the buffer as the relay reads, and the next window it offers then lets in
// what a stalled client wrote after the stall, which then no longer waits in that client's own
// send queue. Linux tunes no socket whose listener set SO_RCVBUF. gVisor gives an accepted socket
// the listener's size and still tunes it, until SO_RCVBUF is set on that socket itself.
func keepSmallestReceiveBuffer(client net.Conn) error {
	tcp, ok := client.(*net.TCPConn)
	if !ok {
		return fmt.Errorf("the stall relay accepted a %T, not a TCP socket", client)
	}
	raw, err := tcp.SyscallConn()
	if err != nil {
		return err
	}
	return smallestReceiveBuffer(raw)
}

// stallReadBuffer is the most one read of a client takes, so a reader waiting inside a read as a
// stall begins takes little of what the client sends after it.
const stallReadBuffer = 512

// toServer forwards what the client sends, stopping at the gate before each read while stalled, until
// the client's side ends; then it ends the relay's writes to the server, which closes its side once
// it has handled them. It forwards whole operations only (wholeOperations), and keeps what it read
// of an operation whose end has not come until a later read brings that end. A stall can come after
// any read, and had the relay forwarded the start of an operation, the relay of a server this
// package runs would wait part-way through it, holding a Reload of that server and every client the
// Reload holds (relay.hold), until Move or until the server closed the stalled connection as stale.
func (r *StallRelay) toServer(c *stallConn) {
	// read is the client's stream as far as the relay has read it, and kept what the relay read of
	// it and has not forwarded: the part of an operation whose end has not come.
	var read protocolStream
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
	// What kept holds now is dropped: part of an operation the client's side ended inside, since
	// each operation is forwarded once it is whole, or, when a write to the server failed, what that
	// write carried, which the server never reads. nats-server acts on an operation only once it has
	// read it to its end, and drops the part of one a stream ends inside, so the server handles the
	// same operations either way, and the relay in front of it reads the stream's end between two
	// operations.
	_ = c.server.(*net.TCPConn).CloseWrite()
}

// wholeOperations reads kept[from:], the bytes the relay has just read of a client, into stream,
// the client's stream as far as the relay had read it, and returns how many bytes of kept run to
// the end of the last operation that ends in them: those the relay forwards. The rest is the part of
// an operation whose end has not come, as kept[:from] is, when it is not empty. A stream the relay
// cannot read as NATS protocol (broken) is forwarded as it comes, all of kept at each read: no end
// of an operation can be found in it, so kept bytes would never go out, and the relay of a server
// this package runs refuses a hold on such a stream at once (relay.hold) rather than wait on it, so
// what is forwarded of it holds no Reload.
func wholeOperations(stream *protocolStream, kept []byte, from int) int {
	whole := 0
	for at := from; at < len(kept) && stream.broken == nil; {
		step := len(kept) - at
		if stream.payload > 0 {
			step = min(stream.payload, step)
		} else if end := bytes.IndexByte(kept[at:], '\n'); end >= 0 {
			step = end + 1
		}
		stream.wrote(kept[at : at+step])
		at += step
		if stream.atBoundary() {
			whole = at
		}
	}
	if stream.broken != nil {
		return len(kept)
	}
	return whole
}

// toClient forwards what the server sends until the server closes its side. After Stall it reads and
// drops it; while frozen (Freeze) it reads nothing until Move, so the server's bytes wait in its
// socket and reach the client once the link moves.
func (r *StallRelay) toClient(c *stallConn) {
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

// close stops listening, ends every stall and closes every connection.
func (r *StallRelay) close() {
	_ = r.listener.Close()
	r.Move()
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, c := range r.conns {
		_ = c.client.Close()
		_ = c.server.Close()
	}
}
