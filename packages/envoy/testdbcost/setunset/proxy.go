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
// upstream, a host:port, and records, for each connection and in its order, the SQL text of every
// Query ('Q') and Parse ('P') message the client sends. It answers an SSLRequest or a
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

// connection is what the proxy recorded of one client connection: the SQL text of each Query and
// Parse message, in the order the client sent them.
type connection struct {
	mu         sync.Mutex
	statements []string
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
		p.mu.Lock()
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
// to close, and answers each connection's statements, in the order the proxy accepted them. It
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

// recorded is a copy of the statements c recorded so far.
func (c *connection) recorded() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.statements...)
}

// record keeps one statement c's client sent.
func (c *connection) record(statement string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.statements = append(c.statements, statement)
}

// handle serves one client connection until either side closes it: it answers the client's
// SSLRequest and GSSENCRequest packets with 'N', dials upstream once the client sends its startup
// message (or a CancelRequest), forwards that packet, and then copies the server's bytes to the
// client as they come and the client's messages to the server one whole message at a time,
// recording each Query's and each Parse's SQL text. It answers an error only where it could not
// reach upstream; a side that closes ends the connection, which is how every connection ends.
func (p *proxy) handle(client net.Conn, c *connection) error {
	defer client.Close()
	reader := bufio.NewReader(client)
	var startup []byte
	for {
		packet, err := readStartupPacket(reader)
		if err != nil {
			return nil
		}
		code := binary.BigEndian.Uint32(packet[4:8])
		if code == sslRequestCode || code == gssEncRequestCode {
			if _, err := client.Write([]byte{'N'}); err != nil {
				return nil
			}
			continue
		}
		startup = packet
		break
	}
	server, err := net.Dial("tcp", p.upstream)
	if err != nil {
		return fmt.Errorf("dial the server the proxy forwards to: %w", err)
	}
	defer server.Close()
	if _, err := server.Write(startup); err != nil {
		return nil
	}
	fromServer := make(chan struct{})
	go func() {
		defer close(fromServer)
		io.Copy(client, server)
		// The server closed, or the client did: either way the client's reads below end.
		client.Close()
	}()
	forwardMessages(reader, server, c)
	// The client closed, or the server did: either way the copy above ends.
	server.Close()
	<-fromServer
	return nil
}

// readStartupPacket reads one untyped packet: its four-byte length, which counts itself, and the
// rest. It refuses a length under eight, which holds no code, or past startupPacketLimit.
func readStartupPacket(reader *bufio.Reader) ([]byte, error) {
	var length [4]byte
	if _, err := io.ReadFull(reader, length[:]); err != nil {
		return nil, err
	}
	n := binary.BigEndian.Uint32(length[:])
	if n < 8 || n > startupPacketLimit {
		return nil, errors.New("not a startup packet")
	}
	packet := make([]byte, n)
	copy(packet, length[:])
	if _, err := io.ReadFull(reader, packet[4:]); err != nil {
		return nil, err
	}
	return packet, nil
}

// forwardMessages forwards the client's typed messages from reader to server until either side
// fails, recording on c the SQL text of each Query and Parse message. A message is its type byte,
// a four-byte length that counts itself, and its body; it is forwarded byte for byte, and written
// once nothing more of the client's is buffered, so the messages the client sent together go to
// the server together.
func forwardMessages(reader *bufio.Reader, server net.Conn, c *connection) {
	writer := bufio.NewWriter(server)
	var header [5]byte
	var body []byte
	for {
		if _, err := io.ReadFull(reader, header[:]); err != nil {
			writer.Flush()
			return
		}
		n := binary.BigEndian.Uint32(header[1:5])
		if n < 4 {
			return
		}
		if size := int(n - 4); cap(body) < size {
			body = make([]byte, size)
		} else {
			body = body[:size]
		}
		if _, err := io.ReadFull(reader, body); err != nil {
			writer.Flush()
			return
		}
		switch header[0] {
		case 'Q':
			// Query: the SQL text, ended by a zero byte.
			c.record(cString(body))
		case 'P':
			// Parse: the prepared statement's name, then the SQL text, each ended by a zero byte,
			// then the parameter types.
			name := cString(body)
			c.record(cString(body[min(len(name)+1, len(body)):]))
		}
		if _, err := writer.Write(header[:]); err != nil {
			return
		}
		if _, err := writer.Write(body); err != nil {
			return
		}
		if reader.Buffered() == 0 {
			if err := writer.Flush(); err != nil {
				return
			}
		}
	}
}

// cString is the text of b up to its first zero byte, or all of b where it holds none.
func cString(b []byte) string {
	for i, x := range b {
		if x == 0 {
			return string(b[:i])
		}
	}
	return string(b)
}
