package receiver

import (
	"bytes"
	"net"
	"net/http"
	"strconv"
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
// It also sees each answer net/http writes for a request no handler ran for, which this receiver
// must count: 431 for a request line and headers past maxRequestHeaderBytes, and the 400, 417, 501
// and 505 net/http answers a request it cannot read as HTTP. net/http writes those answers on the
// connection itself, so the connection reports them (refusedByServer), under the route of its
// first request line where it read that line whole, and NoRoute otherwise: the bytes read after an
// answer can begin anywhere in a later request net/http has already buffered, so they name no
// request line.
type requestConnection struct {
	net.Conn
	clock           clock.Clock
	refusedByServer func(route delivery.Route, status int)
	mu              sync.Mutex
	at              time.Time
	buffered        time.Time
	line            []byte // the first request line's first bytes, up to requestLineCap
	lineWhole       bool   // the first request line was read to its end
	later           bool   // the connection answered its first request, so no line is read
	handled         bool   // a handler ran for the request, or its refusal was reported
}

// requestLineCap is the most of a request line kept to name its route: a route's method and
// path, with room to spare.
const requestLineCap = 256

// answerLines are how Go 1.27's net/http begins each answer it writes, its refusals of a request no
// handler ran for among them: in HTTP/1.1, and in HTTP/1.0 where it answers an HTTP/1.0 request in
// that request's own protocol (writeStatusLine), as its 417 for an Expect other than 100-continue.
var answerLines = [][]byte{[]byte("HTTP/1.1 "), []byte("HTTP/1.0 ")}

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
		if !c.later && !c.lineWhole {
			read := p[:n]
			end := bytes.IndexByte(read, '\n')
			if end >= 0 {
				read, c.lineWhole = read[:end], true
			}
			c.line = append(c.line, read[:min(len(read), requestLineCap-len(c.line))]...)
		}
		c.mu.Unlock()
	}
	return n, err
}

func (c *requestConnection) Write(p []byte) (int, error) {
	if status := refusalStatus(p); status != 0 {
		c.mu.Lock()
		report := !c.handled && c.refusedByServer != nil
		c.handled = true
		route := NoRoute
		if c.lineWhole {
			route = lineRoute(string(c.line))
		}
		c.mu.Unlock()
		if report {
			c.refusedByServer(route, status)
		}
	}
	return c.Conn.Write(p)
}

// refusalStatus is the status of the answer p begins where that is a 4xx or 5xx status line, and
// 0 otherwise.
func refusalStatus(p []byte) int {
	var rest []byte
	ok := false
	for _, line := range answerLines {
		if rest, ok = bytes.CutPrefix(p, line); ok {
			break
		}
	}
	if !ok || len(rest) < 4 || rest[3] != ' ' {
		return 0
	}
	status, err := strconv.Atoi(string(rest[:3]))
	if err != nil || status < 400 || status > 599 {
		return 0
	}
	return status
}

// handling marks that a handler runs for the connection's current request, so no answer written
// for it is net/http's own refusal.
func (c *requestConnection) handling() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.handled = true
}

// reset readies the connection for its next request once it answered one: that request's line is
// never read (requestConnection), so a refusal of it counts under NoRoute.
func (c *requestConnection) reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.at.IsZero() {
		c.buffered = c.at
	}
	c.at = time.Time{}
	c.line, c.lineWhole, c.later, c.handled = nil, false, true, false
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

func requestStart(req *http.Request, c clock.Clock) time.Time {
	// net/http dispatches each HTTP/2 stream after decoding its own header
	// block. A read timestamp on the shared socket would bind one stream to another.
	if req.ProtoMajor == 2 {
		return c.Now()
	}
	if conn, ok := req.Context().Value(firstByteKey{}).(*requestConnection); ok {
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
