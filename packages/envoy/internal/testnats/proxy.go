//go:build unix

package testnats

import (
	"bytes"
	"context"
	"maps"
	"net"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/testport"
)

// Proxy relays a client's TCP connections to a NATS server, so a test can take one client off
// NATS while every other client keeps its own connection: Cut drops it, as a network that ends a
// connection does, and Freeze silences it, as a network that drops packets does, and Restore ends
// either. A Proxy started with ProxyLatency adds a round trip's delay to everything it relays, as
// the route to a remote NATS hub does, and SetLatency changes that delay while the proxy runs; one
// started with ProxyRate moves no faster than its rate, as a slow link does. Both run on the
// proxy's clock (ProxyClock).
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
	// (holding).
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
	// hold is nil while no reply is held, and the hold HoldReplyTo armed from then until Restore.
	hold *replyHold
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

// holding is the delay a chunk queued now is held for (SetLatency).
func (p *Proxy) holding() time.Duration {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.delay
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

// HoldReplyTo holds the answer to a client's request to subject until Restore, and keeps the
// connection open: the request reaches the server and the server answers it, while the answer, and
// everything the server sends that connection after it, waits in the proxy, as on a network that
// delays a connection's packets. The proxy reads both directions of each relayed connection as NATS
// protocol (protocolStream), so a control line split across two reads is read whole: each publish
// a client makes to subject (PUB or HPUB) is read for its reply subject before the proxy writes it
// on, so the reply is known before the server can answer it, and the first chunk from the server
// that finishes the control line of a message to a reply its connection published (MSG or HMSG) is
// held, with every later chunk of that connection, so the client has none of that message. Chunks
// before it, and every other connection, move as before. The returned channel is closed once the
// proxy holds such an answer. A test uses it when a request must be in flight, published and not
// yet answered, at a moment the test chooses. One hold is armed at a time: a second HoldReplyTo
// before Restore releases what the first holds and arms its own.
func (p *Proxy) HoldReplyTo(subject string) <-chan struct{} {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.hold != nil {
		close(p.hold.release)
	}
	p.hold = &replyHold{
		publish:        []byte("PUB " + subject + " "),
		headersPublish: []byte("HPUB " + subject + " "),
		replies:        map[net.Conn]map[string]bool{},
		held:           make(chan struct{}),
		release:        make(chan struct{}),
	}
	return p.hold.held
}

// replyHold is a HoldReplyTo armed until Restore. The proxy's mu guards it.
type replyHold struct {
	// publish and headersPublish begin the control line of a publish to the hold's subject,
	// without headers and with them.
	publish, headersPublish []byte
	// replies holds, by the client's end of each relayed connection, the reply subjects of the
	// publishes to the subject that client made while the hold was armed.
	replies map[net.Conn]map[string]bool
	// held is closed, and holding set, once the proxy holds an answer to one of them.
	held    chan struct{}
	holding bool
	// release is closed when the hold ends, and lets every chunk it holds move on.
	release chan struct{}
}

// record notes the reply subject of line, a control line client wrote, when it is a publish to
// the hold's subject with a reply: PUB <subject> <reply> <size>, or
// HPUB <subject> <reply> <header size> <total size>.
func (h *replyHold) record(client net.Conn, line []byte) {
	var fields int
	switch {
	case bytes.HasPrefix(line, h.publish):
		fields = 4
	case bytes.HasPrefix(line, h.headersPublish):
		fields = 5
	default:
		return
	}
	// A publish with no reply has a field fewer.
	if parts := bytes.Fields(line); len(parts) == fields {
		if h.replies[client] == nil {
			h.replies[client] = map[string]bool{}
		}
		h.replies[client][string(parts[2])] = true
	}
}

// messageLine and headersMessageLine begin the control line of a message the server delivers,
// without headers and with them; the message's subject follows.
var (
	messageLine        = []byte("MSG ")
	headersMessageLine = []byte("HMSG ")
)

// answers reports whether line, a control line the server wrote to client, is a message whose
// subject is a reply client published.
func (h *replyHold) answers(client net.Conn, line []byte) bool {
	rest, ok := bytes.CutPrefix(line, messageLine)
	if !ok {
		if rest, ok = bytes.CutPrefix(line, headersMessageLine); !ok {
			return false
		}
	}
	subject, _, _ := bytes.Cut(rest, []byte(" "))
	return h.replies[client][string(subject)]
}

// Restore ends a Cut, a Freeze, a FreezeServerReplies and a HoldReplyTo: the proxy accepts and
// relays connections again, the bytes a freeze or a hold held move on, and server replies resume.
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
	if p.hold != nil {
		close(p.hold.release)
		p.hold = nil
	}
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

// relay copies src to dst, each chunk written the proxy's delay after it was read and each read
// held to the proxy's rate, both on the proxy's clock, until either ends; then it closes both,
// which ends the other direction too.
func (p *Proxy) relay(dst, src net.Conn, serverToClient bool) {
	defer p.untrack(dst, src)
	type chunk struct {
		data []byte
		// due is when the chunk is written on, or the zero time for one read with no latency.
		due time.Time
	}
	queue := make(chan chunk, 4096)
	// reader names the connection's client-to-server reader to gatedReaders, by the client's address.
	var reader string
	if !serverToClient {
		reader = src.RemoteAddr().String()
	}
	// client is the client's end of the connection, the one a hold records its replies under.
	client := src
	if serverToClient {
		client = dst
	}
	go func() {
		defer close(queue)
		buffer := make([]byte, proxyReadBuffer)
		for {
			p.pass(serverToClient, reader)
			read, err := src.Read(buffer)
			if read > 0 {
				var due time.Time
				if delay := p.holding(); delay > 0 {
					due = p.clock.Now().Add(delay)
				}
				queue <- chunk{data: bytes.Clone(buffer[:read]), due: due}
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
	// stream reads this direction as NATS protocol for a hold (holdReplies).
	stream := protocolStream{fromServer: serverToClient}
	for c := range queue {
		// A chunk read with no latency arms no timer: it is due as it is read.
		if !c.due.IsZero() {
			if err := p.clock.Sleep(p.ctx, c.due.Sub(p.clock.Now())); err != nil {
				break
			}
		}
		p.pass(serverToClient, "")
		if release := p.holdReplies(client, &stream, c.data); release != nil {
			select {
			case <-release:
			case <-p.ctx.Done():
			}
		}
		if _, err := dst.Write(c.data); err != nil {
			// The reader ends once src is closed below.
			break
		}
	}
	_ = src.Close()
	for range queue {
	}
}

// holdReplies reads data, the next chunk one direction of client's connection writes on, through
// stream, that direction's protocolStream, for the armed HoldReplyTo. From the client it records
// the reply subject of each publish to the hold's subject; from the server it returns the channel
// the hold's end closes when data finishes the control line of a message to a reply client
// published, and nil otherwise, as it does while no hold is armed. The stream is read outside the
// proxy's lock, which guards only the hold: every relayed connection reads each of its chunks
// here, and holding the lock through a read would make each connection's relay wait on the others.
func (p *Proxy) holdReplies(client net.Conn, stream *protocolStream, data []byte) <-chan struct{} {
	p.mu.Lock()
	hold := p.hold
	p.mu.Unlock()
	switch {
	case hold == nil:
		stream.lines(data, nil)
		return nil
	case !stream.fromServer:
		stream.lines(data, func(line []byte) {
			p.mu.Lock()
			defer p.mu.Unlock()
			hold.record(client, line)
		})
		return nil
	}
	answered := false
	stream.lines(data, func(line []byte) {
		if answered {
			return
		}
		p.mu.Lock()
		defer p.mu.Unlock()
		answered = hold.answers(client, line)
	})
	if !answered {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if !hold.holding {
		hold.holding = true
		close(hold.held)
	}
	return hold.release
}

// lines reads piece, the stream's next bytes, as wrote does, and calls line with each control line
// piece finishes, the start an earlier piece left included, so a line split across two pieces is
// read whole and a message's payload is never read as a line. With line nil it only reads. line is
// given the stream's own buffer, and keeps nothing of it.
func (p *protocolStream) lines(piece []byte, line func([]byte)) {
	for len(piece) > 0 && p.broken == nil {
		if p.payload > 0 {
			taken := min(p.payload, len(piece))
			p.payload -= taken
			piece = piece[taken:]
			continue
		}
		rest, whole := p.read(piece)
		piece = rest
		if !whole {
			return
		}
		if line != nil {
			line(p.line)
		}
		p.payload, p.broken = payloadAfter(string(p.line), p.fromServer)
		p.line = p.line[:0]
	}
}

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

// close stops listening, closes every relayed connection and releases every copy a freeze or a
// hold holds.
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
