package docs

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const serverSendBufferRequest = 212992

func setSendBuffer(tcp *net.TCPConn) (int, error) {
	if err := tcp.SetWriteBuffer(serverSendBufferRequest); err != nil {
		return 0, err
	}
	return socketBuffer(tcp, syscall.SO_SNDBUF)
}

func socketBuffer(tcp *net.TCPConn, option int) (int, error) {
	raw, err := tcp.SyscallConn()
	if err != nil {
		return 0, err
	}
	var granted int
	var readErr error
	if err := raw.Control(func(fd uintptr) {
		granted, readErr = syscall.GetsockoptInt(int(fd), syscall.SOL_SOCKET, option)
	}); err != nil {
		return 0, err
	}
	return granted, readErr
}

func sendBufferGrant(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen to measure the send buffer the kernel grants: %v", err)
	}
	defer func() { _ = listener.Close() }()
	dialed, err := net.Dial("tcp", listener.Addr().String())
	if err != nil {
		t.Fatalf("connect to measure the send buffer the kernel grants: %v", err)
	}
	defer func() { _ = dialed.Close() }()
	accepted, err := listener.Accept()
	if err != nil {
		t.Fatalf("accept to measure the send buffer the kernel grants: %v", err)
	}
	defer func() { _ = accepted.Close() }()
	tcp, ok := accepted.(*net.TCPConn)
	if !ok {
		t.Fatalf("the loopback listener accepted a %T, want a TCP connection whose send buffer this can set", accepted)
	}
	granted, err := setSendBuffer(tcp)
	if err != nil {
		t.Fatalf("set and read back a send buffer of %d bytes: %v", serverSendBufferRequest, err)
	}
	return granted
}

func receiveBufferControl(request int) func(network, address string, raw syscall.RawConn) error {
	return func(_, _ string, raw syscall.RawConn) error {
		var setErr error
		if err := raw.Control(func(fd uintptr) {
			setErr = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_RCVBUF, request)
		}); err != nil {
			return err
		}
		return setErr
	}
}

func receiveBufferGrant(t *testing.T, request int) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen to measure the receive buffer the kernel grants: %v", err)
	}
	defer func() { _ = listener.Close() }()
	dialed, err := (&net.Dialer{Control: receiveBufferControl(request)}).Dial("tcp", listener.Addr().String())
	if err != nil {
		t.Fatalf("connect asking for a receive buffer of %d bytes: %v", request, err)
	}
	defer func() { _ = dialed.Close() }()
	tcp, ok := dialed.(*net.TCPConn)
	if !ok {
		t.Fatalf("the loopback dial made a %T, want a TCP connection whose receive buffer this can read", dialed)
	}
	granted, err := socketBuffer(tcp, syscall.SO_RCVBUF)
	if err != nil {
		t.Fatalf("read back the receive buffer of %d bytes asked for: %v", request, err)
	}
	return granted
}

type recordingServer struct {
	*httptest.Server
	accepted *recordingListener
}

func newRecordingServer(t *testing.T, service *Service) *recordingServer {
	t.Helper()
	server := httptest.NewUnstartedServer(http.HandlerFunc(service.ServeHTTP))
	accepted := &recordingListener{Listener: server.Listener}
	server.Listener = accepted
	server.Start()
	testcleanup.Add(t, server.Close)
	return &recordingServer{Server: server, accepted: accepted}
}

func (s *recordingServer) dialUnreadPage(t *testing.T, artifactID string, query url.Values, receiveBuffer int) (*gws.Conn, *pageSocket, *serverSocket) {
	t.Helper()
	dialer := *documentDialer(t)
	netDialer := &net.Dialer{Control: receiveBufferControl(receiveBuffer)}
	var pageEnd *pageSocket
	dialer.NetDialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		connection, err := netDialer.DialContext(ctx, network, address)
		if err != nil {
			return nil, err
		}
		pageEnd = &pageSocket{Conn: connection}
		return pageEnd, nil
	}
	address := "ws" + strings.TrimPrefix(s.URL, "http") + "/ws/doc/" + artifactID + "?" + query.Encode()
	connection, response, err := dialer.Dial(address, http.Header{"X-Dispatch-User": []string{"alice"}})
	if err != nil {
		t.Fatalf("connect a page presenting %v with a receive buffer of %d bytes: response=%#v err=%v", query, receiveBuffer, response, err)
	}
	testcleanup.Add(t, func() { _ = connection.Close() })
	sendSyncStep1(t, connection, artifactID)
	sendToken(t, connection, artifactID, query.Get("schema_version"))
	socket := s.accepted.find(connection.LocalAddr().String())
	if socket == nil {
		t.Fatalf("no accepted connection has the page's local address %s, so nothing records what the server writes to it", connection.LocalAddr())
	}
	return connection, pageEnd, socket
}

type pageSocket struct {
	net.Conn
	written atomic.Int64
}

func (s *pageSocket) Write(payload []byte) (int, error) {
	n, err := s.Conn.Write(payload)
	s.written.Add(int64(n))
	return n, err
}

type recordingListener struct {
	net.Listener
	mu       sync.Mutex
	accepted []*serverSocket
}

func (l *recordingListener) Accept() (net.Conn, error) {
	connection, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	if tcp, ok := connection.(*net.TCPConn); ok {
		if _, err := setSendBuffer(tcp); err != nil {
			_ = tcp.Close()
			return nil, err
		}
	}
	socket := &serverSocket{Conn: connection}
	l.mu.Lock()
	l.accepted = append(l.accepted, socket)
	l.mu.Unlock()
	return socket, nil
}

func (l *recordingListener) find(remote string) *serverSocket {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, socket := range l.accepted {
		if socket.RemoteAddr().String() == remote {
			return socket
		}
	}
	return nil
}

type socketWrite struct {
	startedAt  time.Time
	afterClose bool
	asked      []byte
	returnedAt time.Time
	bytes      []byte
}

type serverSocket struct {
	net.Conn
	read     atomic.Int64
	mu       sync.Mutex
	writes   []socketWrite
	closedAt time.Time
	// hold is the channel releaseReturn closes while a write's return is held, and nil
	// otherwise; held is the index of that write.
	hold chan struct{}
	held int
}

func (s *serverSocket) Read(buffer []byte) (int, error) {
	n, err := s.Conn.Read(buffer)
	s.read.Add(int64(n))
	return n, err
}

func (s *serverSocket) Write(payload []byte) (int, error) {
	s.mu.Lock()
	at := len(s.writes)
	s.writes = append(s.writes, socketWrite{startedAt: time.Now(), afterClose: !s.closedAt.IsZero(), asked: append([]byte(nil), payload...)})
	s.mu.Unlock()
	n, err := s.Conn.Write(payload)
	s.mu.Lock()
	if hold := s.hold; hold != nil && s.held == at {
		s.mu.Unlock()
		<-hold
		s.mu.Lock()
	}
	s.writes[at].returnedAt = time.Now()
	s.writes[at].bytes = append([]byte(nil), payload[:n]...)
	s.mu.Unlock()
	return n, err
}

// holdReturn holds the return of write at, when that write has not returned: it reads as not
// returned from then on, and once the connection under it has taken what it takes, its Write
// waits for releaseReturn before it hands the server's writer its answer. gorilla holds its write
// lock for the whole of that Write, so nothing else is written to the socket meanwhile, the
// close frame of a WriteControl included. The check and the hold are one hold of s.mu, under
// which Write records each return, so a write found going out is still going out when the hold
// is released. It reports whether it held the write. The test's cleanup releases the hold, so no
// socket's writer is left waiting on it.
func (s *serverSocket) holdReturn(t *testing.T, at int) bool {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.hold != nil || !s.writes[at].returnedAt.IsZero() {
		return false
	}
	s.hold, s.held = make(chan struct{}), at
	testcleanup.Add(t, s.releaseReturn)
	return true
}

// releaseReturn lets the write whose return is held return.
func (s *serverSocket) releaseReturn() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.hold != nil {
		close(s.hold)
		s.hold = nil
	}
}

func (s *serverSocket) Close() error {
	now := time.Now()
	s.mu.Lock()
	if s.closedAt.IsZero() {
		s.closedAt = now
	}
	s.mu.Unlock()
	return s.Conn.Close()
}

func (s *serverSocket) record() ([]socketWrite, time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]socketWrite(nil), s.writes...), s.closedAt
}

func streamOf(writes []socketWrite) []byte {
	var stream []byte
	for _, write := range writes {
		stream = append(stream, write.bytes...)
	}
	return stream
}

const (
	opcodeContinuation byte = 0x0
	opcodeText         byte = 0x1
	opcodeBinary       byte = 0x2
	opcodeClose        byte = 0x8
	opcodePing         byte = 0x9
	opcodePong         byte = 0xa
)

type websocketFrame struct {
	opcode  byte
	payload []byte
	length  int
	whole   bool
}

const maxFrameLength = 1 << 31

func nextServerFrame(stream []byte) (websocketFrame, []byte, error) {
	opcode := stream[0] & 0x0f
	switch opcode {
	case opcodeContinuation, opcodeText, opcodeBinary, opcodeClose, opcodePing, opcodePong:
	default:
		return websocketFrame{}, nil, fmt.Errorf("a frame whose first byte is %#02x carries the reserved opcode %#x", stream[0], opcode)
	}
	if stream[0]&0x70 != 0 {
		return websocketFrame{}, nil, fmt.Errorf("a frame whose first byte is %#02x sets a reserved bit", stream[0])
	}
	if len(stream) < 2 {
		return websocketFrame{opcode: opcode}, nil, nil
	}
	if stream[1]&0x80 != 0 {
		return websocketFrame{}, nil, fmt.Errorf("a frame whose second byte is %#02x is masked, which a server never does", stream[1])
	}
	length, header := uint64(stream[1]&0x7f), 2
	switch length {
	case 126:
		if header = 4; len(stream) < header {
			return websocketFrame{opcode: opcode}, nil, nil
		}
		length = uint64(binary.BigEndian.Uint16(stream[2:4]))
	case 127:
		if header = 10; len(stream) < header {
			return websocketFrame{opcode: opcode}, nil, nil
		}
		length = binary.BigEndian.Uint64(stream[2:10])
	}
	if length > maxFrameLength {
		return websocketFrame{}, nil, fmt.Errorf("a frame declaring %d payload bytes, past the %d no message reaches", length, maxFrameLength)
	}
	body := stream[header:]
	if length > uint64(len(body)) {
		return websocketFrame{opcode: opcode, payload: body, length: int(length)}, nil, nil
	}
	return websocketFrame{opcode: opcode, payload: body[:length], length: int(length), whole: true}, body[length:], nil
}

func closeFrameCode(payload []byte) (int, bool) {
	frame, after, err := nextServerFrame(payload)
	if err != nil || !frame.whole || frame.opcode != opcodeClose || len(after) > 0 || len(frame.payload) < 2 {
		return 0, false
	}
	return int(binary.BigEndian.Uint16(frame.payload)), true
}

type serverStreamEnd string

const (
	endsOnTheRevokedClose serverStreamEnd = "on the admission-revoked close frame"
	endsAtACut            serverStreamEnd = "at a cut, which the page reads as 1006"
)

type serverStream struct {
	end            serverStreamEnd
	documentFrames int
	documentBytes  int
	answered       bool
	framesAfter    int
}

func readServerStream(stream []byte) (serverStream, error) {
	head := bytes.Index(stream, []byte("\r\n\r\n"))
	if head < 0 {
		return serverStream{}, fmt.Errorf("the %d bytes the server wrote hold no whole HTTP response head, so the socket never became a websocket", len(stream))
	}
	read := serverStream{end: endsAtACut}
	for rest := stream[head+4:]; len(rest) > 0; {
		offset := len(stream) - len(rest)
		frame, after, err := nextServerFrame(rest)
		if err != nil {
			return serverStream{}, fmt.Errorf("%d bytes in: %w", offset, err)
		}
		if !frame.whole {
			return read, nil
		}
		if frame.opcode == opcodeClose {
			if len(frame.payload) < 2 {
				return serverStream{}, fmt.Errorf("the close frame %d bytes in carries %d bytes, too few for a code", offset, len(frame.payload))
			}
			if code := int(binary.BigEndian.Uint16(frame.payload)); code != contracts.DocumentAdmissionRevokedCloseCode {
				return serverStream{}, fmt.Errorf("the close frame %d bytes in carries code %d, want the admission-revoked %d", offset, code, contracts.DocumentAdmissionRevokedCloseCode)
			}
			if len(after) > 0 {
				return serverStream{}, fmt.Errorf("%d bytes follow the close frame %d bytes in", len(after), offset)
			}
			read.end = endsOnTheRevokedClose
			return read, nil
		}
		if read.answered {
			read.framesAfter++
		} else if document, last := documentFrame(frame.payload); frame.opcode == opcodeBinary && document {
			read.documentFrames++
			read.documentBytes += frame.length
			read.answered = last
		}
		rest = after
	}
	return read, nil
}

func documentFrame(payload []byte) (document, last bool) {
	frame, err := decodeRoomFrame(payload)
	if err != nil || frame.tag != hocuspocusSync {
		return false, false
	}
	switch frame.sync {
	case ygsync.MsgUpdate:
		return true, false
	case ygsync.MsgSyncStep2:
		return true, true
	}
	return false, false
}

func serverFrame(opcode byte, payload []byte) []byte {
	frame := []byte{0x80 | opcode}
	switch n := len(payload); {
	case n < 126:
		frame = append(frame, byte(n))
	case n < 1<<16:
		frame = binary.BigEndian.AppendUint16(append(frame, 126), uint16(n))
	default:
		frame = binary.BigEndian.AppendUint64(append(frame, 127), uint64(n))
	}
	return append(frame, payload...)
}
