package fanouttest

import (
	"bytes"
	"cmp"
	"errors"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	natsgo "github.com/nats-io/nats.go"
)

// SocketTrace records each write a NATS client makes to its socket and each read of it that
// returns bytes, in the order the client made them and with the time of each: the client's own
// record of when it sent each request and read each answer. A proxy between the client and the
// server cannot give it, since the proxy reads every byte half a round trip away from the client
// and keeps no time. A test hands Dialer to the client's connection and reads Exchanges once the
// client has sent what the test weighs.
type SocketTrace struct {
	mu    sync.Mutex
	conns int
	ops   []socketOp
}

// socketOp is one write of connection conn, or one read of it that returned bytes: the bytes, and
// when the client made it.
type socketOp struct {
	conn int
	read bool
	data []byte
	at   time.Time
}

// Dialer is the option that dials each connection of a client through s, in place of a dialer an
// earlier option set.
func (s *SocketTrace) Dialer() natsgo.Option { return natsgo.SetCustomDialer(s) }

// Dial is nats.go's CustomDialer: a dial with nats.go's default timeout, as nats.go's own dialer
// makes it, of a connection s traces.
func (s *SocketTrace) Dial(network, address string) (net.Conn, error) {
	conn, err := (&net.Dialer{Timeout: natsgo.DefaultTimeout}).Dial(network, address)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.conns++
	return &tracedConn{Conn: conn, trace: s, id: s.conns}, nil
}

// Mark is the position the next write or read takes: every event the trace holds when Mark returns
// is before it.
func (s *SocketTrace) Mark() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.ops)
}

func (s *SocketTrace) record(conn int, read bool, data []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ops = append(s.ops, socketOp{conn: conn, read: read, data: bytes.Clone(data), at: time.Now()})
}

// tracedConn is a connection s dialled, numbered from 1 in the order s dialled them.
type tracedConn struct {
	net.Conn
	trace *SocketTrace
	id    int
}

// Write records b before it writes it, so the trace holds a request before any answer to it.
func (c *tracedConn) Write(b []byte) (int, error) {
	if len(b) > 0 {
		c.trace.record(c.id, false, b)
	}
	return c.Conn.Write(b)
}

func (c *tracedConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	if n > 0 {
		c.trace.record(c.id, true, b[:n])
	}
	return n, err
}

// Exchange is one request a traced client wrote, a PUB or an HPUB that names a reply subject, and
// each message the server sent to that reply subject. A position is the index, in the trace, of the
// write or the read that carried an event's last byte, so positions order events across both
// directions of every connection; two events that one write or one read carried share a position.
type Exchange struct {
	Subject string
	// Header is the request's header block, empty for a PUB, and Data its payload.
	Header, Data []byte
	// Wrote is the request's position, and WroteAt the time of its write.
	Wrote   int
	WroteAt time.Time
	// Replies are the messages to the request's reply subject read so far, in the order read.
	Replies []Reply
}

// Reply is one message the server sent to an Exchange's reply subject: Status is the first line of
// its header block, such as "NATS/1.0 204 EOB", and empty for a message with no headers; Header is
// that block and Data its payload; Read is its position, and ReadAt the time of that read.
type Reply struct {
	Status       string
	Header, Data []byte
	Read         int
	ReadAt       time.Time
}

// SocketBarrier identifies a client PING and its ordered PONG on one traced connection, with
// ReceivedBytes marking the end of that PONG in the server-to-client byte stream.
type SocketBarrier struct {
	Conn            int
	Wrote, Read     int
	WroteAt, ReadAt time.Time
	ReceivedBytes   int
}

// Barrier returns the first client PING written at or after after and its matching PONG.
// It refuses reconnects and never treats a control word inside a message body as a PONG.
func (s *SocketTrace) Barrier(after int) (SocketBarrier, error) {
	s.mu.Lock()
	ops, conns := slices.Clone(s.ops), s.conns
	s.mu.Unlock()
	if conns != 1 || after < 0 || after > len(ops) {
		return SocketBarrier{}, errors.New("socket barrier requires one traced connection and a valid mark")
	}
	sent, received := directionOf(ops, 1, false), directionOf(ops, 1, true)
	pings, pongs := sent.messages("PING"), received.messages("PONG")
	if len(pongs) > len(pings) {
		return SocketBarrier{}, errors.New("socket barrier has an unmatched PONG")
	}
	for i, ping := range pings {
		wrote := sent.position(ping.end)
		if wrote < after {
			continue
		}
		if i >= len(pongs) {
			break
		}
		read := received.position(pongs[i].end)
		if read <= wrote {
			return SocketBarrier{}, errors.New("socket barrier PONG precedes its PING")
		}
		return SocketBarrier{Conn: 1, Wrote: wrote, Read: read, WroteAt: ops[wrote].at, ReadAt: ops[read].at, ReceivedBytes: pongs[i].end}, nil
	}
	return SocketBarrier{}, errors.New("socket barrier has no complete PING/PONG pair after its mark")
}

// Last is e's last reply read so far, and false before any.
func (e Exchange) Last() (Reply, bool) {
	if len(e.Replies) == 0 {
		return Reply{}, false
	}
	return e.Replies[len(e.Replies)-1], true
}

// Exchanges are the requests s's client wrote so far, in the order it wrote them, each with the
// replies it read so far; a message the trace holds only part of yet is left out. A connection's
// replies are matched to its own requests by reply subject, as its server sends them.
func (s *SocketTrace) Exchanges() []Exchange {
	s.mu.Lock()
	ops, conns := slices.Clone(s.ops), s.conns
	s.mu.Unlock()
	var out []Exchange
	for conn := 1; conn <= conns; conn++ {
		sent, received := directionOf(ops, conn, false), directionOf(ops, conn, true)
		requests := map[string]int{}
		for _, m := range sent.messages("PUB", "HPUB") {
			// PUB <subject> [reply-to] <#bytes>, HPUB <subject> [reply-to] <#header bytes> <#total bytes>.
			named := 4
			if strings.EqualFold(m.fields[0], "HPUB") {
				named = 5
			}
			if len(m.fields) != named {
				continue
			}
			at := sent.position(m.end)
			requests[m.fields[2]] = len(out)
			header, data := m.split(named == 5)
			out = append(out, Exchange{Subject: m.fields[1], Header: header, Data: data, Wrote: at, WroteAt: ops[at].at})
		}
		for _, m := range received.messages("MSG", "HMSG") {
			i, ok := requests[m.fields[1]]
			if !ok {
				continue
			}
			// HMSG <subject> <sid> [reply-to] <#header bytes> <#total bytes>.
			header, data := m.split(strings.EqualFold(m.fields[0], "HMSG"))
			status, _, _ := bytes.Cut(header, []byte("\r\n"))
			at := received.position(m.end)
			out[i].Replies = append(out[i].Replies, Reply{Status: string(status), Header: header, Data: data, Read: at, ReadAt: ops[at].at})
		}
	}
	slices.SortStableFunc(out, func(a, b Exchange) int { return cmp.Compare(a.Wrote, b.Wrote) })
	return out
}

// SocketDelivery is one complete server-to-client message, including its raw header block and End,
// the byte offset where its frame ends in that connection's server-to-client stream.
type SocketDelivery struct {
	Conn         int
	Subject      string
	Header, Data []byte
	Read         int
	ReadAt       time.Time
	End          int
}

// Deliveries returns every complete MSG/HMSG read, in socket receipt order.
func (s *SocketTrace) Deliveries() []SocketDelivery {
	s.mu.Lock()
	ops, conns := slices.Clone(s.ops), s.conns
	s.mu.Unlock()
	var out []SocketDelivery
	for conn := 1; conn <= conns; conn++ {
		received := directionOf(ops, conn, true)
		for _, m := range received.messages("MSG", "HMSG") {
			header, data := m.split(strings.EqualFold(m.fields[0], "HMSG"))
			at := received.position(m.end)
			out = append(out, SocketDelivery{Conn: conn, Subject: m.fields[1], Header: header, Data: data, Read: at, ReadAt: ops[at].at, End: m.end})
		}
	}
	slices.SortStableFunc(out, func(a, b SocketDelivery) int { return cmp.Compare(a.Read, b.Read) })
	return out
}

// direction is what one direction of one connection carried: its bytes in order, and for the i-th
// op that carried them, its position and where its bytes end.
type direction struct {
	data      []byte
	ends      []int
	positions []int
}

func directionOf(ops []socketOp, conn int, read bool) direction {
	var d direction
	for i, op := range ops {
		if op.conn == conn && op.read == read {
			d.data = append(d.data, op.data...)
			d.ends = append(d.ends, len(d.data))
			d.positions = append(d.positions, i)
		}
	}
	return d
}

// position is the position of the op that carried the byte before end.
func (d direction) position(end int) int {
	i, _ := slices.BinarySearch(d.ends, end)
	return d.positions[i]
}

// wireMessage is one whole operation of a direction whose verb carries a message: its control
// line's fields, its message, and where it ends.
type wireMessage struct {
	fields  []string
	payload []byte
	end     int
}

// split is m's header block and the payload after it, where headed says m's verb carries one
// (HPUB, HMSG), sized by the control line's field before its last; otherwise its whole message.
func (m wireMessage) split(headed bool) (header, data []byte) {
	if !headed {
		return nil, m.payload
	}
	size, err := strconv.Atoi(m.fields[len(m.fields)-2])
	if err != nil || size > len(m.payload) {
		return nil, m.payload
	}
	return m.payload[:size], m.payload[size:]
}

func (d direction) messages(verbs ...string) []wireMessage {
	var out []wireMessage
	for at := 0; at < len(d.data); {
		eol := bytes.IndexByte(d.data[at:], '\n')
		if eol < 0 {
			break
		}
		next := at + eol + 1
		fields := strings.Fields(string(d.data[at:next]))
		if len(fields) == 0 {
			at = next
			continue
		}
		end, payload := next, []byte(nil)
		switch strings.ToUpper(fields[0]) {
		case "PUB", "HPUB", "MSG", "HMSG":
			if len(fields) < 3 {
				return out
			}
			size, err := strconv.Atoi(fields[len(fields)-1])
			if err != nil || size < 0 || size > len(d.data)-next-len("\r\n") {
				return out
			}
			end = next + size + len("\r\n")
			if !bytes.Equal(d.data[end-2:end], []byte("\r\n")) {
				return out
			}
			payload = d.data[next : next+size]
		}
		if slices.ContainsFunc(verbs, func(verb string) bool { return strings.EqualFold(fields[0], verb) }) {
			out = append(out, wireMessage{fields: fields, payload: payload, end: end})
		}
		at = end
	}
	return out
}
