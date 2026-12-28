package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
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

// readIn is the access epoch of the last read that documentRoomReads answered from.
func (privacy *documentSocketPrivacy) readIn() <-chan struct{} {
	privacy.mu.Lock()
	defer privacy.mu.Unlock()
	return privacy.epoch
}

func (s *server) documentRoomReads(ctx context.Context, reader documentSocketReader, room string) (bool, error) {
	privacy := reader.privacy
	if privacy == nil || s.deps.System == nil {
		return false, errSocketNotAdmitted
	}
	check, cancel := s.socketReadContext(poolguard.ForConcurrentWorker(ctx))
	defer cancel()
	for {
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
		epoch := s.socketAccess.Epoch()
		if !read {
			allPublic = access.SeesEveryRow(socketContextViewer(ctx))
		} else if previous != epoch {
			viewer, err := s.resolveSocketViewer(check, reader.actor)
			if err != nil {
				return false, err
			}
			allPublic = access.SeesEveryRow(viewer)
		}
		allowed, err := reader.credential.canReadRoom(check, s.deps.System.Pool, room)
		if err != nil {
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
	server *server
	reader documentSocketReader
	room   string
	ctx    context.Context
}

func (w *documentPrivacyWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *documentPrivacyWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, buffered, err := http.NewResponseController(w.ResponseWriter).Hijack()
	if err != nil {
		return nil, nil, err
	}
	return &documentPrivacyConn{Conn: conn, writer: w}, buffered, nil
}

type documentPrivacyConn struct {
	net.Conn
	writer   *documentPrivacyWriter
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
	c.failed = true
	_ = c.Conn.Close()
	return 0, net.ErrClosed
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
