package envoyload

import (
	"bytes"
	"errors"
	"net"
	"strconv"
	"sync"
	"time"
)

// delayProxyQueue is how many read chunks one direction of a relayed connection holds before its
// reads wait for its writer: enough that a held chunk never stops the reads behind it at the rates a
// run sends.
const delayProxyQueue = 4096

// delayProxyMaxLine caps the bytes of a protocol control line the proxy keeps to read: a PUB, HPUB,
// MSG or HMSG line is far shorter, and a longer line, such as a CONNECT with a long JWT, is passed
// on unread.
const delayProxyMaxLine = 4096

// DelayProxy relays every TCP connection made to it to target and adds half of a round trip to
// each direction, as a route to a NATS server in another zone does: each chunk it reads is written
// on half the round trip after its read, the chunks of a direction in the order they were read, and
// a chunk waiting for its time stops no later read from being queued behind it. It is what each
// fan-out replica's container puts between fan-out and each NATS server it dials.
//
// While it records (Record), it keeps each publish a client sends through it, PUB or HPUB, with its
// subject and the time it read it, and the time it read the server's first message to the
// publish's reply subject, which is the request's answer; Take hands them over.
type DelayProxy struct {
	listener net.Listener
	target   string
	delay    time.Duration

	mu        sync.Mutex
	recording bool
	requests  []ProxyRequest
	// pending is the index in requests of each recorded publish whose reply subject has had no
	// message yet.
	pending map[string]int
	conns   map[net.Conn]struct{}
	closed  bool
	wg      sync.WaitGroup
}

// ProxyRequest is one publish a client sent through a DelayProxy while it recorded: its subject,
// when the proxy read it, and when it read the first message the server sent to its reply subject,
// nil where none came or the publish named no reply. Server is the NATS server whose proxy read it,
// which a replica's supervisor names (NodeSupervisor.takeRequests).
type ProxyRequest struct {
	Server  string     `json:"server,omitempty"`
	Subject string     `json:"subject"`
	ReadAt  time.Time  `json:"read_at"`
	ReplyAt *time.Time `json:"reply_at"`
}

// StartDelayProxy listens on listen and relays each connection to target with roundTrip added.
func StartDelayProxy(listen, target string, roundTrip time.Duration) (*DelayProxy, error) {
	if roundTrip < 0 {
		return nil, errors.New("delay proxy: the round trip is negative")
	}
	listener, err := net.Listen("tcp", listen)
	if err != nil {
		return nil, err
	}
	p := &DelayProxy{listener: listener, target: target, delay: roundTrip / 2, pending: map[string]int{}, conns: map[net.Conn]struct{}{}}
	p.wg.Add(1)
	go p.accept()
	return p, nil
}

// Addr is the address the proxy listens on.
func (p *DelayProxy) Addr() string { return p.listener.Addr().String() }

// Record starts keeping each request, forgetting none kept before.
func (p *DelayProxy) Record() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.recording = true
}

// Take returns each request kept since Record, in the order the proxy read them, and stops
// keeping them.
func (p *DelayProxy) Take() []ProxyRequest {
	p.mu.Lock()
	defer p.mu.Unlock()
	taken := p.requests
	p.recording, p.requests, p.pending = false, nil, map[string]int{}
	if taken == nil {
		taken = []ProxyRequest{}
	}
	return taken
}

// Close stops listening, closes every relayed connection and waits for their relays to end.
func (p *DelayProxy) Close() error {
	p.mu.Lock()
	p.closed = true
	for conn := range p.conns {
		_ = conn.Close()
	}
	p.mu.Unlock()
	err := p.listener.Close()
	p.wg.Wait()
	return err
}

func (p *DelayProxy) accept() {
	defer p.wg.Done()
	for {
		client, err := p.listener.Accept()
		if err != nil {
			return
		}
		server, err := net.Dial("tcp", p.target)
		if err != nil {
			_ = client.Close()
			continue
		}
		if !p.track(client, server) {
			return
		}
		p.wg.Add(2)
		go p.relay(client, server, false)
		go p.relay(server, client, true)
	}
}

// track keeps both ends of a relayed connection for Close; it closes them and answers false once
// the proxy closed.
func (p *DelayProxy) track(conns ...net.Conn) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		for _, conn := range conns {
			_ = conn.Close()
		}
		return false
	}
	for _, conn := range conns {
		p.conns[conn] = struct{}{}
	}
	return true
}

type delayChunk struct {
	data []byte
	due  time.Time
}

// relay reads src and writes each chunk to dst at its due time. Once src ends, the chunks read are
// written, and dst's write side is closed, so a peer that ends its writes is seen to end.
func (p *DelayProxy) relay(src, dst net.Conn, fromServer bool) {
	defer p.wg.Done()
	chunks := make(chan delayChunk, delayProxyQueue)
	written := make(chan struct{})
	go func() {
		defer close(written)
		failed := false
		for chunk := range chunks {
			if failed {
				continue
			}
			if wait := time.Until(chunk.due); wait > 0 {
				time.Sleep(wait)
			}
			if _, err := dst.Write(chunk.data); err != nil {
				failed = true
				_ = src.Close()
			}
		}
	}()
	parser := &natsLines{server: fromServer}
	buffer := make([]byte, 32<<10)
	for {
		n, err := src.Read(buffer)
		if n > 0 {
			read := time.Now()
			data := bytes.Clone(buffer[:n])
			parser.read(data, func(subject, reply []byte) { p.observe(fromServer, subject, reply, read) })
			chunks <- delayChunk{data: data, due: read.Add(p.delay)}
		}
		if err != nil {
			break
		}
	}
	close(chunks)
	<-written
	if tcp, ok := dst.(*net.TCPConn); ok {
		_ = tcp.CloseWrite()
	} else {
		_ = dst.Close()
	}
}

// observe keeps a client's publish read at, or marks the answer to a kept one: subject and reply
// are a client's PUB or HPUB, or a server's MSG or HMSG, whose reply is nil.
func (p *DelayProxy) observe(fromServer bool, subject, reply []byte, at time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.recording {
		return
	}
	if fromServer {
		if i, ok := p.pending[string(subject)]; ok {
			p.requests[i].ReplyAt = &at
			delete(p.pending, string(subject))
		}
		return
	}
	p.requests = append(p.requests, ProxyRequest{Subject: string(subject), ReadAt: at})
	if len(reply) > 0 {
		p.pending[string(reply)] = len(p.requests) - 1
	}
}

// natsLines reads one direction of a NATS connection as its peer's parser does, in reads split
// anywhere: a control line ends at its LF, and a client's PUB or HPUB, or a server's MSG or HMSG, is
// followed by as many bytes as its last field says and a CRLF, which hold no control line. Each
// message line it reads whole it hands to its callback, with its subject and, for a client's, its
// reply subject. A stream it cannot read as the protocol it reads no further.
type natsLines struct {
	server  bool
	line    []byte
	skip    bool
	payload int
	broken  bool
}

func (s *natsLines) read(data []byte, message func(subject, reply []byte)) {
	for len(data) > 0 && !s.broken {
		if s.payload > 0 {
			taken := min(s.payload, len(data))
			s.payload -= taken
			data = data[taken:]
			continue
		}
		piece := data
		end := bytes.IndexByte(data, '\n')
		if end >= 0 {
			piece = data[:end+1]
		}
		data = data[len(piece):]
		if !s.skip {
			if len(s.line)+len(piece) > delayProxyMaxLine {
				s.line, s.skip = s.line[:0], true
			} else {
				s.line = append(s.line, piece...)
			}
		}
		if end < 0 {
			continue
		}
		if !s.skip {
			s.message(message)
		}
		s.line, s.skip = s.line[:0], false
	}
}

// message reads the whole control line s.line: a message line sets the payload to skip and goes to
// the callback; any other line is its own operation.
func (s *natsLines) message(message func(subject, reply []byte)) {
	fields := bytes.Fields(s.line)
	if len(fields) == 0 {
		return
	}
	op := string(bytes.ToUpper(fields[0]))
	var subject, reply []byte
	var sizes [][]byte
	switch {
	case !s.server && op == "PUB" && (len(fields) == 3 || len(fields) == 4):
		subject, sizes = fields[1], fields[len(fields)-1:]
		if len(fields) == 4 {
			reply = fields[2]
		}
	case !s.server && op == "HPUB" && (len(fields) == 4 || len(fields) == 5):
		subject, sizes = fields[1], fields[len(fields)-2:]
		if len(fields) == 5 {
			reply = fields[2]
		}
	case s.server && op == "MSG" && (len(fields) == 4 || len(fields) == 5):
		subject, sizes = fields[1], fields[len(fields)-1:]
	case s.server && op == "HMSG" && (len(fields) == 5 || len(fields) == 6):
		subject, sizes = fields[1], fields[len(fields)-2:]
	case op == "PUB" || op == "HPUB" || op == "MSG" || op == "HMSG":
		s.broken = true
		return
	default:
		return
	}
	size := 0
	for i, field := range sizes {
		n, err := strconv.Atoi(string(field))
		if err != nil || n < 0 {
			s.broken = true
			return
		}
		if i == len(sizes)-1 {
			size = n
		}
	}
	s.payload = size + len("\r\n")
	message(subject, reply)
}
