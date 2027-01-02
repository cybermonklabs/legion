//go:build unix

package testnats

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
)

type relay struct {
	listener      *net.TCPListener
	target        func() (string, error)
	clientPort    bool
	announce      string
	done          chan struct{}
	closing       sync.Once
	loginObserver atomic.Pointer[func(string, string)]

	mu      sync.Mutex
	gate    chan struct{}
	replies chan struct{}
	holds   int
	closed  bool
	moved   *sync.Cond
	joins   map[*joined]struct{}
	links   map[int]chan struct{}
}

type joined struct {
	upstream net.Conn
	sent     protocolStream
	writing  bool
	injected int64
	pongs    int64
	drop     map[int64]bool
	received protocolStream
}

func (j *joined) port() int { return j.upstream.LocalAddr().(*net.TCPAddr).Port }

func newRelay(listener *net.TCPListener, target func() (string, error), clientPort bool, announce string) *relay {
	r := &relay{listener: listener, target: target, clientPort: clientPort, announce: announce, done: make(chan struct{}), joins: map[*joined]struct{}{}, links: map[int]chan struct{}{}}
	r.moved = sync.NewCond(&r.mu)
	go r.serve()
	return r
}

func (r *relay) serve() {
	for {
		client, err := r.listener.Accept()
		if err != nil {
			return
		}
		go r.join(client)
	}
}

func (r *relay) observeLoginClose(client net.Conn, reason string) {
	if observe := r.loginObserver.Load(); observe != nil {
		(*observe)(client.RemoteAddr().String(), reason)
	}
}

func (r *relay) join(client net.Conn) {
	address, err := r.target()
	if err != nil {
		r.observeLoginClose(client, "relay closed: no backend")
		_ = client.Close()
		return
	}
	upstream, err := net.Dial("tcp", address)
	if err != nil {
		r.observeLoginClose(client, "relay closed: backend dial failed")
		_ = client.Close()
		return
	}
	if r.clientPort {
		r.joinClient(client, upstream)
		return
	}
	port := upstream.LocalAddr().(*net.TCPAddr).Port
	r.mu.Lock()
	r.links[port] = nil
	r.mu.Unlock()
	ended := sync.OnceFunc(func() {
		_ = upstream.Close()
		_ = client.Close()
		r.mu.Lock()
		delete(r.links, port)
		r.mu.Unlock()
	})
	go func() {
		defer ended()
		r.stream(upstream, client, port)
	}()
	defer ended()
	r.stream(client, upstream, port)
}

func (r *relay) joinClient(client, upstream net.Conn) {
	j := &joined{upstream: upstream, drop: map[int64]bool{}, received: protocolStream{fromServer: true, announce: r.announce}}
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
			reason := "relay closed: backend read failed"
			if errors.Is(err, io.EOF) {
				reason = "relay closed: backend EOF"
			}
			r.observeLoginClose(client, reason)
			return
		}
	}
}

func (r *relay) pong(j *joined) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	j.pongs++
	own := j.drop[j.pongs]
	delete(j.drop, j.pongs)
	return own
}

func (r *relay) streamClient(j *joined, upstream, client net.Conn) {
	buffer := make([]byte, 32*1024)
	for {
		r.pass()
		read, err := client.Read(buffer)
		for rest := buffer[:read]; len(rest) > 0; {
			r.pass()
			written, werr := upstream.Write(rest[:r.enter(j, rest)])
			r.leave(j, rest[:written])
			if werr != nil {
				return
			}
			rest = rest[written:]
		}
		if err != nil {
			if half, ok := upstream.(interface{ CloseWrite() error }); ok {
				_ = half.CloseWrite()
			}
			return
		}
	}
}

func (r *relay) stream(dst io.Writer, src io.Reader, port int) {
	buffer := make([]byte, 32*1024)
	for {
		r.passLink(port)
		read, err := src.Read(buffer)
		if read > 0 {
			r.passLink(port)
			if _, err := dst.Write(buffer[:read]); err != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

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

func (r *relay) passLink(port int) {
	r.pass()
	r.mu.Lock()
	gate := r.links[port]
	r.mu.Unlock()
	if gate == nil {
		return
	}
	select {
	case <-gate:
	case <-r.done:
	}
}

func (r *relay) freezeLinks(ports []int) (thaw func(), frozen int) {
	gate := make(chan struct{})
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, port := range ports {
		if held, joined := r.links[port]; joined && held == nil {
			r.links[port] = gate
			frozen++
		}
	}
	return sync.OnceFunc(func() {
		r.mu.Lock()
		for port, held := range r.links {
			if held == gate {
				r.links[port] = nil
			}
		}
		r.mu.Unlock()
		close(gate)
	}), frozen
}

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

func (r *relay) freeze() func() { return r.shut(&r.gate) }

func (r *relay) freezeReplies() func() { return r.shut(&r.replies) }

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
		if !owned {
			return
		}
		close(held)
	})
}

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

func (r *relay) leave(j *joined, written []byte) {
	r.mu.Lock()
	j.sent.wrote(written)
	j.writing = false
	r.mu.Unlock()
}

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

func (r *relay) Close(t testing.TB) {
	t.Helper()
	if err := r.close(); err != nil {
		t.Errorf("%v", err)
	}
}

func (r *relay) close() error {
	var err error
	r.closing.Do(func() {
		close(r.done)
		syscall.ForkLock.RLock()
		if runtime.GOOS == "linux" {
			raw, rawErr := r.listener.SyscallConn()
			if rawErr != nil {
				err = fmt.Errorf("get the raw listener for relay at %s: %w", r.listener.Addr(), rawErr)
			} else {
				var shutdownErr error
				if controlErr := raw.Control(func(fd uintptr) {
					shutdownErr = syscall.Shutdown(int(fd), syscall.SHUT_RDWR)
				}); controlErr != nil {
					err = fmt.Errorf("control the listener for relay at %s: %w", r.listener.Addr(), controlErr)
				}
				if shutdownErr != nil {
					err = errors.Join(err, fmt.Errorf("shut down the listener for relay at %s: %w", r.listener.Addr(), shutdownErr))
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
	return err
}

const maxControlLine = 1 << 20

type protocolStream struct {
	fromServer bool
	line       []byte
	payload    int
	broken     error
	connected  bool
	pings      int64
	announce   string
}

func (p *protocolStream) atBoundary() bool {
	return p.broken == nil && len(p.line) == 0 && p.payload == 0
}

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

func (p *protocolStream) wrote(piece []byte) {
	p.lines(piece, func(line []byte) {
		switch operation(line) {
		case "CONNECT":
			p.connected = true
		case "PING":
			p.pings++
		}
	})
}

func (p *protocolStream) lines(piece []byte, whole func(line []byte)) {
	for len(piece) > 0 && p.broken == nil {
		if p.payload > 0 {
			taken := min(p.payload, len(piece))
			p.payload -= taken
			piece = piece[taken:]
			continue
		}
		rest, done := p.read(piece)
		piece = rest
		if !done {
			return
		}
		whole(p.line)
		p.payload, p.broken = payloadAfter(p.line, p.fromServer)
		p.line = p.line[:0]
	}
}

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
		switch op := operation(p.line); {
		case op == "PONG" && drop():
		case op == "INFO" && p.announce != "":
			line, err := announced(p.line, p.announce)
			if err != nil {
				p.broken = err
				line = p.line
			}
			passed = append(passed, line...)
		default:
			passed = append(passed, p.line...)
			p.payload, p.broken = payloadAfter(p.line, p.fromServer)
		}
		p.line = p.line[:0]
	}
	return passed
}

func announced(line []byte, version string) ([]byte, error) {
	body := bytes.TrimSpace(line)
	if len(body) < len("INFO") {
		return nil, fmt.Errorf("an INFO line holds no object: %q", line)
	}
	var info map[string]json.RawMessage
	if err := json.Unmarshal(bytes.TrimSpace(body[len("INFO"):]), &info); err != nil {
		return nil, fmt.Errorf("an INFO line's object does not decode: %w: %q", err, line)
	}
	quoted, err := json.Marshal(version)
	if err != nil {
		return nil, err
	}
	info["version"] = quoted
	object, err := json.Marshal(info)
	if err != nil {
		return nil, err
	}
	return append(append([]byte("INFO "), object...), "\r\n"...), nil
}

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

func operation(line []byte) string {
	fields := bytes.Fields(line)
	if len(fields) == 0 {
		return ""
	}
	return strings.ToUpper(string(fields[0]))
}

func payloadAfter(line []byte, fromServer bool) (int, error) {
	fields := bytes.Fields(line)
	if len(fields) == 0 {
		return 0, nil
	}
	arguments := len(fields) - 1
	switch op := strings.ToUpper(string(fields[0])); {
	case !fromServer && (op == "PUB" || op == "HPUB"):
		_, _, size, err := messageLine(line)
		if err != nil {
			return 0, err
		}
		return size + len("\r\n"), nil
	case fromServer && op == "MSG":
		if arguments != 3 && arguments != 4 {
			return 0, fmt.Errorf("a MSG line has %d arguments: %q", arguments, line)
		}
	case fromServer && op == "HMSG":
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
