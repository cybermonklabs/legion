package aborttest

import (
	"crypto/tls"
	"encoding/binary"
	"io"
	"net"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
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

// CancelProxy holds cancel packets while relaying ordinary PostgreSQL connections.
type CancelProxy struct {
	network, address string
	at               string
	answer           CancelAnswer
	serverTLS        *tls.Config
	bound            time.Duration
	Held             chan HeldCancel

	mu       sync.Mutex
	listener net.Listener
	accepted int
	sockets  []net.Conn
	closed   bool
	carrying sync.WaitGroup
}

// NewCancelProxy starts a proxy for config's PostgreSQL server.
func NewCancelProxy(t testing.TB, config *pgx.ConnConfig, answer CancelAnswer, serverTLS *tls.Config, bound time.Duration) *CancelProxy {
	t.Helper()
	network, address := pgconn.NetworkAddress(config.Host, config.Port)
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for the proxy: %v", err)
	}
	proxy := &CancelProxy{network: network, address: address, at: listener.Addr().String(), answer: answer, serverTLS: serverTLS, bound: bound, Held: make(chan HeldCancel, 64)}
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
	server, err := net.Dial(p.network, p.address)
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
	go pipe(client, server)
	<-done
	<-done
}

// Forward delivers a held cancel and waits for PostgreSQL to close its connection.
func (p *CancelProxy) Forward(t testing.TB, cancel HeldCancel) {
	t.Helper()
	conn, err := net.Dial(p.network, p.address)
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
