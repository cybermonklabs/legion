//go:build unix

package testnats

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net"
	"net/url"
	"slices"
	"strings"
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
<<<<<<< 08497491
// network that delays one message does, until the Withheld's Release. A Proxy started with
// ProxyLatency adds a round trip's delay to everything it relays, as the route to a remote NATS hub
// does, and SetLatency changes that delay while the proxy runs; one started with ProxyRate moves no
// faster than its rate, as a slow link does. Both run on the proxy's clock (ProxyClock). One
// started with ProxyRecordSubjects keeps the subject of every publish its clients send, which
// TakeSubjects hands over, and one started with WithOperationRecorder hands each operation either
// side sends to the recorder it was given.
=======
// network that delays one message does, until the Withheld's Release. KeepServerEnds keeps the
// server's end of a connection whose client goes, as a TCP proxy or load balancer that has not seen
// the client go does, and Traffic is what the proxy read of the operations it relays: the clients'
// JetStream pull requests, and the stream messages the server sent to an end it kept. A Proxy
// started with ProxyLatency adds a round trip's delay to everything it relays, as the route to a
// remote NATS hub does, and SetLatency changes that delay while the proxy runs; one started with
// ProxyRate moves no faster than its rate, as a slow link does. Both run on the proxy's clock
// (ProxyClock). One started with ProxyRecordSubjects keeps the subject of every publish its clients
// send, which TakeSubjects hands over.
>>>>>>> a8d93af09412a9e7fa26ce09eddbb918125ff798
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
	// recordSubjects says ProxyRecordSubjects started the proxy, so each client's publishes are
	// kept in subjects.
	recordSubjects bool
	// record is given each operation either side of a relayed connection sends (WithOperationRecorder),
	// or is nil.
	record func(ProxyOperation)

	mu sync.Mutex
	// delay is half the round trip ProxyLatency or SetLatency set: each chunk read is held for it
	// (relaying).
	delay time.Duration
	// conns are the open ends of every connection the proxy is relaying: both, or the server's alone
	// where KeepServerEnds kept it (keepServerEnd).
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
	// withholds are the Withholds in force, in the order they were made, each until its Release.
	// The slice is replaced and never written, so a relay reads the one it was handed (relaying)
	// without the lock.
	withholds []*Withheld
	// replies holds independently gated server messages, not client publishes.
	replies []*Withheld
	// subjects is the subject of each PUB and HPUB a client sent through the proxy since it started
	// or since the last TakeSubjects, in the order the proxy read them, while recordSubjects is set.
	subjects []string
	// keepServerEnds is set from KeepServerEnds on: the server's end of a connection whose client
	// goes stays open (keepServerEnd).
	keepServerEnds bool
	// pullRequests and keptDeliveries are what the proxy has recorded (Traffic), each in the order
	// it recorded them, and changed is closed and replaced at each record (recorded).
	pullRequests   []PullRequest
	keptDeliveries []KeptDelivery
	changed        chan struct{}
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

// ProxyRecordSubjects keeps the subject of every PUB and HPUB each client sends through the proxy,
// in the order the proxy reads them, for TakeSubjects: what a test reads to hold that a process
// published nothing it should not have, or published each subject it should, in order. The proxy
// reads each message line as the server's parser does (clientOperations), so a payload that holds
// the text of one is no publish.
func ProxyRecordSubjects() ProxyOption {
	return func(p *Proxy) { p.recordSubjects = true }
}

// ProxyDirection says which side of a relayed connection sent an operation.
type ProxyDirection string

const (
	// FromClient is an operation the client sent toward the server.
	FromClient ProxyDirection = "client"
	// FromServer is an operation the server sent toward the client.
	FromServer ProxyDirection = "server"
)

// ProxyOperation is one operation of the NATS protocol a side of a relayed connection sent, whole,
// as WithOperationRecorder hands it over: a client's CONNECT, SUB, UNSUB, PUB or HPUB, or a
// server's MSG or HMSG. Every other operation (INFO, PING, PONG, +OK, -ERR) is left out.
type ProxyOperation struct {
	// Connection is the number of the connection the operation crossed, from 1 in the order the
	// proxy accepted them.
	Connection int
	Direction  ProxyDirection
	// Verb is the operation's name in upper case, whatever case its sender wrote it in.
	Verb string
	// Subject is the subject of a SUB, a PUB, an HPUB, a MSG or an HMSG.
	Subject string
	// Reply is a message's reply subject, empty where it names none.
	Reply string
	// Queue is a SUB's queue group, empty where it names none.
	Queue string
	// SID is the subscription id of a SUB, an UNSUB, a MSG or an HMSG, and Max an UNSUB's count of
	// messages after which the subscription ends, empty where it names none.
	SID string
	Max string
	// Header is an HPUB's or an HMSG's header block, from its NATS/1.0 line to the empty line that
	// ends it, and nil for any other operation.
	Header []byte
	// Payload is a message's payload, and a CONNECT's JSON object.
	Payload []byte
}

// WithOperationRecorder hands record each operation either side of each connection sends through
// the proxy (ProxyOperation), once it has read the operation whole and before it passes the
// operation's last byte on, so a server's answer to a client's operation is handed over after that
// operation. record is called from each connection's two readers at once, so it must be safe for
// concurrent use. The proxy reads each side's stream as that side's reader does (clientOperations),
// so a payload that holds the text of an operation is no operation. A publish a Withhold holds back
// is handed over when the proxy reads it, not when Release sends it on.
func WithOperationRecorder(record func(ProxyOperation)) ProxyOption {
	return func(p *Proxy) { p.record = record }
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
		changed:  make(chan struct{}),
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

// TakeSubjects returns the subject of every PUB and HPUB a client sent through the proxy since it
// started or since the last TakeSubjects, in the order the proxy read them, and forgets them, so
// the next call returns only later ones. The proxy reads a publish before it passes it on, so once
// the server has answered a client's flush, every publish that client sent before the flush is
// among them. It fails t for a proxy started without ProxyRecordSubjects, whose empty answer would
// read as no publish at all.
func (p *Proxy) TakeSubjects(t testing.TB) []string {
	t.Helper()
	if !p.recordSubjects {
		t.Fatalf("the proxy at %s records no subjects: start it with ProxyRecordSubjects", p.listener.Addr())
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	subjects := p.subjects
	p.subjects = nil
	return subjects
}

// recordSubject keeps subject, a publish's subject a client's connection just sent (TakeSubjects).
func (p *Proxy) recordSubject(subject string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.subjects = append(p.subjects, subject)
}

// relaying is what a relayed connection's reader reads at each read, under one lock: the delay a
// chunk queued now is held for (SetLatency), and the Withholds in force, a slice the caller only
// reads.
func (p *Proxy) relaying(serverToClient bool) (time.Duration, []*Withheld) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if serverToClient {
		return p.delay, p.replies
	}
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

// KeepServerEnds keeps, from the call on, the server's end of each relayed connection whose client
// goes, as the proxy sees it go: at the end of the client's socket or an error reading it, or at a
// write to the client that fails. The proxy closes the client's end alone, goes on reading what the
// server sends on the server's end and writes it nowhere, as a TCP proxy or load balancer does that
// has not seen the client go. The server then still holds that connection and its subscriptions,
// and delivers to them, until the proxy closes at the test's end or a Cut closes it, or the server
// closes it itself; Traffic records each stream message the server delivers there.
func (p *Proxy) KeepServerEnds() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.keepServerEnds = true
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
// the server's parser does (clientOperations), so the only publish on subject that crosses
// unjudged is one of which the proxy had passed bytes on to the server before the call: the rest of
// it follows them.
func (p *Proxy) Withhold(subject, contains string) *Withheld {
	w := &Withheld{proxy: p, subject: subject, contains: []byte(contains), held: make(chan struct{})}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.withholds = append(slices.Clip(p.withholds), w)
	return w
}

// WithholdPublishAck holds only server messages containing the publish acknowledgement
// for stream and sequence. The server has already stored the message when Held closes.
// Other replies and client publishes continue. Release forwards the original bytes.
func (p *Proxy) WithholdPublishAck(stream string, sequence uint64) *Withheld {
	w := &Withheld{proxy: p, ackStream: stream, ackSequence: sequence, held: make(chan struct{})}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.replies = append(slices.Clip(p.replies), w)
	return w
}

// stopWithholding takes w out of the Withholds in force.
func (p *Proxy) stopWithholding(w *Withheld) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if i := slices.Index(p.withholds, w); i >= 0 {
		p.withholds = slices.Delete(slices.Clone(p.withholds), i, i+1)
	}
	if i := slices.Index(p.replies, w); i >= 0 {
		p.replies = slices.Delete(slices.Clone(p.replies), i, i+1)
	}
}

// Withheld is a Withhold in force: the publishes it holds back, each with the connection it was
// read from, until Release.
type Withheld struct {
	proxy       *Proxy
	subject     string
	contains    []byte
	ackStream   string
	ackSequence uint64
	// held is closed at the first publish held back.
	held chan struct{}

	mu sync.Mutex
	// released is set by Release, from which on nothing is held back.
	released bool
	// ops are the publishes held back, in the order they were held.
	ops []withheldOp
}

// withheldOp is one publish a Withheld holds back: the whole operation, from its control line to
// its payload's CRLF, and the write queue of the connection the proxy read it from.
type withheldOp struct {
	queue *relayQueue
	data  []byte
}

// Held is closed once the Withhold has held back its first publish: the client has sent it, and
// the server has not received it.
func (w *Withheld) Held() <-chan struct{} { return w.held }

// Release ends the Withhold and sends each publish it held back on to the server, in the order it
// held them, each on its own connection after whatever the proxy had already queued there, as a
// network delivers a delayed message late; a publish whose connection has closed is dropped.
// Release acts once however often it is called.
func (w *Withheld) Release() {
	w.proxy.stopWithholding(w)
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.released {
		return
	}
	w.released = true
	// The queues are put to under w's lock, so a publish that hold refuses once the release has
	// begun is queued after every one released here.
	for _, op := range w.ops {
		op.queue.put(op.data)
	}
	w.ops = nil
}

// hold holds back op, a publish read from queue's connection, and reports true, or reports false
// once Release has run.
func (w *Withheld) hold(queue *relayQueue, op []byte) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.released {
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

<<<<<<< 08497491
// serve relays each connection the proxy accepts until it closes, numbering them from 1 in the order
// it accepts them (ProxyOperation.Connection).
func (p *Proxy) serve() {
	for connection := 1; ; connection++ {
=======
// Traffic is what the proxy has read of the NATS operations it relays, read from each connection's
// first byte.
type Traffic struct {
	// PullRequests are the JetStream pull requests clients sent through the proxy, in the order the
	// proxy read them: each whole PUB or HPUB on a subject that begins with
	// "$JS.API.CONSUMER.MSG.NEXT.".
	PullRequests []PullRequest
	// KeptDeliveries are the stream messages the server sent on the server's end of a connection
	// KeepServerEnds kept open, after its client closed: each MSG or HMSG whose reply subject begins
	// with "$JS.ACK.", which a consumer gives each message it delivers; a status or a heartbeat
	// carries no reply and is not one.
	KeptDeliveries []KeptDelivery
	// Changed is closed once the proxy records the next pull request or kept delivery.
	Changed <-chan struct{}
}

// PullRequest is a JetStream pull request a client sent through the proxy.
type PullRequest struct {
	// Conn is the proxy's number for the connection it was read from: 1 for the first connection
	// the proxy accepted, 2 for the next, and so on.
	Conn int
	// Subject is the request's subject, $JS.API.CONSUMER.MSG.NEXT.<stream>.<consumer>.
	Subject string
	// Inbox is its reply subject, where the server delivers what it hands the request.
	Inbox string
	// At is when the proxy read it whole, on the proxy's clock (ProxyClock).
	At time.Time
}

// KeptDelivery is a stream message the server sent on the server's end of a connection that
// KeepServerEnds kept open, after its client had gone.
type KeptDelivery struct {
	// Conn is the proxy's number for the connection, as PullRequest.Conn.
	Conn int
	// Inbox is the subject of the subscription the server delivered to, which the client's SUB of
	// the message's sid named: a stream message carries on the wire the subject it was stored on,
	// not the subject it is delivered to.
	Inbox string
	// Reply is the message's acknowledgement subject.
	Reply string
}

// The subjects the proxy reads its Traffic by.
const (
	// pullRequestSubjects begins the subject of every JetStream pull request.
	pullRequestSubjects = "$JS.API.CONSUMER.MSG.NEXT."
	// ackSubjects begins the reply subject a consumer gives each message it delivers, the message's
	// acknowledgement subject.
	ackSubjects = "$JS.ACK."
)

// Traffic returns a copy of what the proxy has recorded so far. Its Changed is the channel the
// next record closes, taken with the copy, so a record made after the copy closes it.
func (p *Proxy) Traffic() Traffic {
	p.mu.Lock()
	defer p.mu.Unlock()
	return Traffic{PullRequests: slices.Clone(p.pullRequests), KeptDeliveries: slices.Clone(p.keptDeliveries), Changed: p.changed}
}

// recordPull records pull, which c's client-to-server reader has just read whole, as read from c.
func (p *Proxy) recordPull(c *proxyConn, pull PullRequest) {
	pull.Conn, pull.At = c.number, p.clock.Now()
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pullRequests = append(p.pullRequests, pull)
	p.recorded()
}

// recordKept records line, a whole control line the server sent on c's server end, as a kept
// delivery when c is kept and line is a stream message's (streamDelivery): c's client went while
// KeepServerEnds was in force, so nothing reads what the server sends there. It parses line only
// once it has found c kept, so a connection that is not kept costs it no parse.
func (p *Proxy) recordKept(c *proxyConn, line []byte) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !c.kept {
		return
	}
	sid, reply, ok := streamDelivery(line)
	if !ok {
		return
	}
	p.keptDeliveries = append(p.keptDeliveries, KeptDelivery{Conn: c.number, Inbox: c.subscriptions[string(sid)], Reply: string(reply)})
	p.recorded()
}

// recordSubscription records that c's client subscribed to subject under sid, so a kept delivery
// on c names the subscription it reached (recordKept).
func (p *Proxy) recordSubscription(c *proxyConn, sid, subject []byte) {
	p.mu.Lock()
	defer p.mu.Unlock()
	c.subscriptions[string(sid)] = string(subject)
}

// recorded closes the channel Traffic hands out, at each record, and makes the next one. The
// caller holds p.mu.
func (p *Proxy) recorded() {
	close(p.changed)
	p.changed = make(chan struct{})
}

// serve relays each connection the proxy accepts until it closes, and numbers them in the order it
// accepts them, from 1 (PullRequest.Conn).
func (p *Proxy) serve() {
	for number := 1; ; number++ {
>>>>>>> a8d93af09412a9e7fa26ce09eddbb918125ff798
		client, err := p.listener.Accept()
		if err != nil {
			return
		}
<<<<<<< 08497491
		go p.join(client, connection)
	}
}

// join dials the server for client, the proxy's connection numbered connection, and relays the two
// into each other, or closes client at once while the proxy is cut or when the dial fails.
func (p *Proxy) join(client net.Conn, connection int) {
=======
		go p.join(client, number)
	}
}

// join dials the server for client, the proxy's connection number, and relays the two into each
// other, or closes client at once while the proxy is cut or when the dial fails.
func (p *Proxy) join(client net.Conn, number int) {
>>>>>>> a8d93af09412a9e7fa26ce09eddbb918125ff798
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
<<<<<<< 08497491
	go p.relay(server, client, false, connection)
	p.relay(client, server, true, connection)
=======
	c := &proxyConn{number: number, client: client, server: server, subscriptions: map[string]string{}}
	go p.relay(c, false)
	p.relay(c, true)
>>>>>>> a8d93af09412a9e7fa26ce09eddbb918125ff798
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
// before a message it offered the Withholds (split), or a publish a Withhold held back from it, to
// write on to the other end.
type proxyChunk struct {
	data []byte
	// due is when the chunk is written on, or the zero time for one to write as it comes.
	due time.Time
}

// relayQueue is one direction of a relayed connection's chunks, in the order they are written:
// that direction's reader queues each of its reads there, and Release queues there each publish
// its Withhold held back from the connection, so one writer writes the connection. It closes once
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

<<<<<<< 08497491
// relay copies src to dst, each chunk written the proxy's delay after it was read and each read
// held to the proxy's rate, both on the proxy's clock, until either ends; then it closes both,
// which ends the other direction too. What either side sends is read as NATS operations
// (clientOperations), so a Withhold can hold back a whole publish of it, and each operation is
// handed to the proxy's recorder, as an operation of the proxy's connection numbered connection.
func (p *Proxy) relay(dst, src net.Conn, serverToClient bool, connection int) {
	defer p.untrack(dst, src)
=======
// proxyConn is one connection the proxy relays: the client's end, the server's end the proxy
// dialled for it, and the proxy's number for it (serve).
type proxyConn struct {
	number         int
	client, server net.Conn
	// kept is set, under the proxy's lock, once the client went while KeepServerEnds was in force
	// (keepServerEnd): the server's end stays open, and what the server sends there goes nowhere.
	kept bool
	// subscriptions holds, under the proxy's lock, the subject of each subscription the client
	// made, by its sid (recordSubscription).
	subscriptions map[string]string
}

// keepServerEnd is the proxy's answer to c's client going, which either direction of c can see
// first: while KeepServerEnds is in force and c's server end is still open, it closes the client's
// end alone, marks c kept and reports true, so the relay leaves the server's end open; otherwise it
// reports false, and the relay closes both ends. It reports true for a c already kept.
func (p *Proxy) keepServerEnd(c *proxyConn) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if c.kept {
		return true
	}
	// A Cut, the proxy's close and the end of c's server-to-client direction each take the
	// server's end out of conns as they close it.
	if _, open := p.conns[c.server]; !open || !p.keepServerEnds {
		return false
	}
	c.kept = true
	_ = c.client.Close()
	delete(p.conns, c.client)
	return true
}

// serverEndKept reports whether keepServerEnd has kept c's server end.
func (p *Proxy) serverEndKept(c *proxyConn) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return c.kept
}

// relay copies one direction of c, src to dst, each chunk written the proxy's delay after it was
// read and each read held to the proxy's rate, both on the proxy's clock, until either end ends;
// then it closes both, which ends the other direction too. Where the client goes while
// KeepServerEnds is in force (keepServerEnd), only the client's end is closed: the
// server-to-client direction reads the server's end on and drops what it would write to the
// client. What a client sends the server is read as NATS operations (clientOperations), so a
// Withhold can hold back a whole publish of it and the proxy records each pull request in it, and
// so is what the server sends the client (protocolStream), so the proxy records each stream
// message the server sends to an end it kept (Traffic).
func (p *Proxy) relay(c *proxyConn, serverToClient bool) {
	dst, src := c.server, c.client
	if serverToClient {
		dst, src = c.client, c.server
	}
>>>>>>> a8d93af09412a9e7fa26ce09eddbb918125ff798
	queue := &relayQueue{chunks: make(chan proxyChunk, 4096)}
	// reader names the connection's client-to-server reader to gatedReaders, by the client's
	// address, and operations reads either direction, recording each client's published subjects
	// when asked; served also reads the server-to-client stream, and hands keptLine each control
	// line of it once whole.
	var reader string
	operations := &clientOperations{server: serverToClient}
	var served *protocolStream
	var keptLine func(line []byte)
	if serverToClient {
		served = &protocolStream{fromServer: true}
		keptLine = func(line []byte) { p.recordKept(c, line) }
	} else {
		reader = src.RemoteAddr().String()
		operations.pulled = func(pull PullRequest) { p.recordPull(c, pull) }
		operations.subscribed = func(sid, subject []byte) { p.recordSubscription(c, sid, subject) }
		if p.recordSubjects {
			operations.record = p.recordSubject
		}
	}
	if p.record != nil {
		direction := FromClient
		if serverToClient {
			direction = FromServer
		}
		operations.operation = func(line, message []byte) {
			if operation, recorded := proxyOperation(connection, direction, line, message); recorded {
				p.record(operation)
			}
		}
	}
	go func() {
		defer queue.close()
		buffer := make([]byte, proxyReadBuffer)
		for {
			p.pass(serverToClient, reader)
			read, err := src.Read(buffer)
			if read > 0 {
				delay, withholds := p.relaying(serverToClient)
				var due time.Time
				if delay > 0 {
					due = p.clock.Now().Add(delay)
				}
				if serverToClient {
					served.lines(buffer[:read], keptLine)
				}
				data := operations.split(buffer[:read], withholds, queue, due)
				// split queued what of the read crossed ahead of each message it offered the
				// Withholds, so data is what crossed after the last: none where every byte is
				// kept for a Withhold to judge, held back or queued by split.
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
				// The client-to-server reader has met the end of the client's socket, or an error
				// reading it: the client went.
				if !serverToClient {
					p.keepServerEnd(c)
				}
				return
			}
		}
	}()
	// whole says the writer took every chunk the reader queued, so it stopped only once the reader
	// had ended; a failed write or the proxy's close stops it early.
	whole := true
	for chunk := range queue.chunks {
		if serverToClient && p.serverEndKept(c) {
			// The client went, and the server's end stays: what the server sends goes nowhere.
			continue
		}
		// A chunk read with no latency arms no timer: it is due as it is read.
		if !chunk.due.IsZero() {
			if err := p.clock.Sleep(p.ctx, chunk.due.Sub(p.clock.Now())); err != nil {
				whole = false
				break
			}
		}
		p.pass(serverToClient, "")
		if _, err := dst.Write(chunk.data); err != nil {
			// A write to the client that fails is the client gone too.
			if serverToClient && p.keepServerEnd(c) {
				continue
			}
			// The reader ends once src is closed below.
			whole = false
			break
		}
	}
	if whole && !serverToClient && p.serverEndKept(c) {
		// The client went while KeepServerEnds was in force: keepServerEnd closed the client's end
		// alone, and the server's stays open until a Cut, the proxy's close or the server closes
		// it, which ends the server-to-client direction.
		return
	}
	_ = src.Close()
	for range queue.chunks {
	}
	p.untrack(dst, src)
}

// clientOperations reads a client's stream to the server as the server's parser does, from the
// connection's first byte and in reads split anywhere, so a Withhold holds back whole operations
// only: a control line ends at its LF, and a PUB or an HPUB line, which it reads with messageLine,
// is followed by as many bytes as its last field says and a CRLF; CONNECT, SUB, UNSUB, PING and
// PONG are their line alone. A line that cannot be a message line crosses as it is read, and
// while no Withhold is in force so do a message line and its message. While one is, a message
// line crosses once it is whole, and a message on a subject a Withhold is in force on is kept
// until it is whole too, for the Withholds to judge (withhold), and crosses then unless one holds
// it back. A stream that cannot be read as NATS protocol, as one with a message line messageLine
<<<<<<< 08497491
// refuses, crosses as it is read from there on. A server's stream to the client is read the same
// way (server), with a MSG or an HMSG line, which it reads with serverMessageLine, in place of a PUB
// or an HPUB line. Each operation read whole is handed to operation, where a recorder is set.
type clientOperations struct {
	// server says the stream is the server's to the client.
=======
// refuses, crosses as it is read from there on. Whatever the Withholds in force, it hands pulled
// each pull request it reads, a PUB or an HPUB on a subject that begins with pullRequestSubjects,
// once its message is whole, and subscribed the sid and the subject of each SUB line once the line
// is whole (Traffic).
// With server set it reads MSG and HMSG lines with serverMessageLine instead, so a
// WithholdPublishAck can hold a whole server reply; pull and subscription tracking is client-only.
type clientOperations struct {
	// server says this is the server's stream to the client rather than the client's to the server.
>>>>>>> a8d93af09412a9e7fa26ce09eddbb918125ff798
	server bool
	// record is given the subject of each message line of a client's stream as the line is read
	// whole, or is nil when nothing records them (ProxyRecordSubjects).
	record func(subject string)
	// operation is given each operation of the stream once it is read whole: its control line,
	// and after a message line the message's headers and payload, or nil after any other line.
	// It is nil when nothing records them (WithOperationRecorder). whole is the control line read
	// for it so far, and recorded the message read for it so far, from its control line on, whose
	// first recordedLine bytes are that line; recorded is nil while no message is being read.
	operation    func(line, message []byte)
	whole        []byte
	recorded     []byte
	recordedLine int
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
	// message is the message kept for the Withholds, from its control line on, or nil while none
	// is kept; subject is where its subject lies in it and body where its headers and payload start.
	message []byte
	subject [2]int
	body    int
	// broken says the stream cannot be read as NATS protocol.
	broken bool
	// pulled takes each pull request once its message is whole, and pull is the pull request whose
	// message is being read, or nil.
	pulled func(PullRequest)
	pull   *PullRequest
	// sub is the control line read so far while it can be a SUB line, and notSub says the line
	// being read cannot be one; subscribed takes the sid and the subject of each SUB line.
	sub        []byte
	notSub     bool
	subscribed func(sid, subject []byte)
}

// split reads data, the stream's next bytes, under withholds, the Withholds in force, and returns
// what of it crosses now, in order: all of it but what is kept for the Withholds and what one of
// them holds back, which it holds with queue, the write queue of the stream's connection, for its
// Release. Before it offers the Withholds a whole message, it queues what of data crossed ahead of
// that message as a chunk of its own, due at due as the reader queues the rest, so a Release that
// runs once a Withhold holds the message, while split still reads, queues the held publish after
// those bytes, as the client sent them.
func (s *clientOperations) split(data []byte, withholds []*Withheld, queue *relayQueue, due time.Time) []byte {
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
		if s.recorded != nil {
			s.recorded = append(s.recorded, data[:taken]...)
		}
		s.payload -= taken
		data = data[taken:]
<<<<<<< 08497491
		if s.payload == 0 && s.recorded != nil {
			s.operation(s.recorded[:s.recordedLine], s.recorded[s.recordedLine:len(s.recorded)-len("\r\n")])
			s.recorded = nil
=======
		if s.payload == 0 && s.pull != nil {
			s.pulled(*s.pull)
			s.pull = nil
>>>>>>> a8d93af09412a9e7fa26ce09eddbb918125ff798
		}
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

// readLine reads piece, the next bytes of the control line being read, which ends it when it ends
// in an LF, and returns out with what of the line crosses now appended. A line that cannot be a
// message line is known by its first bytes and crosses from there as it is read, unkept. A message
// line is kept back while a Withhold is in force and none of it has crossed; once whole, it is kept
// with the message after it when a Withhold is in force on its subject, and crosses otherwise. A
// SUB line is copied aside as it crosses, and handed to subscribed once whole.
func (s *clientOperations) readLine(out, piece []byte, withholds []*Withheld) []byte {
	before := len(s.line)
	if !s.skip {
		var message bool
		if s.server {
			message = mayBeLineOf(s.line, piece, "MSG", "HMSG")
		} else {
			message = mayBeLineOf(s.line, piece, "PUB", "HPUB")
		}
		if message {
			s.line = append(s.line, piece...)
			s.broken = len(s.line) > maxControlLine
		} else {
			s.skip = true
		}
	}
<<<<<<< 08497491
	if s.operation != nil {
		s.whole = append(s.whole, piece...)
		s.broken = s.broken || len(s.whole) > maxControlLine
=======
	if !s.server && !s.notSub {
		if mayBeLineOf(s.sub, piece, "SUB") && len(s.sub)+len(piece) <= maxControlLine {
			s.sub = append(s.sub, piece...)
		} else {
			s.sub, s.notSub = s.sub[:0], true
		}
>>>>>>> a8d93af09412a9e7fa26ce09eddbb918125ff798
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
	if !s.server && !s.notSub {
		if sid, subject, ok := subscription(s.sub); ok {
			s.subscribed(sid, subject)
		}
	}
	s.sub, s.notSub = s.sub[:0], false
	if !s.skip {
		var (
			subject, reply [2]int
			size           int
			err            error
		)
		if s.server {
			subject, size, err = serverMessageLine(s.line)
		} else {
			subject, reply, size, err = messageLine(s.line)
		}
		if err != nil {
			s.broken = true
			if kept {
				out = append(out, s.line...)
			}
			return out
		}
		if s.record != nil {
			s.record(string(s.line[subject[0]:subject[1]]))
		}
		s.payload = size + len("\r\n")
<<<<<<< 08497491
		if s.operation != nil {
			s.recorded = append(make([]byte, 0, len(s.whole)+min(s.payload, proxyReadBuffer)), s.whole...)
			s.recordedLine = len(s.whole)
=======
		if name := s.line[subject[0]:subject[1]]; !s.server && bytes.HasPrefix(name, []byte(pullRequestSubjects)) {
			s.pull = &PullRequest{Subject: string(name), Inbox: string(s.line[reply[0]:reply[1]])}
>>>>>>> a8d93af09412a9e7fa26ce09eddbb918125ff798
		}
		switch {
		case !kept:
		case slices.ContainsFunc(withholds, func(w *Withheld) bool { return w.subject == "" || w.subject == string(s.line[subject[0]:subject[1]]) }):
			s.message = append(make([]byte, 0, len(s.line)+min(s.payload, proxyReadBuffer)), s.line...)
			s.subject, s.body = subject, len(s.line)
		default:
			out = append(out, s.line...)
		}
	} else if s.operation != nil {
		s.operation(bytes.Clone(s.whole), nil)
	}
	s.line, s.skip, s.passed, s.whole = s.line[:0], false, false, s.whole[:0]
	return out
}

// withhold offers the message just kept whole to withholds, in the order they were made, and
// reports whether one of them held it back, with queue for its Release.
func (s *clientOperations) withhold(withholds []*Withheld, queue *relayQueue) bool {
	subject := s.message[s.subject[0]:s.subject[1]]
	body := s.message[s.body : len(s.message)-len("\r\n")]
	for _, w := range withholds {
		if w.ackStream != "" {
			var ack struct {
				Stream   string `json:"stream"`
				Sequence uint64 `json:"seq"`
			}
			if json.Unmarshal(body, &ack) != nil || ack.Stream != w.ackStream || ack.Sequence != w.ackSequence {
				continue
			}
		}
		if (w.subject == "" || w.subject == string(subject)) && bytes.Contains(body, w.contains) && w.hold(queue, s.message) {
			return true
		}
	}
	return false
}

// mayBeLineOf reports whether a control line, of which kept is what was kept so far and next the
// bytes read after it, can be a line of one of the operations names: readLine asks it of PUB and
// HPUB from a client or MSG and HMSG from the server, the operations a Withhold holds back, and of
// SUB from a client. The line's first bytes tell, and only those are read: mayBeOperation reads no
// more of a line than a name and the byte after it, so head holds as much as HPUB or HMSG needs.
func mayBeLineOf(kept, next []byte, names ...string) bool {
	var head [len("HPUB ")]byte
	n := copy(head[:], kept)
	n += copy(head[n:], next)
	for _, name := range names {
		if mayBeOperation(head[:n], name) {
			return true
		}
	}
	return false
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

// messageLine is the package's one reading of a client's message line. It reads line, a whole PUB
// or HPUB line, LF included, as nats-server v2.15.1 does. The server's parser (PUB_ARG and
// HPUB_ARG, server/parser.go) takes the LF off the line and, once a CR has come among the
// arguments after their first byte, the byte before the LF too, the CR of a line that ends in a
// CRLF; processPub and processHeaderPub (server/client.go) split the rest on spaces and tabs
// alone, so a CR left in it is a byte of its field. A line with a CR among its arguments before
// its ending is read as the server reads it in one read, since split across reads the server can
// read it otherwise. The line's first field names its operation, in any case, as the server reads
// an operation. It returns where the line's subject lies in it, where its reply subject lies (the
// field after the subject of a PUB line of four fields or of an HPUB line of five), zero for a
// line that names none, and how many bytes its message holds before the message's CRLF, an HPUB's
// headers and payload together, or an error, which quotes line, that says why the line is not of
// a form the server accepts: PUB <subject> [reply-to] <#bytes> or HPUB <subject> [reply-to]
// <#header bytes> <#total bytes>, each size a messageSize and an HPUB's header bytes no more than
// its total. A limit of the connection, such as its largest payload, is the server's to judge.
func messageLine(line []byte) (subject, reply [2]int, size int, err error) {
	end := len(line)
	if end > 0 && line[end-1] == '\n' {
		end--
	}
	// fields holds where each of the line's first fields lies, as many as a message line has at
	// most, and count is how many fields the line has, for the error that names a line with more.
	var fields [5][2]int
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
	// A line of no field has an empty first field, which names neither operation.
	operation := line[fields[0][0]:fields[0][1]]
	hpub := isOperation(operation, "HPUB")
	switch {
	case hpub:
		if count != 4 && count != 5 {
			return subject, reply, 0, fmt.Errorf("an HPUB line has %d arguments: %q", count-1, line)
		}
	case isOperation(operation, "PUB"):
		if count != 3 && count != 4 {
			return subject, reply, 0, fmt.Errorf("a PUB line has %d arguments: %q", count-1, line)
		}
	default:
		return subject, reply, 0, fmt.Errorf("a client's message line names neither PUB nor HPUB: %q", line)
	}
	last := fields[count-1]
	size, ok := messageSize(line[last[0]:last[1]])
	if !ok {
		return subject, reply, 0, fmt.Errorf("a message line's size is not a count of bytes: %q", line)
	}
	if hpub {
		field := fields[count-2]
		headers, valid := messageSize(line[field[0]:field[1]])
		if !valid {
			return subject, reply, 0, fmt.Errorf("an HPUB line's header size is not a count of bytes: %q", line)
		}
		if headers > size {
			return subject, reply, 0, fmt.Errorf("an HPUB line's %d header bytes are more than its %d bytes in all: %q", headers, size, line)
		}
	}
	if hpub && count == 5 || !hpub && count == 4 {
		reply = fields[2]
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

// subscription reads line, a client's whole SUB line, LF included, as nats-server v2.15.1 reads
// one (parseSub and splitArg, server/client.go): SUB <subject> [queue group] <sid>, its fields split
// on spaces, tabs, CRs and LFs. It returns the subscription's sid and subject, and false for a
// line of another form, which the server refuses.
func subscription(line []byte) (sid, subject []byte, ok bool) {
	fields := bytes.FieldsFunc(line, func(r rune) bool { return r == ' ' || r == '\t' || r == '\r' || r == '\n' })
	if (len(fields) != 3 && len(fields) != 4) || !isOperation(fields[0], "SUB") {
		return nil, nil, false
	}
	return fields[len(fields)-1], fields[1], true
}

// streamDelivery reads line, a whole control line of a server's stream to a client, split as
// payloadAfter splits it, and returns the sid and the reply subject of a MSG or an HMSG whose
// reply begins with ackSubjects, a stream message a consumer delivered, and true. A status or a
// heartbeat carries no reply: it, and every other line, returns false.
func streamDelivery(line []byte) (sid, reply []byte, ok bool) {
	fields := bytes.Fields(line)
	// MSG <subject> <sid> <reply-to> <#bytes>, or HMSG <subject> <sid> <reply-to> <#header bytes>
	// <#total bytes>.
	replied := (len(fields) == 5 && isOperation(fields[0], "MSG")) || (len(fields) == 6 && isOperation(fields[0], "HMSG"))
	if !replied || !bytes.HasPrefix(fields[3], []byte(ackSubjects)) {
		return nil, nil, false
	}
	return fields[2], fields[3], true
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

// serverMessageLine reads MSG/HMSG framing, including its subscription ID.
func serverMessageLine(line []byte) (subject [2]int, size int, err error) {
	fields := bytes.Fields(line)
	if len(fields) < 4 || (!bytes.Equal(fields[0], []byte("MSG")) && !bytes.Equal(fields[0], []byte("HMSG"))) {
		return subject, 0, fmt.Errorf("not a server message: %q", line)
	}
	size, ok := messageSize(fields[len(fields)-1])
	if !ok {
		return subject, 0, fmt.Errorf("not a server message size: %q", line)
	}
	start := bytes.Index(line, fields[1])
	return [2]int{start, start + len(fields[1])}, size, nil
}

// proxyOperation is the operation WithOperationRecorder hands over for line, a whole control line
// that direction's side sent on the proxy's connection numbered connection, and message, the
// headers and payload after a message line, or false for an operation it leaves out. The stream's
// reader framed both (clientOperations), so line holds as many fields as its operation's form says
// and message as many bytes as its sizes say; a line of another form is left out.
func proxyOperation(connection int, direction ProxyDirection, line, message []byte) (ProxyOperation, bool) {
	line = bytes.TrimRight(line, "\r\n")
	name, rest := line, []byte(nil)
	if i := bytes.IndexAny(line, " \t"); i >= 0 {
		name, rest = line[:i], line[i+1:]
	}
	operation := ProxyOperation{Connection: connection, Direction: direction, Verb: strings.ToUpper(string(name))}
	fields := bytes.Fields(rest)
	field := func(i int) string { return string(fields[i]) }
	switch fromClient := direction == FromClient; {
	case fromClient && operation.Verb == "CONNECT":
		operation.Payload = bytes.TrimSpace(rest)
	case fromClient && operation.Verb == "SUB" && (len(fields) == 2 || len(fields) == 3):
		operation.Subject, operation.SID = field(0), field(len(fields)-1)
		if len(fields) == 3 {
			operation.Queue = field(1)
		}
	case fromClient && operation.Verb == "UNSUB" && (len(fields) == 1 || len(fields) == 2):
		operation.SID = field(0)
		if len(fields) == 2 {
			operation.Max = field(1)
		}
	case fromClient && operation.Verb == "PUB" && (len(fields) == 2 || len(fields) == 3):
		operation.Subject, operation.Payload = field(0), message
		if len(fields) == 3 {
			operation.Reply = field(1)
		}
	case fromClient && operation.Verb == "HPUB" && (len(fields) == 3 || len(fields) == 4):
		operation.Subject = field(0)
		if len(fields) == 4 {
			operation.Reply = field(1)
		}
		return withHeader(operation, fields[len(fields)-2], message)
	case !fromClient && operation.Verb == "MSG" && (len(fields) == 3 || len(fields) == 4):
		operation.Subject, operation.SID, operation.Payload = field(0), field(1), message
		if len(fields) == 4 {
			operation.Reply = field(2)
		}
	case !fromClient && operation.Verb == "HMSG" && (len(fields) == 4 || len(fields) == 5):
		operation.Subject, operation.SID = field(0), field(1)
		if len(fields) == 5 {
			operation.Reply = field(2)
		}
		return withHeader(operation, fields[len(fields)-2], message)
	default:
		return operation, false
	}
	return operation, true
}

// withHeader is operation, an HPUB or an HMSG, with message split into its header block, as many
// bytes as size says, and its payload, or false where size is no count of bytes within message.
func withHeader(operation ProxyOperation, size, message []byte) (ProxyOperation, bool) {
	header, ok := messageSize(size)
	if !ok || header > len(message) {
		return operation, false
	}
	operation.Header, operation.Payload = message[:header], message[header:]
	return operation, true
}
