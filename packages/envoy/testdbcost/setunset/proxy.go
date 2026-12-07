package setunset

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"time"
)

// The codes of the untyped packets a client can send before its startup message, in the packet's
// second four bytes: SSLRequest and GSSENCRequest ask for an encrypted session, which the proxy
// refuses with 'N' so the client goes on in the clear; a CancelRequest is forwarded as a startup
// message is.
const (
	sslRequestCode    = 80877103
	gssEncRequestCode = 80877104
)

// startupPacketLimit is the largest untyped packet the proxy reads: PostgreSQL itself refuses a
// startup packet over 10,000 bytes (MAX_STARTUP_PACKET_LENGTH), so a larger length is no client's.
const startupPacketLimit = 10_000

// proxy is a PostgreSQL wire-protocol proxy on 127.0.0.1 that forwards each client connection to
// upstream, a host:port, and records, for each connection and in its order, the work the client
// asks of the server (session): each Query's SQL text, each Parse's, each execution of a prepared
// statement with the values it was bound with and its row limit, each Bind never executed, each
// FunctionCall, and the length and SHA-256 of each COPY's data. It answers an SSLRequest or a
// GSSENCRequest with 'N' itself and forwards every other byte unchanged in both directions: the
// startup message, authentication, COPY data and every other message the client sends, and all
// the server sends.
type proxy struct {
	listener net.Listener
	upstream string
	served   chan struct{}

	mu          sync.Mutex
	connections []*connection
	failures    []string
	handlers    sync.WaitGroup
}

// connection is what the proxy recorded of one client connection: the work its client asked for, in
// the order the client sent it (session), and, apart from it, what the proxy observed of how the
// connection went (diagnostic), which Run logs and no comparison reads.
type connection struct {
	mu         sync.Mutex
	records    []string
	diagnostic connectionDiagnostic
}

// startProxy starts a proxy to upstream on a port of 127.0.0.1 the system picks.
func startProxy(upstream string) (*proxy, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listen for the proxy: %w", err)
	}
	p := &proxy{listener: listener, upstream: upstream, served: make(chan struct{})}
	go p.serve()
	return p, nil
}

// addr is the proxy's host:port.
func (p *proxy) addr() string { return p.listener.Addr().String() }

// serve accepts client connections until the listener closes, each handled on a goroutine of its
// own that close waits for.
func (p *proxy) serve() {
	defer close(p.served)
	for {
		client, err := p.listener.Accept()
		if err != nil {
			return
		}
		c := &connection{}
		c.diagnostic.ClientPort, c.diagnostic.Loopback = diagnosticPort(client.RemoteAddr())
		c.diagnostic.ProxyPort, _ = diagnosticPort(client.LocalAddr())
		p.mu.Lock()
		c.diagnostic.ID = len(p.connections) + 1
		p.connections = append(p.connections, c)
		p.mu.Unlock()
		p.handlers.Add(1)
		go func() {
			defer p.handlers.Done()
			if err := p.handle(client, c); err != nil {
				p.mu.Lock()
				p.failures = append(p.failures, err.Error())
				p.mu.Unlock()
			}
		}()
	}
}

// close stops accepting connections and waits, up to bound, for every connection the proxy took
// to close, and answers each connection's records, in the order the proxy accepted them. It
// fails where a connection is still open at bound, and where the proxy could not reach upstream
// for one.
func (p *proxy) close(bound time.Duration) ([][]string, error) {
	p.listener.Close()
	<-p.served
	closed := make(chan struct{})
	go func() {
		p.handlers.Wait()
		close(closed)
	}()
	timer := time.NewTimer(bound)
	defer timer.Stop()
	select {
	case <-closed:
	case <-timer.C:
		return nil, fmt.Errorf("a connection through the proxy was still open %s after the copy of the test binary exited", bound)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.failures) > 0 {
		return nil, fmt.Errorf("the proxy failed a connection: %s", p.failures[0])
	}
	recorded := make([][]string, len(p.connections))
	for i, c := range p.connections {
		recorded[i] = c.recorded()
	}
	return recorded, nil
}

// recorded is a copy of what c recorded so far.
func (c *connection) recorded() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.records...)
}

// record keeps one record of the work c's client asked for.
func (c *connection) record(record string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.records = append(c.records, record)
	if diagnosticRecordMalformed(record) {
		c.diagnostic.MalformedRecords++
		c.diagnostic.Ends = append(c.diagnostic.Ends, diagnosticEnd{Stage: "frontend-decoded-body", Class: "malformed"})
	}
}

// handle serves one client connection until either side closes it: it answers the client's
// SSLRequest and GSSENCRequest packets with 'N', dials upstream once the client sends its startup
// message (or a CancelRequest), forwards that packet, and then copies the server's bytes to the
// client as they come and the client's messages to the server one whole message at a time,
// recording the work each asks for. It answers an error only where it could not reach upstream; a
// side that closes ends the connection, which is how every connection ends. On the way it notes on
// c what it observes of the connection's startup, framing and end, which changes no byte it
// forwards, no record and no answer.
func (p *proxy) handle(client net.Conn, c *connection) error {
	defer c.diagnosticFinish()
	defer func() {
		c.diagnosticEnd("client-close", client.Close(), 0, false)
	}()
	reader := bufio.NewReader(client)
	var startup []byte
	for {
		packet, err := readStartupPacket(reader, c)
		if err != nil {
			return nil
		}
		code := binary.BigEndian.Uint32(packet[4:8])
		if code == sslRequestCode || code == gssEncRequestCode {
			if _, err := client.Write([]byte{'N'}); err != nil {
				c.diagnosticEnd("probe-reply", err, 0, true)
				return nil
			}
			continue
		}
		startup = packet
		break
	}
	c.mu.Lock()
	c.diagnostic.UpstreamDial = true
	c.mu.Unlock()
	server, err := net.Dial("tcp", p.upstream)
	if err != nil {
		c.diagnosticEnd("upstream-dial", err, 0, true)
		return fmt.Errorf("dial the server the proxy forwards to: %w", err)
	}
	c.mu.Lock()
	c.diagnostic.UpstreamConnected = true
	c.mu.Unlock()
	defer func() {
		c.diagnosticEnd("server-close", server.Close(), 0, false)
	}()
	n, err := server.Write(startup)
	c.mu.Lock()
	c.diagnostic.StartupForwarded = err == nil && n == len(startup)
	c.mu.Unlock()
	c.diagnosticEnd("startup-forward", err, n, err != nil || n != len(startup))
	if err != nil {
		return nil
	}
	fromServer := make(chan struct{})
	go func() {
		defer close(fromServer)
		observed := &diagnosticServerWriter{Writer: client, c: c}
		_, err := io.Copy(observed, server)
		observed.finish(err)
		// The server closed, or the client did: either way the client's reads below end.
		c.diagnosticEnd("server-ended-client-close", client.Close(), 0, false)
	}()
	forwardMessages(reader, server, c)
	// The client closed, or the server did: either way the copy above ends.
	c.diagnosticEnd("frontend-ended-server-close", server.Close(), 0, false)
	<-fromServer
	return nil
}

// readStartupPacket reads one untyped packet: its four-byte length, which counts itself, and the
// rest. It refuses a length under eight, which holds no code, or past startupPacketLimit. It notes
// on c the packet's code and length and how its read ended, never its bytes.
func readStartupPacket(reader *bufio.Reader, c *connection) ([]byte, error) {
	var length [4]byte
	if n, err := io.ReadFull(reader, length[:]); err != nil {
		c.diagnosticEnd("startup-length", err, n, n != 0 || !errors.Is(err, io.EOF))
		return nil, err
	}
	n := binary.BigEndian.Uint32(length[:])
	if n < 8 || n > startupPacketLimit {
		c.diagnosticMalformed("startup-length")
		return nil, errors.New("not a startup packet")
	}
	packet := make([]byte, n)
	copy(packet, length[:])
	if count, err := io.ReadFull(reader, packet[4:]); err != nil {
		c.diagnosticStartup(packet[:4+count], false)
		c.diagnosticEnd("startup-body", err, count, true)
		return nil, err
	}
	c.diagnosticStartup(packet, true)
	return packet, nil
}

// forwardMessages forwards the client's typed messages from reader to server until either side
// fails, recording on c the work each asks for (session) and, at the end, what the end leaves. A
// message is its type byte, a four-byte length that counts itself, and its body; it is forwarded
// byte for byte, and written once nothing more of the client's is buffered, so the messages the
// client sent together go to the server together.
func forwardMessages(reader *bufio.Reader, server net.Conn, c *connection) {
	s := newSession(c)
	defer c.diagnosticFinishSession(s)
	writer := bufio.NewWriter(server)
	flush := func() {
		if err := writer.Flush(); err != nil {
			c.diagnosticEnd("frontend-flush", err, 0, true)
		}
	}
	var header [5]byte
	var body []byte
	for {
		if count, err := io.ReadFull(reader, header[:]); err != nil {
			c.diagnosticEnd("frontend-header", err, count, count != 0)
			flush()
			return
		}
		n := binary.BigEndian.Uint32(header[1:5])
		if n < 4 {
			c.diagnosticMalformed("frontend-length")
			return
		}
		if size := int(n - 4); cap(body) < size {
			body = make([]byte, size)
		} else {
			body = body[:size]
		}
		if count, err := io.ReadFull(reader, body); err != nil {
			c.diagnosticEnd("frontend-body", err, count, true)
			flush()
			return
		}
		c.diagnosticFrontend(header[0])
		s.observe(header[0], body)
		if count, err := writer.Write(header[:]); err != nil {
			c.diagnosticEnd("frontend-header-write", err, count, true)
			return
		}
		if count, err := writer.Write(body); err != nil {
			c.diagnosticEnd("frontend-body-write", err, count, true)
			return
		}
		if reader.Buffered() == 0 {
			if err := writer.Flush(); err != nil {
				c.diagnosticEnd("frontend-flush", err, 0, true)
				return
			}
		}
	}
}
