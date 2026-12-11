package receiver

import (
	"context"
	"net"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
)

type firstByteKey struct{}

type requestListener struct {
	net.Listener
	clock clock.Clock
}

func (l *requestListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &requestConnection{Conn: conn, clock: l.clock}, nil
}

// requestConnection records arrival before net/http finishes the headers. Idle
// resets it for the next request on a keep-alive connection. The stamp lives on
// the connection's request context, not in any sender-controlled header.
type requestConnection struct {
	net.Conn
	clock    clock.Clock
	mu       sync.Mutex
	at       time.Time
	buffered time.Time
}

// CloseWrite preserves net/http's half-close when a refusal leaves an upload unread.
func (c *requestConnection) CloseWrite() error {
	if conn, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return conn.CloseWrite()
	}
	return nil
}

func (c *requestConnection) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 {
		c.mu.Lock()
		if c.at.IsZero() {
			c.at = c.clock.Now()
		}
		c.mu.Unlock()
	}
	return n, err
}
func (c *requestConnection) reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.at.IsZero() {
		c.buffered = c.at
	}
	c.at = time.Time{}
}
func firstByte(ctx context.Context, c clock.Clock) time.Time {
	if conn, ok := ctx.Value(firstByteKey{}).(*requestConnection); ok {
		conn.mu.Lock()
		at := conn.at
		// net/http can already hold a pipelined request in its buffer, with
		// no new socket read after Idle. Keep the earlier read's bound rather
		// than giving those bytes a fresh deadline when their handler starts.
		if at.IsZero() {
			at = conn.buffered
		}
		conn.mu.Unlock()
		if !at.IsZero() {
			return at
		}
	}
	return c.Now()
}
