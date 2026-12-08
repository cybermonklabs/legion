//go:build unix

package testnats

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"net"
	"net/url"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/testport"
)

// Proxy relays a client's TCP connections to a NATS server, so a test can take one client off
// NATS while every other client keeps its own connection: Cut drops it, as a network that ends a
// connection does, and Freeze silences it, as a network that drops packets does, and Restore ends
// either. Withhold holds back the publishes a test names while every other operation crosses, as a
// network that delays one message does, WithholdReply lets such a publish cross and holds back the
// server's answer to it, as a network that loses an answer does, and WithholdDeliveries holds back
// the server's messages on a subject, each until the Withheld's Release. A Proxy started with
// ProxyLatency adds a round trip's delay to everything it relays, as the route to a remote NATS hub
// does, and SetLatency changes that delay while the proxy runs; one started with ProxyRate moves no
// faster than its rate, as a slow link does. Both run on the proxy's clock (ProxyClock).
type Proxy struct {
	listener net.Listener
	target   string
	url      string
	// clock is the clock the delay and the rate run on: clock.Real for a test that takes the
	// latency as it comes, and a clocktest.Fake for one that asserts what the proxy holds back.
	clock   clock.Clock
	ctx     context.Context
	stop    context.CancelFunc
	closing sync.Once
	// rate is the bytes a second each direction of each connection reads at, 0 for no limit.
	rate int

	mu sync.Mutex
	// delay is half the round trip ProxyLatency or SetLatency set: each chunk read is held for it
	// (relaying).
	delay time.Duration
	// conns are both ends of every connection the proxy is relaying.
	conns map[net.Conn]struct{}
	// cut is set from Cut until Restore: every connection is closed as it is accepted.
	cut bool
	// refusedWhileCut counts the connections closed as they were accepted because the proxy was
	// cut: each is one dial the network refused.
	refusedWhileCut int
	// gate is nil while the proxy moves bytes, and open from Freeze until Restore: every read
	// and every write of a relayed connection waits for it to close.
	gate chan struct{}
	// serverGate is nil while server replies move, and open from FreezeServerReplies until Restore.
	// It holds only server-to-client reads and writes.
	serverGate chan struct{}
	// atGate holds, by the client's address, each connection whose client-to-server reader waits at
	// a freeze's gate: that reader reads nothing more of its client until Restore (gatedReaders).
	atGate map[string]bool
	// withholds are the Withhelds in force, in the order they were made, each until its Release.
	// The slice is replaced and never written, so a relay reads the one it was handed (relaying)
	// without the lock.
	withholds []*Withheld
}

// ProxyOption configures a Proxy.
type ProxyOption func(*Proxy)

// ProxyLatency holds every chunk read from either side for half of rtt before writing it on, in
// the order it was read, so a connection through the proxy sees rtt added to each round trip and
// nothing else. The holding runs on the proxy's clock (ProxyClock).
func ProxyLatency(rtt time.Duration) ProxyOption {
	return func(p *Proxy) { p.delay = rtt / 2 }
}

// ProxyClock is the clock the proxy's latency and rate run on, clock.Real by default: a test that
// asserts what a round trip through the proxy costs hands it a clocktest.Fake, whose armed
// deadlines are the chunks the proxy is holding and which moves only when the test moves it.
func ProxyClock(c clock.Clock) ProxyOption {
	return func(p *Proxy) { p.clock = c }
}

// ProxyRate reads each direction of each connection at about bytesPerSecond, so a sender's socket
// backs up as it does behind a slow link: the throttle is on the read, so the proxy's queue never
// holds more than one read ahead of the rate, and the sender, not the proxy, buffers the rest.
func ProxyRate(bytesPerSecond int) ProxyOption {
	return func(p *Proxy) { p.rate = bytesPerSecond }
}

// StartProxy relays to the NATS server at target, a client URL such as Start returns, on a
// loopback port and address of its own (testport.LoopbackIP), until the test ends. URL is the same
// server through the proxy.
func StartProxy(t testing.TB, target string, options ...ProxyOption) *Proxy {
	t.Helper()
	server, err := url.Parse(target)
	if err != nil || server.Host == "" {
		t.Fatalf("read the NATS URL %q the proxy relays to: %v", target, err)
	}
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen for the NATS proxy: %v", err)
	}
	proxied := *server
	proxied.Host = listener.Addr().String()
	ctx, stop := context.WithCancel(context.Background())
	p := &Proxy{
		listener: listener,
		target:   server.Host,
		url:      proxied.String(),
		clock:    clock.Real(),
		ctx:      ctx,
		stop:     stop,
		conns:    map[net.Conn]struct{}{},
		atGate:   map[string]bool{},
	}
	for _, option := range options {
		option(p)
	}
	go p.serve()
	t.Cleanup(p.close)
	return p
}

// URL is the NATS URL of the proxy's address: the target's, credentials included, with the host
// and port the proxy listens on.
func (p *Proxy) URL() string { return p.url }

// SetLatency sets the round trip the proxy adds, as ProxyLatency does. Each chunk takes the delay in
// force when the proxy queues it, just after its read, so a chunk queued before the call keeps its
// delay, and chunks are still written on in the order they were read. A test whose subject is what
// a client does over a slow link connects the client first and then slows the link: nats-server
// closes a connection that must authenticate when its CONNECT has not come by the auth timeout, 2 s
// by default (AUTH_TIMEOUT, server/const.go in v2.15.1), armed once the server has sent the
// connection its INFO, and a connect through the latency spends one round trip of that before its
// CONNECT arrives.
func (p *Proxy) SetLatency(rtt time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.delay = rtt / 2
}

// relaying is what a relayed connection's reader reads at each read, under one lock: the delay a
// chunk queued now is held for (SetLatency), and the Withhelds in force, a slice the caller only
// reads.
func (p *Proxy) relaying() (time.Duration, []*Withheld) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.delay, p.withholds
}

// Cut closes every connection the proxy is relaying and every one it accepts until Restore, as a
// dial the network refuses ends: a client through it is disconnected at once, and each of its
// reconnects fails.
func (p *Proxy) Cut() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.cut = true
	for conn := range p.conns {
		_ = conn.Close()
	}
	clear(p.conns)
}

// Freeze stops the proxy moving bytes in either direction until Restore, and keeps every
// connection open: a client through it stays connected while nothing it sends reaches the server
// and nothing the server sends reaches it, as on a network that silently drops packets. What either
// side sent meanwhile is delivered once the proxy is restored, as TCP retransmits it.
func (p *Proxy) Freeze() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.gate == nil {
		p.gate = make(chan struct{})
	}
}

// FreezeServerReplies stops server replies while client writes still reach the server. Restore
// releases the replies. A test uses it when it must prove a request stored before it loses the
// request's acknowledgement.
func (p *Proxy) FreezeServerReplies() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.serverGate == nil {
		p.serverGate = make(chan struct{})
	}
}

// Restore ends a Cut, a Freeze and a FreezeServerReplies: the proxy accepts and relays connections
// again, the bytes a freeze held move on, and server replies resume.
func (p *Proxy) Restore() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.cut = false
	if p.gate != nil {
		close(p.gate)
		p.gate = nil
	}
	if p.serverGate != nil {
		close(p.serverGate)
		p.serverGate = nil
	}
}

// Withhold holds back, from the call on, each publish a client sends through the proxy on subject
// whose message contains contains (an HPUB's headers and payload together), so the server does not
// receive it, as a network that delays that one message would: every other operation of the
// connection, a later publish on the same subject among them, crosses unchanged and in order. Held
// says when the first is held back and Release sends each on. A test uses it to stand a client's
// request in flight at a moment of its choosing: sent, so the client waits for its answer, and
// neither received nor answered by the server.
//
// It holds back only whole operations, which the proxy reads from each connection's first byte as
// the server's parser does (streamOperations), so the only publish on subject that crosses
// unjudged is one of which the proxy had passed bytes on to the server before the call: the rest of
// it follows them.
func (p *Proxy) Withhold(subject, contains string) *Withheld {
	return p.WithholdAfter(subject, contains, 0)
}

// WithholdAfter is Withhold, except that the first passing such publishes cross unheld: a test
// uses it to stand a client's request in flight at the moment it makes a request again, after an
// earlier one of the same subject and body, when no other operation of the connection comes
// between the two.
func (p *Proxy) WithholdAfter(subject, contains string, passing int) *Withheld {
	return p.withhold(&Withheld{kind: holdPublishes, subject: subject, contains: []byte(contains), passing: passing})
}

// WithholdReply holds back, from the call on, the server's answer to each publish a client sends
// through the proxy on subject whose message contains contains, as Withhold judges a publish: the
// publish crosses, so the server receives it and acts on it, and each message the server sends on
// the publish's reply subject is held back until Release, as a network that loses an answer would
// hold it. Held says when the first answer is held back. A test uses it to stand a request the
// server has taken, a JetStream write that has landed among them, whose client still waits for its
// answer. A publish a Withhold released crosses unjudged by it, since the proxy read that publish
// before its Release, so a WithholdReply made while a Withhold holds a publish of subject judges the
// publishes the client sends after it and not the one released.
func (p *Proxy) WithholdReply(subject, contains string) *Withheld {
	return p.WithholdReplyAfter(subject, contains, 0)
}

// WithholdReplyAfter is WithholdReply, except that the first passing matching client publishes
// cross with their answers unheld. The publishes after them cross too, but their answers are held.
func (p *Proxy) WithholdReplyAfter(subject, contains string, passing int) *Withheld {
	return p.withhold(&Withheld{kind: holdReplies, subject: subject, contains: []byte(contains), passing: passing, awaited: map[string]bool{}})
}

// WithholdDeliveries holds back, from the call on, each message the server sends a client through
// the proxy on subject (a MSG or an HMSG), until Release: a JetStream consumer's delivery is sent
// on the subject the stream stored the message on, so a test uses it to keep one key's changes
// from a KV bucket's watchers through the proxy while every other operation crosses. The client
// reads no gap at once: an ordered consumer (nats.go's KV watch) finds one at its next delivery or
// idle heartbeat and makes a new consumer, whose delivery of subject is held back too.
func (p *Proxy) WithholdDeliveries(subject string) *Withheld {
	return p.withhold(&Withheld{kind: holdDeliveries, subject: subject})
}

// withhold puts w in force, after every Withheld in force already.
func (p *Proxy) withhold(w *Withheld) *Withheld {
	w.proxy, w.held = p, make(chan struct{})
	p.mu.Lock()
	defer p.mu.Unlock()
	p.withholds = append(slices.Clip(p.withholds), w)
	return w
}

// stopWithholding takes w out of the Withhelds in force.
func (p *Proxy) stopWithholding(w *Withheld) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if i := slices.Index(p.withholds, w); i >= 0 {
		p.withholds = slices.Delete(slices.Clone(p.withholds), i, i+1)
	}
}

// withholdKind is what a Withheld holds back.
type withholdKind uint8

const (
	// holdPublishes holds a client's publishes on its subject (Withhold, WithholdAfter).
	holdPublishes withholdKind = iota
	// holdReplies holds the server's messages on the reply subject of a client's publish on its
	// subject (WithholdReply).
	holdReplies
	// holdDeliveries holds the server's messages on its subject (WithholdDeliveries).
	holdDeliveries
)

// Withheld is a Withhold, a WithholdReply or a WithholdDeliveries in force: the operations it holds
// back, each with the connection it was read from, until Release.
type Withheld struct {
	proxy    *Proxy
	kind     withholdKind
	subject  string
	contains []byte
	// held is closed at the first operation held back.
	held chan struct{}

	mu sync.Mutex
	// released is set by Release, from which on nothing is held back.
	released bool
	// passing is how many more matching publishes cross before their publish (WithholdAfter) or
	// their answer (WithholdReplyAfter) is held back.
	passing int
	// awaited is the reply subject of each publish a WithholdReply judged, whose answers it holds.
	awaited map[string]bool
	// ops are the operations held back, in the order they were held.
	ops []withheldOp
}

// withheldOp is one operation a Withheld holds back, a client's publish or a server's message: the
// whole operation, from its control line to its payload's CRLF, and the write queue of the
// connection direction the proxy read it from.
type withheldOp struct {
	queue *relayQueue
	data  []byte
}

// Held is closed once the Withheld has held back its first operation: for a Withhold the client has
// sent its publish and the server has not received it, for a WithholdReply the server has answered
// the publish and the client has not received the answer, and for a WithholdDeliveries the server
// has sent the message and the client has not received it.
func (w *Withheld) Held() <-chan struct{} { return w.held }

// Release ends the Withheld and sends each operation it held back on, a publish to the server and a
// server's message to its client, in the order it held them, each on its own connection after
// whatever the proxy had already queued there, as a network delivers a delayed message late; an
// operation whose connection has closed is dropped. Release acts once however often it is called.
func (w *Withheld) Release() {
	w.proxy.stopWithholding(w)
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.released {
		return
	}
	w.released = true
	w.awaited = nil
	// The queues are put to under w's lock, so an operation that hold refuses once the release has
	// begun is queued after every one released here.
	for _, op := range w.ops {
		op.queue.put(op.data)
	}
	w.ops = nil
}

// reads reports whether w judges operations of the server's stream to its client (fromServer) or
// of the client's stream to the server: a Withhold the client's, a WithholdDeliveries the server's,
// and a WithholdReply both, its publishes in one and their answers in the other.
func (w *Withheld) reads(fromServer bool) bool {
	return w.kind == holdReplies || (w.kind == holdDeliveries) == fromServer
}

// judges reports whether w judges a message on subject read from the stream fromServer says
// (reads): a client's publish on w's subject for a Withhold and a WithholdReply, a server's message
// on it for a WithholdDeliveries, and a server's message on the reply subject of a publish a
// WithholdReply judged (await).
func (w *Withheld) judges(fromServer bool, subject []byte) bool {
	switch {
	case !w.reads(fromServer):
		return false
	case w.kind == holdReplies && fromServer:
		w.mu.Lock()
		defer w.mu.Unlock()
		return !w.released && w.awaited[string(subject)]
	}
	return w.subject == string(subject)
}

// await has a WithholdReply hold the server's answers on reply, the reply subject of a publish it
// judged, until Release; a publish with no reply subject has no answer to hold. WithholdReplyAfter's
// first passing matching publishes leave their answers unheld.
func (w *Withheld) await(reply []byte) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.released || len(reply) == 0 {
		return
	}
	if w.passing > 0 {
		w.passing--
		return
	}
	w.awaited[string(reply)] = true
}

// hold holds back op, an operation read from queue's connection direction, and reports true, or
// reports false once Release has run, and for each of the first publishes WithholdAfter lets cross.
func (w *Withheld) hold(queue *relayQueue, op []byte) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.released {
		return false
	}
	if w.passing > 0 {
		w.passing--
		return false
	}
	select {
	case <-w.held:
	default:
		close(w.held)
	}
	w.ops = append(w.ops, withheldOp{queue: queue, data: op})
	return true
}

// serve relays each connection the proxy accepts until it closes.
func (p *Proxy) serve() {
	for {
		client, err := p.listener.Accept()
		if err != nil {
			return
		}
		go p.join(client)
	}
}

// join dials the server for client and relays the two into each other, or closes client at once
// while the proxy is cut or when the dial fails.
func (p *Proxy) join(client net.Conn) {
	if !p.track(client) {
		return
	}
	server, err := net.Dial("tcp", p.target)
	if err != nil || !p.track(server) {
		if err == nil {
			_ = server.Close()
		}
		p.untrack(client)
		return
	}
	go p.relay(server, client, false)
	p.relay(client, server, true)
}

// track records conn as relayed and reports true, or closes it and reports false while the proxy
// is cut or closed.
func (p *Proxy) track(conn net.Conn) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	select {
	case <-p.ctx.Done():
		_ = conn.Close()
		return false
	default:
	}
	if p.cut {
		p.refusedWhileCut++
		_ = conn.Close()
		return false
	}
	p.conns[conn] = struct{}{}
	return true
}

func (p *Proxy) untrack(conns ...net.Conn) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, conn := range conns {
		_ = conn.Close()
		delete(p.conns, conn)
	}
}

// refusedDials is how many dials the proxy has refused while cut.
func (p *Proxy) refusedDials() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.refusedWhileCut
}

// proxyReadBuffer is the most one read of a relayed connection takes. With ProxyRate the reader
// forwards each read before it waits for it, so a direction can run up to proxyReadBuffer bytes
// ahead of its rate.
const proxyReadBuffer = 64 << 10

// proxyChunk is bytes one read of a relayed connection took, the whole read or the part of it
// before a message it offered the Withhelds (split), or an operation a Withheld held back from it,
// to write on to the other end.
type proxyChunk struct {
	data []byte
	// due is when the chunk is written on, or the zero time for one to write as it comes.
	due time.Time
}

// relayQueue is one direction of a relayed connection's chunks, in the order they are written:
// that direction's reader queues each of its reads there, and Release queues there each operation
// its Withheld held back from that direction, so one writer writes the connection. It closes once
// its reader ends, and takes nothing after.
type relayQueue struct {
	chunks chan proxyChunk
	mu     sync.Mutex
	closed bool
}

// put queues data, which the reader did not queue, to write as it comes; a queue that has closed
// drops it.
func (q *relayQueue) put(data []byte) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return
	}
	q.chunks <- proxyChunk{data: data}
}

// close ends the queue: its reader calls it once it reads nothing more, and the writer, which
// takes from the queue until it closes, is what unblocks a put waiting on a full queue.
func (q *relayQueue) close() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.closed = true
	close(q.chunks)
}

// relay copies src to dst, each chunk written the proxy's delay after it was read and each read
// held to the proxy's rate, both on the proxy's clock, until either ends; then it closes both,
// which ends the other direction too. Each direction is read as NATS operations
// (streamOperations), so a Withheld can hold back a whole publish a client sends the server, or a
// whole message the server sends its client.
func (p *Proxy) relay(dst, src net.Conn, serverToClient bool) {
	defer p.untrack(dst, src)
	queue := &relayQueue{chunks: make(chan proxyChunk, 4096)}
	// reader names the connection's client-to-server reader to gatedReaders, by the client's
	// address, and operations reads what the direction's reader reads.
	var reader string
	if !serverToClient {
		reader = src.RemoteAddr().String()
	}
	operations := &streamOperations{fromServer: serverToClient}
	go func() {
		defer queue.close()
		buffer := make([]byte, proxyReadBuffer)
		for {
			p.pass(serverToClient, reader)
			read, err := src.Read(buffer)
			if read > 0 {
				delay, withholds := p.relaying()
				var due time.Time
				if delay > 0 {
					due = p.clock.Now().Add(delay)
				}
				data := operations.split(buffer[:read], withholds, queue, due)
				// split queued what of the read crossed ahead of each message it offered the
				// Withhelds, so data is what crossed after the last: none where every byte is
				// kept for a Withheld to judge, held back or queued by split.
				if len(data) > 0 {
					queue.chunks <- proxyChunk{data: data, due: due}
				}
				if p.rate > 0 {
					if err := p.clock.Sleep(p.ctx, time.Duration(read)*time.Second/time.Duration(p.rate)); err != nil {
						return
					}
				}
			}
			if err != nil {
				return
			}
		}
	}()
	for c := range queue.chunks {
		// A chunk read with no latency arms no timer: it is due as it is read.
		if !c.due.IsZero() {
			if err := p.clock.Sleep(p.ctx, c.due.Sub(p.clock.Now())); err != nil {
				break
			}
		}
		p.pass(serverToClient, "")
		if _, err := dst.Write(c.data); err != nil {
			// The reader ends once src is closed below.
			break
		}
	}
	_ = src.Close()
	for range queue.chunks {
	}
}

// streamOperations reads one direction of a relayed connection as its reading side's parser does,
// from the connection's first byte and in reads split anywhere, so a Withheld holds back whole
// operations only: a control line ends at its LF, and a message line - a client's PUB or HPUB, or a
// server's MSG or HMSG, which it reads with messageLine - is followed by as many bytes as its last
// field says and a CRLF; every other operation (CONNECT, SUB, UNSUB, PING, PONG, INFO, +OK, -ERR)
// is its line alone. A line that cannot be a message line crosses as it is read, and while no
// Withheld that reads the direction is in force (Withheld.reads) so do a message line and its
// message. While one is, a message line crosses once it is whole, and a message one judges
// (Withheld.judges) is kept until it is whole too, for them to judge (withhold), and crosses then
// unless one holds it back. A stream that cannot be read as NATS protocol, as one with a message
// line messageLine refuses, crosses as it is read from there on.
type streamOperations struct {
	// fromServer says the stream is the server's to its client, and not the client's to the server.
	fromServer bool
	// line is the control line read so far while it can be a message line; skip says the line
	// being read cannot, so nothing more of it is kept.
	line []byte
	skip bool
	// passed says part of the line being read has crossed already, so neither it nor its message
	// is kept.
	passed bool
	// payload is how many bytes of the current message, its CRLF among them, are still to come: 0
	// while a control line is being read.
	payload int
	// message is the message kept for the Withhelds, from its control line on, or nil while none
	// is kept; subject and reply are where its subject and its reply subject lie in it, and body
	// where its headers and payload start.
	message []byte
	subject [2]int
	reply   [2]int
	body    int
	// broken says the stream cannot be read as NATS protocol.
	broken bool
}

// split reads data, the stream's next bytes, under withholds, the Withhelds in force, and returns
// what of it crosses now, in order: all of it but what is kept for the Withhelds that read the
// stream and what one of them holds back, which it holds with queue, the write queue of the
// stream's direction of its connection, for its Release. Before it offers them a whole message, it
// queues what of data crossed ahead of that message as a chunk of its own, due at due as the reader
// queues the rest, so a Release that runs once a Withheld holds the message, while split still
// reads, queues the held operation after those bytes, as its sender sent them.
func (s *streamOperations) split(data []byte, withholds []*Withheld, queue *relayQueue, due time.Time) []byte {
	withholds = readersOf(withholds, s.fromServer)
	out := make([]byte, 0, len(data))
	for len(data) > 0 {
		if s.broken {
			s.line = nil
			return append(out, data...)
		}
		if s.payload == 0 {
			piece := data
			if end := bytes.IndexByte(data, '\n'); end >= 0 {
				piece = data[:end+1]
			}
			data = data[len(piece):]
			out = s.readLine(out, piece, withholds)
			continue
		}
		taken := min(s.payload, len(data))
		if s.message != nil {
			s.message = append(s.message, data[:taken]...)
		} else {
			out = append(out, data[:taken]...)
		}
		s.payload -= taken
		data = data[taken:]
		if s.payload == 0 && s.message != nil {
			// split runs on the reader, the queue's only closer, which closes it only once its
			// reads have ended, so the queue is open for this send.
			if len(out) > 0 {
				queue.chunks <- proxyChunk{data: out, due: due}
				out = make([]byte, 0, len(data))
			}
			if !s.withhold(withholds, queue) {
				out = append(out, s.message...)
			}
			s.message = nil
		}
	}
	return out
}

// readersOf is each of withholds that reads the stream fromServer says (Withheld.reads), in their
// order: nil, with nothing allocated, while none does.
func readersOf(withholds []*Withheld, fromServer bool) []*Withheld {
	var readers []*Withheld
	for _, w := range withholds {
		if w.reads(fromServer) {
			readers = append(readers, w)
		}
	}
	return readers
}

// readLine reads piece, the next bytes of the control line being read, which ends it when it ends
// in an LF, and returns out with what of the line crosses now appended. A line that cannot be a
// message line is known by its first bytes and crosses from there as it is read, unkept. A message
// line is kept back while a Withheld that reads the stream is in force and none of the line has
// crossed; once whole, it is kept with the message after it when one of them judges its subject,
// and crosses otherwise.
func (s *streamOperations) readLine(out, piece []byte, withholds []*Withheld) []byte {
	before := len(s.line)
	if !s.skip {
		if mayBeMessageLine(s.line, piece, s.fromServer) {
			s.line = append(s.line, piece...)
			s.broken = len(s.line) > maxControlLine
		} else {
			s.skip = true
		}
	}
	kept := !s.passed && !s.skip && !s.broken && len(withholds) > 0
	switch {
	case kept:
	case s.passed:
		out = append(out, piece...)
	default:
		// Nothing of the line has crossed: what line kept of it before piece, then piece.
		out = append(append(out, s.line[:before]...), piece...)
		s.passed = true
	}
	if s.broken || piece[len(piece)-1] != '\n' {
		return out
	}
	if !s.skip {
		subject, reply, size, err := messageLine(s.line, s.fromServer)
		if err != nil {
			s.broken = true
			if kept {
				out = append(out, s.line...)
			}
			return out
		}
		s.payload = size + len("\r\n")
		switch {
		case !kept:
		case slices.ContainsFunc(withholds, func(w *Withheld) bool { return w.judges(s.fromServer, s.line[subject[0]:subject[1]]) }):
			s.message = append(make([]byte, 0, len(s.line)+min(s.payload, proxyReadBuffer)), s.line...)
			s.subject, s.reply, s.body = subject, reply, len(s.line)
		default:
			out = append(out, s.line...)
		}
	}
	s.line, s.skip, s.passed = s.line[:0], false, false
	return out
}

// withhold offers the message just kept whole to withholds, in the order they were made, and
// reports whether one of them held it back, with queue for its Release. A server's message is held
// by the first that judges it. A client's publish whose message contains what a Withheld that
// judges it asks for has each such WithholdReply hold the server's answers to it (await), and is
// held by the first such Withhold that holds it (hold, which WithholdAfter's passing publishes
// refuse).
func (s *streamOperations) withhold(withholds []*Withheld, queue *relayQueue) bool {
	subject := s.message[s.subject[0]:s.subject[1]]
	body := s.message[s.body : len(s.message)-len("\r\n")]
	held := false
	for _, w := range withholds {
		if !w.judges(s.fromServer, subject) {
			continue
		}
		switch {
		case s.fromServer:
			held = held || w.hold(queue, s.message)
		case !bytes.Contains(body, w.contains):
		case w.kind == holdReplies:
			w.await(s.message[s.reply[0]:s.reply[1]])
		case !held:
			held = w.hold(queue, s.message)
		}
	}
	return held
}

// mayBeMessageLine reports whether a control line, of which kept is what was kept so far and next
// the bytes read after it, can be a message line, the operations a Withheld holds back: a PUB or
// an HPUB line of a client's, or with fromServer a MSG or an HMSG line of the server's. Their first
// bytes tell, and only those are read.
func mayBeMessageLine(kept, next []byte, fromServer bool) bool {
	var head [len("HPUB ")]byte
	n := copy(head[:], kept)
	n += copy(head[n:], next)
	if fromServer {
		return mayBeOperation(head[:n], "MSG") || mayBeOperation(head[:n], "HMSG")
	}
	return mayBeOperation(head[:n], "PUB") || mayBeOperation(head[:n], "HPUB")
}

// mayBeOperation reports whether line, or the start of it read so far, can name the operation
// name, in upper case, followed by a space or a tab: the server reads an operation's name in any
// case.
func mayBeOperation(line []byte, name string) bool {
	for i := range min(len(line), len(name)) {
		// Clearing bit 0x20 turns a lower-case ASCII letter into its upper case, and turns no
		// other byte into one of the letters a name holds.
		if line[i]&^0x20 != name[i] {
			return false
		}
	}
	return len(line) <= len(name) || line[len(name)] == ' ' || line[len(name)] == '\t'
}

// messageLine is streamOperations' parser for a message line. It reads line, a whole PUB or HPUB
// line of a client's, LF included, as nats-server v2.15.1 does, or with fromServer a whole MSG or
// HMSG line the server sends its client. The server's parser (PUB_ARG and HPUB_ARG,
// server/parser.go) takes the LF off the line and, once a CR has come among the arguments after
// their first byte, the byte before the LF too, the CR of a line that ends in a CRLF; processPub
// and processHeaderPub (server/client.go) split the rest on spaces and tabs alone, so a CR left in
// it is a byte of its field. A line with a CR among its arguments before its ending is read as the
// server reads it in one read, since split across reads the server can read it otherwise. A
// server's line, which ends in a CRLF and holds no other CR, reads the same way. The line's first
// field names its operation, in any case, as the server reads an operation. It returns where the
// line's subject and its reply subject lie in it, the reply's the zero span where it names none,
// and how many bytes its message holds before the message's CRLF, the headers and payload
// together, or an error, which quotes line, that says why the line is not of a form the server
// writes or accepts: PUB <subject> [reply-to] <#bytes> or HPUB <subject> [reply-to] <#header
// bytes> <#total bytes> from a client, and MSG <subject> <sid> [reply-to] <#bytes> or HMSG
// <subject> <sid> [reply-to] <#header bytes> <#total bytes> from the server, each size a
// messageSize and the header bytes no more than the total. A limit of the connection, such as its
// largest payload, is the server's to judge.
func messageLine(line []byte, fromServer bool) (subject, reply [2]int, size int, err error) {
	end := len(line)
	if end > 0 && line[end-1] == '\n' {
		end--
	}
	// fields holds where each of the line's first fields lies, as many as a message line has at
	// most, and count is how many fields the line has, for the error that names a line with more.
	var fields [6][2]int
	count := 0
	for i := 0; i < end; {
		if blank(line[i]) {
			i++
			continue
		}
		// The arguments start at the second field: a CR anywhere after its first byte takes the
		// byte before the LF off too.
		if count == 1 && bytes.LastIndexByte(line[i+1:end], '\r') >= 0 {
			end--
		}
		start := i
		for i < end && !blank(line[i]) {
			i++
		}
		if count < len(fields) {
			fields[count] = [2]int{start, i}
		}
		count++
	}
	// plain and headed are the stream's two message operations, sender whose stream it is, and sid
	// how many fields stand between the subject and the reply subject: a server's message names its
	// subscription.
	plain, headed, sender, sid := "PUB", "HPUB", "client", 0
	if fromServer {
		plain, headed, sender, sid = "MSG", "HMSG", "server", 1
	}
	// A line of no field has an empty first field, which names neither operation.
	operation := line[fields[0][0]:fields[0][1]]
	headers := isOperation(operation, headed)
	if !headers && !isOperation(operation, plain) {
		return subject, reply, 0, fmt.Errorf("a %s's message line names neither %s nor %s: %q", sender, plain, headed, line)
	}
	// least is how many fields the line has with no reply subject: its operation, its subject, its
	// subscription where the server sends it, its header size where it carries headers, and its size.
	least := 3 + sid
	if headers {
		least++
	}
	name := func() string {
		if headers {
			return "an " + headed
		}
		return "a " + plain
	}
	if count != least && count != least+1 {
		return subject, reply, 0, fmt.Errorf("%s line has %d arguments: %q", name(), count-1, line)
	}
	if count == least+1 {
		reply = fields[2+sid]
	}
	last := fields[count-1]
	size, ok := messageSize(line[last[0]:last[1]])
	if !ok {
		return subject, reply, 0, fmt.Errorf("a message line's size is not a count of bytes: %q", line)
	}
	if headers {
		field := fields[count-2]
		headerSize, valid := messageSize(line[field[0]:field[1]])
		if !valid {
			return subject, reply, 0, fmt.Errorf("%s line's header size is not a count of bytes: %q", name(), line)
		}
		if headerSize > size {
			return subject, reply, 0, fmt.Errorf("%s line's %d header bytes are more than its %d bytes in all: %q", name(), headerSize, size, line)
		}
	}
	return fields[1], reply, size, nil
}

// isOperation reports whether field, a control line's first field, is the operation name, in
// upper case, which the server reads in any case.
func isOperation(field []byte, name string) bool {
	return len(field) == len(name) && mayBeOperation(field, name)
}

// messageSize reads field, a size of a message line, as nats-server reads a client's (parseSize,
// server/util.go in v2.15.1): at most 9 digits and nothing else, or false, so no size it returns
// overflows an int when the message's CRLF is added to it.
func messageSize(field []byte) (int, bool) {
	if len(field) > 9 {
		return 0, false
	}
	size := 0
	for _, digit := range field {
		if digit < '0' || digit > '9' {
			return 0, false
		}
		size = size*10 + int(digit-'0')
	}
	return size, true
}

// blank reports whether b separates two fields of a message line: a space or a tab.
func blank(b byte) bool { return b == ' ' || b == '\t' }

// pass waits for any active gate before a relay read or write proceeds. serverToClient selects the
// server-to-client gate in addition to the bidirectional one. A client-to-server reader passes its
// client's address as reader, and is named in atGate while it waits at a freeze's gate.
func (p *Proxy) pass(serverToClient bool, reader string) {
	p.mu.Lock()
	gate := p.gate
	serverGate := p.serverGate
	if gate != nil && reader != "" {
		p.atGate[reader] = true
	}
	p.mu.Unlock()
	if gate != nil {
		select {
		case <-gate:
		case <-p.ctx.Done():
		}
		if reader != "" {
			p.mu.Lock()
			delete(p.atGate, reader)
			p.mu.Unlock()
		}
	}
	if serverToClient && serverGate != nil {
		select {
		case <-serverGate:
		case <-p.ctx.Done():
		}
	}
}

// gatedReaders is the set of client addresses whose connection's client-to-server reader waits at
// a freeze's gate now. Such a reader has made its last read of its client: it reads nothing more of
// it until Restore, so the client's socket and the proxy's end of it move no more bytes than the
// kernel already lets them.
func (p *Proxy) gatedReaders() map[string]bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return maps.Clone(p.atGate)
}

// close stops listening, closes every relayed connection and releases every copy a freeze holds.
func (p *Proxy) close() {
	p.closing.Do(func() {
		p.stop()
		_ = p.listener.Close()
		p.mu.Lock()
		defer p.mu.Unlock()
		for conn := range p.conns {
			_ = conn.Close()
		}
		clear(p.conns)
	})
}
