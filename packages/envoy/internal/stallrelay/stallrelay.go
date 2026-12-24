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
	"unicode"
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
// server's parser reads it (clientStream), and keeps the bytes of an operation it has not read to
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

// conn is one connection the relay relays, with the state of its stall.
type conn struct {
	client, server net.Conn
	// gate is nil while the relay reads the client, and open from Stall or Freeze until Move.
	gate chan struct{}
	// stalled is set by Stall and Freeze and never cleared; dropServer is set by Stall alone: the
	// server's bytes are dropped from then on, where a frozen connection holds them until Move.
	stalled    bool
	dropServer bool
	// parked is closed once the reader has stopped at the gate Stall set, or has ended, so it reads
	// nothing more.
	parked    chan struct{}
	parkOnce  *sync.Once
	readSince bytes.Buffer
	// readerEnded is set once the reader (toServer) has returned: no reader is left to stop at a
	// gate, and the relay reads the client's socket no more.
	readerEnded bool
	// ended is closed once the client's side has ended and the server has closed its side after it,
	// so the server has read and handled every byte the relay forwarded.
	ended chan struct{}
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
			// The kernel raises 1 to its minimum, and the sockets the listener accepts take it.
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
	// Client is the address of the connection's client.
	Client net.Addr
	// Parked is closed once the relay's reader of the connection has stopped at its stall, or has
	// ended (AwaitParked).
	Parked <-chan struct{}
	// Ended is closed once the connection has ended at both ends (AwaitEnded).
	Ended <-chan struct{}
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

// AwaitParked waits until the reader of every stalled connection has stopped at its stall, and
// returns an error naming the connection whose reader had not when ctx ended. A reader waiting
// inside a read as the stall began reads what its client sends next, at most stallReadBuffer bytes,
// forwards the operations those bytes end and keeps the rest (toServer), and stops after it; a
// client that sends nothing keeps it there. A reader that has ended, as its client's side ended,
// counts as stopped.
func (r *Relay) AwaitParked(ctx context.Context) error {
	stalled := r.Stalled()
	for i, c := range stalled {
		if !await(ctx, c.Parked) {
			return fmt.Errorf("the relay's reader of stalled connection %d of %d, from client %s, did not stop at its stall, "+
				"which a reader inside a read as the stall began does only once its client sends again: %w", i+1, len(stalled), c.Client, context.Cause(ctx))
		}
	}
	return nil
}

// ReadByRelay is what the relay read from stalled connections' clients after their stall began,
// forwarded or kept as the part of an operation whose end has not come (toServer), and what their
// sockets' kernel receive queues hold now, which the relay has acknowledged and not read (peeked,
// so the relay still reads it after Move); a connection whose reader has ended has no queue the
// relay reads. A client's byte in neither is in its own kernel's send queue, or still in its process.
func (r *Relay) ReadByRelay() ([]byte, error) {
	var read bytes.Buffer
	var peek []byte
	for _, c := range r.stalledConns() {
		r.mu.Lock()
		read.Write(c.readSince.Bytes())
		ended := c.readerEnded
		r.mu.Unlock()
		if ended {
			// Its reader read the socket to its end, or gave it up: the relay reads it no more, and
			// toClient closes it once the server closes its side, so a peek would fail on it.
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
		// A socket its client reset answers ECONNRESET once its queue is empty.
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

// AwaitEnded waits until every stalled connection has ended at both ends: its client's side has
// ended -- a normal close once the relay has read everything it sent, or a reset -- and the server has
// closed its side after reading everything the relay forwarded, which it handles before it closes. It
// returns an error naming the connection that had not ended when ctx ended, and one when the relay
// stalled no connection, which leaves nothing to wait for.
func (r *Relay) AwaitEnded(ctx context.Context) error {
	stalled := r.Stalled()
	if len(stalled) == 0 {
		return errors.New("the stall relay stalled no connection")
	}
	for i, c := range stalled {
		if !await(ctx, c.Ended) {
			return fmt.Errorf("stalled connection %d of %d, from client %s, did not end at both ends once the relay moved: "+
				"its client's side ended and the server's side closed after it: %w", i+1, len(stalled), c.Client, context.Cause(ctx))
		}
	}
	return nil
}

// await waits until ch closes, and reports whether it did before ctx ended; a close that came
// beside ctx's end is taken.
func await(ctx context.Context, ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	case <-ctx.Done():
	}
	select {
	case <-ch:
		return true
	default:
		return false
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
		// gVisor's netstack gives an accepted socket the listener's receive buffer size but not
		// the lock a set size puts on it, so it grows that buffer with what the client sends
		// before a stall. A size set on the accepted socket itself holds, as Linux holds the
		// listener's.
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

// stallReadBuffer is the most one read of a client takes, so a reader waiting inside a read as a
// stall begins takes little of what the client sends after it.
const stallReadBuffer = 512

// toServer forwards what the client sends, stopping at the gate before each read while stalled, until
// the client's side ends; then it ends the relay's writes to the server, which closes its side once
// it has handled them. It forwards whole operations only (wholeOperations), and keeps what it read
// of an operation whose end has not come until a later read brings that end. A stall can come after
// any read, and had the relay forwarded the start of an operation, a server that holds a Reload
// until each of its clients is at the end of an operation (internal/testnats's relay.hold) would
// wait part-way through it, holding the Reload and every client the Reload holds, until Move or
// until the server closed the stalled connection as stale.
func (r *Relay) toServer(c *conn) {
	// read is the client's stream as far as the relay has read it, and kept what the relay read of
	// it and has not forwarded: the part of an operation whose end has not come.
	var read clientStream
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
	// No reader is left to stop at a gate: a stall's parked closes now if a gate is up, and at the
	// stall's start for a later one (stall).
	r.mu.Lock()
	c.readerEnded = true
	gate, parkOnce, parked := c.gate, c.parkOnce, c.parked
	r.mu.Unlock()
	if gate != nil {
		parkOnce.Do(func() { close(parked) })
	}
	// What kept holds now is dropped: part of an operation the client's side ended inside, since
	// each operation is forwarded once it is whole, or, when a write to the server failed, what that
	// write carried, which the server never reads. nats-server acts on an operation only once it has
	// read it to its end, and drops the part of one a stream ends inside, so the server handles the
	// same operations either way, and a relay in front of it reads the stream's end between two
	// operations.
	_ = c.server.(*net.TCPConn).CloseWrite()
}

// wholeOperations reads kept[from:], the bytes the relay has just read of a client, into stream,
// the client's stream as far as the relay had read it, and returns how many bytes of kept run to
// the end of the last operation that ends in them: those the relay forwards. The rest is the part of
// an operation whose end has not come, as kept[:from] is, when it is not empty. A stream the relay
// cannot read as NATS protocol (broken) is forwarded as it comes, all of kept at each read: no end
// of an operation can be found in it, so kept bytes would never go out, and a server's parser
// refuses such a stream rather than wait on it.
func wholeOperations(stream *clientStream, kept []byte, from int) int {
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

// maxControlLine bounds the control line a clientStream keeps while it waits for the line's end.
// A message line past nats-server's max_control_line (4,096 bytes unless a configuration raises
// it) closes the client, so a line past a mebibyte is a stream that is not NATS protocol.
const maxControlLine = 1 << 20

// clientStream reads a client's stream to a NATS server as the server's parser does: a control
// line ends at its LF, and a PUB or HPUB line is followed by as many bytes as its last field says
// and a CRLF (payloadAfter). It is shown the stream in order, in pieces split anywhere. It reads the
// stream as internal/testnats's protocolStream reads a client's, which this package cannot import.
type clientStream struct {
	// line is the control line read so far, and payload how many bytes of the current message,
	// its CRLF among them, are still to come: 0 while a control line is being read.
	line    []byte
	payload int
	// broken is why the stream stopped reading as NATS protocol.
	broken error
}

// atBoundary reports whether the stream so far ends between two operations.
func (s *clientStream) atBoundary() bool {
	return s.broken == nil && len(s.line) == 0 && s.payload == 0
}

// wrote records the next piece of the client's stream.
func (s *clientStream) wrote(piece []byte) {
	for len(piece) > 0 && s.broken == nil {
		if s.payload > 0 {
			taken := min(s.payload, len(piece))
			s.payload -= taken
			piece = piece[taken:]
			continue
		}
		end := bytes.IndexByte(piece, '\n')
		if end < 0 {
			s.line = append(s.line, piece...)
			if len(s.line) > maxControlLine {
				s.broken = fmt.Errorf("a control line runs past %d bytes", maxControlLine)
			}
			return
		}
		s.line = append(s.line, piece[:end+1]...)
		piece = piece[end+1:]
		s.payload, s.broken = payloadAfter(s.line)
		s.line = s.line[:0]
	}
}

// payloadAfter is how many bytes follow line, a client's whole control line, before the next one:
// a PUB's or an HPUB's message and its CRLF, whose size messageSize reads, and none after any
// other operation. A message line of a form the server refuses is an error, which says why.
func payloadAfter(line []byte) (int, error) {
	// The operation is the line's first field, split on any white space.
	operation := bytes.TrimLeftFunc(line, unicode.IsSpace)
	if end := bytes.IndexFunc(operation, unicode.IsSpace); end >= 0 {
		operation = operation[:end]
	}
	if !isOperation(operation, "PUB") && !isOperation(operation, "HPUB") {
		return 0, nil
	}
	size, err := messageSize(line)
	if err != nil {
		return 0, err
	}
	return size + len("\r\n"), nil
}

// messageSize reads line, a whole PUB or HPUB line, LF included, as nats-server v2.15.1 does, and
// returns how many bytes its message holds before the message's CRLF, an HPUB's headers and
// payload together. The server's parser (PUB_ARG and HPUB_ARG, server/parser.go) takes the LF off
// the line and, once a CR has come among the arguments after their first byte, the byte before the
// LF too, the CR of a line that ends in a CRLF; processPub and processHeaderPub
// (server/client.go) split the rest on spaces and tabs alone, so a CR left in it is a byte of its
// field. The error, which quotes line, says why the line is not of a form the server accepts:
// PUB <subject> [reply-to] <#bytes> or HPUB <subject> [reply-to] <#header bytes> <#total bytes>,
// each size a sizeField and an HPUB's header bytes no more than its total.
func messageSize(line []byte) (int, error) {
	end := len(line)
	if end > 0 && line[end-1] == '\n' {
		end--
	}
	// fields holds where each of the line's first fields lies, as many as a message line has at
	// most, and count is how many fields the line has, for the error that names a line with more.
	var fields [5][2]int
	count := 0
	for i := 0; i < end; {
		if blank(line[i]) {
			i++
			continue
		}
		// The arguments start at the second field: a CR anywhere after its first byte takes the
		// byte before the LF off too.
		if count == 1 && bytes.LastIndexByte(line[i+1:end], '\r') >= 0 {
			end--
		}
		start := i
		for i < end && !blank(line[i]) {
			i++
		}
		if count < len(fields) {
			fields[count] = [2]int{start, i}
		}
		count++
	}
	operation := line[fields[0][0]:fields[0][1]]
	hpub := isOperation(operation, "HPUB")
	switch {
	case hpub:
		if count != 4 && count != 5 {
			return 0, fmt.Errorf("an HPUB line has %d arguments: %q", count-1, line)
		}
	case isOperation(operation, "PUB"):
		if count != 3 && count != 4 {
			return 0, fmt.Errorf("a PUB line has %d arguments: %q", count-1, line)
		}
	default:
		return 0, fmt.Errorf("a client's message line names neither PUB nor HPUB: %q", line)
	}
	last := fields[count-1]
	size, ok := sizeField(line[last[0]:last[1]])
	if !ok {
		return 0, fmt.Errorf("a message line's size is not a count of bytes: %q", line)
	}
	if hpub {
		field := fields[count-2]
		headers, valid := sizeField(line[field[0]:field[1]])
		if !valid {
			return 0, fmt.Errorf("an HPUB line's header size is not a count of bytes: %q", line)
		}
		if headers > size {
			return 0, fmt.Errorf("an HPUB line's %d header bytes are more than its %d bytes in all: %q", headers, size, line)
		}
	}
	return size, nil
}

// isOperation reports whether field, a control line's first field, is the operation name in any
// case, as the server reads it.
func isOperation(field []byte, name string) bool {
	return bytes.EqualFold(field, []byte(name))
}

// sizeField reads field, a size of a message line, as nats-server reads a client's (parseSize,
// server/util.go in v2.15.1): at most 9 digits and nothing else, or false, so no size it returns
// overflows an int when the message's CRLF is added to it.
func sizeField(field []byte) (int, bool) {
	if len(field) > 9 {
		return 0, false
	}
	size := 0
	for _, digit := range field {
		if digit < '0' || digit > '9' {
			return 0, false
		}
		size = size*10 + int(digit-'0')
	}
	return size, true
}

// blank reports whether b separates two fields of a message line: a space or a tab.
func blank(b byte) bool { return b == ' ' || b == '\t' }
