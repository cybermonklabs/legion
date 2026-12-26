package aborttest

import (
	"context"
	"crypto/tls"
	"encoding/binary"
	"io"
	"net"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	cancelRequestCode = 80877102
	sslRequestCode    = 80877103
)

// HeldCancel is a cancel packet waiting for Forward.
type HeldCancel struct {
	PID    uint32
	packet []byte
	client net.Conn
}

// CancelAnswer chooses when the proxy answers a cancel connection.
type CancelAnswer int

const (
	CloseCancelAtOnce CancelAnswer = iota
	RelayCancelClose
	RelayCancelReset
)

// LockResultGate holds one granted session lock's result before its caller receives it.
type LockResultGate struct {
	Granted        <-chan uint32
	granted        chan uint32
	released       chan struct{}
	once           sync.Once
	mu             sync.Mutex
	client, server net.Conn
}

// Release forwards the held result.
func (g *LockResultGate) Release() {
	g.once.Do(func() { close(g.released) })
}

// Cut closes the connection whose granted lock result is held.
func (g *LockResultGate) Cut() {
	g.mu.Lock()
	if g.client != nil {
		_ = g.client.Close()
		_ = g.server.Close()
	}
	g.mu.Unlock()
	g.Release()
}

// CancelProxy holds cancel packets while relaying ordinary PostgreSQL connections.
type CancelProxy struct {
	upstream  func(context.Context) (net.Conn, error)
	ctx       context.Context
	at        string
	answer    CancelAnswer
	serverTLS *tls.Config
	bound     time.Duration
	Held      chan HeldCancel

	mu         sync.Mutex
	listener   net.Listener
	accepted   int
	sockets    []net.Conn
	closed     bool
	lockResult *LockResultGate
	stopped    chan struct{}
	cleanup    func(func())
	carrying   sync.WaitGroup
}

// NewCancelProxy starts a proxy for a separate TLS-free local PostgreSQL fixture.
// It snapshots and validates the original upstream before Carries rewrites the client route.
func NewCancelProxy(t testing.TB, config *pgx.ConnConfig, answer CancelAnswer, serverTLS *tls.Config, bound time.Duration) *CancelProxy {
	t.Helper()
	ctx := testwait.Context(t)
	lookupCtx, cancel := context.WithTimeout(ctx, bound)
	upstream, err := testdb.PlaintextObserverEndpoint(lookupCtx, &config.Config)
	cancel()
	if err != nil {
		t.Fatalf("validate the proxy's original upstream fixture: %v", err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for the proxy: %v", err)
	}
	proxy := &CancelProxy{upstream: upstream, ctx: ctx, at: listener.Addr().String(), answer: answer, serverTLS: serverTLS, bound: bound, Held: make(chan HeldCancel, 64), stopped: make(chan struct{}), cleanup: t.Cleanup}
	proxy.serve(listener)
	t.Cleanup(proxy.close)
	return proxy
}

// Carries routes a pool through the proxy with at most maxConns connections.
func (p *CancelProxy) Carries(maxConns int32) func(*pgxpool.Config) {
	return func(config *pgxpool.Config) {
		host, port, _ := net.SplitHostPort(p.at)
		parsed, _ := strconv.ParseUint(port, 10, 16)
		config.ConnConfig.Host = host
		config.ConnConfig.Port = uint16(parsed)
		config.ConnConfig.Fallbacks = nil
		config.ConnConfig.TLSConfig = nil
		config.MaxConns = maxConns
	}
}

// HoldLockResult holds the next single-column void or true result after PostgreSQL grants a lock.
// Arm it after warming the pool and read Granted before ending the request.
func (p *CancelProxy) HoldLockResult() *LockResultGate {
	granted := make(chan uint32, 1)
	gate := &LockResultGate{Granted: granted, granted: granted, released: make(chan struct{})}
	p.cleanup(gate.Cut)
	p.mu.Lock()
	p.lockResult = gate
	p.mu.Unlock()
	return gate
}

func (p *CancelProxy) serve(listener net.Listener) {
	p.mu.Lock()
	p.listener = listener
	p.mu.Unlock()
	p.carrying.Add(1)
	go func() {
		defer p.carrying.Done()
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			p.track(client)
			p.carrying.Add(1)
			go func() {
				defer p.carrying.Done()
				p.carry(client)
			}()
		}
	}()
}

func (p *CancelProxy) track(socket net.Conn) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		_ = socket.Close()
		return
	}
	p.sockets = append(p.sockets, socket)
}

func (p *CancelProxy) carry(client net.Conn) {
	var head [8]byte
	if _, err := io.ReadFull(client, head[:]); err != nil {
		_ = client.Close()
		return
	}
	if p.serverTLS != nil && binary.BigEndian.Uint32(head[4:8]) == sslRequestCode {
		if _, err := client.Write([]byte{'S'}); err != nil {
			_ = client.Close()
			return
		}
		client = tls.Server(client, p.serverTLS)
		if _, err := io.ReadFull(client, head[:]); err != nil {
			_ = client.Close()
			return
		}
	}
	length := binary.BigEndian.Uint32(head[0:4])
	if binary.BigEndian.Uint32(head[4:8]) == cancelRequestCode && length >= 12 && length <= 1024 {
		packet := make([]byte, length)
		copy(packet, head[:])
		if _, err := io.ReadFull(client, packet[8:]); err != nil {
			_ = client.Close()
			return
		}
		cancel := HeldCancel{PID: binary.BigEndian.Uint32(packet[8:12]), packet: packet}
		if p.answer != CloseCancelAtOnce {
			cancel.client = client
		} else {
			_ = client.Close()
		}
		p.Held <- cancel
		return
	}
	p.mu.Lock()
	p.accepted++
	p.mu.Unlock()
	ctx, cancel := context.WithTimeout(p.ctx, p.bound)
	server, err := p.upstream(ctx)
	cancel()
	if err != nil {
		_ = client.Close()
		return
	}
	p.track(server)
	if _, err := server.Write(head[:]); err != nil {
		_ = client.Close()
		_ = server.Close()
		return
	}
	done := make(chan struct{}, 2)
	pipe := func(to, from net.Conn) {
		_, _ = io.Copy(to, from)
		_ = to.Close()
		_ = from.Close()
		done <- struct{}{}
	}
	go pipe(server, client)
	go func() {
		p.relayResults(client, server)
		_ = client.Close()
		_ = server.Close()
		done <- struct{}{}
	}()
	<-done
	<-done
}

func (p *CancelProxy) relayResults(client, server net.Conn) {
	var backend uint32
	for {
		var header [5]byte
		if _, err := io.ReadFull(server, header[:]); err != nil {
			return
		}
		length := int64(binary.BigEndian.Uint32(header[1:])) - 4
		if length < 0 || header[0] == 'K' && (length < 8 || length > 4+256) {
			return
		}
		if header[0] == 'K' || header[0] == 'D' && length <= 32 {
			body := make([]byte, int(length))
			if _, err := io.ReadFull(server, body); err != nil {
				return
			}
			if header[0] == 'K' && len(body) >= 4 {
				backend = binary.BigEndian.Uint32(body[:4])
			}
			if header[0] == 'D' && len(body) >= 6 && binary.BigEndian.Uint16(body[:2]) == 1 {
				size := binary.BigEndian.Uint32(body[2:6])
				if size == 0 || size == 1 && len(body) == 7 && (body[6] == 1 || body[6] == 't') {
					p.mu.Lock()
					gate := p.lockResult
					p.lockResult = nil
					p.mu.Unlock()
					if gate != nil {
						gate.mu.Lock()
						gate.client, gate.server = client, server
						gate.mu.Unlock()
						gate.granted <- backend
						select {
						case <-gate.released:
						case <-p.stopped:
							return
						}
					}
				}
			}
			if _, err := client.Write(header[:]); err != nil {
				return
			}
			if _, err := client.Write(body); err != nil {
				return
			}
			continue
		}
		if _, err := client.Write(header[:]); err != nil {
			return
		}
		if _, err := io.CopyN(client, server, length); err != nil {
			return
		}
	}
}

// Forward delivers a held cancel and waits for PostgreSQL to close its connection.
func (p *CancelProxy) Forward(t testing.TB, cancel HeldCancel) {
	t.Helper()
	ctx, stop := context.WithTimeout(p.ctx, p.bound)
	conn, err := p.upstream(ctx)
	stop()
	if err != nil {
		t.Fatalf("dial Postgres to forward backend %d's cancel: %v", cancel.PID, err)
	}
	defer conn.Close()
	if _, err := conn.Write(cancel.packet); err != nil {
		t.Fatalf("forward backend %d's cancel: %v", cancel.PID, err)
	}
	_, _ = io.Copy(io.Discard, conn)
	if cancel.client != nil {
		p.endCancel(cancel.client)
	}
}

func (p *CancelProxy) endCancel(client net.Conn) {
	session, ok := client.(*tls.Conn)
	if !ok {
		_ = client.Close()
		return
	}
	raw := session.NetConn().(*net.TCPConn)
	_ = session.CloseWrite()
	if p.answer == RelayCancelClose {
		_ = raw.CloseWrite()
	}
	_ = session.SetReadDeadline(time.Now().Add(p.bound))
	_, _ = io.Copy(io.Discard, session)
	if p.answer == RelayCancelReset {
		_ = raw.SetLinger(0)
	}
	_ = raw.Close()
}

// Refuse closes the proxy listener until Listen opens it again.
func (p *CancelProxy) Refuse(t testing.TB) {
	t.Helper()
	p.mu.Lock()
	listener := p.listener
	p.listener = nil
	p.mu.Unlock()
	if err := listener.Close(); err != nil {
		t.Fatalf("close the proxy's listener: %v", err)
	}
}

// Listen reopens a listener closed by Refuse at the same address.
func (p *CancelProxy) Listen(t testing.TB) {
	t.Helper()
	listener, err := net.Listen("tcp", p.at)
	if err != nil {
		t.Fatalf("listen for the proxy again at %s: %v", p.at, err)
	}
	p.serve(listener)
}

// AcceptedCount counts the ordinary PostgreSQL connections relayed by the proxy.
func (p *CancelProxy) AcceptedCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.accepted
}

func (p *CancelProxy) close() {
	p.mu.Lock()
	p.closed = true
	close(p.stopped)
	if p.listener != nil {
		_ = p.listener.Close()
	}
	sockets := p.sockets
	p.mu.Unlock()
	for _, socket := range sockets {
		_ = socket.Close()
	}
	p.carrying.Wait()
}
