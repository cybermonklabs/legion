package receiver

import (
	"bytes"
	"context"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/intake/delivery"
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
//
// It also sees the one answer net/http writes for a request no handler ran for that this receiver
// must count: 431 for a request line and headers past maxRequestHeaderBytes. net/http writes that
// answer on the connection itself, so the connection reports it (refusedHeaders), with the route
// of the request line it read.
type requestConnection struct {
	net.Conn
	clock          clock.Clock
	refusedHeaders func(delivery.Route)
	mu             sync.Mutex
	at             time.Time
	buffered       time.Time
	line           []byte // the request's first bytes, up to its line's end or requestLineCap
	lineRead       bool
	handled        bool // a handler ran for the request, or its refusal was reported
}

// requestLineCap is the most of a request line kept to name its route: a route's method and
// path, with room to spare.
const requestLineCap = 256

// headersRefused is how net/http v1.27 begins its answer to a request whose line and headers pass
// MaxHeaderBytes or MaxHeaderValueCount.
var headersRefused = []byte("HTTP/1.1 431 ")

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
		if !c.lineRead {
			read := p[:min(n, requestLineCap-len(c.line))]
			if end := bytes.IndexByte(read, '\n'); end >= 0 {
				read, c.lineRead = read[:end], true
			}
			c.line = append(c.line, read...)
			c.lineRead = c.lineRead || len(c.line) >= requestLineCap
		}
		c.mu.Unlock()
	}
	return n, err
}

func (c *requestConnection) Write(p []byte) (int, error) {
	if bytes.HasPrefix(p, headersRefused) {
		c.mu.Lock()
		report := !c.handled && c.refusedHeaders != nil
		c.handled = true
		line := string(c.line)
		c.mu.Unlock()
		if report {
			c.refusedHeaders(lineRoute(line))
		}
	}
	return c.Conn.Write(p)
}

// handling marks that a handler runs for the connection's current request, so no answer written
// for it is net/http's own refusal.
func (c *requestConnection) handling() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.handled = true
}

func (c *requestConnection) reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.at.IsZero() {
		c.buffered = c.at
	}
	c.at = time.Time{}
	c.line, c.lineRead, c.handled = c.line[:0], false, false
}

// lineRoute is the route whose path a request line names, NoRoute for any other.
func lineRoute(line string) delivery.Route {
	fields := strings.Fields(line)
	if len(fields) < 2 {
		return NoRoute
	}
	path, _, _ := strings.Cut(fields[1], "?")
	for _, route := range Routes() {
		if path == route.Path {
			return route.Route
		}
	}
	return NoRoute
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
