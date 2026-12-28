package docs

import (
	"bytes"
	"context"
	"errors"
	"net"
	"sync"

	gws "github.com/gorilla/websocket"
)

type socketEnd struct {
	own, request    context.Context
	mu              sync.Mutex
	ended           bool
	upgraded        bool
	header          []byte
	left            int64
	passing         bool
	frames          int
	framesBeforeEnd int
	parts           [][]byte
	closing         bool
	finished        chan struct{}
	finishOnce      sync.Once
}

func newSocketEnd(own, request context.Context) *socketEnd {
	return &socketEnd{own: own, request: request, finished: make(chan struct{})}
}

func (e *socketEnd) finish() {
	e.finishOnce.Do(func() { close(e.finished) })
}

func (e *socketEnd) noteEnd() {
	if !e.ended && (e.own.Err() != nil || e.request.Err() != nil) {
		e.ended = true
		e.framesBeforeEnd = e.frames
	}
}

func (e *socketEnd) framesWrittenBeforeEnd() (int, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.noteEnd()
	return e.framesBeforeEnd, e.ended
}

func (e *socketEnd) refusesMessage() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.noteEnd()
	return e.ended
}

func (e *socketEnd) decide(p []byte) (parts [][]byte, whole, closes bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.upgraded {
		e.upgraded = true
		return nil, true, false
	}
	e.noteEnd()
	e.parts = e.parts[:0]
	whole = len(e.header) == 0
	headerAt := -1
	for i := 0; i < len(p); {
		if e.left > 0 {
			n := int(min(int64(len(p)-i), e.left))
			if e.passing {
				e.parts = append(e.parts, p[i:i+n])
			} else {
				whole = false
			}
			e.left -= int64(n)
			i += n
			if e.left == 0 && e.closing {
				closes, e.closing = true, false
			}
			continue
		}
		if len(e.header) == 0 {
			headerAt = i
		}
		n := min(frameHeaderLength(e.header)-len(e.header), len(p)-i)
		e.header = append(e.header, p[i:i+n]...)
		i += n
		if len(e.header) < frameHeaderLength(e.header) {
			continue
		}
		e.passing = e.admits(e.header[0])
		if !e.passing {
			whole = false
		} else {
			e.frames++
			if headerAt >= 0 {
				e.parts = append(e.parts, p[headerAt:i])
			} else {
				e.parts = append(e.parts, bytes.Clone(e.header))
			}
		}
		e.left = max(framePayloadLength(e.header), 0)
		e.closing = e.passing && e.header[0]&0x0f == gws.CloseMessage
		e.header, headerAt = e.header[:0], -1
		if e.left == 0 && e.closing {
			closes, e.closing = true, false
		}
	}
	if len(e.header) > 0 {
		whole = false
	}
	return e.parts, whole, closes
}

func (e *socketEnd) admits(first byte) bool {
	return !e.ended || first&0x0f == gws.CloseMessage
}

type socketEndConn struct {
	net.Conn
	end *socketEnd
}

func (c *socketEndConn) Write(p []byte) (int, error) {
	parts, whole, closes := c.end.decide(p)
	defer clear(parts)
	written, err := len(p), error(nil)
	switch {
	case whole:
		written, err = c.Conn.Write(p)
	case len(parts) > 0:
		buffers := net.Buffers(parts)
		if _, err = buffers.WriteTo(c.Conn); err != nil {
			written = 0
		}
	}
	if closes && err == nil {
		c.end.finish()
	}
	return written, err
}

// Close closes the connection: the socket sends the page nothing more from here.
func (c *socketEndConn) Close() error {
	defer c.end.finish()
	return c.Conn.Close()
}

// CloseWrite shuts the connection's write side alone (closeWrite).
func (c *socketEndConn) CloseWrite() error { return closeWrite(c.Conn) }

func closeWrite(conn net.Conn) error {
	if half, ok := conn.(interface{ CloseWrite() error }); ok {
		return half.CloseWrite()
	}
	return errors.ErrUnsupported
}
