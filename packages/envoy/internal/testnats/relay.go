//go:build unix

package testnats

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// relay holds the port a server's URL names for the test's life and joins each connection it
// accepts to wherever that server listens at the moment the connection arrives. The server's own
// port is one it picks at each start, which a restart therefore changes and the relay hides; a
// connection made while the server is down is closed at once, as a refused dial would be, and one
// the server drops is dropped on the client's side too.
//
// The relay of a server's client port (newRelay's clientPort) can be held: a hold stops each
// client's bytes to the server at a message boundary while the server's bytes keep reaching the
// client, and a barrier then sends the server a PING of the relay's own on each connection and
// waits for its PONG, which is how Server.Reload keeps a reload clear of client traffic. A gate's
// relay and a cluster's route relays cannot be held.
type relay struct {
	listener   *net.TCPListener
	target     func() (string, error)
	clientPort bool
	done       chan struct{}
	closing    sync.Once

	mu sync.Mutex
	// gate is nil while the relay moves bytes, and open while it is frozen: every copy waits for
	// it to close, which thawing does.
	gate chan struct{}
	// replies is nil while a client port's relay passes what the server sends its clients, and
	// open while it holds those bytes (freezeReplies): the copies from the server wait for it to
	// close as well as for gate, and the copies to the server go on.
	replies chan struct{}
	// holds is how many holds are in force and closed whether the relay has closed; moved is
	// signalled whenever either changes.
	holds  int
	closed bool
	moved  *sync.Cond
	// joins are the connections of a client port's relay that the server has not yet closed.
	joins map[*joined]struct{}
}

// joined is one connection a client port's relay joins to the server: upstream is the relay's own
// connection to the server. The rest is guarded by the relay's mu, but for received, which only
// the copy from the server reads.
type joined struct {
	upstream net.Conn
	// sent is the client's stream as far as the relay has written it to the server, and writing
	// whether a write of it to the server is under way.
	sent    protocolStream
	writing bool
	// injected is how many PINGs of its own the relay has sent the server on the connection, and
	// pongs how many PONGs the server has sent on it; drop holds the numbers of the PONGs that
	// answer the relay's own PINGs, which the client never sent and never sees.
	injected int64
	pongs    int64
	drop     map[int64]bool
	// received is the server's stream to the client.
	received protocolStream
	// forced is the forcing's reading of the client's stream (forcedHold), nil while no
	// TESTNATS_FREEZE_ variable is set.
	forced *forcedStream
}

// port is the local port of the relay's connection to the server, the port the server reports
// the client by.
func (j *joined) port() int { return j.upstream.LocalAddr().(*net.TCPAddr).Port }

// newRelay starts a relay that serves listener and dials target for each connection it accepts;
// clientPort says it is the relay of a server's client port, which a hold can stop.
func newRelay(listener *net.TCPListener, target func() (string, error), clientPort bool) *relay {
	r := &relay{listener: listener, target: target, clientPort: clientPort, done: make(chan struct{}), joins: map[*joined]struct{}{}}
	r.moved = sync.NewCond(&r.mu)
	go r.serve()
	return r
}

// serve joins each connection the relay accepts to the server, until the relay closes.
func (r *relay) serve() {
	for {
		client, err := r.listener.Accept()
		if err != nil {
			return
		}
		go r.join(client)
	}
}

// join copies client and the server's connection into each other until either side ends, then
// closes both. One direction runs on this goroutine and the other on one of its own, and whichever
// ends first closes both connections, which ends the other. The relay of a client port ends a
// connection as joinClient says instead.
func (r *relay) join(client net.Conn) {
	address, err := r.target()
	if err != nil {
		_ = client.Close()
		return
	}
	upstream, err := net.Dial("tcp", address)
	if err != nil {
		_ = client.Close()
		return
	}
	if r.clientPort {
		r.joinClient(client, upstream)
		return
	}
	ended := sync.OnceFunc(func() {
		_ = upstream.Close()
		_ = client.Close()
	})
	go func() {
		defer ended()
		r.stream(upstream, client)
	}()
	defer ended()
	r.stream(client, upstream)
}

// joinClient is join on the relay of a client port. The connection is the relay's until the server
// closes it: a client that ends its side has the server read the end of the stream after
// everything the client sent, as a client connected to the server itself does, and the server's
// replies are read and dropped until the server closes. What the server sends the client passes
// through j.received, which drops the PONGs that answer the relay's own PINGs (barrier), and waits
// in the relay while the relay is frozen or holds the server's replies (freezeReplies).
func (r *relay) joinClient(client, upstream net.Conn) {
	j := &joined{upstream: upstream, drop: map[int64]bool{}, received: protocolStream{fromServer: true}, forced: newForcedStream()}
	r.mu.Lock()
	r.joins[j] = struct{}{}
	r.mu.Unlock()
	defer func() {
		_ = upstream.Close()
		_ = client.Close()
		r.mu.Lock()
		delete(r.joins, j)
		r.mu.Unlock()
	}()
	go r.streamClient(j, upstream, client)
	buffer := make([]byte, 32*1024)
	delivering := true
	for {
		r.passReplies()
		read, err := upstream.Read(buffer)
		if read > 0 {
			passed := j.received.filter(buffer[:read], func() bool { return r.pong(j) })
			if len(passed) > 0 && delivering {
				r.passReplies()
				if _, err := client.Write(passed); err != nil {
					delivering = false
				}
			}
		}
		if err != nil {
			return
		}
	}
}

// pong counts a PONG the server sent on j and reports whether it answers one of the relay's own
// PINGs, which the client is not to see.
func (r *relay) pong(j *joined) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	j.pongs++
	own := j.drop[j.pongs]
	delete(j.drop, j.pongs)
	return own
}

// streamClient copies what the client sends into the server's connection, as stream does, under
// the relay's holds (enter), recording in j.sent what each write carried. Once the client ends its
// side, the server's connection is closed for writing, which the server reads as the end of the
// client's stream. Under the forcing (j.forced), the operation its trigger fires on is written
// only once the freeze it starts has thawed, and every byte before it is written first.
func (r *relay) streamClient(j *joined, upstream, client net.Conn) {
	buffer := make([]byte, 32*1024)
	for {
		r.pass()
		read, err := client.Read(buffer)
		now := buffer[:read]
		var fired *forcedOp
		var after []byte
		if j.forced != nil {
			now, fired, after = j.forced.split(now, err != nil)
		}
		if !r.send(j, upstream, now) {
			return
		}
		if fired != nil {
			j.forced.hold.freeze(r, *fired)
			if !r.send(j, upstream, after) {
				return
			}
		}
		if err != nil {
			if half, ok := upstream.(interface{ CloseWrite() error }); ok {
				_ = half.CloseWrite()
			}
			return
		}
	}
}

// send writes data to the server's connection, each write waiting while the relay is frozen
// (pass) and cut at the end of an operation while a hold is in force (enter), and reports whether
// every write went through.
func (r *relay) send(j *joined, upstream net.Conn, data []byte) bool {
	for rest := data; len(rest) > 0; {
		r.pass()
		written, werr := upstream.Write(rest[:r.enter(j, rest)])
		r.leave(j, rest[:written])
		if werr != nil {
			return false
		}
		rest = rest[written:]
	}
	return true
}

// stream copies src into dst, a frozen relay moving nothing: the read and the write each wait for
// the thaw, so the bytes stay where they were and both connections stay open.
func (r *relay) stream(dst io.Writer, src io.Reader) {
	buffer := make([]byte, 32*1024)
	for {
		r.pass()
		read, err := src.Read(buffer)
		if read > 0 {
			r.pass()
			if _, err := dst.Write(buffer[:read]); err != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

// pass waits while the relay is frozen, and returns at once once it is thawed or closed.
func (r *relay) pass() {
	r.mu.Lock()
	gate := r.gate
	r.mu.Unlock()
	if gate == nil {
		return
	}
	select {
	case <-gate:
	case <-r.done:
	}
}

// passReplies waits while the relay is frozen or holds the server's replies, and returns at once
// once it does neither or has closed.
func (r *relay) passReplies() {
	for {
		r.mu.Lock()
		gate := r.gate
		if gate == nil {
			gate = r.replies
		}
		r.mu.Unlock()
		if gate == nil {
			return
		}
		select {
		case <-gate:
		case <-r.done:
			return
		}
	}
}

// freeze stops the relay moving bytes and returns the func that starts it again, which runs once
// however often it is called.
func (r *relay) freeze() func() { return r.shut(&r.gate) }

// freezeReplies stops a client port's relay passing what the server sends its clients, while what
// they send goes on reaching the server, and returns the func that passes them again, which runs
// once however often it is called.
func (r *relay) freezeReplies() func() { return r.shut(&r.replies) }

// shut opens the gate *gate names, under which the copies it guards wait, unless one is open
// already, and returns the func that closes it again.
func (r *relay) shut(gate *chan struct{}) func() {
	r.mu.Lock()
	if *gate == nil {
		*gate = make(chan struct{})
	}
	held := *gate
	r.mu.Unlock()
	return sync.OnceFunc(func() {
		r.mu.Lock()
		owned := *gate == held
		if owned {
			*gate = nil
		}
		r.mu.Unlock()
		// A second freeze while this one held the gate shares it: only the thaw that still owns
		// the gate closes it, so the other returns rather than closing it twice.
		if !owned {
			return
		}
		close(held)
	})
}

// hold stops the relay of a client port writing what its clients send to the server, each
// connection at the end of a protocol operation, and returns once every connection has stopped
// there, with the func that lets the writes through again, which runs once however often it is
// called. Holds nest: the relay writes again once every hold has been released. Bytes a client
// sends meanwhile wait in the relay, as a freeze keeps them, while the server's own bytes keep
// reaching the client. hold fails at once on a relay that is frozen or holds the server's replies,
// whose PONGs barrier could not read, and on a connection the relay cannot read as NATS protocol,
// and the func it returns must run all the same; a connection that stays part-way through an
// operation is waited for until end (await), which fails t when it comes. That failure ends the
// calling goroutine inside hold, so hold never returns the func to its caller: hold then releases
// its hold itself, as the goroutine ends, and the relay writes the clients' bytes again.
func (r *relay) hold(t testing.TB, end waitEnd) (func(), error) {
	t.Helper()
	r.mu.Lock()
	r.holds++
	frozen := r.gate != nil || r.replies != nil
	r.mu.Unlock()
	release := sync.OnceFunc(func() {
		r.mu.Lock()
		r.holds--
		r.moved.Broadcast()
		r.mu.Unlock()
	})
	// await fails t when end comes, which ends this goroutine (runtime.Goexit, as t.Fatalf does)
	// before hold returns; the deferred call then releases the hold no caller can.
	returned := false
	defer func() {
		if !returned {
			release()
		}
	}()
	if frozen {
		returned = true
		return release, errors.New("the relay is frozen or holds the server's replies, so the server's answer to the relay's PING could not reach it")
	}
	err := r.await(t, end, "every client's bytes to the server to stop at the end of an operation", func() (string, bool, error) {
		var partway []string
		for j := range r.joins {
			if j.sent.broken != nil {
				return "", false, fmt.Errorf("the relay cannot read what the client on port %d sends as NATS protocol: %w", j.port(), j.sent.broken)
			}
			if j.writing || !j.sent.atBoundary() {
				partway = append(partway, fmt.Sprintf("port %d (writing %t, at the end of an operation %t)", j.port(), j.writing, j.sent.atBoundary()))
			}
		}
		slices.Sort(partway)
		return fmt.Sprintf("%d of %d connections part-way through an operation: %v", len(partway), len(r.joins), partway), len(partway) == 0, nil
	})
	returned = true
	return release, err
}

// enter waits while a hold is in force and j's stream to the server is at the end of an operation,
// unless the relay has closed, then marks a write of j's as under way until leave, and returns how
// much of data to write: all of it with no hold in force, or else the bytes that end the operation
// the stream is part-way through, so a hold stops it at the end of that operation.
func (r *relay) enter(j *joined, data []byte) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	for r.holds > 0 && !r.closed && j.sent.atBoundary() {
		r.moved.Wait()
	}
	j.writing = true
	if r.holds > 0 && !r.closed {
		return j.sent.toBoundary(data)
	}
	return len(data)
}

// leave ends the write to the server that enter began, which carried written.
func (r *relay) leave(j *joined, written []byte) {
	r.mu.Lock()
	j.sent.wrote(written)
	j.writing = false
	r.mu.Unlock()
}

// barrier sends the server a PING of the relay's own on each connection whose client has sent its
// CONNECT, with a hold in force, and returns once the server has answered each with its PONG or
// closed the connection, waiting until end (await). The server reads a connection in order and
// answers a PING only once it has processed everything before it, so every request a client sent
// before the hold has been processed: the server's unlocked read of a service import's account
// (Server.Reload), and the importing account's lock it takes after that read, are behind it, which
// orders them before a reload's write under that lock. The client never sees that PONG.
func (r *relay) barrier(t testing.TB, end waitEnd) error {
	t.Helper()
	type ping struct {
		j      *joined
		number int64
	}
	var pings []ping
	r.mu.Lock()
	for j := range r.joins {
		if !j.sent.connected {
			continue
		}
		j.injected++
		number := j.sent.pings + j.injected
		j.drop[number] = true
		pings = append(pings, ping{j, number})
	}
	r.mu.Unlock()
	for _, p := range pings {
		// A write that fails is a connection the server has closed, which the wait below sees.
		_, _ = p.j.upstream.Write([]byte("PING\r\n"))
	}
	return r.await(t, end, "the server's answer to the relay's PING on every connection", func() (string, bool, error) {
		var unanswered []string
		for _, p := range pings {
			if _, open := r.joins[p.j]; open && p.j.pongs < p.number {
				unanswered = append(unanswered, fmt.Sprintf("port %d (%d PONGs of the %d that answer it)", p.j.port(), p.j.pongs, p.number))
			}
		}
		return fmt.Sprintf("%d of %d PINGs unanswered on open connections: %v", len(unanswered), len(pings), unanswered), len(unanswered) == 0, nil
	})
}

// await waits until end (until), the end of the caller's Reload (testDeadline), for settled, called
// under the relay's mu, to say the relay's connections are where it wants them, or to answer an
// error, and returns that error. A relay that has closed has nothing to wait for. A try that finds
// the connections not yet there reads what settled names of them.
func (r *relay) await(t testing.TB, end waitEnd, what string, settled func() (reading string, done bool, err error)) error {
	t.Helper()
	var failed error
	until(t, end, what, func() (string, bool) {
		r.mu.Lock()
		defer r.mu.Unlock()
		reading, done, err := settled()
		switch {
		case err != nil:
			failed = err
			return err.Error(), true
		case r.closed:
			return "the relay has closed", true
		}
		return reading, done
	})
	return failed
}

// Close frees the port the relay held and releases every copy a freeze or a hold holds, which then
// runs on until one of its endpoints ends. It reports listener shutdown errors to t.
func (r *relay) Close(t testing.TB) {
	t.Helper()
	r.closing.Do(func() {
		close(r.done)
		// A child forked while the relay listens, such as a parallel test's child binary, inherits
		// a copy of the listener and can hold it after Close returns, until it execs or exits.
		// Closing the relay's descriptor alone leaves the address answering dials while any copy
		// is open.
		//
		// On Linux the shutdown stops the socket itself from listening, so every copy refuses
		// dials, and a copy still open blocks no SO_REUSEADDR bind such as Gate.Open's beside its
		// reservation.
		//
		// Holding ForkLock for reading across the shutdown and the close keeps a fork out
		// meanwhile, which gVisor needs before the next bind takes the port: in an issue pod, with
		// the shutdown alone, the regression test's gate rows failed their reopen with "bind:
		// address already in use", and with the lock held they pass.
		//
		// Elsewhere the close under ForkLock is all there is: Darwin refuses shutdown on a
		// listening socket with ENOTCONN, and StartGate refuses every system but Linux.
		syscall.ForkLock.RLock()
		if runtime.GOOS == "linux" {
			raw, err := r.listener.SyscallConn()
			if err != nil {
				t.Errorf("get the raw listener for relay at %s: %v", r.listener.Addr(), err)
			} else {
				var shutdownErr error
				if err := raw.Control(func(fd uintptr) {
					shutdownErr = syscall.Shutdown(int(fd), syscall.SHUT_RDWR)
				}); err != nil {
					t.Errorf("control the listener for relay at %s: %v", r.listener.Addr(), err)
				}
				if shutdownErr != nil {
					t.Errorf("shut down the listener for relay at %s: %v", r.listener.Addr(), shutdownErr)
				}
			}
		}
		_ = r.listener.Close()
		syscall.ForkLock.RUnlock()
		r.mu.Lock()
		r.closed = true
		r.moved.Broadcast()
		r.mu.Unlock()
	})
}

// maxControlLine bounds the control line a protocolStream keeps while it waits for the line's end.
// A message line past nats-server's max_control_line (4,096 bytes unless a configuration raises
// it) closes the client, so a line past a mebibyte is a stream that is not NATS protocol.
const maxControlLine = 1 << 20

// protocolStream reads one direction of a connection to a NATS server as the reading side's parser
// does: a control line ends at its LF, and a message line (PUB or HPUB from a client, MSG or HMSG
// from the server) is followed by as many bytes as its last field says and a CRLF (payloadAfter).
// It is shown the stream in order, in pieces split anywhere.
type protocolStream struct {
	// fromServer says the stream is the server's to the client.
	fromServer bool
	// line is the control line read so far, and payload how many bytes of the current message,
	// its CRLF among them, are still to come: 0 while a control line is being read.
	line    []byte
	payload int
	// broken is why the stream stopped reading as NATS protocol.
	broken error
	// connected says a client's stream has sent its CONNECT, and pings counts its PINGs.
	connected bool
	pings     int64
}

// atBoundary reports whether the stream so far ends between two operations.
func (p *protocolStream) atBoundary() bool {
	return p.broken == nil && len(p.line) == 0 && p.payload == 0
}

// toBoundary is how many bytes of data, the stream's next bytes, end the operation the stream is
// in: all of data when that end is beyond it, or when the stream cannot be read.
func (p *protocolStream) toBoundary(data []byte) int {
	if p.broken != nil {
		return len(data)
	}
	if p.payload > 0 {
		return min(p.payload, len(data))
	}
	end := bytes.IndexByte(data, '\n')
	if end < 0 {
		return len(data)
	}
	line := append(p.line[:len(p.line):len(p.line)], data[:end+1]...)
	payload, err := payloadAfter(line, p.fromServer)
	if err != nil {
		return len(data)
	}
	return min(end+1+payload, len(data))
}

// wrote records the next piece of a client's stream, which reached the server.
func (p *protocolStream) wrote(piece []byte) {
	for len(piece) > 0 && p.broken == nil {
		if p.payload > 0 {
			taken := min(p.payload, len(piece))
			p.payload -= taken
			piece = piece[taken:]
			continue
		}
		rest, whole := p.read(piece)
		piece = rest
		if !whole {
			return
		}
		switch operation(p.line) {
		case "CONNECT":
			p.connected = true
		case "PING":
			p.pings++
		}
		p.payload, p.broken = payloadAfter(p.line, p.fromServer)
		p.line = p.line[:0]
	}
}

// filter returns what of piece, the server's next bytes to the client, the client is to get: all
// of it but each PONG that drop, asked of every PONG in order, says to drop. A control line is
// passed on once it is whole, so no PONG is passed on in part; once the stream cannot be read,
// everything is passed on as it comes.
func (p *protocolStream) filter(piece []byte, drop func() bool) []byte {
	var passed []byte
	for len(piece) > 0 {
		if p.broken != nil {
			return append(passed, piece...)
		}
		if p.payload > 0 {
			taken := min(p.payload, len(piece))
			passed = append(passed, piece[:taken]...)
			p.payload -= taken
			piece = piece[taken:]
			continue
		}
		rest, whole := p.read(piece)
		piece = rest
		if !whole {
			if p.broken != nil {
				passed = append(passed, p.line...)
				p.line = nil
			}
			return passed
		}
		if operation(p.line) != "PONG" || !drop() {
			passed = append(passed, p.line...)
			p.payload, p.broken = payloadAfter(p.line, p.fromServer)
		}
		p.line = p.line[:0]
	}
	return passed
}

// read adds piece to the control line being read, up to the line's LF, and returns the rest of
// piece and whether the line is now whole.
func (p *protocolStream) read(piece []byte) ([]byte, bool) {
	end := bytes.IndexByte(piece, '\n')
	if end < 0 {
		p.line = append(p.line, piece...)
		if len(p.line) > maxControlLine {
			p.broken = fmt.Errorf("a control line runs past %d bytes", maxControlLine)
		}
		return nil, false
	}
	p.line = append(p.line, piece[:end+1]...)
	return piece[end+1:], true
}

// operation is the operation a control line names, in upper case, as the server reads it.
func operation(line []byte) string {
	fields := bytes.Fields(line)
	if len(fields) == 0 {
		return ""
	}
	return strings.ToUpper(string(fields[0]))
}

// payloadAfter is how many bytes follow the control line line before the next one: a message's
// payload and its CRLF after a PUB or an HPUB from a client, whose line it reads with messageLine,
// or after a MSG or an HMSG from the server, whose size it reads with messageSize; none after any
// other operation. A message line of a form its reader refuses is an error, which says why.
func payloadAfter(line []byte, fromServer bool) (int, error) {
	fields := bytes.Fields(line)
	if len(fields) == 0 {
		return 0, nil
	}
	arguments := len(fields) - 1
	switch op := strings.ToUpper(string(fields[0])); {
	case !fromServer && (op == "PUB" || op == "HPUB"):
		_, size, err := messageLine(line)
		if err != nil {
			return 0, err
		}
		return size + len("\r\n"), nil
	case fromServer && op == "MSG":
		// MSG <subject> <sid> [reply-to] <#bytes>
		if arguments != 3 && arguments != 4 {
			return 0, fmt.Errorf("a MSG line has %d arguments: %q", arguments, line)
		}
	case fromServer && op == "HMSG":
		// HMSG <subject> <sid> [reply-to] <#header bytes> <#total bytes>
		if arguments != 4 && arguments != 5 {
			return 0, fmt.Errorf("an HMSG line has %d arguments: %q", arguments, line)
		}
	default:
		return 0, nil
	}
	size, ok := messageSize(fields[len(fields)-1])
	if !ok {
		return 0, fmt.Errorf("a message line's size is not a count of bytes: %q", line)
	}
	return size + len("\r\n"), nil
}

// forcedHold is the forcing of dispatch://INFRA-8440 (plan task t-5061, step 4): it holds one
// operation a client sends past nats.go's 5 s default wait, so a test whose JetStream context keeps
// that wait fails at the held request, and one whose context waits to the test's deadline (MaxWait,
// RequestTimeout) passes. It reads only what a client sends to a server's client port
// (joinClient), and only while one of these variables is set:
//
//   - TESTNATS_FREEZE_LOG=1 holds nothing and prints, for each PUB or HPUB a client sends,
//     "testnats forced hold: log <verb> <subject> match <n> <first 80 bytes of the message>", the
//     bytes Go-quoted (an HPUB's headers, then its payload), where n counts the operations so far
//     that match the trigger below;
//   - TESTNATS_FREEZE_SUBJECT=<prefix> sets the trigger, with TESTNATS_FREEZE_CONTAINS=<text>
//     (any message when unset) and TESTNATS_FREEZE_NTH=<n> (1 when unset): the n-th PUB or HPUB
//     whose subject starts with prefix and whose headers and payload hold text freezes the relay
//     that read it (relay.freeze, the gate Server.Freeze closes) for TESTNATS_FREEZE_FOR (a Go
//     duration, 6s when unset), once in the process, before any byte of that operation reaches
//     the server, and prints "testnats forced hold: froze the relay <span> at <verb> <subject>
//     match <n>". Until it fires, the relay keeps each operation a client sends until the
//     operation is whole, so the one it fires on is held from its first byte. TESTNATS_FREEZE_LOG=1
//     wins: a logging run freezes nothing.
//
// Both lines go to stdout, where go test -v and go test -json keep them as the running test's
// output, and each starts "testnats forced hold:", the fired line forced-run.sh reads. The count is
// the process's, over every client port's relay, in the order the relays read the operations.
type forcedHold struct {
	// log says the run prints each publish and holds nothing.
	log bool
	// trigger says TESTNATS_FREEZE_SUBJECT is set; subject, contains and nth are the trigger.
	trigger  bool
	subject  string
	contains []byte
	nth      int
	// span is how long the freeze holds the relay.
	span time.Duration

	mu sync.Mutex
	// matched is how many operations have matched the trigger so far, and fired whether the
	// freeze has run.
	matched int
	fired   bool
}

// forcing is the process's forcedHold, read from the environment once, or nil while neither
// TESTNATS_FREEZE_LOG=1 nor TESTNATS_FREEZE_SUBJECT is set. A setting it cannot read panics, so a
// run meant to be forced never goes on unforced.
var forcing = sync.OnceValue(func() *forcedHold {
	h := &forcedHold{
		log:      os.Getenv("TESTNATS_FREEZE_LOG") == "1",
		subject:  os.Getenv("TESTNATS_FREEZE_SUBJECT"),
		contains: []byte(os.Getenv("TESTNATS_FREEZE_CONTAINS")),
		nth:      1,
		span:     6 * time.Second,
	}
	h.trigger = h.subject != ""
	if !h.log && !h.trigger {
		return nil
	}
	if value := os.Getenv("TESTNATS_FREEZE_NTH"); value != "" {
		nth, err := strconv.Atoi(value)
		if err != nil || nth < 1 {
			panic(fmt.Sprintf("testnats: TESTNATS_FREEZE_NTH=%q is not a count of 1 or more", value))
		}
		h.nth = nth
	}
	if value := os.Getenv("TESTNATS_FREEZE_FOR"); value != "" {
		span, err := time.ParseDuration(value)
		if err != nil || span <= 0 {
			panic(fmt.Sprintf("testnats: TESTNATS_FREEZE_FOR=%q is not a Go duration above 0", value))
		}
		h.span = span
	}
	return h
})

// armed reports whether the trigger is yet to fire.
func (h *forcedHold) armed() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.trigger && !h.log && !h.fired
}

// judge counts a client's whole verb operation on subject, whose headers and payload are message,
// against the trigger, prints it on a logging run, and returns the count so far and whether the
// freeze is to hold this operation.
func (h *forcedHold) judge(verb, subject string, message []byte) (int, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	matches := strings.HasPrefix(subject, h.subject) && bytes.Contains(message, h.contains)
	if matches {
		h.matched++
	}
	if h.log {
		fmt.Printf("testnats forced hold: log %s %s match %d %q\n", verb, subject, h.matched, message[:min(len(message), 80)])
		return h.matched, false
	}
	if !matches || h.fired || !h.trigger || h.matched != h.nth {
		return h.matched, false
	}
	h.fired = true
	return h.matched, true
}

// freeze freezes r, the relay that read op, for the forcing's span and says so; the thaw comes
// from a timer, so the relay's own copies wait at the gate as they wait for any thaw (pass). The
// span is the forcing's subject, a fixed wait on purpose.
func (h *forcedHold) freeze(r *relay, op forcedOp) {
	thaw := r.freeze()
	fmt.Printf("testnats forced hold: froze the relay %s at %s %s match %d\n", h.span, op.verb, op.subject, op.n)
	time.AfterFunc(h.span, thaw)
}

// forcedOp is the operation the trigger fired on: its verb, its subject and its count.
type forcedOp struct {
	verb, subject string
	n             int
}

// forcedStream is the forcing's reading of one client's stream to the server, in whole
// operations, as the stream's own reading does (protocolStream, operation, payloadAfter).
type forcedStream struct {
	hold *forcedHold
	ops  protocolStream
	// verb and subject name the message being read, and message holds what of it ops has read
	// after its control line: an HPUB's headers, then the payload, then the message's CRLF.
	verb, subject string
	message       []byte
	// kept is the operation being read, from its first byte, while the trigger is armed: the relay
	// writes none of it until it is whole.
	kept []byte
}

// newForcedStream is the forcing's reading of a new client's stream, or nil while no
// TESTNATS_FREEZE_ variable is set.
func newForcedStream() *forcedStream {
	h := forcing()
	if h == nil {
		return nil
	}
	return &forcedStream{hold: h}
}

// split reads data, the client's next bytes, end saying the client's stream ends after them, and
// returns what the relay writes to the server now. When the trigger fires on an operation data
// completes, it returns that operation too, and after, the bytes from that operation's first on,
// which the relay writes once the freeze thaws. While the trigger is armed, the bytes of an
// operation data leaves part-way are kept for the next call, unless the stream ends; a stream
// the relay cannot read as NATS protocol passes as it comes from there on, as toBoundary passes it.
func (s *forcedStream) split(data []byte, end bool) (now []byte, fired *forcedOp, after []byte) {
	armed := s.hold.armed()
	stream := data
	// owned says stream is an array of the relay's own, kept and data after it, rather than the
	// read buffer the client's next read reuses.
	owned := len(s.kept) > 0
	if owned {
		stream = append(s.kept, data...)
		s.kept = nil
	}
	if !armed && !s.hold.log {
		return stream, nil, nil
	}
	// start is where the operation being read began in stream: at its start, since kept holds
	// that operation from its first byte, or after the last whole operation.
	start := 0
	for i := len(stream) - len(data); i < len(stream) && s.ops.broken == nil; {
		if s.ops.payload > 0 {
			taken := min(s.ops.payload, len(stream)-i)
			s.message = append(s.message, stream[i:i+taken]...)
			s.ops.payload -= taken
			i += taken
			if s.ops.payload > 0 {
				continue
			}
			n, fire := s.hold.judge(s.verb, s.subject, s.message[:len(s.message)-len("\r\n")])
			if fire {
				return stream[:start], &forcedOp{verb: s.verb, subject: s.subject, n: n}, stream[start:]
			}
			start = i
			continue
		}
		rest, whole := s.ops.read(stream[i:])
		i = len(stream) - len(rest)
		if !whole {
			continue
		}
		s.ops.payload, s.ops.broken = payloadAfter(s.ops.line, false)
		if s.ops.payload > 0 {
			// payloadAfter has read the line as a PUB or an HPUB line (messageLine), whose
			// message follows.
			subject, _, _ := messageLine(s.ops.line)
			s.verb, s.subject, s.message = operation(s.ops.line), string(s.ops.line[subject[0]:subject[1]]), s.message[:0]
		} else {
			start = i
		}
		s.ops.line = s.ops.line[:0]
	}
	if !armed || end || s.ops.broken != nil {
		return stream, nil, nil
	}
	switch {
	case start == len(stream):
	case owned:
		// The next call appends past stream's end, so now, the part before start, stays as it is
		// until it is written.
		s.kept = stream[start:]
	default:
		s.kept = append([]byte(nil), stream[start:]...)
	}
	return stream[:start], nil, nil
}
