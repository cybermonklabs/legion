package docs

import (
	"bytes"
	"context"
	"errors"
	"net"
	"strconv"
	"sync"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/encoding"
	"github.com/reearth/ygo/persistence"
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
	receipts        *socketReceipts
}

const storedUpdateReceiptPrefix = "dispatch-stored-update:"

const (
	receiptStatelessType  = 5
	receiptSyncStatusType = 8
)

type socketReceipts struct {
	document []byte
	pending  []persistence.Version
}

func newSocketReceipts(room string) *socketReceipts {
	return &socketReceipts{document: encoding.EncodeBytes(func(e *encoding.Encoder) { e.WriteVarString(room) })}
}

var errReceiptQueueFull = errors.New("the document socket has too many stored-update receipts waiting to be sent")

// Record the row before making it visible to the SyncStatus hold. This only
// takes the frame decision lock; it never waits for the socket to write.
func (a *schemaAdmission) recordStoredUpdate(version persistence.Version) {
	if a == nil || a.end == nil || a.end.receipts == nil {
		return
	}
	e := a.end
	e.mu.Lock()
	e.noteEnd()
	full := !e.ended && len(e.receipts.pending) >= peerWriteQueueFrames
	if !e.ended && !full {
		e.receipts.pending = append(e.receipts.pending, version)
	}
	e.mu.Unlock()
	if full {
		a.closeForStore(errReceiptQueueFull)
	}
}

// Gorilla's uncompressed server writer puts the small SyncStatus frame in
// one write. For a large binary frame it puts the header and first payload
// bytes in its first write, enough to identify reserved Stateless text.
func (r *socketReceipts) offered(p []byte) (status, reserved bool) {
	if len(p) < 2 || p[0] != finalFrame|gws.BinaryMessage {
		return false, false
	}
	at := frameHeaderLength(p)
	if len(p) < at {
		return false, false
	}
	size := min(int64(len(p)-at), framePayloadLength(p[:at]))
	if size <= int64(len(r.document)) || !bytes.HasPrefix(p[at:at+int(size)], r.document) {
		return false, false
	}
	body := p[at+len(r.document) : at+int(size)]
	switch body[0] {
	case receiptSyncStatusType:
		return true, false
	case receiptStatelessType:
		dec := encoding.NewDecoder(body[1:])
		_, err := dec.ReadVarUint() // length of the Stateless text
		return false, err == nil && bytes.HasPrefix(dec.RemainingBytes(), []byte(storedUpdateReceiptPrefix))
	default:
		return false, false
	}
}

func (r *socketReceipts) take() []byte {
	const maxDigits = 20 // uint64
	wire := make([]byte, 0, len(r.pending)*(len(r.document)+4+len(storedUpdateReceiptPrefix)+maxDigits))
	var decimal [maxDigits]byte
	for _, version := range r.pending {
		digits := strconv.AppendUint(decimal[:0], uint64(version), 10)
		text := len(storedUpdateReceiptPrefix) + len(digits)
		// The document is a canonical UUID, so both lengths fit in one byte.
		wire = append(wire, finalFrame|gws.BinaryMessage, byte(len(r.document)+2+text))
		wire = append(wire, r.document...)
		wire = append(wire, receiptStatelessType, byte(text))
		wire = append(wire, storedUpdateReceiptPrefix...)
		wire = append(wire, digits...)
	}
	r.pending = r.pending[:0]
	return wire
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
	reserved := false
	if r := e.receipts; r != nil && !e.ended && whole && e.left == 0 {
		var status bool
		status, reserved = r.offered(p)
		if status && len(r.pending) != 0 {
			// Write the receipts before the first eligible SyncStatus, within
			// that same serialized Gorilla write and with its deadline.
			e.frames += len(r.pending)
			e.parts = append(e.parts, r.take())
			whole = false
		}
	}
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
		// The room can relay a peer's BroadcastStateless as Stateless.
		// On an opted-in socket only the storage path may send receipt text.
		e.passing = e.admits(e.header[0]) && !(headerAt == 0 && reserved)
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
