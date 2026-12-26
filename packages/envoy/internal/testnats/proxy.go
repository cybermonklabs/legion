//go:build unix

package testnats

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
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

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/testport"
)

type Proxy struct {
	listener          net.Listener
	target            string
	url               string
	clock             clock.Clock
	ctx               context.Context
	stop              context.CancelFunc
	closing           sync.Once
	rate              int
	recordSubjects    bool
	smallClientWindow bool

	mu               sync.Mutex
	delay            time.Duration
	conns            map[net.Conn]struct{}
	cut              bool
	refusing         bool
	accepted         int
	refusedWhileCut  int
	acceptedRefusing int
	refusedConnects  map[string]int
	gate             chan struct{}
	serverGate       chan struct{}
	atGate           map[string]bool
	withholds        []*Withheld
	replies          []*Withheld
	subjects         []string
	keepServerEnds   bool
	announced        *announcedBuild
	pullRequests     []PullRequest
	keptDeliveries   []KeptDelivery
	changed          chan struct{}
}

type ProxyOption func(*Proxy)

func ProxyLatency(rtt time.Duration) ProxyOption {
	return func(p *Proxy) { p.delay = rtt / 2 }
}

func ProxyClock(c clock.Clock) ProxyOption {
	return func(p *Proxy) { p.clock = c }
}

func ProxyRate(bytesPerSecond int) ProxyOption {
	return func(p *Proxy) { p.rate = bytesPerSecond }
}

func ProxyRecordSubjects() ProxyOption {
	return func(p *Proxy) { p.recordSubjects = true }
}

func ProxySmallClientWindow() ProxyOption {
	return func(p *Proxy) { p.smallClientWindow = true }
}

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

func (p *Proxy) URL() string { return p.url }

func (p *Proxy) SetLatency(rtt time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.delay = rtt / 2
}

// An unconfigured recorder's empty result would falsely prove that nothing was published.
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

func (p *Proxy) recordSubject(subject string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.subjects = append(p.subjects, subject)
}

func (p *Proxy) RecordPublishes(prefix string) *RecordedPublishes {
	r := &RecordedPublishes{prefix: []byte(prefix), proxy: p}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.withholds = append(slices.Clip(p.withholds), &Withheld{proxy: p, publishes: r})
	return r
}

// RecordPublishEvidence records complete publishes and their paired replies under prefix.
func (p *Proxy) RecordPublishEvidence(prefix string) *RecordedPublishes {
	r := &RecordedPublishes{prefix: []byte(prefix), proxy: p, complete: true}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.withholds = append(slices.Clip(p.withholds), &Withheld{proxy: p, publishes: r})
	return r
}

// DropPublishes keeps each publish whose subject begins with prefix as RecordPublishes does, and
// drops it, so the server stores none of them and their senders read no answer, until Release.
func (p *Proxy) DropPublishes(prefix string) *RecordedPublishes {
	r := &RecordedPublishes{prefix: []byte(prefix), proxy: p, drop: true}
	r.rule = &Withheld{proxy: p, publishes: r}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.withholds = append(slices.Clip(p.withholds), r.rule)
	return r
}

type RecordedPublishes struct {
	proxy    *Proxy
	prefix   []byte
	drop     bool
	rule     *Withheld
	complete bool

	mu        sync.Mutex
	publishes []PublishEvidence
}

// Release stops DropPublishes' dropping; publishes it already dropped stay dropped.
func (r *RecordedPublishes) Release() {
	if r.rule != nil {
		r.rule.proxy.stopWithholding(r.rule)
	}
}

type Publish struct {
	Subject string
	Header  []byte
}

// PublishEvidence is one complete publish and its first observed response on the reply subject.
type PublishEvidence struct {
	Publish
	Data    []byte
	Reply   string
	At      time.Time
	Replies []Answer
	answers *RecordedAnswers
}

func (r *RecordedPublishes) Publishes() []Publish {
	r.mu.Lock()
	defer r.mu.Unlock()
	publishes := make([]Publish, len(r.publishes))
	for i, publish := range r.publishes {
		publishes[i] = Publish{Subject: publish.Subject, Header: bytes.Clone(publish.Header)}
	}
	return publishes
}

// Evidence returns byte-independent copies of the complete recorded publishes and replies.
func (r *RecordedPublishes) Evidence() []PublishEvidence {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]PublishEvidence, len(r.publishes))
	for i, publish := range r.publishes {
		out[i] = PublishEvidence{Publish: Publish{Subject: publish.Subject, Header: bytes.Clone(publish.Header)}, Data: bytes.Clone(publish.Data), Reply: publish.Reply, At: publish.At}
		if publish.answers != nil {
			out[i].Replies = publish.answers.Answers()
		}
	}
	return out
}

func (r *RecordedPublishes) keep(subject, header, data []byte, reply string) {
	publish := PublishEvidence{Publish: Publish{Subject: string(subject), Header: bytes.Clone(header)}}
	if r.complete {
		publish.Data, publish.Reply, publish.At = bytes.Clone(data), reply, time.Now()
		if reply != "" {
			publish.answers = &RecordedAnswers{proxy: r.proxy}
			publish.answers.take(reply)
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.publishes = append(r.publishes, publish)
}

func (p *Proxy) relaying(serverToClient bool) (time.Duration, []*Withheld) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if serverToClient {
		return p.delay, p.replies
	}
	return p.delay, p.withholds
}

func (p *Proxy) Cut() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.cut = true
	p.closeRelayedLocked()
}

func (p *Proxy) RefuseConnects() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.refusing = true
	p.closeRelayedLocked()
}

func (p *Proxy) RefusedConnects() map[string]int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return maps.Clone(p.refusedConnects)
}

func (p *Proxy) closeRelayedLocked() {
	for conn := range p.conns {
		_ = conn.Close()
	}
	clear(p.conns)
}

func (p *Proxy) Freeze() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.gate == nil {
		p.gate = make(chan struct{})
	}
}

func (p *Proxy) FreezeServerReplies() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.serverGate == nil {
		p.serverGate = make(chan struct{})
	}
}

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

func (p *Proxy) KeepServerEnds() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.keepServerEnds = true
}

func (p *Proxy) AnnounceBuild(version, gitCommit string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.announced = &announcedBuild{version: version, gitCommit: gitCommit}
}

// nats.go ignores git_commit, so a non-string value rejects the bus's build read without
// preventing the client from connecting.
func (p *Proxy) AnnounceUnreadableBuild() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.announced = &announcedBuild{unreadable: true}
}

type announcedBuild struct {
	version, gitCommit string
	unreadable         bool
}

func (a announcedBuild) rewrite(line []byte) []byte {
	body, ok := bytes.CutPrefix(bytes.TrimRight(line, "\r\n"), []byte("INFO "))
	if !ok {
		return line
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(body, &fields) != nil {
		return line
	}
	if a.unreadable {
		fields["git_commit"] = json.RawMessage("1234567")
	} else {
		for name, value := range map[string]string{"version": a.version, "git_commit": a.gitCommit} {
			if value == "" {
				delete(fields, name)
				continue
			}
			fields[name], _ = json.Marshal(value)
		}
	}
	rewritten, err := json.Marshal(fields)
	if err != nil {
		return line
	}
	return append(append([]byte("INFO "), rewritten...), "\r\n"...)
}

type serverFirstLine struct {
	announced announcedBuild
	line      []byte
}

func (f *serverFirstLine) add(read []byte) ([]byte, bool) {
	end := bytes.IndexByte(read, '\n')
	if end < 0 {
		f.line = append(f.line, read...)
		return nil, false
	}
	f.line = append(f.line, read[:end+1]...)
	return append(f.announced.rewrite(f.line), read[end+1:]...), true
}

func (p *Proxy) Withhold(subject, contains string) *Withheld {
	w := &Withheld{proxy: p, subject: subject, contains: []byte(contains), held: make(chan struct{})}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.withholds = append(slices.Clip(p.withholds), w)
	return w
}

func (p *Proxy) WithholdPublishAck(stream string, sequence uint64) *Withheld {
	w := &Withheld{proxy: p, ackStream: stream, ackSequence: sequence, held: make(chan struct{})}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.replies = append(slices.Clip(p.replies), w)
	return w
}

func (p *Proxy) LoseAnswers(subject, contains string, n int, late time.Duration) *LostAnswers {
	return p.answers(subject, contains, &LostAnswers{proxy: p, left: n, n: n, late: late, lost: make(chan struct{})})
}

func (p *Proxy) SlowAnswers(subject, contains string, n int, after time.Duration) *LostAnswers {
	return p.answers(subject, contains, &LostAnswers{proxy: p, left: n, n: n, late: after, slow: true, lost: make(chan struct{})})
}

func (p *Proxy) answers(subject, contains string, l *LostAnswers) *LostAnswers {
	if l.n == 0 {
		close(l.lost)
	}
	p.matchAnswers(subject, contains, l)
	return l
}

func (p *Proxy) matchAnswers(subject, contains string, taker answerTaker) *Withheld {
	w := &Withheld{proxy: p, subject: subject, contains: []byte(contains), held: make(chan struct{}), takes: taker}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.withholds = append(slices.Clip(p.withholds), w)
	return w
}

type answerTaker interface {
	take(reply string)
}

func (p *Proxy) awaitAnswer(answer *Withheld) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.replies = append(slices.Clip(p.replies), answer)
}

type LostAnswers struct {
	proxy *Proxy
	lost  chan struct{}
	n     int
	late  time.Duration
	slow  bool

	mu                      sync.Mutex
	left, dropped, requests int
}

func (l *LostAnswers) Lost() <-chan struct{} { return l.lost }

func (l *LostAnswers) Requests() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.requests
}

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

func (l *LostAnswers) count() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.dropped++
	if l.dropped == l.n {
		close(l.lost)
	}
}

const UntilReleased = -1

type Answer struct {
	Header []byte
	Data   []byte
}

func (p *Proxy) StaleAnswers(subject, contains string, n int, answer Answer) *ReplacedAnswers {
	r := &ReplacedAnswers{proxy: p, answer: answer, n: n, left: n, replaced: make(chan struct{})}
	if n == 0 {
		close(r.replaced)
	}
	r.matcher = p.matchAnswers(subject, contains, r)
	return r
}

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

func (p *Proxy) RefuseRequests(subject, contains string) *ReplacedAnswers {
	return p.StaleAnswers(subject, contains, UntilReleased, Answer{Data: []byte(`{"type":"io.nats.jetstream.api.v1.refused","error":{"code":503,"err_code":10008,"description":"JetStream system temporarily unavailable"}}`)})
}

const (
	messageGetSubjects = "$JS.API.STREAM.MSG.GET."
	directGetSubjects  = "$JS.API.DIRECT.GET."
)

var (
	noMessageFound  = Answer{Data: []byte(`{"type":"io.nats.jetstream.api.v1.stream_msg_get_response","error":{"code":404,"err_code":10037,"description":"no message found"}}`)}
	messageNotFound = Answer{Header: []byte("NATS/1.0 404 Message Not Found\r\n\r\n")}
)

type ReplacedAnswers struct {
	proxy    *Proxy
	matcher  *Withheld
	answer   Answer
	n        int
	replaced chan struct{}

	mu                   sync.Mutex
	left, requests, done int
	released             bool
}

func (r *ReplacedAnswers) Replaced() <-chan struct{} { return r.replaced }

func (r *ReplacedAnswers) Requests() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.requests
}

func (r *ReplacedAnswers) Release() {
	r.mu.Lock()
	r.released = true
	r.mu.Unlock()
	r.proxy.stopWithholding(r.matcher)
}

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

func (a Answer) in(line []byte) []byte {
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

func (p *Proxy) RecordAnswers(subject, contains string) *RecordedAnswers {
	r := &RecordedAnswers{proxy: p}
	p.matchAnswers(subject, contains, r)
	return r
}

type RecordedAnswers struct {
	proxy *Proxy

	mu      sync.Mutex
	answers []Answer
}

func (r *RecordedAnswers) Answers() []Answer {
	r.mu.Lock()
	defer r.mu.Unlock()
	answers := make([]Answer, len(r.answers))
	for i, answer := range r.answers {
		answers[i] = Answer{Header: bytes.Clone(answer.Header), Data: bytes.Clone(answer.Data)}
	}
	return answers
}

func (r *RecordedAnswers) take(reply string) {
	r.proxy.awaitAnswer(&Withheld{proxy: r.proxy, subject: reply, records: r})
}

func (r *RecordedAnswers) keep(answer *Withheld, header, data []byte) {
	r.proxy.stopWithholding(answer)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.answers = append(r.answers, Answer{Header: bytes.Clone(header), Data: bytes.Clone(data)})
}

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

type Withheld struct {
	proxy       *Proxy
	subject     string
	contains    []byte
	ackStream   string
	ackSequence uint64
	takes       answerTaker
	answers     *LostAnswers
	late        bool
	replaces    *ReplacedAnswers
	records     *RecordedAnswers
	rewrites    *RewrittenAnswers
	stream      *streamReplacement
	publishes   *RecordedPublishes
	held        chan struct{}

	mu       sync.Mutex
	released bool
	ops      []withheldOp
}

type withheldOp struct {
	queue *relayQueue
	data  []byte
}

func (w *Withheld) on(subject []byte, to string) bool {
	if w.publishes != nil {
		return bytes.HasPrefix(subject, w.publishes.prefix)
	}
	return w.subject == "" || w.subject == string(subject) || w.subject == to
}

func (w *Withheld) Held() <-chan struct{} { return w.held }

// PublishEvidence returns each currently held publish's complete subject, reply, raw header and body.
func (w *Withheld) PublishEvidence() ([]PublishEvidence, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []PublishEvidence
	for _, op := range w.ops {
		end := bytes.IndexByte(op.data, '\n') + 1
		if end == 0 {
			return nil, errors.New("held publish has no control line")
		}
		subject, reply, headers, size, err := messageLine(op.data[:end])
		if err != nil || headers > size || end+size+2 != len(op.data) || !bytes.HasSuffix(op.data, []byte("\r\n")) {
			return nil, errors.New("held publish has an invalid frame")
		}
		out = append(out, PublishEvidence{Publish: Publish{Subject: string(op.data[subject[0]:subject[1]]), Header: bytes.Clone(op.data[end : end+headers])},
			Reply: string(op.data[reply[0]:reply[1]]), Data: bytes.Clone(op.data[end+headers : end+size])})
	}
	return out, nil
}

func (w *Withheld) Release() {
	w.proxy.stopWithholding(w)
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.released {
		return
	}
	w.released = true
	for _, op := range w.ops {
		op.queue.put(op.data)
	}
	w.ops = nil
}

func (w *Withheld) Drop() {
	w.proxy.stopWithholding(w)
	w.mu.Lock()
	defer w.mu.Unlock()
	w.released = true
	w.ops = nil
}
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

func (w *Withheld) meet() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.released {
		return false
	}
	w.released = true
	return true
}

type Traffic struct {
	PullRequests   []PullRequest
	KeptDeliveries []KeptDelivery
	Changed        <-chan struct{}
}

type PullRequest struct {
	Conn    int
	Subject string
	Inbox   string
	At      time.Time
}

type KeptDelivery struct {
	Conn  int
	Inbox string
	Reply string
}

const (
	pullRequestSubjects = "$JS.API.CONSUMER.MSG.NEXT."
	ackSubjects         = "$JS.ACK."
)

func (p *Proxy) Traffic() Traffic {
	p.mu.Lock()
	defer p.mu.Unlock()
	return Traffic{PullRequests: slices.Clone(p.pullRequests), KeptDeliveries: slices.Clone(p.keptDeliveries), Changed: p.changed}
}

func (p *Proxy) recordPull(c *proxyConn, pull PullRequest) {
	pull.Conn, pull.At = c.number, p.clock.Now()
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pullRequests = append(p.pullRequests, pull)
	p.recorded()
}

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

func (p *Proxy) recordSubscription(c *proxyConn, sid, subject []byte) {
	p.mu.Lock()
	defer p.mu.Unlock()
	c.subscriptions[string(sid)] = string(subject)
}

func (p *Proxy) subscriptionOf(c *proxyConn, sid []byte) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return c.subscriptions[string(sid)]
}

func (p *Proxy) recorded() {
	close(p.changed)
	p.changed = make(chan struct{})
}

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
	c := &proxyConn{number: number, client: client, server: server, subscriptions: map[string]string{}, announced: p.announcement()}
	go p.relay(c, false)
	p.relay(c, true)
}

func (p *Proxy) announcement() *announcedBuild {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.announced
}

// Count acceptance and refusal under one lock so Relayed cannot count a refused connection.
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

const authorizationViolation = "-ERR 'Authorization Violation'\r\n"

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
func (p *Proxy) track(conn net.Conn) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.trackLocked(conn)
}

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

func (p *Proxy) refusedDials() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.refusedWhileCut
}

func (p *Proxy) Relayed() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.accepted - p.refusedWhileCut - p.acceptedRefusing
}

const proxyReadBuffer = 64 << 10

type proxyChunk struct {
	data []byte
	due  time.Time
}

type relayQueue struct {
	chunks chan proxyChunk
	mu     sync.Mutex
	closed bool
}

func (q *relayQueue) put(data []byte) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return
	}
	q.chunks <- proxyChunk{data: data}
}

func (q *relayQueue) close() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.closed = true
	close(q.chunks)
}

type proxyConn struct {
	number         int
	client, server net.Conn
	kept           bool
	subscriptions  map[string]string
	announced      *announcedBuild
}

func (p *Proxy) keepServerEnd(c *proxyConn) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if c.kept {
		return true
	}
	if _, open := p.conns[c.server]; !open || !p.keepServerEnds {
		return false
	}
	c.kept = true
	_ = c.client.Close()
	delete(p.conns, c.client)
	return true
}

func (p *Proxy) serverEndKept(c *proxyConn) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return c.kept
}

func (p *Proxy) relay(c *proxyConn, serverToClient bool) {
	dst, src := c.server, c.client
	if serverToClient {
		dst, src = c.client, c.server
	}
	queue := &relayQueue{chunks: make(chan proxyChunk, 4096)}
	var reader string
	operations := &clientOperations{server: serverToClient}
	var served *protocolStream
	var keptLine func(line []byte)
	var first *serverFirstLine
	if serverToClient {
		served = &protocolStream{fromServer: true}
		keptLine = func(line []byte) { p.recordKept(c, line) }
		operations.inbox = func(sid []byte) string { return p.subscriptionOf(c, sid) }
		if c.announced != nil {
			first = &serverFirstLine{announced: *c.announced}
		}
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
			received := buffer[:read]
			if first != nil && read > 0 {
				var whole bool
				if received, whole = first.add(received); whole {
					first = nil
				}
			}
			if len(received) > 0 {
				delay, withholds := p.relaying(serverToClient)
				var due time.Time
				if delay > 0 {
					due = p.clock.Now().Add(delay)
				}
				if served != nil {
					served.lines(received, keptLine)
				}
				data := operations.split(received, withholds, queue, due)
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
				if !serverToClient {
					p.keepServerEnd(c)
				}
				return
			}
		}
	}()
	whole := true
	for chunk := range queue.chunks {
		if serverToClient && p.serverEndKept(c) {
			continue
		}
		if !chunk.due.IsZero() {
			if err := p.clock.Sleep(p.ctx, chunk.due.Sub(p.clock.Now())); err != nil {
				whole = false
				break
			}
		}
		p.pass(serverToClient, "")
		if _, err := dst.Write(chunk.data); err != nil {
			if serverToClient && p.keepServerEnd(c) {
				continue
			}
			whole = false
			break
		}
	}
	if whole && !serverToClient && p.serverEndKept(c) {
		return
	}
	_ = src.Close()
	for range queue.chunks {
	}
	p.untrack(dst, src)
}

type clientOperations struct {
	server     bool
	record     func(subject string)
	line       []byte
	skip       bool
	passed     bool
	payload    int
	message    []byte
	subject    [2]int
	reply      [2]int
	body       int
	headers    int
	to         string
	inbox      func(sid []byte) string
	broken     bool
	pulled     func(PullRequest)
	pull       *PullRequest
	sub        []byte
	notSub     bool
	subscribed func(sid, subject []byte)
}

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

func (s *clientOperations) withhold(withholds []*Withheld, queue *relayQueue) []byte {
	subject := s.message[s.subject[0]:s.subject[1]]
	body := s.message[s.body : len(s.message)-len("\r\n")]
	crosses, decided := s.message, false
	for _, w := range withholds {
		if w.publishes != nil {
			if w.on(subject, s.to) {
				reply := string(s.message[s.reply[0]:s.reply[1]])
				w.publishes.keep(subject, body[:s.headers], body[s.headers:], reply)
				if w.publishes.drop {
					crosses, decided = nil, true
				}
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

func mayBeOperation(line []byte, name string) bool {
	for i := range min(len(line), len(name)) {
		if line[i]&^0x20 != name[i] {
			return false
		}
	}
	return len(line) <= len(name) || line[len(name)] == ' ' || line[len(name)] == '\t'
}

func messageLine(line []byte) (subject, reply [2]int, headers, size int, err error) {
	end := len(line)
	if end > 0 && line[end-1] == '\n' {
		end--
	}
	var fields [5][2]int
	count := 0
	for i := 0; i < end; {
		if blank(line[i]) {
			i++
			continue
		}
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

func isOperation(field []byte, name string) bool {
	return len(field) == len(name) && mayBeOperation(field, name)
}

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

func blank(b byte) bool { return b == ' ' || b == '\t' }

func subscription(line []byte) (sid, subject []byte, ok bool) {
	fields := bytes.FieldsFunc(line, func(r rune) bool { return r == ' ' || r == '\t' || r == '\r' || r == '\n' })
	if (len(fields) != 3 && len(fields) != 4) || !isOperation(fields[0], "SUB") {
		return nil, nil, false
	}
	return fields[len(fields)-1], fields[1], true
}

func streamDelivery(line []byte) (sid, reply []byte, ok bool) {
	fields := bytes.Fields(line)
	replied := (len(fields) == 5 && isOperation(fields[0], "MSG")) || (len(fields) == 6 && isOperation(fields[0], "HMSG"))
	if !replied || !bytes.HasPrefix(fields[3], []byte(ackSubjects)) {
		return nil, nil, false
	}
	return fields[2], fields[3], true
}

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

func (p *Proxy) gatedReaders() map[string]bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return maps.Clone(p.atGate)
}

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
