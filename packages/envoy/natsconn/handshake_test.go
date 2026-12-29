package natsconn_test

import (
	"bufio"
	"context"
	"crypto/sha1"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/natsconn"
)

type countedConn struct {
	net.Conn
	closed atomic.Bool
	open   *atomic.Int32
}

func (c *countedConn) Close() error {
	if c.closed.CompareAndSwap(false, true) {
		c.open.Add(-1)
	}
	return c.Conn.Close()
}

type pipeServer struct {
	ctx           context.Context
	config        *tls.Config
	dialled, open atomic.Int32
	serve         func(s *pipeServer, dial int32, conn net.Conn)
}

func (s *pipeServer) dial(context.Context, string, string) (net.Conn, error) {
	client, server := net.Pipe()
	dial := s.dialled.Add(1)
	s.open.Add(1)
	context.AfterFunc(s.ctx, func() { _ = server.Close() })
	go func() {
		s.serve(s, dial, server)
		_, _ = io.Copy(io.Discard, server)
	}()
	return &countedConn{Conn: client, open: &s.open}, nil
}

func (s *pipeServer) upgrade(conn net.Conn) (*tls.Conn, *http.Request, error) {
	server := tls.Server(conn, s.config)
	request, err := http.ReadRequest(bufio.NewReader(server))
	return server, request, err
}

func (s *pipeServer) comeThrough(conn net.Conn, step time.Duration) *tls.Conn {
	frame := func(text string) string { return string([]byte{0x82, byte(len(text))}) + text }
	time.Sleep(step)
	server, request, err := s.upgrade(conn)
	if err != nil {
		return server
	}
	time.Sleep(step)
	accept := sha1.Sum([]byte(request.Header.Get("Sec-WebSocket-Key") + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	_, _ = fmt.Fprintf(server, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n%s",
		base64.StdEncoding.EncodeToString(accept[:]), frame(`INFO {"server_id":"pipe","version":"2.10.0","max_payload":1024}`+"\r\n"))
	go func() { _, _ = io.WriteString(server, frame("PONG\r\n")) }()
	return server
}

func handshakeConfig(t *testing.T) (*tls.Config, *x509.CertPool) {
	t.Helper()
	server := httptest.NewTLSServer(nil)
	defer server.Close()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	return &tls.Config{Certificates: server.TLS.Certificates, SessionTicketsDisabled: true}, roots
}

const handshakeTimeout = 2 * time.Second

func (s *pipeServer) connect(roots *x509.CertPool, options ...nats.Option) (*nats.Conn, error) {
	return natsconn.Connect("wss://example.com", append(options, nats.SetCustomDialer(natsconn.DialFunc(s.dial)), nats.SkipHostLookup(),
		nats.Secure(&tls.Config{RootCAs: roots}), nats.Timeout(handshakeTimeout), nats.PingInterval(time.Hour))...)
}

func TestConnectHoldsNoConnectionOfAHandshakeThatFailed(t *testing.T) {
	t.Parallel()
	config, roots := handshakeConfig(t)
	for _, row := range []struct {
		name     string
		roots    *x509.CertPool
		timesOut bool
		serve    func(s *pipeServer, dial int32, conn net.Conn)
	}{
		{"the server never answers", roots, true, func(*pipeServer, int32, net.Conn) {}},
		{"the server never answers a reconnect", roots, true, func(s *pipeServer, dial int32, conn net.Conn) {
			if dial == 1 {
				server := s.comeThrough(conn, 0)
				time.AfterFunc(time.Second, func() { _ = conn.Close() })
				_, _ = io.Copy(io.Discard, server)
			}
		}},
		{"the server never answers the upgrade", roots, true, func(s *pipeServer, _ int32, conn net.Conn) { _, _, _ = s.upgrade(conn) }},
		{"the client refuses the server's certificate", x509.NewCertPool(), false, func(s *pipeServer, _ int32, conn net.Conn) { _, _, _ = s.upgrade(conn) }},
		{"the server refuses the upgrade", roots, false, func(s *pipeServer, _ int32, conn net.Conn) {
			if server, _, err := s.upgrade(conn); err == nil {
				_, _ = io.WriteString(server, "HTTP/1.1 503 Service Unavailable\r\nContent-Length: 0\r\n\r\n")
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				server := &pipeServer{ctx: t.Context(), config: config, serve: row.serve}
				failed := func(_ *nats.Conn, err error) {
					if open := server.open.Load(); row.timesOut && (!errors.Is(err, os.ErrDeadlineExceeded) || open != 0) {
						t.Errorf("a handshake ended with %v and %d connections open, want its timeout and none", err, open)
					}
				}
				conn, err := server.connect(row.roots, nats.RetryOnFailedConnect(true), nats.MaxReconnects(-1),
					nats.ReconnectWait(5*time.Second), nats.ReconnectJitter(0, 0), nats.ReconnectErrHandler(failed))
				if err != nil {
					t.Fatal(err)
				}
				time.Sleep(time.Minute)
				synctest.Wait()
				if dialled, open := server.dialled.Load(), server.open.Load(); dialled < 5 || open > 2 {
					t.Errorf("after %d dials, %d connections are open, want 5 dials or more and 2 connections at most", dialled, open)
				}
				conn.Close()
				time.Sleep(time.Minute)
				synctest.Wait()
				if open := server.open.Load(); open != 0 {
					t.Errorf("%d connections are open a minute after the client was closed, want none", open)
				}
			})
		})
	}
}

func TestConnectKeepsAConnectionWhoseHandshakeCameThrough(t *testing.T) {
	t.Parallel()
	config, roots := handshakeConfig(t)
	synctest.Test(t, func(t *testing.T) {
		const step = handshakeTimeout - time.Millisecond
		server := &pipeServer{ctx: t.Context(), config: config, serve: func(s *pipeServer, _ int32, conn net.Conn) {
			_, _ = io.Copy(io.Discard, s.comeThrough(conn, step))
		}}
		conn, err := server.connect(roots)
		if err != nil {
			t.Fatalf("a server that took %s for each step of the handshake was refused: %v", step, err)
		}
		defer conn.Close()
		time.Sleep(time.Minute)
		synctest.Wait()
		if !conn.IsConnected() || server.dialled.Load() != 1 || server.open.Load() != 1 {
			t.Errorf("a minute later the client is %s after %d dials, with %d connections open, want its first connection still in use", conn.Status(), server.dialled.Load(), server.open.Load())
		}
	})
}
