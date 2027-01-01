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

type StallRelay struct {
	listener   net.Listener
	target     string
	url        string
	readBuffer int

	mu          sync.Mutex
	conns       []*stallConn
	accepted    int
	untilFreeze int
	frozen      chan struct{}
}

type stallConn struct {
	client, server net.Conn
	gate           chan struct{}
	stalled        bool
	dropServer     bool
	parked         chan struct{}
	parkOnce       *sync.Once
	readSince      bytes.Buffer
	ended          chan struct{}
}

const smallestReadBuffer = 1

func StartStallRelay(t testing.TB, target string) *StallRelay {
	t.Helper()
	return startStallRelay(t, target, smallestReadBuffer)
}

// StartBulkStallRelay is StartStallRelay for a test that sends messages of hundreds of KiB before
// the stall. Through the least receive buffer one such message can take longer to pass than a
// client waits for its pings' answers, and the client then gives the connection up before the stall.
func StartBulkStallRelay(t testing.TB, target string) *StallRelay {
	t.Helper()
	return startStallRelay(t, target, 256<<10)
}

func startStallRelay(t testing.TB, target string, readBuffer int) *StallRelay {
	t.Helper()
	server, err := url.Parse(target)
	if err != nil || server.Host == "" {
		t.Fatalf("read the NATS URL %q the stall relay relays to: %v", target, err)
	}
	config := net.ListenConfig{Control: func(_, _ string, raw syscall.RawConn) error {
		var set error
		if err := raw.Control(func(fd uintptr) {
			set = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_RCVBUF, readBuffer)
		}); err != nil {
			return err
		}
		return set
	}}
	listener, err := config.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for the stall relay: %v", err)
	}
	relayed := *server
	relayed.Host = listener.Addr().String()
	r := &StallRelay{listener: listener, target: server.Host, url: relayed.String(), readBuffer: readBuffer}
	t.Cleanup(r.close)
	go r.serve()
	return r
}

func (r *StallRelay) URL() string { return r.url }

func (r *StallRelay) Accepted() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.accepted
}

func (r *StallRelay) Stall() { r.stall(true) }

func (r *StallRelay) Freeze() { r.stall(false) }

// FreezeOnceRead freezes the relay (Freeze) once its clients have sent it n more bytes in all, and
// closes the channel it returns then. It freezes a client inside a transfer longer than n. A Freeze
// before the transfer can land in another request of the client's instead, whose missing answer makes
// the client give the frozen connection up for one that is not frozen.
func (r *StallRelay) FreezeOnceRead(n int) <-chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.untilFreeze, r.frozen = n, make(chan struct{})
	return r.frozen
}

func (r *StallRelay) countLocked(n int) {
	if r.untilFreeze <= 0 {
		return
	}
	if r.untilFreeze -= n; r.untilFreeze <= 0 {
		r.stallLocked(false)
		close(r.frozen)
	}
}

func (r *StallRelay) stall(dropServer bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.stallLocked(dropServer)
}

func (r *StallRelay) stallLocked(dropServer bool) {
	for _, c := range r.conns {
		if c.gate == nil {
			c.gate, c.parked, c.parkOnce = make(chan struct{}), make(chan struct{}), new(sync.Once)
		}
		c.stalled = true
		c.dropServer = dropServer
	}
}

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
		if peekErr != nil && !errors.Is(peekErr, syscall.EAGAIN) && !errors.Is(peekErr, syscall.ECONNRESET) {
			t.Fatalf("peek a stalled connection's socket: %v", peekErr)
		}
		if n > 0 {
			read.Write(peek[:n])
		}
	}
	return read.Bytes()
}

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
		if err := client.(*net.TCPConn).SetReadBuffer(r.readBuffer); err != nil {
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

const stallReadBuffer = 512

func (r *StallRelay) toServer(c *stallConn) {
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
			r.countLocked(n)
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
	_ = c.server.(*net.TCPConn).CloseWrite()
}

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

func (r *StallRelay) toClient(c *stallConn) {
	defer close(c.ended)
	defer func() {
		_ = c.server.Close()
		_ = c.client.Close()
	}()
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
