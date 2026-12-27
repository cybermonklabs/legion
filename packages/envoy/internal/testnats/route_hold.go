package testnats

import (
	"io"
	"net"
	"regexp"
	"sync"
	"sync/atomic"
	"testing"
)

// routeHolds holds the bytes that one member sends another, and lets every other route pass.
type routeHolds struct {
	mu    sync.Mutex
	gates map[[2]string]chan struct{}
}

func (h *routeHolds) pass(from, to string, done <-chan struct{}) {
	h.mu.Lock()
	gate := h.gates[[2]string{from, to}]
	h.mu.Unlock()
	if gate == nil {
		return
	}
	select {
	case <-gate:
	case <-done:
	}
}

// HoldRoute keeps what member from sends member to on its way until the returned function is called.
func (c *Cluster) HoldRoute(t testing.TB, from, to int) func() {
	t.Helper()
	pair, gate := [2]string{c.Name(from), c.Name(to)}, make(chan struct{})
	c.holds.mu.Lock()
	c.holds.gates[pair] = gate
	c.holds.mu.Unlock()
	return sync.OnceFunc(func() {
		c.holds.mu.Lock()
		delete(c.holds.gates, pair)
		c.holds.mu.Unlock()
		close(gate)
	})
}

var routeName = regexp.MustCompile(`"server_name":"([^"]+)"`)

// joinRoute passes a route's bytes, and learns the member that dialed from the INFO it sends.
func (r *relay) joinRoute(client, upstream net.Conn, ended func()) {
	var dialer atomic.Pointer[string]
	named := func() string {
		if name := dialer.Load(); name != nil {
			return *name
		}
		return ""
	}
	go func() {
		defer ended()
		var head []byte
		r.streamRoute(upstream, client, func(data []byte) (string, string) {
			if dialer.Load() == nil && len(head) < 64*1024 {
				head = append(head, data...)
				if found := routeName.FindSubmatch(head); found != nil {
					name := string(found[1])
					dialer.Store(&name)
				}
			}
			return named(), r.member
		})
	}()
	defer ended()
	r.streamRoute(client, upstream, func([]byte) (string, string) { return r.member, named() })
}

func (r *relay) streamRoute(dst io.Writer, src io.Reader, between func([]byte) (from, to string)) {
	buffer := make([]byte, 32*1024)
	for {
		r.pass()
		read, err := src.Read(buffer)
		if read > 0 {
			r.pass()
			from, to := between(buffer[:read])
			r.holdsOf.pass(from, to, r.done)
			if _, err := dst.Write(buffer[:read]); err != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}
