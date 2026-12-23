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
	// parts is decide's answer, reused from one write to the next: a connection takes one write
	// at a time (socketEndConn), which clears it once it is done with it.
	parts [][]byte
	// closing is set while the frame in hand is a close frame: the write that carries its last byte
	// finishes the socket.
	closing bool
	// finished is closed once the socket sends the page nothing more (finish): a close frame went
	// out whole, the connection closed, or the socket's ServeHTTP returned.
	finished   chan struct{}
	finishOnce sync.Once
}

func newSocketEnd(own, request context.Context) *socketEnd {
	return &socketEnd{own: own, request: request, finished: make(chan struct{})}
}

// finish records that the socket sends the page nothing more.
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

// decide reads p, the next bytes ygo's connection writes, and returns what of them goes out:
// whole when every byte of p goes out as it is, else the parts that do, in order, which may
// start with header bytes an earlier write left waiting; and closes when p carries the last byte
// of a close frame that goes out.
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
	// headerAt is where in p the header being read began, or -1 when an earlier write began it.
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
	// The parts are the caller's bytes; none is kept past this write.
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

// closeWrite shuts conn's write side alone where conn can (a *net.TCPConn can), and answers
// errors.ErrUnsupported where it cannot. ygo ends a socket it sent a close frame by shutting the
// write side and reading on until the page closes, so the frame is not lost to a reset, and closes
// the connection at once where the shut fails (the pinned fork's provider/websocket/peer.go,
// lingerClose); each connection Dispatch puts under a document socket forwards it.
func closeWrite(conn net.Conn) error {
	if half, ok := conn.(interface{ CloseWrite() error }); ok {
		return half.CloseWrite()
	}
	return errors.ErrUnsupported
}
