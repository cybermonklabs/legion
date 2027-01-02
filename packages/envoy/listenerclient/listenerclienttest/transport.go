package listenerclienttest

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
)

// NewHTTP2 starts a temporary listener that serves HTTP/2 over TLS, with the same scripts and
// records as New's. Its Transport trusts its certificate.
func NewHTTP2(t testing.TB) *Server {
	t.Helper()
	s := &Server{scripts: make(map[string][]Answer), credentials: make(map[string]string), stored: make(map[string]string)}
	s.server = httptest.NewUnstartedServer(http.HandlerFunc(s.handle))
	s.server.EnableHTTP2 = true
	s.server.StartTLS()
	t.Cleanup(s.server.Close)
	return s
}

// Dial opens the connection numbered n (from 1) of a Transport: it calls open, or refuses the
// connection with an error before it opens, and may wrap the connection it opened.
type Dial func(n int, open func() (net.Conn, error)) (net.Conn, error)

// Transport is a transport of its own that reaches s, and Dials counts the connections it tried to
// open, refused ones included. dial opens each connection; nil opens it as it is. For a listener of
// NewHTTP2 the transport trusts the listener's certificate and speaks HTTP/2 over TLS 1.2, whose
// records CutWrites tells apart.
func (s *Server) Transport(t testing.TB, dial Dial) (transport *http.Transport, dials *atomic.Int32) {
	t.Helper()
	dials = new(atomic.Int32)
	if dial == nil {
		dial = func(_ int, open func() (net.Conn, error)) (net.Conn, error) { return open() }
	}
	transport = &http.Transport{DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
		n := int(dials.Add(1))
		return dial(n, func() (net.Conn, error) { return (&net.Dialer{}).DialContext(ctx, network, address) })
	}}
	if s.server.TLS != nil {
		roots := x509.NewCertPool()
		roots.AddCert(s.server.Certificate())
		transport.TLSClientConfig = &tls.Config{RootCAs: roots, MaxVersion: tls.VersionTLS12}
		transport.ForceAttemptHTTP2 = true
	}
	t.Cleanup(transport.CloseIdleConnections)
	return transport, dials
}

// ErrRefused is the error of a connection a Dial refuses.
var ErrRefused = errors.New("listenerclienttest: connection refused")

const (
	recordHeader     = 5
	applicationData  = 23
	controlRecordMax = 64
)

// CutWrites wraps conn so that the request bytes it carries stop after prefix bytes: the write that
// reaches the limit sends only its bytes below it and fails, and every later write fails. With
// prefix 0 no byte of a request goes out. On a TLS connection (tlsRecords) only the TLS records of a
// request count: the handshake, the first application-data record (HTTP/2's preface and settings)
// and the application-data records of at most 64 bytes (HTTP/2's control frames) go out whole.
// blocked, when not nil, runs once, before the first write fails returns.
func CutWrites(conn net.Conn, tlsRecords bool, prefix int, blocked func()) net.Conn {
	return &cutConn{Conn: conn, tls: tlsRecords, left: prefix, blocked: blocked}
}

type cutConn struct {
	net.Conn
	tls     bool
	left    int
	blocked func()
	mu      sync.Mutex
	apps    int
	broken  bool
	once    sync.Once
}

var errCut = errors.New("listenerclienttest: the connection broke before the rest of the request")

func (c *cutConn) Write(b []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.broken {
		return 0, c.fail()
	}
	allowed := c.allowed(b)
	if allowed == len(b) {
		return c.Conn.Write(b)
	}
	c.broken = true
	n := 0
	if allowed > 0 {
		n, _ = c.Conn.Write(b[:allowed])
	}
	return n, c.fail()
}

func (c *cutConn) fail() error {
	if c.blocked != nil {
		c.once.Do(c.blocked)
	}
	return errCut
}

func (c *cutConn) allowed(b []byte) int {
	if !c.tls {
		n := min(len(b), c.left)
		c.left -= n
		return n
	}
	for off := 0; off+recordHeader <= len(b); {
		length := int(b[off+3])<<8 | int(b[off+4])
		end := min(off+recordHeader+length, len(b))
		if b[off] != applicationData {
			off = end
			continue
		}
		c.apps++
		if c.apps == 1 || length <= controlRecordMax {
			off = end
			continue
		}
		if c.left >= end-off {
			c.left -= end - off
			off = end
			continue
		}
		n := off + c.left
		c.left = 0
		return n
	}
	return len(b)
}
