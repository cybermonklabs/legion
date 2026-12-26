package api

import (
	"bufio"
	"context"
	"net"
	"net/http"
	"sync"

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
			if viewer, held := socketContextViewer(ctx); held {
				allPublic = viewerSeesEveryRow(viewer)
			}
		} else if previous != epoch {
			viewer, err := s.resolveSocketViewer(check, reader.actor)
			if err != nil {
				return false, err
			}
			allPublic = viewerSeesEveryRow(viewer)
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
	writer *documentPrivacyWriter
}

func (c *documentPrivacyConn) CloseWrite() error {
	if half, ok := c.Conn.(interface{ CloseWrite() error }); ok {
		return half.CloseWrite()
	}
	return c.Conn.Close()
}

func (c *documentPrivacyConn) Write(p []byte) (int, error) {
	writer := c.writer
	allowed, err := writer.server.documentRoomReads(writer.ctx, writer.reader, writer.room)
	if err == nil && allowed {
		return c.Conn.Write(p)
	}
	if err != nil {
		writer.server.log().Error("dispatch: read the protected row of an open document socket's room", "room", writer.room, "error", err)
	}
	_ = c.Conn.Close()
	return 0, net.ErrClosed
}
