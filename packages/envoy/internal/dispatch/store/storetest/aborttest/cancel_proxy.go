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

// CancelAnswer chooses how the proxy ends a cancel's connection once PostgreSQL has taken the cancel.
type CancelAnswer int

const (
	RelayCancelClose CancelAnswer = iota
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
	upstream  *testdb.PlaintextEndpoint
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
	peers      map[string]testdb.PlaintextPeer
	stopped    chan struct{}
	cleanup    func(func())
	carrying   sync.WaitGroup
}

// NewCancelProxy starts a proxy for a separate TLS-free local PostgreSQL fixture.
// It snapshots and validates the original upstream before Carries rewrites the client route.
// serverTLS, where it is given, secures the leg from the pool to the proxy alone.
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

// HoldLockResult holds the next result row whose last column is void after PostgreSQL grants a
// session lock: the lock's own row, or the registry's timed row with the clock before it.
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
		p.Held <- HeldCancel{PID: binary.BigEndian.Uint32(packet[8:12]), packet: packet, client: client}
		return
	}
	p.mu.Lock()
	p.accepted++
	p.mu.Unlock()
	ctx, cancel := context.WithTimeout(p.ctx, p.bound)
	server, peer, err := p.upstream.Dial(ctx)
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
		p.relayResults(client, server, peer)
		_ = client.Close()
		_ = server.Close()
		done <- struct{}{}
	}()
	<-done
	<-done
}

func (p *CancelProxy) relayResults(client, server net.Conn, peer testdb.PlaintextPeer) {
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
		if header[0] == 'K' || header[0] == 'D' && length <= maxLockRowBytes {
			body := make([]byte, int(length))
			if _, err := io.ReadFull(server, body); err != nil {
				return
			}
			if header[0] == 'K' && len(body) >= 4 {
				backend = binary.BigEndian.Uint32(body[:4])
				p.bind(body, peer)
			}
			if header[0] == 'D' && endsInVoid(body) {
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

// maxLockRowBytes bounds the result rows the relay reads whole to find a lock's grant: the
// registry's timed grant, a text clock and a void, is under 64 bytes.
const maxLockRowBytes = 64

// endsInVoid reports whether the DataRow body has a last column of zero bytes, as PostgreSQL
// answers pg_advisory_lock's void: alone, or after the clock the registry's waiting take selects
// first (advisorystore's timed statement).
func endsInVoid(body []byte) bool {
	if len(body) < 2 {
		return false
	}
	columns := int(binary.BigEndian.Uint16(body[:2]))
	rest := body[2:]
	size := int32(-1)
	for range columns {
		if len(rest) < 4 {
			return false
		}
		size = int32(binary.BigEndian.Uint32(rest[:4]))
		rest = rest[4:]
		if size > 0 {
			if int(size) > len(rest) {
				return false
			}
			rest = rest[size:]
		}
	}
	return columns > 0 && size == 0 && len(rest) == 0
}

// Forward delivers a held cancel to the peer that carried its backend's connection, as pgx cancels
// through the connection's own address, and waits for PostgreSQL to close the cancel's connection.
func (p *CancelProxy) Forward(t testing.TB, cancel HeldCancel) {
	t.Helper()
	if len(cancel.packet) < 12 || binary.BigEndian.Uint32(cancel.packet[:4]) != uint32(len(cancel.packet)) ||
		binary.BigEndian.Uint32(cancel.packet[4:8]) != cancelRequestCode || binary.BigEndian.Uint32(cancel.packet[8:12]) != cancel.PID {
		t.Fatalf("backend %d's held cancel has no valid protocol identity", cancel.PID)
	}
	peer, ok := p.peerOf(cancel.packet[8:])
	if !ok {
		t.Fatalf("backend %d's cancel was held for no connection the proxy relayed", cancel.PID)
	}
	ctx, stop := context.WithTimeout(p.ctx, p.bound)
	defer stop()
	conn, err := p.upstream.DialPeer(ctx, peer)
	if err != nil {
		t.Fatalf("dial Postgres to forward backend %d's cancel: %v", cancel.PID, err)
	}
	defer conn.Close()
	deadline, _ := ctx.Deadline()
	if err := conn.SetDeadline(deadline); err != nil {
		t.Fatalf("bound the forward of backend %d's cancel: %v", cancel.PID, err)
	}
	if n, err := conn.Write(cancel.packet); err != nil || n != len(cancel.packet) {
		t.Fatalf("forward backend %d's cancel: bytes=%d of %d, error=%v", cancel.PID, n, len(cancel.packet), err)
	}
	if n, err := io.Copy(io.Discard, conn); err != nil || n != 0 {
		t.Fatalf("backend %d's forwarded cancel did not end in a clean close from PostgreSQL within %s: bytes=%d, error=%v", cancel.PID, p.bound, n, err)
	}
	if cancel.client != nil {
		p.endCancel(cancel.client, deadline)
	}
}

func (p *CancelProxy) bind(identity []byte, peer testdb.PlaintextPeer) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.peers == nil {
		p.peers = map[string]testdb.PlaintextPeer{}
	}
	p.peers[string(identity)] = peer
}

func (p *CancelProxy) peerOf(identity []byte) (testdb.PlaintextPeer, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	peer, ok := p.peers[string(identity)]
	return peer, ok
}

// Reset breaks a held cancel's connection with a TCP reset before Postgres has taken the cancel.
func (p *CancelProxy) Reset(t testing.TB, cancel HeldCancel) {
	t.Helper()
	raw := cancel.client
	if session, ok := raw.(*tls.Conn); ok {
		raw = session.NetConn()
	}
	if err := raw.(*net.TCPConn).SetLinger(0); err != nil {
		t.Fatalf("reset the connection of backend %d's cancel: %v", cancel.PID, err)
	}
	if err := raw.Close(); err != nil {
		t.Fatalf("reset the connection of backend %d's cancel: %v", cancel.PID, err)
	}
}

func (p *CancelProxy) endCancel(client net.Conn, deadline time.Time) {
	session, ok := client.(*tls.Conn)
	_ = client.SetDeadline(deadline)
	if !ok {
		_ = client.Close()
		return
	}
	raw := session.NetConn().(*net.TCPConn)
	_ = session.CloseWrite()
	if p.answer == RelayCancelClose {
		_ = raw.CloseWrite()
	}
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
