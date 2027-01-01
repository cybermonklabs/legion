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
	"sync"
	"sync/atomic"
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
	smallClientWindow bool

	releaseTimings atomic.Pointer[ProxyReleaseTimings]

	backendPingTimings *BackendPingTimings

	mu             sync.Mutex
	delay          time.Duration
	conns          map[net.Conn]struct{}
	links          map[*proxyConn]struct{}
	cut            bool
	gate           chan struct{}
	serverGate     chan struct{}
	atGate         map[string]bool
	withholds      []*Withheld
	replies        []*Withheld
	keepServerEnds bool
	pullRequests   []PullRequest
	keptDeliveries []KeptDelivery
	apiRequests    []APIRequest
	changed        chan struct{}
}

type proxyReleaseTiming struct {
	released atomic.Int64
	over1ms  atomic.Int64
	over5ms  atomic.Int64
	total    atomic.Int64
	max      atomic.Int64
}

type ProxyReleaseTimings struct {
	directions [2]proxyReleaseTiming
}

func (p *Proxy) TrackReleaseTimings() *ProxyReleaseTimings {
	profile := new(ProxyReleaseTimings)
	p.releaseTimings.Store(profile)
	return profile
}

func (p *ProxyReleaseTimings) record(serverToClient bool, late time.Duration) {
	index := 0
	if serverToClient {
		index = 1
	}
	phase := &p.directions[index]
	phase.released.Add(1)
	if late > time.Millisecond {
		phase.over1ms.Add(1)
	}
	if late > 5*time.Millisecond {
		phase.over5ms.Add(1)
	}
	nanos := int64(max(0, late))
	phase.total.Add(nanos)
	for seen := phase.max.Load(); nanos > seen; seen = phase.max.Load() {
		if phase.max.CompareAndSwap(seen, nanos) {
			break
		}
	}
}

func (p *ProxyReleaseTimings) Lines() [2]string {
	var lines [2]string
	for i, direction := range [2]string{"to-server", "to-client"} {
		row := &p.directions[i]
		over5ms, over1ms, released := row.over5ms.Load(), row.over1ms.Load(), row.released.Load()
		maximum, total := time.Duration(row.max.Load()), time.Duration(row.total.Load())
		lines[i] = fmt.Sprintf("direction=%s released=%d over1ms=%d over5ms=%d total_late=%s max_late=%s",
			direction, released, over1ms, over5ms, total, maximum)
	}
	return lines
}

type BackendPingTimings struct {
	mu              sync.Mutex
	pairs, unpaired int
	total, longest  time.Duration
}

type backendPing struct {
	sent    time.Time
	delayed bool
}

func ProxyBackendPingTimings(timings *BackendPingTimings) ProxyOption {
	return func(p *Proxy) { p.backendPingTimings = timings }
}

func (t *BackendPingTimings) sent(c *proxyConn, at time.Time, delayed bool) {
	c.backendPingMu.Lock()
	defer c.backendPingMu.Unlock()
	c.backendPings = append(c.backendPings, backendPing{sent: at, delayed: delayed})
}

func (t *BackendPingTimings) received(c *proxyConn, at time.Time) {
	c.backendPingMu.Lock()
	defer c.backendPingMu.Unlock()
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(c.backendPings) == 0 {
		t.unpaired++
		return
	}
	ping := c.backendPings[0]
	copy(c.backendPings, c.backendPings[1:])
	c.backendPings = c.backendPings[:len(c.backendPings)-1]
	if ping.delayed {
		elapsed := at.Sub(ping.sent)
		if elapsed <= 0 {
			t.unpaired++
			return
		}
		t.pairs++
		t.total += elapsed
		t.longest = max(t.longest, elapsed)
	}
}

func (t *BackendPingTimings) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return fmt.Sprintf("pairs=%d unpaired=%d total=%s max=%s", t.pairs, t.unpaired, t.total, t.longest)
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
		listener: listener,
		target:   server.Host,
		url:      proxied.String(),
		clock:    clock.Real(),
		ctx:      ctx,
		stop:     stop,
		conns:    map[net.Conn]struct{}{},
		links:    map[*proxyConn]struct{}{},
		atGate:   map[string]bool{},
		changed:  make(chan struct{}),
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

func (p *Proxy) KeepServerEnds() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.keepServerEnds = true
}

// ForgetClients ends every connection on the client's side alone, as a gateway does that lost its
// table. The server's ends stay open, and what a client sent and the proxy still holds is lost.
func (p *Proxy) ForgetClients() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for c := range p.links {
		if c.kept {
			continue
		}
		c.kept, c.forgotten = true, true
		_ = c.client.Close()
		delete(p.conns, c.client)
	}
}

func (p *Proxy) Withhold(subject, contains string) *Withheld {
	w := &Withheld{proxy: p, subject: subject, contains: []byte(contains), held: make(chan struct{})}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.withholds = append(slices.Clip(p.withholds), w)
	return w
}

// WithholdFrom holds the first message a client publishes that Withhold(subject, contains) would hold,
// and every message published after it on any subject.
func (p *Proxy) WithholdFrom(subject, contains string) *Withheld {
	w := &Withheld{proxy: p, subject: subject, contains: []byte(contains), from: true, held: make(chan struct{})}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.withholds = append(slices.Clip(p.withholds), w)
	return w
}

func (p *Proxy) WithholdDelivery(subject, contains string) *Withheld {
	w := &Withheld{proxy: p, subject: subject, contains: []byte(contains), held: make(chan struct{})}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.replies = append(slices.Clip(p.replies), w)
	return w
}

func (p *Proxy) WithholdPublishAck(stream string, sequence uint64) *Withheld {
	w := &Withheld{proxy: p, ackStream: stream, ackSequence: sequence, held: make(chan struct{})}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.replies = append(slices.Clip(p.replies), w)
	return w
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
	from        bool
	held        chan struct{}

	mu       sync.Mutex
	released bool
	ops      []withheldOp
	requests int
}

type withheldOp struct {
	queue *relayQueue
	data  []byte
}

func (w *Withheld) Held() <-chan struct{} { return w.held }

// Count is how many operations the withhold holds now; after Release or Drop it holds none.
func (w *Withheld) Count() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.ops)
}

func (w *Withheld) Requests() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.requests
}

// Release passes on what the withhold held, in order and ahead of every message that comes after it.
func (w *Withheld) Release() {
	defer w.proxy.stopWithholding(w)
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.released {
		return
	}
	for _, op := range w.ops {
		op.queue.put(op.data)
	}
	w.released, w.ops = true, nil
}

// Drop ends the withhold and discards what it held, as a network that lost those operations.
func (w *Withheld) Drop() {
	w.proxy.stopWithholding(w)
	w.mu.Lock()
	defer w.mu.Unlock()
	w.released = true
	w.ops = nil
}

func (w *Withheld) mayTake(subject []byte) bool {
	return w.from || w.subject == "" || w.subject == string(subject)
}

func (w *Withheld) takes(subject, body []byte) bool {
	if (w.subject == "" || w.subject == string(subject)) && bytes.Contains(body, w.contains) {
		return true
	}
	if !w.from {
		return false
	}
	select {
	case <-w.held:
		return true
	default:
		return false
	}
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
	w.requests++
	return true
}

type Traffic struct {
	PullRequests   []PullRequest
	KeptDeliveries []KeptDelivery
	APIRequests    []APIRequest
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

// APIRequest is a JetStream API request a client sent through the proxy.
type APIRequest struct {
	Subject string
	Reply   string
	At      time.Time
	Get     *StoredMessageGet
}

// StoredMessageGet is the part of a stored-message get's body that says which message it asks
// for, as nats-server reads the body (JSApiMsgGetRequest): a field the body does not name, or a body
// that is no JSON, is zero.
type StoredMessageGet struct {
	Seq           uint64 `json:"seq"`
	NextBySubject string `json:"next_by_subj"`
	LastBySubject string `json:"last_by_subj"`
}

const (
	pullRequestSubjects      = "$JS.API.CONSUMER.MSG.NEXT."
	apiSubjects              = "$JS.API."
	storedMessageGetSubjects = "$JS.API.STREAM.MSG.GET."
	ackSubjects              = "$JS.ACK."
)

func (p *Proxy) Traffic() Traffic {
	p.mu.Lock()
	defer p.mu.Unlock()
	return Traffic{PullRequests: slices.Clone(p.pullRequests), KeptDeliveries: slices.Clone(p.keptDeliveries),
		APIRequests: slices.Clone(p.apiRequests), Changed: p.changed}
}

func (p *Proxy) recordPull(c *proxyConn, pull PullRequest) {
	pull.Conn, pull.At = c.number, p.clock.Now()
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pullRequests = append(p.pullRequests, pull)
	p.recorded()
}

func (p *Proxy) recordAPIRequest(request APIRequest) {
	request.At = p.clock.Now()
	p.mu.Lock()
	defer p.mu.Unlock()
	p.apiRequests = append(p.apiRequests, request)
	p.recorded()
}

func storedMessageGet(message []byte, hpub bool) *StoredMessageGet {
	body := bytes.TrimSuffix(message, []byte("\r\n"))
	if hpub {
		if _, payload, ok := bytes.Cut(body, []byte("\r\n\r\n")); ok {
			body = payload
		}
	}
	var get StoredMessageGet
	if json.Unmarshal(body, &get) != nil {
		return &StoredMessageGet{}
	}
	return &get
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
	c := &proxyConn{number: number, client: client, server: server, subscriptions: map[string]string{}}
	p.mu.Lock()
	p.links[c] = struct{}{}
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		delete(p.links, c)
	}()
	go p.relay(c, false)
	p.relay(c, true)
}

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
	backendPingMu  sync.Mutex
	backendPings   []backendPing
	number         int
	client, server net.Conn
	kept           bool
	forgotten      bool
	subscriptions  map[string]string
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

func (p *Proxy) clientForgotten(c *proxyConn) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return c.forgotten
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
	var receivedAt time.Time
	var pingStream *protocolStream
	if serverToClient {
		served = &protocolStream{fromServer: true}
		keptLine = func(line []byte) { p.recordKept(c, line) }
		if p.backendPingTimings != nil {
			original := keptLine
			keptLine = func(line []byte) {
				if operation(line) == "PONG" {
					p.backendPingTimings.received(c, receivedAt)
				}
				original(line)
			}
		}
	} else {
		if p.backendPingTimings != nil {
			pingStream = &protocolStream{}
		}
		reader = src.RemoteAddr().String()
		operations.pulled = func(pull PullRequest) { p.recordPull(c, pull) }
		operations.subscribed = func(sid, subject []byte) { p.recordSubscription(c, sid, subject) }
		operations.requested = p.recordAPIRequest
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
					if p.backendPingTimings != nil {
						receivedAt = p.clock.Now()
					}
					served.lines(buffer[:read], keptLine)
				}
				data := operations.split(buffer[:read], withholds, queue, due)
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
		if !serverToClient && p.clientForgotten(c) {
			continue
		}
		if profile := p.releaseTimings.Load(); profile != nil && !chunk.due.IsZero() {
			profile.record(serverToClient, p.clock.Now().Sub(chunk.due))
		}
		if pingStream != nil {
			pingStream.lines(chunk.data, func(line []byte) {
				if operation(line) == "PING" {
					p.backendPingTimings.sent(c, p.clock.Now(), !chunk.due.IsZero())
				}
			})
		}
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
	line       []byte
	skip       bool
	passed     bool
	payload    int
	message    []byte
	subject    [2]int
	body       int
	broken     bool
	pulled     func(PullRequest)
	pull       *PullRequest
	requested  func(APIRequest)
	request    *APIRequest
	get        []byte
	hpub       bool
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
		if s.get != nil {
			s.get = append(s.get, data[:taken]...)
		}
		s.payload -= taken
		data = data[taken:]
		if s.payload == 0 && s.pull != nil {
			s.pulled(*s.pull)
			s.pull = nil
		}
		if s.payload == 0 && s.request != nil {
			if s.get != nil {
				s.request.Get, s.get = storedMessageGet(s.get, s.hpub), nil
			}
			s.requested(*s.request)
			s.request = nil
		}
		if s.payload == 0 && s.message != nil {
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
		var size int
		var err error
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
		s.payload = size + len("\r\n")
		if name := s.line[subject[0]:subject[1]]; !s.server && bytes.HasPrefix(name, []byte(pullRequestSubjects)) {
			s.pull = &PullRequest{Subject: string(name), Inbox: string(s.line[reply[0]:reply[1]])}
		}
		if name := s.line[subject[0]:subject[1]]; !s.server && bytes.HasPrefix(name, []byte(apiSubjects)) {
			s.request = &APIRequest{Subject: string(name), Reply: string(s.line[reply[0]:reply[1]])}
			if bytes.HasPrefix(name, []byte(storedMessageGetSubjects)) {
				s.get, s.hpub = make([]byte, 0, min(s.payload, proxyReadBuffer)), mayBeOperation(s.line, "HPUB")
			}
		}
		switch {
		case !kept:
		case slices.ContainsFunc(withholds, func(w *Withheld) bool { return w.mayTake(s.line[subject[0]:subject[1]]) }):
			s.message = append(make([]byte, 0, len(s.line)+min(s.payload, proxyReadBuffer)), s.line...)
			s.subject, s.body = subject, len(s.line)
		default:
			out = append(out, s.line...)
		}
	}
	s.line, s.skip, s.passed = s.line[:0], false, false
	return out
}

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
		if w.takes(subject, body) && w.hold(queue, s.message) {
			return true
		}
	}
	return false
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

func messageLine(line []byte) (subject, reply [2]int, size int, err error) {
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
