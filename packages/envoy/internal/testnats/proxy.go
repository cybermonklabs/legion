//go:build unix

package testnats

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"net/url"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/testport"
)

// Proxy relays a client's TCP connections to a NATS server, so a test can take one client off
// NATS while every other client keeps its own connection: Cut drops it, as a network that ends a
// connection does, RefuseConnects drops it and answers each of its reconnects with the server's
// refusal of its credential, as a server that refuses the credential does, and Freeze silences it,
// as a network that drops packets does, and Restore ends each. Withhold holds back the publishes a
// test names while every other operation crosses, as a
// network that delays one message does, until the Withheld's Release, and LoseAnswers drops the
// server's answers to the requests a test names, as a network that loses those replies does.
// StaleAnswers and NoMessageAnswers put an answer the test chooses in place of the server's answer
// to the reads a test names, as a deposed stream leader or a store that fails a load answers them,
// and RecordAnswers keeps the server's answers, so a test can hand one back later as stale.
// KeepServerEnds keeps the server's end of a connection whose client goes, as a TCP proxy or load
// balancer that has not seen the client go does, and Traffic is what the proxy read of the
// operations it relays: the clients' JetStream pull requests, and the stream messages the server
// sent to an end it kept. A Proxy started with ProxyLatency adds a round trip's delay to
// everything it relays, as the route to a remote NATS hub does, and SetLatency changes that delay
// while the proxy runs; one started with
// ProxyRate moves no faster than its rate, as a slow link does. Both run on the proxy's clock
// (ProxyClock). One started with ProxyRecordSubjects keeps the subject of every publish its clients
// send, which TakeSubjects hands over, and RecordPublishes keeps the subject and the header block
// of each publish under a prefix.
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
	// smallClientWindow is set by ProxySmallClientWindow: the proxy's sockets from its clients
	// receive into a buffer of smallBuffer bytes.
	smallClientWindow bool

	mu sync.Mutex
	// delay is half the round trip ProxyLatency or SetLatency set: each chunk read is held for it
	// (relaying).
	delay time.Duration
	// conns are the open ends of every connection the proxy is relaying: both, or the server's alone
	// where KeepServerEnds kept it (keepServerEnd).
	conns map[net.Conn]struct{}
	// cut is set from Cut until Restore: every connection is closed as it is accepted.
	cut bool
	// refusing is set from RefuseConnects until Restore: every connection accepted meanwhile is
	// refused at its CONNECT (refuse), and none is relayed.
	refusing bool
	// accepted counts the client connections the listener took (accept), refusedWhileCut those
	// the proxy closed because it was cut as it took them or their server's end, each one dial the
	// network refused, and acceptedRefusing those it took while refusing. Relayed is the first less
	// the other two.
	accepted         int
	refusedWhileCut  int
	acceptedRefusing int
	// refusedConnects counts each CONNECT the proxy answered with the server's refusal of a
	// credential, by the client name the CONNECT carries (RefusedConnects).
	refusedConnects map[string]int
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

// ProxySmallClientWindow gives the proxy's sockets from its clients a receive buffer of smallBuffer
// bytes, on the proxy's listener before any client dials and again on each socket the proxy
// accepts. On Linux an accepted socket takes the listener's size, so the first window the proxy
// offers a client is already that small (a TCP receiver does not take back a window it has
// offered). gVisor gives an accepted socket its default size (1 MiB) whatever the listener's, so
// there only the accept's setting holds, and the first window is the default's, about 64 KiB.
// Once the proxy stops reading a client (Freeze), that client can put no more than the proxy's
// receive buffer past the proxy's last read, besides what its own send buffer holds (FreezeWrite).
func ProxySmallClientWindow() ProxyOption {
	return func(p *Proxy) { p.smallClientWindow = true }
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
		listener:        listener,
		target:          server.Host,
		url:             proxied.String(),
		clock:           clock.Real(),
		ctx:             ctx,
		stop:            stop,
		conns:           map[net.Conn]struct{}{},
		atGate:          map[string]bool{},
		changed:         make(chan struct{}),
		refusedConnects: map[string]int{},
	}
	for _, option := range options {
		option(p)
	}
	if p.smallClientWindow {
		if err := setSmallBuffer(listener.(syscall.Conn), syscall.SO_RCVBUF); err != nil {
			_ = listener.Close()
			t.Fatalf("give the NATS proxy's listener a %d-byte receive buffer: %v", smallBuffer, err)
		}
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

// RecordPublishes keeps the subject and the header block of each PUB and HPUB a client sends
// through the proxy on a subject that begins with prefix, from the call on, in the order the proxy
// reads them, for Publishes: what a test reads to hold that a process sent each publish under the
// prefix with the headers it should, and none it should not. It holds nothing back, and keeps a
// publish whatever a Withhold does with it.
func (p *Proxy) RecordPublishes(prefix string) *RecordedPublishes {
	r := &RecordedPublishes{prefix: []byte(prefix)}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.withholds = append(slices.Clip(p.withholds), &Withheld{proxy: p, publishes: r})
	return r
}

// RecordedPublishes is a RecordPublishes in force.
type RecordedPublishes struct {
	// prefix is what the subject of each publish it keeps begins with.
	prefix []byte

	mu sync.Mutex
	// publishes are the publishes kept so far, in the order the proxy read them.
	publishes []Publish
}

// Publish is a publish a client sent through the proxy: its subject, and its header block as the
// client sent it, from NATS/1.0 to the blank line that ends it, or nil for a PUB, which has none.
type Publish struct {
	Subject string
	Header  []byte
}

// Publishes returns a copy of each publish kept so far, in the order the proxy read them.
func (r *RecordedPublishes) Publishes() []Publish {
	r.mu.Lock()
	defer r.mu.Unlock()
	publishes := make([]Publish, len(r.publishes))
	for i, publish := range r.publishes {
		publishes[i] = Publish{Subject: publish.Subject, Header: bytes.Clone(publish.Header)}
	}
	return publishes
}

// keep keeps a publish on subject whose header block is header, empty for a PUB's.
func (r *RecordedPublishes) keep(subject, header []byte) {
	publish := Publish{Subject: string(subject)}
	if len(header) > 0 {
		publish.Header = bytes.Clone(header)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.publishes = append(r.publishes, publish)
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
	p.closeRelayedLocked()
}

// RefuseConnects closes every connection the proxy is relaying, as Cut does, and until Restore
// relays none it accepts: it passes the server's INFO on to the client, answers the client's
// CONNECT with nats-server's refusal of a credential, -ERR 'Authorization Violation', in place of
// the server's answer, and closes the connection, as the server closes one whose credential it
// refuses. A client through it so reads each reconnect as refused at connect, as a writer hold
// refuses an ordinary writer's credential; RefusedConnects counts each refusal.
func (p *Proxy) RefuseConnects() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.refusing = true
	p.closeRelayedLocked()
}

// RefusedConnects is how many CONNECTs the proxy has refused (RefuseConnects), by the client name
// each carried, "" for one that carried none.
func (p *Proxy) RefusedConnects() map[string]int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return maps.Clone(p.refusedConnects)
}

// closeRelayedLocked closes every connection the proxy is relaying. The caller holds p.mu.
func (p *Proxy) closeRelayedLocked() {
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

// Restore ends a Cut, a RefuseConnects, a Freeze and a FreezeServerReplies: the proxy accepts and
// relays connections again, the bytes a freeze held move on, and server replies resume.
func (p *Proxy) Restore() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.cut, p.refusing = false, false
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

// LoseAnswers lets each publish a client sends through the proxy on subject whose message contains
// contains reach the server, drops the server's answer to each of the next n, the message the
// server sends to the publish's reply subject, as a network that loses that one reply does, and
// holds back the answer to each later one for late, none where late is 0: the server acts on each
// request, and its client hears late or never. The answer to a pull of a consumer is the first
// message the consumer delivers to it, or the status that ends it with none. A publish with no
// reply subject is not counted. Lost says when the nth answer is dropped. Nothing releases a
// dropped answer.
func (p *Proxy) LoseAnswers(subject, contains string, n int, late time.Duration) *LostAnswers {
	return p.answers(subject, contains, &LostAnswers{proxy: p, left: n, n: n, late: late, lost: make(chan struct{})})
}

// SlowAnswers lets each publish a client sends through the proxy on subject whose message contains
// contains reach the server, holds back the server's answer to each of the next n for after and
// then passes it on, and passes the answer to each later one at once. Lost says when the nth held
// answer is passed on.
func (p *Proxy) SlowAnswers(subject, contains string, n int, after time.Duration) *LostAnswers {
	return p.answers(subject, contains, &LostAnswers{proxy: p, left: n, n: n, late: after, slow: true, lost: make(chan struct{})})
}

// answers puts l in force on the publishes on subject whose message contains contains.
func (p *Proxy) answers(subject, contains string, l *LostAnswers) *LostAnswers {
	if l.n == 0 {
		close(l.lost)
	}
	p.matchAnswers(subject, contains, l)
	return l
}

// matchAnswers puts taker in force on the publishes on subject whose message contains contains,
// and returns the Withheld that matches them.
func (p *Proxy) matchAnswers(subject, contains string, taker answerTaker) *Withheld {
	w := &Withheld{proxy: p, subject: subject, contains: []byte(contains), held: make(chan struct{}), takes: taker}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.withholds = append(slices.Clip(p.withholds), w)
	return w
}

// answerTaker is what a LoseAnswers, a SlowAnswers, a StaleAnswers, a NoMessageAnswers or a
// RecordAnswers does with each publish it matches: it takes the publish's reply subject, where the
// server sends its answer, before the publish crosses to the server.
type answerTaker interface {
	take(reply string)
}

// awaitAnswer puts answer, the server's Withheld for the answer to one request, in force.
func (p *Proxy) awaitAnswer(answer *Withheld) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.replies = append(slices.Clip(p.replies), answer)
}

// LostAnswers is a LoseAnswers or a SlowAnswers in force.
type LostAnswers struct {
	proxy *Proxy
	// lost is closed once n answers are dropped, or held and passed on where slow; late is how
	// long each later answer is held, or each of the n where slow.
	lost chan struct{}
	n    int
	late time.Duration
	slow bool

	mu sync.Mutex
	// left is how many more publishes have their answers dropped or held, dropped how many answers
	// are dropped or held and passed on, and requests how many publishes it matched.
	left, dropped, requests int
}

// Lost is closed once the LoseAnswers has dropped its nth answer.
func (l *LostAnswers) Lost() <-chan struct{} { return l.lost }

// Requests is how many publishes the LoseAnswers has matched so far, each answered or not.
func (l *LostAnswers) Requests() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.requests
}

// take holds back the server's next message to reply, a matched publish's reply subject: for good
// while the LoseAnswers has answers left to drop, and for late after; for late while a SlowAnswers
// has answers left to hold, and not at all after.
func (l *LostAnswers) take(reply string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.requests++
	late := l.left == 0
	if late && (l.slow || l.late == 0) {
		return
	}
	if !late {
		l.left--
	}
	l.proxy.awaitAnswer(&Withheld{proxy: l.proxy, subject: reply, held: make(chan struct{}), answers: l, late: late || l.slow})
}

// hold takes answer out of the server's Withholds once it holds its message: it releases a late
// answer after late, and counts any other dropped, or a slow one once it is released.
func (l *LostAnswers) hold(answer *Withheld) {
	if answer.late {
		time.AfterFunc(l.late, func() {
			answer.Release()
			if l.slow {
				l.count()
			}
		})
		return
	}
	l.proxy.stopWithholding(answer)
	l.count()
}

// count counts one answer dropped, or held and passed on, and closes lost at the nth.
func (l *LostAnswers) count() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.dropped++
	if l.dropped == l.n {
		close(l.lost)
	}
}

// UntilReleased is the count that has a StaleAnswers or a NoMessageAnswers answer every request it
// matches, until its Release.
const UntilReleased = -1

// Answer is a message the server sent a client in answer to a request, as it crossed the wire: its
// header block, from its NATS/1.0 line to the blank line that ends it, empty for a message with no
// headers, and its payload. RecordAnswers keeps each answer it matches as one, and StaleAnswers
// sends one in place of the server's; a test can also make one, from a recorded one or anew.
type Answer struct {
	Header []byte
	Data   []byte
}

// StaleAnswers lets each publish a client sends through the proxy on subject whose message contains
// contains reach the server, and sends the client answer in place of the server's answer to each
// of the next n, or to every one until Release where n is UntilReleased: the server acts on each
// request, and its client hears answer, one the server gave earlier (RecordAnswers) or one the
// test makes, as a client of a deposed stream leader hears that leader's older store. The proxy
// sends answer on the subject and the subscription of the server's own answer, so the client takes
// it for that answer. A publish with no reply subject is not counted. Replaced says when the nth
// answer is replaced.
//
// A stream message get ($JS.API.STREAM.MSG.GET.<stream>, whose JSON request names seq,
// last_by_subj or next_by_subj), a direct get ($JS.API.DIRECT.GET.<stream>, or
// $JS.API.DIRECT.GET.<stream>.<subject> for the last message on subject) and a stream info
// ($JS.API.STREAM.INFO.<stream>) are publishes as any other: contains is matched against the
// request's bytes, so it names a JSON field as encoding/json writes it.
func (p *Proxy) StaleAnswers(subject, contains string, n int, answer Answer) *ReplacedAnswers {
	r := &ReplacedAnswers{proxy: p, answer: answer, n: n, left: n, replaced: make(chan struct{})}
	if n == 0 {
		close(r.replaced)
	}
	r.matcher = p.matchAnswers(subject, contains, r)
	return r
}

// NoMessageAnswers is StaleAnswers with the answer nats-server v2.15.4 gives a read that finds no
// message: to a stream message get, subject $JS.API.STREAM.MSG.GET.<stream>, the JetStream error
// 10037, "no message found", of code 404, and to a direct get, a subject that begins with
// $JS.API.DIRECT.GET., a message of the status header "NATS/1.0 404 Message Not Found" alone. The
// server gives each for a message its store does not hold and for any error loading one it does
// (jsMsgGetRequest, server/jetstream_api.go; getDirectRequest, server/stream.go), so it is what a
// deposed leader whose store lacks the message answers, and what a failed load answers. It fails t
// for a subject of any other request, which has no such answer.
func (p *Proxy) NoMessageAnswers(t testing.TB, subject, contains string, n int) *ReplacedAnswers {
	t.Helper()
	switch {
	case strings.HasPrefix(subject, messageGetSubjects):
		return p.StaleAnswers(subject, contains, n, noMessageFound)
	case strings.HasPrefix(subject, directGetSubjects):
		return p.StaleAnswers(subject, contains, n, messageNotFound)
	}
	t.Fatalf("NoMessageAnswers on %q: only a stream message get (%s<stream>) or a direct get (%s<stream>[.<subject>]) has a no-message answer", subject, messageGetSubjects, directGetSubjects)
	return nil
}

// RefuseRequests is StaleAnswers with a JetStream API refusal, the 503 error 10008 "JetStream system
// temporarily unavailable" that nats-server answers while it cannot act, sent in answer to every
// publish on subject whose message contains contains until Release: the server acts on each
// request, and its client hears it refused, as a client does whose read a stream's leader turns
// away.
func (p *Proxy) RefuseRequests(subject, contains string) *ReplacedAnswers {
	return p.StaleAnswers(subject, contains, UntilReleased, Answer{Data: []byte(`{"type":"io.nats.jetstream.api.v1.refused","error":{"code":503,"err_code":10008,"description":"JetStream system temporarily unavailable"}}`)})
}

// The subjects of the reads NoMessageAnswers answers, each followed by the stream's name.
const (
	messageGetSubjects = "$JS.API.STREAM.MSG.GET."
	directGetSubjects  = "$JS.API.DIRECT.GET."
)

// The answers of nats-server v2.15.4 to a read that finds no message (NoMessageAnswers):
// noMessageFound is the JSApiMsgGetResponse that jsMsgGetRequest sends, with no headers, carrying
// NewJSNoMessageFoundError, as encoding/json writes it; messageNotFound is the message of a status
// header alone that getDirectRequest sends.
var (
	noMessageFound  = Answer{Data: []byte(`{"type":"io.nats.jetstream.api.v1.stream_msg_get_response","error":{"code":404,"err_code":10037,"description":"no message found"}}`)}
	messageNotFound = Answer{Header: []byte("NATS/1.0 404 Message Not Found\r\n\r\n")}
)

// ReplacedAnswers is a StaleAnswers or a NoMessageAnswers in force.
type ReplacedAnswers struct {
	proxy *Proxy
	// matcher is the client's Withheld that takes the reply subject of each publish it matches,
	// answer is what the server's answer to each is replaced with, and replaced is closed once n
	// answers are replaced, or the first where n is UntilReleased.
	matcher  *Withheld
	answer   Answer
	n        int
	replaced chan struct{}

	mu sync.Mutex
	// left is how many more publishes have their answers replaced, UntilReleased for every one,
	// requests how many publishes it matched, and done how many answers it replaced; released
	// says Release has run, from which on it matches none.
	left, requests, done int
	released             bool
}

// Replaced is closed once the proxy has sent the chosen answer in place of the server's to the nth
// request matched, or to the first where n is UntilReleased.
func (r *ReplacedAnswers) Replaced() <-chan struct{} { return r.replaced }

// Requests is how many publishes it has matched so far, their answers replaced or not.
func (r *ReplacedAnswers) Requests() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.requests
}

// Release ends it: each publish the proxy reads after it is answered as the server answers it. A
// request the proxy read before it still gets the chosen answer. Release acts once however often
// it is called.
func (r *ReplacedAnswers) Release() {
	r.mu.Lock()
	r.released = true
	r.mu.Unlock()
	r.proxy.stopWithholding(r.matcher)
}

// take has the server's next message to reply, a matched publish's reply subject, replaced while
// the ReplacedAnswers has answers left to replace.
func (r *ReplacedAnswers) take(reply string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.released {
		return
	}
	r.requests++
	if r.left == 0 {
		return
	}
	if r.left > 0 {
		r.left--
	}
	r.proxy.awaitAnswer(&Withheld{proxy: r.proxy, subject: reply, replaces: r})
}

// instead takes answer, the server's Withheld that has met the answer it stands for (meet), out of
// force, counts that answer replaced, and returns the message to send in its place: line is the
// control line of the server's.
func (r *ReplacedAnswers) instead(answer *Withheld, line []byte) []byte {
	r.proxy.stopWithholding(answer)
	r.mu.Lock()
	r.done++
	if r.done == r.n || r.n == UntilReleased && r.done == 1 {
		close(r.replaced)
	}
	r.mu.Unlock()
	return r.answer.in(line)
}

// in returns the message the server would send with a's header and data on the subject and the
// subscription of line, a whole MSG or HMSG line the server sent (serverMessageLine): an HMSG
// where a has a header, else a MSG, with line's subject, sid and reply subject, where it has one.
func (a Answer) in(line []byte) []byte {
	// MSG <subject> <sid> [reply-to] <#bytes>, or HMSG <subject> <sid> [reply-to] <#header bytes>
	// <#total bytes>.
	fields := bytes.Fields(line)
	names := fields[1 : len(fields)-1]
	if bytes.Equal(fields[0], []byte("HMSG")) {
		names = names[:len(names)-1]
	}
	message := make([]byte, 0, len(line)+len(a.Header)+len(a.Data)+len("\r\n"))
	if len(a.Header) > 0 {
		message = append(message, "HMSG"...)
	} else {
		message = append(message, "MSG"...)
	}
	for _, name := range names {
		message = append(append(message, ' '), name...)
	}
	if len(a.Header) > 0 {
		message = fmt.Appendf(message, " %d", len(a.Header))
	}
	message = fmt.Appendf(message, " %d\r\n", len(a.Header)+len(a.Data))
	return append(append(append(message, a.Header...), a.Data...), "\r\n"...)
}

// RecordAnswers lets each publish a client sends through the proxy on subject whose message
// contains contains reach the server, and keeps, from the call on, the server's answer to each, the
// message the server sends to the publish's reply subject, which the proxy passes on unchanged:
// Answers hands them over, so a test can send one in place of a later answer (StaleAnswers). It
// keeps the server's answer also where a StaleAnswers or a NoMessageAnswers replaces it or a
// LoseAnswers drops it, so a test reads there what the server answered the request it received. A
// publish with no reply subject is not counted. The proxy keeps an answer before it passes it on,
// so once a client has its answer, Answers holds the server's.
func (p *Proxy) RecordAnswers(subject, contains string) *RecordedAnswers {
	r := &RecordedAnswers{proxy: p}
	p.matchAnswers(subject, contains, r)
	return r
}

// RecordedAnswers is a RecordAnswers in force.
type RecordedAnswers struct {
	proxy *Proxy

	mu sync.Mutex
	// answers are the answers kept so far, in the order the proxy read them.
	answers []Answer
}

// Answers returns a copy of each answer kept so far, in the order the proxy read them.
func (r *RecordedAnswers) Answers() []Answer {
	r.mu.Lock()
	defer r.mu.Unlock()
	answers := make([]Answer, len(r.answers))
	for i, answer := range r.answers {
		answers[i] = Answer{Header: bytes.Clone(answer.Header), Data: bytes.Clone(answer.Data)}
	}
	return answers
}

// take has the server's next message to reply, a matched publish's reply subject, kept.
func (r *RecordedAnswers) take(reply string) {
	r.proxy.awaitAnswer(&Withheld{proxy: r.proxy, subject: reply, records: r})
}

// keep takes answer, the server's Withheld that has met the answer it stands for (meet), out of
// force, and keeps that answer: header and data, which the proxy goes on reading.
func (r *RecordedAnswers) keep(answer *Withheld, header, data []byte) {
	r.proxy.stopWithholding(answer)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.answers = append(r.answers, Answer{Header: bytes.Clone(header), Data: bytes.Clone(data)})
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
	// takes is set on the client's Withheld of a LoseAnswers, a SlowAnswers, a StaleAnswers, a
	// NoMessageAnswers, a RecordAnswers or a RewriteAnswers, which holds nothing back and has takes
	// take the reply subject of each publish it matches. answers is set on the server's Withheld
	// that holds one of a LoseAnswers's answers, late where it releases it after the LoseAnswers's
	// late, else for good; replaces on the one that replaces one of a StaleAnswers's answers,
	// records on the one that keeps one of a RecordAnswers's, and rewrites on the one that passes
	// one of a RewriteAnswers's on rewritten. publishes is set on the client's Withheld of a
	// RecordPublishes, which holds nothing back and keeps each publish under its prefix.
	takes     answerTaker
	answers   *LostAnswers
	late      bool
	replaces  *ReplacedAnswers
	records   *RecordedAnswers
	rewrites  *RewrittenAnswers
	stream    *streamReplacement
	publishes *RecordedPublishes
	// held is closed at the first publish held back.
	held chan struct{}

	mu sync.Mutex
	// released is set by Release, or for the Withheld of one answer once it meets it (meet), from
	// which on nothing is held back, replaced or kept.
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

// on reports whether w is in force on a message on subject, which reaches the client's
// subscription to where it is the server's: one on a subject under its prefix for a
// RecordPublishes, else every message where w names no subject, and one on the subject it names or
// reaching it.
func (w *Withheld) on(subject []byte, to string) bool {
	if w.publishes != nil {
		return bytes.HasPrefix(subject, w.publishes.prefix)
	}
	return w.subject == "" || w.subject == string(subject) || w.subject == to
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

// meet reports true the first time w, the server's Withheld for one answer of a StaleAnswers or a
// RecordAnswers, meets a message to its reply subject, and false after: the reads it stands for, a
// stream message get, a direct get of one message and a stream info, each have one answer.
func (w *Withheld) meet() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.released {
		return false
	}
	w.released = true
	return true
}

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
// on c names the subscription it reached (recordKept), and a Withheld judges a server's message on
// c by it too (subscriptionOf).
func (p *Proxy) recordSubscription(c *proxyConn, sid, subject []byte) {
	p.mu.Lock()
	defer p.mu.Unlock()
	c.subscriptions[string(sid)] = string(subject)
}

// subscriptionOf is the subject of c's client's subscription sid, "" for one the proxy never read.
func (p *Proxy) subscriptionOf(c *proxyConn, sid []byte) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return c.subscriptions[string(sid)]
}

// recorded closes the channel Traffic hands out, at each record, and makes the next one. The
// caller holds p.mu.
func (p *Proxy) recorded() {
	close(p.changed)
	p.changed = make(chan struct{})
}

// serve relays each connection the proxy accepts until it closes, and numbers them in the order it
// accepts them, from 1 (PullRequest.Conn). With ProxySmallClientWindow it gives each accepted socket
// a receive buffer of smallBuffer bytes again, and closes one whose buffer it cannot set, so its
// client sees the connection fail rather than a window larger than the option promises.
func (p *Proxy) serve() {
	for number := 1; ; number++ {
		client, err := p.listener.Accept()
		if err != nil {
			return
		}
		if p.smallClientWindow {
			if err := setSmallBuffer(client.(syscall.Conn), syscall.SO_RCVBUF); err != nil {
				_ = client.Close()
				continue
			}
		}
		go p.join(client, number)
	}
}

// join dials the server for client, the proxy's connection number, and relays the two into each
// other, or refuses client's CONNECT where the proxy took it while refusing connects (refuse), or
// closes client at once while the proxy is cut or when the dial fails.
func (p *Proxy) join(client net.Conn, number int) {
	refusing, tracked := p.accept(client)
	if !tracked {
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
	if refusing {
		p.refuse(client, server)
		return
	}
	c := &proxyConn{number: number, client: client, server: server, subscriptions: map[string]string{}}
	go p.relay(c, false)
	p.relay(c, true)
}

// accept counts client, a connection the listener took, and tracks it, under the one lock that
// also counts its refusal while the proxy is cut, so Relayed never reads a connection accepted and
// not yet refused. It reports whether the proxy refuses connects as it takes client, and whether
// it tracked client.
func (p *Proxy) accept(client net.Conn) (refusing, tracked bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.accepted++
	if !p.trackLocked(client) {
		return false, false
	}
	if p.refusing {
		p.acceptedRefusing++
	}
	return p.refusing, true
}

// authorizationViolation is nats-server's answer to a CONNECT whose credential it refuses, after
// which it closes the connection (authViolation's sendErr, server/client.go in v2.15.4).
const authorizationViolation = "-ERR 'Authorization Violation'\r\n"

// refuse passes the server's INFO on server, the server's end the proxy dialled for client while
// it refused connects, on to client, answers the client's CONNECT with authorizationViolation, which
// it counts by the client name the CONNECT carries, and closes both ends: the server reads nothing
// of the client. It reads the client's end until the client closes it, so no byte of the client's
// is left unread when the proxy closes its end, which would reset the connection under the answer.
func (p *Proxy) refuse(client, server net.Conn) {
	defer p.untrack(client, server)
	info, err := bufio.NewReader(server).ReadBytes('\n')
	if err != nil {
		return
	}
	if _, err := client.Write(info); err != nil {
		return
	}
	connect, err := bufio.NewReader(client).ReadBytes('\n')
	if err != nil || !mayBeOperation(connect, "CONNECT") {
		return
	}
	if _, err := io.WriteString(client, authorizationViolation); err != nil {
		return
	}
	var named struct {
		Name string `json:"name"`
	}
	_ = json.Unmarshal(bytes.TrimSpace(connect[len("CONNECT"):]), &named)
	p.mu.Lock()
	p.refusedConnects[named.Name]++
	p.mu.Unlock()
	if half, ok := client.(*net.TCPConn); ok {
		_ = half.CloseWrite()
	}
	_, _ = io.Copy(io.Discard, client)
}

// track records conn as relayed and reports true, or closes it and reports false while the proxy
// is cut or closed.
func (p *Proxy) track(conn net.Conn) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.trackLocked(conn)
}

// trackLocked is track for a caller that holds p.mu.
func (p *Proxy) trackLocked(conn net.Conn) bool {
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

// Relayed is how many of its clients' connections the proxy has relayed: every one it accepted,
// less each it refused while cut and each it took while refusing connects. A client's reconnects
// that a Cut or a RefuseConnects refuses count none, and its reconnect once restored counts one.
func (p *Proxy) Relayed() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.accepted - p.refusedWhileCut - p.acceptedRefusing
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
		operations.inbox = func(sid []byte) string { return p.subscriptionOf(c, sid) }
	} else {
		reader = src.RemoteAddr().String()
		operations.pulled = func(pull PullRequest) { p.recordPull(c, pull) }
		operations.subscribed = func(sid, subject []byte) { p.recordSubscription(c, sid, subject) }
		if p.recordSubjects {
			operations.record = p.recordSubject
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
				if served != nil {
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
// refuses, crosses as it is read from there on. Whatever the Withholds in force, it hands pulled
// each pull request it reads, a PUB or an HPUB on a subject that begins with pullRequestSubjects,
// once its message is whole, and subscribed the sid and the subject of each SUB line once the line
// is whole (Traffic).
// With server set it reads MSG and HMSG lines with serverMessageLine instead, so a
// WithholdPublishAck can hold a whole server reply, and a StaleAnswers replace one and a
// RecordAnswers keep one; pull and subscription tracking is client-only. A server's message is on
// the subject its line names and on the subject of the client's subscription its sid names
// (inbox), so the answer to a pull, a stream message under the subject the stream stored it on, is
// on the pull's reply subject too.
type clientOperations struct {
	// server says this is the server's stream to the client rather than the client's to the server.
	server bool
	// record is given the subject of each message line of a client's stream as the line is read
	// whole, or is nil when nothing records them (ProxyRecordSubjects).
	record func(subject string)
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
	// is kept; subject is where its subject lies in it, reply where a client's reply subject lies
	// (zero for none), body where its headers and payload start, headers how many bytes of the
	// message after body are its headers (zero for none), and to the subject of the client's
	// subscription a server's message reaches ("" for a client's).
	message []byte
	subject [2]int
	reply   [2]int
	body    int
	headers int
	to      string
	// inbox, on the server's stream, is the subject of the client's subscription of sid: a stream
	// message a consumer delivers names on the wire the subject the stream stored it on, not the
	// subject it is delivered to, such as a pull's reply subject.
	inbox func(sid []byte) string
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
// Release, with the answer a StaleAnswers sends in place of a server's message it replaces. Before
// it offers the Withholds a whole message, it queues what of data crossed ahead of that message as
// a chunk of its own, due at due as the reader queues the rest, so a Release that runs once a
// Withhold holds the message, while split still reads, queues the held publish after those bytes,
// as the client sent them.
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
		s.payload -= taken
		data = data[taken:]
		if s.payload == 0 && s.pull != nil {
			s.pulled(*s.pull)
			s.pull = nil
		}
		if s.payload == 0 && s.message != nil {
			// split runs on the reader, the queue's only closer, which closes it only once its
			// reads have ended, so the queue is open for this send.
			if len(out) > 0 {
				queue.chunks <- proxyChunk{data: out, due: due}
				out = make([]byte, 0, len(data))
			}
			out = append(out, s.withhold(withholds, queue)...)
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
	if !s.server && !s.notSub {
		if mayBeLineOf(s.sub, piece, "SUB") && len(s.sub)+len(piece) <= maxControlLine {
			s.sub = append(s.sub, piece...)
		} else {
			s.sub, s.notSub = s.sub[:0], true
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
	if !s.server && !s.notSub {
		if sid, subject, ok := subscription(s.sub); ok {
			s.subscribed(sid, subject)
		}
	}
	s.sub, s.notSub = s.sub[:0], false
	if !s.skip {
		var subject, reply [2]int
		var sid []byte
		var headers, size int
		var err error
		if s.server {
			subject, sid, headers, size, err = serverMessageLine(s.line)
		} else {
			subject, reply, headers, size, err = messageLine(s.line)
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
		if name := s.line[subject[0]:subject[1]]; !s.server && bytes.HasPrefix(name, []byte(pullRequestSubjects)) {
			s.pull = &PullRequest{Subject: string(name), Inbox: string(s.line[reply[0]:reply[1]])}
		}
		var to string
		if kept && s.server {
			to = s.inbox(sid)
		}
		switch {
		case !kept:
		case slices.ContainsFunc(withholds, func(w *Withheld) bool { return w.on(s.line[subject[0]:subject[1]], to) }):
			s.message = append(make([]byte, 0, len(s.line)+min(s.payload, proxyReadBuffer)), s.line...)
			s.subject, s.reply, s.headers, s.body, s.to = subject, reply, headers, len(s.line), to
		default:
			out = append(out, s.line...)
		}
	}
	s.line, s.skip, s.passed = s.line[:0], false, false
	return out
}

// withhold offers the message just kept whole to withholds, in the order they were made, and
// returns what of it crosses: the message, none where one of them held it back, with queue for its
// Release, the answer a StaleAnswers or a NoMessageAnswers sends in its place, or the answer a
// RewriteAnswers rewrote. The first that holds it back, replaces or rewrites it decides, and the
// Withholds after it judge it no more, but for the server's Withheld of a RecordAnswers, which
// keeps the server's answer whatever crosses, and the client's Withheld of a RecordPublishes,
// which keeps the publish whatever crosses. The client's Withheld of a LoseAnswers, a SlowAnswers,
// a StaleAnswers, a NoMessageAnswers, a RecordAnswers or a RewriteAnswers holds nothing back: it
// takes the reply subject of a publish it matches.
func (s *clientOperations) withhold(withholds []*Withheld, queue *relayQueue) []byte {
	subject := s.message[s.subject[0]:s.subject[1]]
	body := s.message[s.body : len(s.message)-len("\r\n")]
	crosses, decided := s.message, false
	for _, w := range withholds {
		if w.publishes != nil {
			if w.on(subject, s.to) {
				w.publishes.keep(subject, body[:s.headers])
			}
			continue
		}
		if decided && w.records == nil {
			continue
		}
		matches := w.on(subject, s.to) && bytes.Contains(body, w.contains)
		if w.takes != nil {
			if matches && s.reply[1] > s.reply[0] {
				w.takes.take(string(s.message[s.reply[0]:s.reply[1]]))
			}
			continue
		}
		if w.ackStream != "" {
			var ack struct {
				Stream   string `json:"stream"`
				Sequence uint64 `json:"seq"`
			}
			if json.Unmarshal(body, &ack) != nil || ack.Stream != w.ackStream || ack.Sequence != w.ackSequence {
				continue
			}
		}
		switch {
		case !matches:
		case w.records != nil:
			if w.meet() {
				w.records.keep(w, body[:s.headers], body[s.headers:])
			}
		case w.stream != nil:
			crosses, decided = w.stream.instead(w, s.message[:s.body], body[:s.headers]), true
		case w.replaces != nil:
			if w.meet() {
				crosses, decided = w.replaces.instead(w, s.message[:s.body]), true
			}
		case w.rewrites != nil:
			if w.meet() {
				crosses, decided = w.rewrites.instead(w, s.message[:s.body], body[:s.headers], body[s.headers:]), true
			}
		case w.hold(queue, s.message):
			if w.answers != nil {
				w.answers.hold(w)
			}
			crosses, decided = nil, true
		}
	}
	return crosses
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
// line that names none, how many bytes of its message are an HPUB's headers, none for a PUB, and
// how many bytes its message holds before the message's CRLF, an HPUB's headers and payload
// together, or an error, which quotes line, that says why the line is not of a form the server
// accepts: PUB <subject> [reply-to] <#bytes> or HPUB <subject> [reply-to] <#header bytes> <#total
// bytes>, each size a messageSize and an HPUB's header bytes no more than its total. A limit of
// the connection, such as its largest payload, is the server's to judge.
func messageLine(line []byte) (subject, reply [2]int, headers, size int, err error) {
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
			return subject, reply, 0, 0, fmt.Errorf("an HPUB line has %d arguments: %q", count-1, line)
		}
	case isOperation(operation, "PUB"):
		if count != 3 && count != 4 {
			return subject, reply, 0, 0, fmt.Errorf("a PUB line has %d arguments: %q", count-1, line)
		}
	default:
		return subject, reply, 0, 0, fmt.Errorf("a client's message line names neither PUB nor HPUB: %q", line)
	}
	last := fields[count-1]
	size, ok := messageSize(line[last[0]:last[1]])
	if !ok {
		return subject, reply, 0, 0, fmt.Errorf("a message line's size is not a count of bytes: %q", line)
	}
	if hpub {
		field := fields[count-2]
		if headers, ok = messageSize(line[field[0]:field[1]]); !ok {
			return subject, reply, 0, 0, fmt.Errorf("an HPUB line's header size is not a count of bytes: %q", line)
		}
		if headers > size {
			return subject, reply, 0, 0, fmt.Errorf("an HPUB line's %d header bytes are more than its %d bytes in all: %q", headers, size, line)
		}
	}
	if hpub && count == 5 || !hpub && count == 4 {
		reply = fields[2]
	}
	return fields[1], reply, headers, size, nil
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

// serverMessageLine reads line, a whole MSG or HMSG line the server sent, LF included: MSG <subject>
// <sid> [reply-to] <#bytes> or HMSG <subject> <sid> [reply-to] <#header bytes> <#total bytes>. It
// returns where the line's subject lies in it, its sid, how many bytes of its message are headers,
// none for a MSG, and how many bytes its message holds before the message's CRLF.
func serverMessageLine(line []byte) (subject [2]int, sid []byte, headers, size int, err error) {
	fields := bytes.Fields(line)
	hmsg := len(fields) >= 5 && bytes.Equal(fields[0], []byte("HMSG"))
	if len(fields) < 4 || !hmsg && !bytes.Equal(fields[0], []byte("MSG")) {
		return subject, nil, 0, 0, fmt.Errorf("not a server message: %q", line)
	}
	size, ok := messageSize(fields[len(fields)-1])
	if !ok {
		return subject, nil, 0, 0, fmt.Errorf("not a server message size: %q", line)
	}
	if hmsg {
		if headers, ok = messageSize(fields[len(fields)-2]); !ok || headers > size {
			return subject, nil, 0, 0, fmt.Errorf("not a server message's header size: %q", line)
		}
	}
	start := bytes.Index(line, fields[1])
	return [2]int{start, start + len(fields[1])}, fields[2], headers, size, nil
}
