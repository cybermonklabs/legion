package envoyload

import (
	"bytes"
	"encoding/json"
	"errors"
	"net"
	"runtime"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/router"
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
// fan-out replica's container puts between fan-out and each NATS server it dials, with no round
// trip, so it relays each chunk as it reads it, and what each NATS server of a native run puts
// between its peers' routes and its cluster port.
//
// A proxy of a client's connections reads the NATS client protocol. Once it records (Record), it
// keeps each publish a client sends through it, PUB or HPUB, with its subject and the time it read
// it, and the time it read the server's first message to the publish's reply subject, which is the
// request's answer, with that answer's header status; Take hands them over. It holds each chunk of
// a round trip it is given on Go's timer, which wakes about a millisecond late.
//
// A proxy of routes reads no protocol and keeps nothing. Production's route links run at about half
// a millisecond, which Go's timer cannot hold, so it holds each chunk with a shortSleeper and counts
// the time that spent spinning (Spun), CPU of the route-proxies container it runs in
// (RunProxiesCommand).
type DelayProxy struct {
	listener net.Listener
	target   string
	delay    time.Duration
	route    bool
	spun     atomic.Int64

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
// nil where none came or the publish named no reply, with the status code of that message's
// header, as a direct get of a missing key answers 404, "" where it has none. Seq is the sequence a
// message delete ($JS.API.STREAM.MSG.DELETE.<stream>) names, or the source a route of the read-once
// arm's router to a partition's owner (router.RouteSubject) names, with that route's Step, 0 and ""
// for any other publish; SubjectsFilter is the subjects filter a stream info names, and MultiLast
// the first multi_last subject a direct get of a stream names, which name the partition a
// takeover's state read reads. RefusedForRoom is the stream whose answer refused the publish for
// room, "" for any other answer: a JetStream store failure "maximum bytes exceeded", which a stream
// at its byte limit answers, or "insufficient resources", which a server whose store is full
// answers. Server is the NATS server whose proxy read it, which a replica's supervisor names
// (NodeSupervisor.takeRequests).
type ProxyRequest struct {
	Server         string     `json:"server,omitempty"`
	Subject        string     `json:"subject"`
	Seq            uint64     `json:"seq,omitempty"`
	Step           string     `json:"step,omitempty"`
	SubjectsFilter string     `json:"subjects_filter,omitempty"`
	MultiLast      string     `json:"multi_last,omitempty"`
	ReadAt         time.Time  `json:"read_at"`
	ReplyAt        *time.Time `json:"reply_at"`
	ReplyStatus    string     `json:"reply_status,omitempty"`
	RefusedForRoom string     `json:"refused_for_room,omitempty"`
}

// StartDelayProxy listens on listen and relays each connection to target with roundTrip added,
// reading the NATS client protocol of each.
func StartDelayProxy(listen, target string, roundTrip time.Duration) (*DelayProxy, error) {
	return startDelayProxy(listen, target, roundTrip, false)
}

// startRouteDelayProxy is StartDelayProxy for NATS routes, whose protocol it does not read.
func startRouteDelayProxy(listen, target string, roundTrip time.Duration) (*DelayProxy, error) {
	return startDelayProxy(listen, target, roundTrip, true)
}

func startDelayProxy(listen, target string, roundTrip time.Duration, route bool) (*DelayProxy, error) {
	if roundTrip < 0 {
		return nil, errors.New("delay proxy: the round trip is negative")
	}
	listener, err := net.Listen("tcp", listen)
	if err != nil {
		return nil, err
	}
	p := &DelayProxy{listener: listener, target: target, delay: roundTrip / 2, route: route, pending: map[string]int{}, conns: map[net.Conn]struct{}{}}
	p.wg.Add(1)
	go p.accept()
	return p, nil
}

// Addr is the address the proxy listens on.
func (p *DelayProxy) Addr() string { return p.listener.Addr().String() }

// Spun is how long the proxy has spun waiting for its chunks' times, nothing for a client's proxy.
func (p *DelayProxy) Spun() time.Duration { return time.Duration(p.spun.Load()) }

// proxyAnswerWait is how long Take holds back a request whose answer has not come, so a request
// taken while its answer is on its way still has it.
const proxyAnswerWait = 10 * time.Second

// Record starts keeping each request, until the proxy closes.
func (p *DelayProxy) Record() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.recording = true
}

// Take hands over the requests kept so far in the order the proxy read them, up to the first that
// still awaits its answer and was read less than proxyAnswerWait ago, or every one where all is
// set, and goes on recording.
func (p *DelayProxy) Take(all bool) []ProxyRequest {
	p.mu.Lock()
	defer p.mu.Unlock()
	cut := len(p.requests)
	if !all {
		now := time.Now()
		for _, i := range p.pending {
			if i < cut && now.Sub(p.requests[i].ReadAt) < proxyAnswerWait {
				cut = i
			}
		}
	}
	taken := slices.Clone(p.requests[:cut])
	if taken == nil {
		taken = []ProxyRequest{}
	}
	p.requests = slices.Clone(p.requests[cut:])
	for reply, i := range p.pending {
		if i < cut {
			delete(p.pending, reply)
		} else {
			p.pending[reply] = i - cut
		}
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

// fineTimerLateAtFirst is how late a shortSleeper expects its timer to end a sleep before it has
// slept once: about as late as Go's timer wakes, so its first waits spin rather than run late.
const fineTimerLateAtFirst = 2 * time.Millisecond

// shortSleeper waits for one direction's chunks of a route proxy: it sleeps on its fineTimer for
// the part of each wait that such a sleep is expected to end within, and spins the rest, so a chunk
// leaves within microseconds of its time and never before. late is that expectation: it rises at
// once to a sleep that ended later, and eases by a sixteenth toward each that ended sooner, and
// toward nothing on each wait too short to sleep, so a stall raises it for a few chunks rather than
// for good. On a node's kernel a short sleep ends within tens of microseconds and most of each wait
// sleeps; under gVisor one often ends a millisecond late and most waits spin.
type shortSleeper struct {
	timer *fineTimer
	late  time.Duration
}

// wait returns at due, never before, and answers how long it spun.
func (s *shortSleeper) wait(due time.Time) time.Duration {
	if sleep := time.Until(due) - s.late; sleep > 0 {
		start := time.Now()
		s.timer.sleep(sleep)
		if over := time.Since(start) - sleep; over > s.late {
			s.late = over
		} else {
			s.late -= (s.late - over) / 16
		}
	} else {
		s.late -= s.late / 16
	}
	spin := time.Now()
	for now := spin; now.Before(due); now = time.Now() {
		runtime.Gosched()
	}
	return time.Since(spin)
}

// relay reads src and writes each chunk to dst at its due time. Once src ends, the chunks read are
// written, and dst's write side is closed, so a peer that ends its writes is seen to end. A route
// proxy that cannot make its direction's timer relays nothing and closes src.
func (p *DelayProxy) relay(src, dst net.Conn, fromServer bool) {
	defer p.wg.Done()
	chunks := make(chan delayChunk, delayProxyQueue)
	written := make(chan struct{})
	go func() {
		defer close(written)
		failed := false
		var short *shortSleeper
		if p.route {
			timer, err := newFineTimer()
			if err != nil {
				failed = true
				_ = src.Close()
			} else {
				defer timer.close()
				short = &shortSleeper{timer: timer, late: fineTimerLateAtFirst}
			}
		}
		for chunk := range chunks {
			if failed {
				continue
			}
			if short != nil {
				p.spun.Add(int64(short.wait(chunk.due)))
			} else if wait := time.Until(chunk.due); wait > 0 {
				time.Sleep(wait)
			}
			if _, err := dst.Write(chunk.data); err != nil {
				failed = true
				_ = src.Close()
			}
		}
	}()
	var parser *natsLines
	if !p.route {
		parser = &natsLines{server: fromServer}
	}
	buffer := make([]byte, 32<<10)
	for {
		n, err := src.Read(buffer)
		if n > 0 {
			read := time.Now()
			data := bytes.Clone(buffer[:n])
			if parser != nil {
				parser.read(data, read, func(subject, reply []byte, status string, body proxyBody, at time.Time) {
					p.observe(fromServer, subject, reply, status, body, at)
				})
			}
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
// are a client's PUB or HPUB, with what its body names (proxyBody), or a server's MSG or HMSG,
// whose reply is nil and whose header's status is status.
func (p *DelayProxy) observe(fromServer bool, subject, reply []byte, status string, body proxyBody, at time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.recording {
		return
	}
	if fromServer {
		if i, ok := p.pending[string(subject)]; ok {
			p.requests[i].ReplyAt, p.requests[i].ReplyStatus, p.requests[i].RefusedForRoom = &at, status, body.RefusedForRoom
			delete(p.pending, string(subject))
		}
		return
	}
	p.requests = append(p.requests, ProxyRequest{Subject: string(subject), Seq: body.Seq, Step: body.Step, SubjectsFilter: body.SubjectsFilter, MultiLast: body.MultiLast, ReadAt: at})
	if len(reply) > 0 {
		p.pending[string(reply)] = len(p.requests) - 1
	}
}

// natsStatusLine caps the bytes of a header's first line the proxy keeps to read its status: the
// version and a three-digit code.
const natsStatusLine = 16

// The client publishes whose body the proxy reads, and natsRequestBody caps the bytes of a body it
// keeps: a stream's message delete, whose body names the sequence it deletes (fan-out's is
// {"seq":N,"no_erase":true}); a stream info, whose body may name a subjects filter; a direct get of
// a stream (the stream alone after natsDirectGetPrefix), whose body may name multi_last subjects, of
// which the cap keeps the first; and the router's route to a partition's owner, whose body names
// its step and its source (router.Route).
const (
	natsDeletePrefix    = "$JS.API.STREAM.MSG.DELETE."
	natsStreamInfo      = "$JS.API.STREAM.INFO."
	natsDirectGetPrefix = "$JS.API.DIRECT.GET."
	natsRequestBody     = 512
)

// natsRoutePrefix begins the subject of the router's route to each partition's owner
// (router.RouteSubject).
const natsRoutePrefix = router.RoutePrefix + "partition."

// proxyBody is what a kept publish's body names: the sequence a message delete deletes or a route
// names, a route's step, the subjects filter of a stream info and the first multi_last subject of a
// direct get, each zero where the body names none; and what a server's answer names: the stream
// that refused the publish for room (roomRefusal).
type proxyBody struct {
	Seq            uint64
	Step           string
	SubjectsFilter string
	MultiLast      string
	RefusedForRoom string
}

const (
	natsAnswerBody            = 256
	natsStoreFailed           = 10077
	natsInsufficientResources = 10023
	natsMaxBytesExceeded      = "maximum bytes exceeded"
)

func roomRefusal(body []byte) string {
	if !bytes.HasPrefix(body, []byte(`{"error"`)) {
		return ""
	}
	var answer struct {
		Error *struct {
			ErrCode     int    `json:"err_code"`
			Description string `json:"description"`
		} `json:"error"`
		Stream string `json:"stream"`
	}
	if json.Unmarshal(body, &answer) != nil || answer.Error == nil {
		return ""
	}
	if answer.Error.ErrCode == natsInsufficientResources || (answer.Error.ErrCode == natsStoreFailed && answer.Error.Description == natsMaxBytesExceeded) {
		return answer.Stream
	}
	return ""
}

// readsBody reports whether a client's publish on subject is one whose body the proxy reads.
func readsBody(subject []byte) bool {
	if bytes.HasPrefix(subject, []byte(natsDeletePrefix)) || bytes.HasPrefix(subject, []byte(natsStreamInfo)) || bytes.HasPrefix(subject, []byte(natsRoutePrefix)) {
		return true
	}
	stream, ok := bytes.CutPrefix(subject, []byte(natsDirectGetPrefix))
	return ok && len(stream) > 0 && !bytes.Contains(stream, []byte("."))
}

// parseRequestBody reads body, the kept first bytes of a JSON object, token by token, so that a
// multi_last list the cap cut still gives its first subject.
func parseRequestBody(body []byte) proxyBody {
	var out proxyBody
	dec := json.NewDecoder(bytes.NewReader(body))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return out
	}
	for {
		key, err := dec.Token()
		name, ok := key.(string)
		if err != nil || !ok {
			return out
		}
		switch name {
		case "seq":
			if dec.Decode(&out.Seq) != nil {
				return out
			}
		case "step":
			if dec.Decode(&out.Step) != nil {
				return out
			}
		case "subjects_filter":
			if dec.Decode(&out.SubjectsFilter) != nil {
				return out
			}
		case "multi_last":
			if t, err := dec.Token(); err != nil || t != json.Delim('[') {
				return out
			}
			if first, err := dec.Token(); err == nil {
				out.MultiLast, _ = first.(string)
			}
			return out
		default:
			var skip json.RawMessage
			if dec.Decode(&skip) != nil {
				return out
			}
		}
	}
}

// natsMessage takes one message line natsLines read: its subject, a client's reply subject, a
// server's HMSG header status, what a client's kept publish's body or a server's kept answer names,
// and when it was read.
type natsMessage func(subject, reply []byte, status string, body proxyBody, at time.Time)

// natsLines reads one direction of a NATS connection as its peer's parser does, in reads split
// anywhere: a control line ends at its LF, and a client's PUB or HPUB, or a server's MSG or HMSG, is
// followed by as many bytes as its last field says and a CRLF, which hold no control line. Each
// message line it reads whole it hands to its callback, with its subject, for a client's its reply
// subject, and the time of the read that held the line; a server's HMSG it hands over once it has
// read its header's first line too, with that line's status code, a server's MSG of at most
// natsAnswerBody bytes once it has read its body, with the stream that body names refusing a
// publish for room, and a client's publish whose body it reads (readsBody) once it has read that
// body, with what it names. A stream it cannot read as the protocol it reads no further.
type natsLines struct {
	server  bool
	line    []byte
	skip    bool
	payload int
	broken  bool
	// header is how many bytes of a pending HMSG's header are still to read, status the start of
	// its first line, and pending and pendingAt its subject and the time of its control line's read;
	// for a pending message delete or server MSG (answer), pendingReply is a delete's reply, bodySkip
	// the header bytes still before its body, and body the body read so far, bodyLeft more of it
	// still to keep.
	header       int
	status       []byte
	pending      []byte
	pendingAt    time.Time
	pendingReply []byte
	bodySkip     int
	bodyLeft     int
	body         []byte
	answer       bool
}

func (s *natsLines) read(data []byte, at time.Time, message natsMessage) {
	for len(data) > 0 && !s.broken {
		if s.payload > 0 {
			taken := min(s.payload, len(data))
			if s.pending != nil && s.server && !s.answer {
				head := data[:min(taken, s.header)]
				s.header -= len(head)
				end := bytes.IndexByte(head, '\n')
				if end >= 0 {
					head = head[:end]
				}
				s.status = append(s.status, head[:min(len(head), natsStatusLine-len(s.status))]...)
				if end >= 0 || s.header == 0 {
					s.emitPending(message)
				}
			}
			if s.pending != nil && (!s.server || s.answer) {
				chunk := data[:taken]
				skipped := min(s.bodySkip, len(chunk))
				s.bodySkip, chunk = s.bodySkip-skipped, chunk[skipped:]
				kept := min(s.bodyLeft, len(chunk))
				s.body, s.bodyLeft = append(s.body, chunk[:kept]...), s.bodyLeft-kept
			}
			s.payload -= taken
			data = data[taken:]
			switch {
			case s.payload == 0 && s.pending != nil && s.answer:
				message(s.pending, nil, "", proxyBody{RefusedForRoom: roomRefusal(s.body)}, s.pendingAt)
				s.pending, s.answer, s.body = nil, false, s.body[:0]
			case s.payload == 0 && s.pending != nil && !s.server:
				message(s.pending, s.pendingReply, "", parseRequestBody(s.body), s.pendingAt)
				s.pending, s.pendingReply, s.body = nil, nil, s.body[:0]
			}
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
			s.message(at, message)
		}
		s.line, s.skip = s.line[:0], false
	}
}

// emitPending hands the pending HMSG to message with its header's status code.
func (s *natsLines) emitPending(message natsMessage) {
	var status string
	if fields := bytes.Fields(s.status); len(fields) >= 2 {
		status = string(fields[1])
	}
	message(s.pending, nil, status, proxyBody{}, s.pendingAt)
	s.pending, s.status, s.header = nil, s.status[:0], 0
}

// message reads the whole control line s.line, read at at: a message line sets the payload to skip
// and goes to the callback, a server's HMSG once its header's first line is read; any other line is
// its own operation.
func (s *natsLines) message(at time.Time, message natsMessage) {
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
	var values [2]int
	for i, field := range sizes {
		n, err := strconv.Atoi(string(field))
		if err != nil || n < 0 {
			s.broken = true
			return
		}
		values[i] = n
	}
	s.payload = values[len(sizes)-1] + len("\r\n")
	if s.server && op == "HMSG" && values[0] > 0 {
		// The subject's bytes are s.line's, which the next control line reuses.
		s.pending, s.pendingAt, s.header = bytes.Clone(subject), at, values[0]
		return
	}
	if !s.server && readsBody(subject) {
		// The subject's and reply's bytes are s.line's, which the next control line reuses.
		s.pending, s.pendingReply, s.pendingAt = bytes.Clone(subject), bytes.Clone(reply), at
		s.bodySkip = 0
		if len(sizes) == 2 {
			s.bodySkip = values[0]
		}
		s.bodyLeft, s.body = min(max(values[len(sizes)-1]-s.bodySkip, 0), natsRequestBody), s.body[:0]
		return
	}
	if s.server && op == "MSG" && values[0] > 0 && values[0] <= natsAnswerBody {
		s.pending, s.pendingAt, s.answer = bytes.Clone(subject), at, true
		s.bodySkip, s.bodyLeft, s.body = 0, values[0], s.body[:0]
		return
	}
	message(subject, reply, "", proxyBody{}, at)
}
