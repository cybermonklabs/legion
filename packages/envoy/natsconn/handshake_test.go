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
	dialled, open atomic.Int32
	serve         func(net.Conn)
}

func (s *pipeServer) dial(context.Context, string, string) (net.Conn, error) {
	client, server := net.Pipe()
	s.dialled.Add(1)
	s.open.Add(1)
	context.AfterFunc(s.ctx, func() { _ = server.Close() })
	go func() {
		s.serve(server)
		_, _ = io.Copy(io.Discard, server)
	}()
	return &countedConn{Conn: client, open: &s.open}, nil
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

func TestConnectHoldsNoConnectionOfAHandshakeThatFailed(t *testing.T) {
	t.Parallel()
	config, roots := handshakeConfig(t)
	secured := func(conn net.Conn) (*tls.Conn, error) {
		server := tls.Server(conn, config)
		return server, server.Handshake()
	}
	for _, row := range []struct {
		name  string
		roots *x509.CertPool
		want  error
		serve func(net.Conn)
	}{
		{"the server never answers", roots, os.ErrDeadlineExceeded, func(net.Conn) {}},
		{"the client refuses the server's certificate", x509.NewCertPool(), nats.ErrTLS, func(conn net.Conn) { _, _ = secured(conn) }},
		{"the server refuses the upgrade", roots, nil, func(conn net.Conn) {
			server, err := secured(conn)
			if err != nil {
				return
			}
			if _, err := http.ReadRequest(bufio.NewReader(server)); err == nil {
				_, _ = io.WriteString(server, "HTTP/1.1 503 Service Unavailable\r\nContent-Length: 0\r\n\r\n")
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				server := &pipeServer{ctx: t.Context(), serve: row.serve}
				failed := func(_ *nats.Conn, err error) {
					if row.want != nil && !errors.Is(err, row.want) {
						t.Errorf("a handshake failed with %v, want %v", err, row.want)
					}
				}
				conn, err := natsconn.Connect("wss://example.com", nats.SetCustomDialer(natsconn.DialFunc(server.dial)), nats.SkipHostLookup(),
					nats.Secure(&tls.Config{RootCAs: row.roots}), nats.Timeout(handshakeTimeout),
					nats.RetryOnFailedConnect(true), nats.MaxReconnects(-1), nats.ReconnectWait(5*time.Second), nats.ReconnectJitter(0, 0), nats.ReconnectErrHandler(failed))
				if err != nil {
					t.Fatal(err)
				}
				time.Sleep(time.Minute)
				synctest.Wait()
				if dialled, open := server.dialled.Load(), server.open.Load(); dialled < 5 || open > 1 {
					t.Errorf("after %d handshakes that failed, %d connections are open, want 1 at most", dialled, open)
				}
				conn.Close()
				time.Sleep(handshakeTimeout)
				synctest.Wait()
				if open := server.open.Load(); open != 0 {
					t.Errorf("%d connections are open %s after the client was closed, want none", open, handshakeTimeout)
				}
			})
		})
	}
}

func TestConnectKeepsAConnectionWhoseHandshakeCameThrough(t *testing.T) {
	t.Parallel()
	config, roots := handshakeConfig(t)
	synctest.Test(t, func(t *testing.T) {
		frame := func(text string) string { return string([]byte{0x82, byte(len(text))}) + text }
		slow := handshakeTimeout * 3 / 4
		server := &pipeServer{ctx: t.Context(), serve: func(conn net.Conn) {
			time.Sleep(slow)
			server := tls.Server(conn, config)
			request, err := http.ReadRequest(bufio.NewReader(server))
			if err != nil {
				return
			}
			time.Sleep(slow)
			accept := sha1.Sum([]byte(request.Header.Get("Sec-WebSocket-Key") + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
			_, _ = fmt.Fprintf(server, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n%s",
				base64.StdEncoding.EncodeToString(accept[:]), frame(`INFO {"server_id":"slow","version":"2.10.0","max_payload":1024}`+"\r\n"))
			go func() { _, _ = io.WriteString(server, frame("PONG\r\n")) }()
			_, _ = io.Copy(io.Discard, server)
		}}
		conn, err := natsconn.Connect("wss://example.com", nats.SetCustomDialer(natsconn.DialFunc(server.dial)), nats.SkipHostLookup(),
			nats.Secure(&tls.Config{RootCAs: roots}), nats.Timeout(handshakeTimeout), nats.PingInterval(time.Hour))
		if err != nil {
			t.Fatalf("a server that took %s for each step of the handshake was refused: %v", slow, err)
		}
		defer conn.Close()
		time.Sleep(time.Minute)
		synctest.Wait()
		if !conn.IsConnected() || server.dialled.Load() != 1 || server.open.Load() != 1 {
			t.Errorf("a minute later the client is %s after %d dials, with %d connections open, want its first connection still in use", conn.Status(), server.dialled.Load(), server.open.Load())
		}
	})
}
