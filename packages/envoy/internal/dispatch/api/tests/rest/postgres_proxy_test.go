//go:build testhooks

package rest_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	postgresCancelRequestCode = 80877102
	postgresProtocolMajor3    = 3
	proxyMaxStartupBytes      = 1 << 20
	proxyMaxMessageBytes      = 64 << 20
)

type proxyHold struct {
	armed          atomic.Bool
	text           []byte
	held, released chan struct{}
}

func newProxyHold() proxyHold {
	return proxyHold{held: make(chan struct{}), released: make(chan struct{})}
}

func (h *proxyHold) arm(text string) {
	h.text = []byte(text)
	h.armed.Store(true)
}

func carriesStatement(message, text []byte) bool {
	return len(message) >= 5 && (message[0] == 'Q' || message[0] == 'P') && bytes.Contains(message[5:], text)
}

func (h *proxyHold) takes(message []byte) bool {
	return h.armed.Load() && carriesStatement(message, h.text) && h.armed.CompareAndSwap(true, false)
}

func (h *proxyHold) wait(stopped <-chan struct{}) bool {
	close(h.held)
	select {
	case <-h.released:
		return true
	case <-stopped:
		return false
	}
}

type postgresProxy struct {
	listener                        net.Listener
	postgres                        *testdb.PlaintextEndpoint
	armed                           atomic.Uint32
	commitAnswerDropped             chan struct{}
	statementArmed                  atomic.Uint32
	statementText                   []byte
	statementAnswerDropped          chan struct{}
	afterStatement, readyAfterError proxyHold
	stopped                         chan struct{}
	closeArmed                      atomic.Uint32
	closeAnswerDropped              chan struct{}
	cancelDials                     atomic.Uint32
	mu                              sync.Mutex
	open                            []net.Conn
	served                          sync.WaitGroup
}

func newPostgresProxy(t *testing.T, database *store.Store) *postgresProxy {
	t.Helper()
	config := database.Pool.Config().ConnConfig
	config.DialFunc = nil
	postgres, err := testdb.PlaintextObserverEndpoint(t.Context(), &config.Config)
	if err != nil {
		t.Fatalf("approve the test's Postgres for the proxy: %v", err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for the proxy to Postgres: %v", err)
	}
	proxy := &postgresProxy{listener: listener, postgres: postgres, commitAnswerDropped: make(chan struct{}), statementAnswerDropped: make(chan struct{}),
		afterStatement: newProxyHold(), readyAfterError: newProxyHold(), stopped: make(chan struct{}), closeAnswerDropped: make(chan struct{})}
	proxy.served.Go(proxy.accept)
	testcleanup.Add(t, func() {
		_ = listener.Close()
		close(proxy.stopped)
		proxy.cut()
		testwait.Returns(t, "every connection of the proxy to Postgres to end", proxy.served.Wait)
	})
	return proxy
}

func (p *postgresProxy) dial(ctx context.Context, _, address string) (net.Conn, error) {
	if address == p.listener.Addr().String() {
		p.cancelDials.Add(1)
	}
	var dialer net.Dialer
	return dialer.DialContext(ctx, "tcp", p.listener.Addr().String())
}

func (p *postgresProxy) dropNextCommitAnswerOf(pid uint32) { p.armed.Store(pid) }

func (p *postgresProxy) dropAnswersFromStatementOf(pid uint32, text string) {
	p.statementText = []byte(text)
	p.statementArmed.Store(pid)
}

func (p *postgresProxy) dialPostgres(ctx context.Context, _, _ string) (net.Conn, error) {
	conn, _, err := p.postgres.Dial(ctx)
	return conn, err
}

func (p *postgresProxy) cut() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, conn := range p.open {
		_ = conn.Close()
	}
}

func (p *postgresProxy) accept() {
	for {
		client, err := p.listener.Accept()
		if err != nil {
			return
		}
		p.track(client)
		p.served.Go(func() { p.serve(client) })
	}
}

func (p *postgresProxy) track(conn net.Conn) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.open = append(p.open, conn)
}

func (p *postgresProxy) serve(client net.Conn) {
	defer func() { _ = client.Close() }()
	reader := bufio.NewReader(client)
	startup, err := readStartupPacket(reader)
	if err != nil || len(startup) < 8 {
		return
	}
	code := binary.BigEndian.Uint32(startup[4:8])
	if code == postgresCancelRequestCode || code>>16 != postgresProtocolMajor3 {
		return
	}
	upstream, _, err := p.postgres.Dial(context.Background())
	if err != nil {
		return
	}
	p.track(upstream)
	defer func() { _ = upstream.Close() }()
	if _, err := upstream.Write(startup); err != nil {
		return
	}
	var pid atomic.Uint32
	var dropping, splitting atomic.Bool
	p.served.Go(func() {
		p.answer(upstream, client, &pid, &dropping, &splitting)
		if !dropping.Load() {
			_ = client.Close()
		}
	})
	holdNext := false
	for {
		message, err := readTypedMessage(reader)
		if err != nil {
			return
		}
		if holdNext {
			holdNext = false
			if !p.afterStatement.wait(p.stopped) {
				return
			}
		}
		backend := pid.Load()
		if message[0] == 'Q' && isCommitQuery(message[5:]) && backend != 0 && p.armed.CompareAndSwap(backend, 0) {
			dropping.Store(true)
			close(p.commitAnswerDropped)
		}
		if backend != 0 && p.statementArmed.Load() == backend && carriesStatement(message, p.statementText) && p.statementArmed.CompareAndSwap(backend, 0) {
			dropping.Store(true)
			close(p.statementAnswerDropped)
		}
		if p.afterStatement.takes(message) {
			holdNext = true
		}
		if p.readyAfterError.takes(message) {
			splitting.Store(true)
		}
		if message[0] == 'C' && backend != 0 && p.closeArmed.CompareAndSwap(backend, 0) {
			dropping.Store(true)
			close(p.closeAnswerDropped)
		}
		if _, err := upstream.Write(message); err != nil || message[0] == 'X' {
			return
		}
	}
}

type flushingReader struct {
	from io.Reader
	to   *bufio.Writer
}

func (r flushingReader) Read(b []byte) (int, error) {
	if err := r.to.Flush(); err != nil {
		return 0, err
	}
	return r.from.Read(b)
}

func (p *postgresProxy) answer(upstream, client net.Conn, pid *atomic.Uint32, dropping, splitting *atomic.Bool) {
	forward := bufio.NewWriter(client)
	reader := bufio.NewReader(flushingReader{upstream, forward})
	for pid.Load() == 0 {
		message, err := readTypedMessage(reader)
		if err != nil {
			return
		}
		if message[0] == 'K' && len(message) >= 9 {
			pid.Store(binary.BigEndian.Uint32(message[5:9]))
		}
		if _, err := forward.Write(message); err != nil {
			return
		}
	}
	errored := false
	for {
		message, err := readTypedMessage(reader)
		if err != nil {
			return
		}
		if splitting.Load() {
			switch message[0] {
			case 'E':
				errored = true
			case 'Z':
				splitting.Store(false)
				if errored {
					errored = false
					if err := forward.Flush(); err != nil || !p.readyAfterError.wait(p.stopped) {
						return
					}
				}
			}
		}
		if dropping.Load() {
			continue
		}
		if _, err := forward.Write(message); err != nil {
			return
		}
	}
}

func readStartupPacket(reader *bufio.Reader) ([]byte, error) {
	var length [4]byte
	if _, err := io.ReadFull(reader, length[:]); err != nil {
		return nil, err
	}
	size := binary.BigEndian.Uint32(length[:])
	if size < 4 || size > proxyMaxStartupBytes {
		return nil, fmt.Errorf("a startup packet of %d bytes", size)
	}
	packet := make([]byte, size)
	copy(packet, length[:])
	_, err := io.ReadFull(reader, packet[4:])
	return packet, err
}

func readTypedMessage(reader *bufio.Reader) ([]byte, error) {
	var header [5]byte
	if _, err := io.ReadFull(reader, header[:]); err != nil {
		return nil, err
	}
	size := binary.BigEndian.Uint32(header[1:])
	if size < 4 || size > proxyMaxMessageBytes {
		return nil, fmt.Errorf("a message of %d bytes", size)
	}
	message := make([]byte, 1+int(size))
	copy(message, header[:])
	_, err := io.ReadFull(reader, message[5:])
	return message, err
}

func isCommitQuery(body []byte) bool {
	return bytes.EqualFold(bytes.TrimSpace(bytes.TrimRight(body, "\x00")), []byte("commit"))
}

func TestThePostgresProxyRejectsMalformedFrameLengths(t *testing.T) {
	t.Parallel()
	for _, format := range []struct {
		name   string
		prefix []byte
		limit  uint32
		read   func(*bufio.Reader) ([]byte, error)
	}{
		{"startup", nil, 1048576, readStartupPacket},
		{"typed", []byte{'D'}, 67108864, readTypedMessage},
	} {
		t.Run(format.name, func(t *testing.T) {
			t.Parallel()
			for _, length := range []uint32{0, 3, format.limit + 1} {
				t.Run(fmt.Sprint(length), func(t *testing.T) {
					t.Parallel()
					packet := binary.BigEndian.AppendUint32(bytes.Clone(format.prefix), length)
					got, err := format.read(bufio.NewReader(bytes.NewReader(packet)))
					if got != nil || err == nil || err == io.EOF || err == io.ErrUnexpectedEOF {
						t.Fatalf("frame length %d returned %x, %v; want a rejected length without reading a payload", length, got, err)
					}
				})
			}
		})
	}
}

func TestThePostgresProxyPreservesLegitimateFramePayloads(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		packet []byte
		read   func(*bufio.Reader) ([]byte, error)
	}{
		{"startup", []byte{0, 0, 0, 8, 0, 3, 0, 0}, readStartupPacket},
		{"typed empty", []byte{'1', 0, 0, 0, 4}, readTypedMessage},
		{"typed binary", []byte{'D', 0, 0, 0, 12, 0, 1, 0, 0, 0, 2, 0, 2}, readTypedMessage},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			reader := bufio.NewReader(bytes.NewReader(append(bytes.Clone(row.packet), 0xa5)))
			got, err := row.read(reader)
			if err != nil || !bytes.Equal(got, row.packet) {
				t.Fatalf("read frame = %x, %v; want %x", got, err, row.packet)
			}
			if next, err := reader.ReadByte(); err != nil || next != 0xa5 {
				t.Fatalf("the byte after the frame = %x, %v; want a5", next, err)
			}
		})
	}
}
