//go:build natslive

package publish_test

import (
	"bytes"
	"fmt"
	"net"
	"strconv"
	"sync"
	"testing"

	natsgo "github.com/nats-io/nats.go"
)

// wire dials a connection for nats.go and reads what nats.go writes to it: each PING, and the
// subject of each publish. It sees a publish that the server refuses too, which no subscriber does.
type wire struct {
	net.Dialer
	pings chan struct{}
	mu    sync.Mutex
	sent  []string
}

func (r *rig) wiredAt(t *testing.T, uri string, options ...natsgo.Option) (*natsgo.Conn, *wire) {
	t.Helper()
	w := &wire{pings: make(chan struct{}, 100)}
	return r.daemonAt(t, uri, append([]natsgo.Option{natsgo.SetCustomDialer(w)}, options...)...), w
}

func (w *wire) Dial(network, address string) (net.Conn, error) {
	conn, err := w.Dialer.Dial(network, address)
	if err != nil {
		return nil, err
	}
	return &wireConn{Conn: conn, wire: w}, nil
}

// published answers the subjects published since the last call, in order.
func (w *wire) published() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	sent := w.sent
	w.sent = nil
	return sent
}

type wireConn struct {
	net.Conn
	wire    *wire
	line    []byte
	payload int
}

func (c *wireConn) Write(b []byte) (int, error) {
	n, err := c.Conn.Write(b)
	c.wire.mu.Lock()
	defer c.wire.mu.Unlock()
	c.read(b[:n])
	return n, err
}

// read follows the client protocol, whose commands and payloads can share a write or span several.
func (c *wireConn) read(b []byte) {
	for len(b) > 0 {
		if c.payload > 0 {
			taken := min(c.payload, len(b))
			c.payload -= taken
			b = b[taken:]
			continue
		}
		line, rest, whole := bytes.Cut(b, []byte("\n"))
		c.line = append(c.line, line...)
		if !whole {
			return
		}
		b = rest
		c.command(bytes.Fields(c.line))
		c.line = c.line[:0]
	}
}

func (c *wireConn) command(fields [][]byte) {
	if len(fields) == 0 {
		return
	}
	switch string(fields[0]) {
	case "PING":
		select {
		case c.wire.pings <- struct{}{}:
		default:
		}
	case "PUB", "HPUB":
		size, err := strconv.Atoi(string(fields[len(fields)-1]))
		if err != nil {
			panic(fmt.Sprintf("the connection wrote %q, a publish with no size", bytes.Join(fields, []byte(" "))))
		}
		c.payload = size + len("\r\n")
		c.wire.sent = append(c.wire.sent, string(fields[1]))
	}
}
