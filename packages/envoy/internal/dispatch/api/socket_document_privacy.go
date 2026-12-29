package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"sync"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/poolguard"
)

type documentSocketPrivacy struct {
	mu        sync.Mutex
	epoch     <-chan struct{}
	allowed   bool
	read      bool
	allPublic bool
}

func (s *server) documentRoomReads(ctx context.Context, reader documentSocketReader, room string) (bool, error) {
	privacy := reader.privacy
	if privacy == nil || s.deps.System == nil {
		return false, errSocketNotAdmitted
	}
	check, cancel := s.socketReadContext(poolguard.ForConcurrentWorker(ctx))
	defer cancel()
	for {
		epoch := s.socketAccess.Epoch()
		if ctx.Err() == nil && s.nothingRestricted() {
			// The epoch ends with the first restriction, and the write after it reads the viewer and the room.
			privacy.mu.Lock()
			privacy.epoch, privacy.allowed, privacy.read, privacy.allPublic = epoch, true, true, true
			privacy.mu.Unlock()
			return true, nil
		}
		if check.Err() != nil {
			return false, check.Err()
		}
		privacy.mu.Lock()
		read, previous, allPublic := privacy.read, privacy.epoch, privacy.allPublic
		allowed := privacy.allowed
		privacy.mu.Unlock()
		if read && allPublic && !epochEnded(previous) {
			return allowed, nil
		}
		if !read {
			if viewer, held := socketContextViewer(ctx); held {
				allPublic = access.SeesEveryRow(viewer)
			}
		} else if previous != epoch {
			viewer, err := s.resolveSocketViewer(check, reader.actor)
			if err != nil {
				if s.nothingRestricted() {
					continue
				}
				return false, err
			}
			allPublic = access.SeesEveryRow(viewer)
		}
		allowed, err := reader.credential.canReadRoom(check, s.deps.System.Pool, room)
		if err != nil {
			if s.nothingRestricted() {
				continue
			}
			return false, err
		}
		if epochEnded(epoch) {
			continue
		}
		privacy.mu.Lock()
		privacy.epoch, privacy.allowed, privacy.read, privacy.allPublic = epoch, allowed, true, allPublic
		privacy.mu.Unlock()
		return allowed, nil
	}
}

type documentPrivacyWriter struct {
	http.ResponseWriter
	server  *server
	socket  documentSocket
	reader  documentSocketReader
	room    string
	ctx     context.Context
	decided bool
	refused bool
}

func (w *documentPrivacyWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *documentPrivacyWriter) WriteHeader(status int) {
	if w.decided {
		return
	}
	w.decided = true
	allowed, err := w.server.documentRoomReads(context.WithoutCancel(w.ctx), w.reader, w.room)
	if err == nil && allowed {
		w.ResponseWriter.WriteHeader(status)
		return
	}
	if err != nil {
		w.server.log().Error("dispatch: verify the document socket's protected row before refusing admission", "room", w.room, "error", err)
	}
	w.refused = true
	header := w.ResponseWriter.Header()
	header.Del("Sec-Websocket-Version")
	header.Del("Upgrade")
	w.refuseHidden(w.ResponseWriter)
}

func (w *documentPrivacyWriter) Write(p []byte) (int, error) {
	if !w.decided {
		w.WriteHeader(http.StatusOK)
	}
	if w.refused {
		return len(p), nil
	}
	return w.ResponseWriter.Write(p)
}

func (w *documentPrivacyWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	var headers http.Header
	if w.ResponseWriter != nil {
		headers = w.ResponseWriter.Header().Clone()
	}
	conn, buffered, err := http.NewResponseController(w.ResponseWriter).Hijack()
	if err != nil {
		return nil, nil, err
	}
	return &documentPrivacyConn{Conn: conn, writer: w, headers: headers}, buffered, nil
}

func (w *documentPrivacyWriter) refuseHidden(target http.ResponseWriter) {
	if w.socket != nil {
		w.socket.RefuseHiddenDocument(target)
		return
	}
	http.Error(target, "document not found", http.StatusNotFound)
}

type documentPrivacyConn struct {
	net.Conn
	writer   *documentPrivacyWriter
	headers  http.Header
	upgraded bool
	failed   bool
	header   [10]byte
	headerN  int
	left     uint64
}

func (c *documentPrivacyConn) CloseWrite() error {
	if half, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return half.CloseWrite()
	}
	return c.Conn.Close()
}

func (c *documentPrivacyConn) Write(p []byte) (int, error) {
	if c.failed {
		return 0, net.ErrClosed
	}
	if c.admissionClose(p) {
		return c.write(p)
	}
	writer := c.writer
	allowed, err := writer.server.documentRoomReads(writer.ctx, writer.reader, writer.room)
	if err == nil && allowed {
		return c.write(p)
	}
	if err != nil {
		writer.server.log().Error("dispatch: read the protected row of an open document socket's room", "room", writer.room, "error", err)
	}
	if !c.upgraded {
		c.writeHiddenDocument()
	}
	c.failed = true
	_ = c.Conn.Close()
	return 0, net.ErrClosed
}

func (c *documentPrivacyConn) writeHiddenDocument() {
	header := c.headers.Clone()
	if header == nil {
		header = make(http.Header)
	}
	header.Del("Sec-Websocket-Version")
	header.Del("Upgrade")
	answer := errorAnswer{header: header}
	c.writer.refuseHidden(&answer)
	status := answer.status
	if status == 0 {
		status = http.StatusNotFound
	}
	body := answer.body.Bytes()
	response := &http.Response{
		StatusCode:    status,
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        answer.header,
		Body:          io.NopCloser(bytes.NewReader(body)),
		ContentLength: int64(len(body)),
		Close:         true,
	}
	var wire bytes.Buffer
	if err := response.Write(&wire); err == nil {
		_, _ = c.Conn.Write(wire.Bytes())
	}
}

func (c *documentPrivacyConn) admissionClose(p []byte) bool {
	const reason = contracts.DocumentAdmissionRevokedCloseReason
	return c.upgraded && c.headerN == 0 && c.left == 0 &&
		len(p) == 4+len(reason) && p[0] == 0x80|gws.CloseMessage && int(p[1]) == 2+len(reason) &&
		binary.BigEndian.Uint16(p[2:4]) == contracts.DocumentAdmissionRevokedCloseCode &&
		bytes.Equal(p[4:], []byte(reason))
}

func (c *documentPrivacyConn) write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	if err != nil || n != len(p) {
		c.failed = true
		return n, err
	}
	c.noteWritten(p)
	return n, nil
}

func (c *documentPrivacyConn) noteWritten(p []byte) {
	if !c.upgraded {
		c.upgraded = true
		return
	}
	for len(p) > 0 {
		if c.left > 0 {
			n := int(min(uint64(len(p)), c.left))
			c.left -= uint64(n)
			p = p[n:]
			continue
		}
		want := 2
		if c.headerN >= 2 {
			switch c.header[1] & 0x7f {
			case 126:
				want = 4
			case 127:
				want = 10
			}
		}
		n := copy(c.header[c.headerN:want], p)
		c.headerN += n
		p = p[n:]
		if c.headerN < 2 {
			continue
		}
		switch c.header[1] & 0x7f {
		case 126:
			if c.headerN < 4 {
				continue
			}
			c.left = uint64(binary.BigEndian.Uint16(c.header[2:4]))
		case 127:
			if c.headerN < 10 {
				continue
			}
			c.left = binary.BigEndian.Uint64(c.header[2:10])
		default:
			c.left = uint64(c.header[1] & 0x7f)
		}
		if c.header[1]&0x80 != 0 {
			c.left += 4
		}
		c.headerN = 0
	}
}
