package kvwatch_test

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
)

// orderedPrefixGate drops only data beyond each accepted prefix and all later data from a retired
// consumer. It passes API replies and flow control unchanged. This is a transport fault, not a
// substitute watcher: nats.go still owns the subscription, accepted position, resets and nil.
// The heavy finite-scan control uses it to prevent the 256-entry update buffer or nats.go's pending
// queue from accepting past a prescribed boundary before that consumer is lost.
type orderedPrefixGate struct {
	mu      sync.Mutex
	limits  []uint64
	phase   int
	retired map[string]bool
}

func (g *orderedPrefixGate) advance(consumer string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.retired == nil {
		g.retired = map[string]bool{}
	}
	g.retired[consumer] = true
	g.phase++
}
func (g *orderedPrefixGate) pass(reply, header []byte) bool {
	// Only the explicitly injected sequence-gap heartbeat may force a reset. A server heartbeat
	// about deliberately dropped data must not race the application's prescribed boundary.
	if bytes.Contains(header, []byte("Nats-Last-Consumer:")) {
		return bytes.Contains(header, []byte("Envoy-Forced-Prefix-Gap: true"))
	}
	if !bytes.HasPrefix(reply, []byte("$JS.ACK.")) {
		return true
	}
	fields := bytes.Split(reply, []byte("."))
	if len(fields) < 9 {
		return true
	}
	seq, err := strconv.ParseUint(string(fields[len(fields)-4]), 10, 64)
	if err != nil {
		return true
	}
	consumer := fields[len(fields)-6]
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.retired[string(consumer)] {
		return false
	}
	return g.phase >= len(g.limits) || seq <= g.limits[g.phase]
}

type prefixDialer struct{ gate *orderedPrefixGate }

func (d prefixDialer) Dial(network, address string) (net.Conn, error) {
	conn, err := net.DialTimeout(network, address, 5*time.Second)
	if err != nil {
		return nil, err
	}
	return &prefixConn{Conn: conn, reader: bufio.NewReader(conn), gate: d.gate}, nil
}

type prefixConn struct {
	net.Conn
	reader         *bufio.Reader
	gate           *orderedPrefixGate
	frame, pending []byte
}

func (c *prefixConn) Read(p []byte) (int, error) {
	for len(c.pending) == 0 {
		line, err := c.reader.ReadSlice('\n')
		if err != nil {
			return 0, err
		}
		c.frame = append(c.frame[:0], line...)
		fields := bytes.Fields(c.frame)
		headerSize := 0
		var reply []byte
		switch {
		case len(fields) >= 4 && bytes.Equal(fields[0], []byte("MSG")):
			if len(fields) == 5 {
				reply = fields[3]
			}
		case len(fields) >= 5 && bytes.Equal(fields[0], []byte("HMSG")):
			if len(fields) == 6 {
				reply = fields[3]
			}
			headerSize, err = strconv.Atoi(string(fields[len(fields)-2]))
			if err != nil {
				return 0, err
			}
		default:
			c.pending = c.frame
			continue
		}
		size, err := strconv.Atoi(string(fields[len(fields)-1]))
		if err != nil || size < 0 {
			return 0, fmt.Errorf("invalid NATS frame size: %q", line)
		}
		lineSize := len(c.frame)
		// Preserve reply's offsets if growing the frame moves its backing array.
		replyStart := bytes.Index(c.frame, reply)
		replyLen := len(reply)
		c.frame = slices.Grow(c.frame, size+2)
		c.frame = c.frame[:lineSize+size+2]
		if _, err := io.ReadFull(c.reader, c.frame[lineSize:]); err != nil {
			return 0, err
		}
		if headerSize < 0 || headerSize > size {
			return 0, fmt.Errorf("invalid NATS header size %d", headerSize)
		}
		if replyLen != 0 {
			reply = c.frame[replyStart : replyStart+replyLen]
		}
		if c.gate.pass(reply, c.frame[lineSize:lineSize+headerSize]) {
			c.pending = c.frame
		}
	}
	n := copy(p, c.pending)
	c.pending = c.pending[n:]
	return n, nil
}

func (g *orderedPrefixGate) loseConsumer(t *testing.T, conn *natsgo.Conn, kv bus.KeyValue) error {
	t.Helper()
	consumers := testConsumers(t, testwait.Context(t), kv)
	if len(consumers) != 1 {
		return fmt.Errorf("prefix boundary consumers %v, want one", consumers)
	}
	js := jetStream(t, conn)
	info, err := js.ConsumerInfo(testStream, consumers[0])
	if err != nil {
		return err
	}
	g.advance(consumers[0])
	if err := js.DeleteConsumer(testStream, consumers[0]); err != nil {
		return err
	}
	// OrderedConsumerGap's mismatched heartbeat, tagged to distinguish it from the incidental
	// idle heartbeats this transport gate suppresses while withholding data.
	gap := &natsgo.Msg{Subject: info.Config.DeliverSubject, Header: natsgo.Header{
		"Status": {"100"}, "Description": {"Idle Heartbeat"},
		"Nats-Last-Consumer":      {fmt.Sprint(info.Delivered.Consumer + 1)},
		"Nats-Last-Stream":        {fmt.Sprint(info.Delivered.Stream + 1)},
		"Envoy-Forced-Prefix-Gap": {"true"},
	}}
	if err := conn.PublishMsg(gap); err != nil {
		return err
	}
	return conn.FlushWithContext(testwait.Context(t))
}
