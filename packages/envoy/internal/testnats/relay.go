//go:build unix

package testnats

import (
	"errors"
	"fmt"
	"io"
	"net"
	"runtime"
	"slices"
	"sync"
	"syscall"
	"testing"

	"github.com/sjawhar/envoy/internal/natsstream"
)

type relay struct {
	listener   *net.TCPListener
	target     func() (string, error)
	clientPort bool
	announce   string
	done       chan struct{}
	closing    sync.Once

	mu      sync.Mutex
	gate    chan struct{}
	replies chan struct{}
	holds   int
	closed  bool
	moved   *sync.Cond
	joins   map[*joined]struct{}
}

type joined struct {
	upstream net.Conn
	sent     natsstream.Stream
	writing  bool
	injected int64
	pongs    int64
	drop     map[int64]bool
	received natsstream.Stream
}

func (j *joined) port() int { return j.upstream.LocalAddr().(*net.TCPAddr).Port }

func newRelay(listener *net.TCPListener, target func() (string, error), clientPort bool, announce string) *relay {
	r := &relay{listener: listener, target: target, clientPort: clientPort, announce: announce, done: make(chan struct{}), joins: map[*joined]struct{}{}}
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

func (r *relay) joinClient(client, upstream net.Conn) {
	j := &joined{upstream: upstream, drop: map[int64]bool{}, received: natsstream.Stream{FromServer: true, Announce: r.announce}}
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
			passed := j.received.Filter(buffer[:read], func() bool { return r.pong(j) })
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
			if j.sent.Broken != nil {
				return "", false, fmt.Errorf("the relay cannot read what the client on port %d sends as NATS protocol: %w", j.port(), j.sent.Broken)
			}
			if j.writing || !j.sent.AtBoundary() {
				partway = append(partway, fmt.Sprintf("port %d (writing %t, at the end of an operation %t)", j.port(), j.writing, j.sent.AtBoundary()))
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
	for r.holds > 0 && !r.closed && j.sent.AtBoundary() {
		r.moved.Wait()
	}
	j.writing = true
	if r.holds > 0 && !r.closed {
		return j.sent.ToBoundary(data)
	}
	return len(data)
}

func (r *relay) leave(j *joined, written []byte) {
	r.mu.Lock()
	j.sent.Wrote(written)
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
		if !j.sent.Connected {
			continue
		}
		j.injected++
		number := j.sent.Pings + j.injected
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
	r.closing.Do(func() {
		close(r.done)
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
