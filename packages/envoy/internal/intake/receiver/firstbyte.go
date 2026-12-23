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

type requestConnection struct {
	net.Conn
	clock           clock.Clock
	refusedByServer func(route delivery.Route, status int)
	mu              sync.Mutex
	at              time.Time
	buffered        time.Time
	line            []byte
	lineWhole       bool
	later           bool
	handled         bool
}

const requestLineCap = 256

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
	c.line, c.lineWhole, c.later, c.handled = nil, false, true, false
}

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
	if req.ProtoMajor == 2 {
		return c.Now()
	}
	if conn, ok := req.Context().Value(firstByteKey{}).(*requestConnection); ok {
		conn.mu.Lock()
		at := conn.at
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
