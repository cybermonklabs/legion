package fanouttest

import (
	"bytes"
	"cmp"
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
	mu          sync.Mutex
	conns       int
	ops         []socketOp
	connections []TraceConnection
}

// socketOp is one write of connection conn, or one read of it that returned bytes: the bytes, and
// when the client made it.
type socketOp struct {
	conn int
	read bool
	data []byte
	at   time.Time
}

// TraceConnection identifies one socket, including a replacement dial, in a SocketTrace.
type TraceConnection struct {
	Connection int
	Role       string
	Address    string
}

// Connections returns every socket the trace dialled successfully.
func (s *SocketTrace) Connections() []TraceConnection {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.connections)
}

type roleDialer struct {
	trace *SocketTrace
	role  string
}

func (d roleDialer) Dial(network, address string) (net.Conn, error) {
	return d.trace.dial(network, address, d.role)
}

// DialerFor labels each socket made through this option with role.
func (s *SocketTrace) DialerFor(role string) natsgo.Option {
	return natsgo.SetCustomDialer(roleDialer{trace: s, role: role})
}

// Dialer is the option that dials each connection of a client through s, in place of a dialer an
// earlier option set.
func (s *SocketTrace) Dialer() natsgo.Option { return natsgo.SetCustomDialer(s) }

// Dial is nats.go's CustomDialer: a dial with nats.go's default timeout, as nats.go's own dialer
// makes it, of a connection s traces.
func (s *SocketTrace) Dial(network, address string) (net.Conn, error) {
	return s.dial(network, address, "storage")
}

func (s *SocketTrace) dial(network, address, role string) (net.Conn, error) {
	conn, err := (&net.Dialer{Timeout: natsgo.DefaultTimeout}).Dial(network, address)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.conns++
	s.connections = append(s.connections, TraceConnection{Connection: s.conns, Role: role, Address: address})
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
	Subject      string
	Connection   int
	ReplySubject string
	Ambiguous    bool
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
	return s.exchanges(false)
}

// Publications includes requests and publishes without reply subjects, including inner batch
// members. Replies remain paired by connection and the exact request reply subject.
func (s *SocketTrace) Publications() []Exchange {
	return s.exchanges(true)
}

func (s *SocketTrace) exchanges(publications bool) []Exchange {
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
			replied := len(m.fields) == named
			if !replied && (!publications || len(m.fields) != named-1) {
				continue
			}
			at := sent.position(m.end)
			replySubject := ""
			ambiguous := false
			if replied {
				replySubject = m.fields[2]
				if previous, reused := requests[replySubject]; reused {
					out[previous].Ambiguous = true
					ambiguous = true
				}
				requests[replySubject] = len(out)
			}
			header, data := m.split(named == 5)
			out = append(out, Exchange{Subject: m.fields[1], Connection: conn, ReplySubject: replySubject, Ambiguous: ambiguous, Header: header, Data: data, Wrote: at, WroteAt: ops[at].at})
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

// messages reads d as the NATS protocol, one control line after another, each followed by its
// message where its verb, in any case, is one of verbs, sized by the line's last field. It answers
// the operations of verbs, and stops at the first operation d holds only part of.
func (d direction) messages(verbs ...string) []wireMessage {
	var out []wireMessage
	for at := 0; at < len(d.data); {
		eol := bytes.IndexByte(d.data[at:], '\n')
		if eol < 0 {
			break
		}
		next := at + eol + 1
		fields := strings.Fields(string(d.data[at:next]))
		if len(fields) < 3 || !slices.ContainsFunc(verbs, func(verb string) bool { return strings.EqualFold(fields[0], verb) }) {
			at = next
			continue
		}
		size, err := strconv.Atoi(fields[len(fields)-1])
		if err != nil || next+size+len("\r\n") > len(d.data) {
			break
		}
		end := next + size + len("\r\n")
		out = append(out, wireMessage{fields: fields, payload: d.data[next : next+size], end: end})
		at = end
	}
	return out
}
