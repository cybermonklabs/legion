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

	"github.com/cybermonklabs/legion/packages/envoy/internal/testdial"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natsconn"
)

type pipeServer struct {
	ctx                 context.Context
	config              *tls.Config
	roots               *x509.CertPool
	refusesCertificates bool
	comesThrough        int
	serve               func(s *pipeServer, dial int, conn net.Conn)

	dials    *testdial.Counting
	upgraded atomic.Int32
}

func newPipeServer(t *testing.T, serve func(s *pipeServer, dial int, conn net.Conn)) *pipeServer {
	t.Helper()
	server := httptest.NewTLSServer(nil)
	defer server.Close()
	roots := x509.NewCertPool()
	roots.AddCert(server.Certificate())
	s := &pipeServer{config: &tls.Config{Certificates: server.TLS.Certificates, SessionTicketsDisabled: true}, roots: roots, serve: serve}
	s.dials = &testdial.Counting{Dial: s.dial}
	return s
}

func (s *pipeServer) dial(context.Context, string, string) (net.Conn, error) {
	client, server := net.Pipe()
	dial := s.dials.Counts().Dialled + 1
	context.AfterFunc(s.ctx, func() { _ = server.Close() })
	go func() {
		s.serve(s, dial, server)
		_, _ = io.Copy(io.Discard, server)
	}()
	return client, nil
}

var errCertificateRefused = errors.New("refused")

func (s *pipeServer) connect(options ...nats.Option) (*nats.Conn, error) {
	verify := func(tls.ConnectionState) error {
		if s.refusesCertificates && s.dials.Counts().Dialled > s.comesThrough {
			return errCertificateRefused
		}
		return nil
	}
	return natsconn.Connect("wss://example.com", append([]nats.Option{nats.SetCustomDialer(natsconn.DialFunc(s.dials.DialContext)), nats.SkipHostLookup(),
		nats.Secure(&tls.Config{RootCAs: s.roots, VerifyConnection: verify}), nats.Timeout(handshakeTimeout), nats.PingInterval(time.Hour)}, options...)...)
}

func (s *pipeServer) secure(conn net.Conn) (*tls.Conn, *http.Request, error) {
	server := tls.Server(conn, s.config)
	request, err := http.ReadRequest(bufio.NewReader(server))
	return server, request, err
}

const (
	handshakeTimeout = 2 * time.Second
	serverInfo       = `INFO {"server_id":"pipe","version":"2.10.0","max_payload":1024}` + "\r\n"
)

func frame(text string) string { return string([]byte{0x82, byte(len(text))}) + text }

func (s *pipeServer) upgrade(conn net.Conn, step time.Duration, info, answer string) {
	time.Sleep(step)
	server, request, err := s.secure(conn)
	if err != nil {
		return
	}
	time.Sleep(step)
	accept := sha1.Sum([]byte(request.Header.Get("Sec-WebSocket-Key") + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"))
	if _, err := fmt.Fprintf(server, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Accept: %s\r\n\r\n",
		base64.StdEncoding.EncodeToString(accept[:])); err != nil {
		return
	}
	s.upgraded.Add(1)
	if info != "" {
		go func() { _, _ = io.WriteString(server, frame(info)+frame(answer)) }()
	}
	_, _ = io.Copy(io.Discard, server)
}

func TestAClientHoldsOneConnectionAtMostWhileItsConnectsFail(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                string
		refusesCertificates bool
		fail                func(s *pipeServer, conn net.Conn)
		failedSo            func(s *pipeServer, err error) bool
	}{
		{"the server never answers the handshake", false, func(*pipeServer, net.Conn) {}, func(_ *pipeServer, err error) bool {
			return errors.Is(err, nats.ErrTLS) && errors.Is(err, os.ErrDeadlineExceeded)
		}},
		{"the server never answers the upgrade", false, func(s *pipeServer, conn net.Conn) { _, _, _ = s.secure(conn) }, func(_ *pipeServer, err error) bool {
			return !errors.Is(err, nats.ErrTLS) && errors.Is(err, os.ErrDeadlineExceeded)
		}},
		{"the client refuses the server's certificate", true, func(s *pipeServer, conn net.Conn) { _, _, _ = s.secure(conn) }, func(_ *pipeServer, err error) bool {
			return errors.Is(err, errCertificateRefused)
		}},
		{"the server refuses the upgrade", false, func(s *pipeServer, conn net.Conn) {
			if server, _, err := s.secure(conn); err == nil {
				_, _ = io.WriteString(server, "HTTP/1.1 503 Service Unavailable\r\nContent-Length: 0\r\n\r\n")
			}
		}, func(_ *pipeServer, err error) bool { return err.Error() == "invalid websocket connection" }},
		{"the server sends no INFO", false, func(s *pipeServer, conn net.Conn) { s.upgrade(conn, 0, "", "") }, func(s *pipeServer, err error) bool {
			return errors.Is(err, os.ErrDeadlineExceeded) && int(s.upgraded.Load()) == s.dials.Counts().Dialled
		}},
		{"the server refuses the login", false, func(s *pipeServer, conn net.Conn) {
			s.upgrade(conn, 0, serverInfo, "-ERR 'Authorization Violation'\r\n")
		}, func(_ *pipeServer, err error) bool { return errors.Is(err, nats.ErrAuthorization) }},
	} {
		serve := func(s *pipeServer, dial int, conn net.Conn) {
			if dial > s.comesThrough {
				row.fail(s, conn)
				return
			}
			time.AfterFunc(time.Second, func() { _ = conn.Close() })
			s.upgrade(conn, 0, serverInfo, "PONG\r\n")
		}
		for comesThrough, name := range []string{"from the first connect on", "after a connection that worked"} {
			t.Run(row.name+" "+name, func(t *testing.T) {
				t.Parallel()
				server := newPipeServer(t, serve)
				server.refusesCertificates, server.comesThrough = row.refusesCertificates, comesThrough
				synctest.Test(t, func(t *testing.T) {
					server.ctx = t.Context()
					var failures []error
					conn, err := server.connect(nats.RetryOnFailedConnect(true), nats.MaxReconnects(-1), nats.IgnoreAuthErrorAbort(),
						nats.ReconnectWait(5*time.Second), nats.ReconnectJitter(0, 0), nats.ReconnectErrHandler(func(_ *nats.Conn, err error) { failures = append(failures, err) }))
					if err != nil {
						t.Fatal(err)
					}
					if first := conn.Status(); (first == nats.CONNECTED) != (comesThrough == 1) {
						t.Errorf("the client is %s after its first connect, which was to come through: %t", first, comesThrough == 1)
					}
					time.Sleep(time.Minute)
					synctest.Wait()
					counts := server.dials.Counts()
					if counts.Dialled < 5 || counts.Most != 1 || conn.IsConnected() {
						t.Errorf("in %d dials the client held %d connections at once and is %s, want 5 dials or more, one connection at once and no connect that came through", counts.Dialled, counts.Most, conn.Status())
					}
					if len(failures) != counts.Dialled-comesThrough {
						t.Errorf("%d connects failed in %d dials, want each but the first %d", len(failures), counts.Dialled, comesThrough)
					}
					for _, err := range failures {
						if !row.failedSo(server, err) {
							t.Errorf("a connect failed with %v, which is another failure than the row's", err)
						}
					}
					conn.Close()
					synctest.Wait()
					if open := server.dials.Counts().Open; open != 0 {
						t.Errorf("%d connections are open after the client was closed, want none", open)
					}
				})
			})
		}
		t.Run(row.name+" and the client does not try again", func(t *testing.T) {
			t.Parallel()
			server := newPipeServer(t, serve)
			server.refusesCertificates = row.refusesCertificates
			synctest.Test(t, func(t *testing.T) {
				server.ctx = t.Context()
				conn, err := server.connect()
				if err == nil {
					conn.Close()
					t.Fatal("the connect came through, want its error")
				}
				if !row.failedSo(server, err) {
					t.Errorf("the connect failed with %v, which is another failure than the row's", err)
				}
				if counts := server.dials.Counts(); counts.Dialled != 1 || counts.Open != 0 {
					t.Errorf("after %d dials, %d connections are open once the connect ended with its error, want one dial and none", counts.Dialled, counts.Open)
				}
			})
		})
	}
}

func TestConnectKeepsAConnectionWhoseHandshakeCameThrough(t *testing.T) {
	t.Parallel()
	const step = handshakeTimeout - time.Millisecond
	server := newPipeServer(t, func(s *pipeServer, _ int, conn net.Conn) { s.upgrade(conn, step, serverInfo, "PONG\r\n") })
	synctest.Test(t, func(t *testing.T) {
		server.ctx = t.Context()
		conn, err := server.connect()
		if err != nil {
			t.Fatalf("a server that took %s for each step of the handshake was refused: %v", step, err)
		}
		defer conn.Close()
		time.Sleep(time.Minute)
		synctest.Wait()
		if counts := server.dials.Counts(); !conn.IsConnected() || counts.Dialled != 1 || counts.Open != 1 {
			t.Errorf("a minute later the client is %s after %d dials, with %d connections open, want its first connection still in use", conn.Status(), counts.Dialled, counts.Open)
		}
	})
}

func TestTwoClientsWithTheSameOptionsKeepTheirOwnConnections(t *testing.T) {
	t.Parallel()
	server := newPipeServer(t, func(s *pipeServer, _ int, conn net.Conn) { s.upgrade(conn, 0, serverInfo, "PONG\r\n") })
	server.ctx = testwait.Context(t)
	first, err := server.connect(nats.Timeout(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	reconnected := make(chan struct{}, 1)
	second, err := natsconn.Connect("", func(o *nats.Options) error {
		*o = first.Opts
		o.ReconnectedCB = func(*nats.Conn) { reconnected <- struct{}{} }
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	if err := second.ForceReconnect(); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the second client to connect again", reconnected)
	if again, open := first.Stats().Reconnects, server.dials.Counts().Open; again != 0 || !first.IsConnected() || !second.IsConnected() || open != 2 {
		t.Errorf("the first client is %s after %d reconnects and the second %s, with %d connections open, want both connected, the first with no reconnect",
			first.Status(), again, second.Status(), open)
	}
}
