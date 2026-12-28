package main

import (
	"context"
	"fmt"
	"log"
	"math/rand/v2"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/loadtest/listenerclient"
)

const unitCapPerProposal = 30

const unitStartStream = 3

const loopHeartbeat = 90 * time.Second

const loopCallTimeout = 10 * time.Second

const loopLogLimit = 5

const (
	deliveryClassUnit   = "unit"
	deliveryClassDriver = "driver"
)

func unitExitTopic(nonce int64) string {
	return "notifications.team.loadtest-" + formatNonce(nonce) + ".unit-exit"
}

type loopSessionFlags struct {
	unitStarts   float64
	unitLife     time.Duration
	listeners    string
	driverTopics int
	deadline     time.Duration
}

func (f loopSessionFlags) check(loopSeed bool) ([]string, error) {
	eps, err := parseLoopListeners(f.listeners)
	if err != nil {
		return nil, err
	}
	switch {
	case f.unitStarts < 0 || !finite(f.unitStarts):
		return nil, fmt.Errorf("-unit-starts is the rate the unit sessions start at and must be 0 or more")
	case f.listeners != "" && !loopSeed:
		return nil, fmt.Errorf("-loop-listeners applies only with -loop-seed: the loop's sessions follow its proposals")
	case f.unitStarts > 0 && !loopSeed:
		return nil, fmt.Errorf("-unit-starts applies only with -loop-seed: a unit session follows one of its proposals")
	case f.unitLife <= 0:
		return nil, fmt.Errorf("-unit-life is how long a unit session lives and must be more than 0")
	case f.driverTopics < 1:
		return nil, fmt.Errorf("-driver-topics is how many issue topics the driver session follows and must be at least 1")
	case f.deadline <= 0:
		return nil, fmt.Errorf("-receipt-deadline is the deadline a receipt is expected by and must be more than 0")
	case f.unitStarts > 0 && len(eps) == 0:
		return nil, fmt.Errorf("-unit-starts needs -loop-listeners: the unit sessions and the driver session register on them")
	}
	return eps, nil
}

func parseLoopListeners(v string) ([]string, error) {
	if strings.TrimSpace(v) == "" {
		return nil, nil
	}
	var out []string
	for _, ep := range strings.Split(v, ",") {
		ep = strings.TrimSpace(ep)
		if !isEndpointURL("-loop-listeners", ep) {
			return nil, fmt.Errorf("-loop-listeners %q is not a URL with a scheme and a host", ep)
		}
		out = append(out, strings.TrimSuffix(ep, "/"))
	}
	if len(out) < 2 {
		return nil, fmt.Errorf("-loop-listeners needs at least two endpoints: the unit sessions take all but the last, and the driver session the last")
	}
	return out, nil
}

type unitEnd struct {
	at       time.Time
	proposal int
}

type unitPlacer struct {
	ls    *loopSeed
	cap   int
	order []int
	pos   map[int]int

	mu    sync.Mutex
	live  []int
	ends  []unitEnd
	at    int
	total int
	most  int
	spill int
}

func newUnitPlacer(ls *loopSeed, capPerProposal int) *unitPlacer {
	p := &unitPlacer{ls: ls, cap: capPerProposal, order: ls.picks[loopNeedAny].at,
		pos: make(map[int]int, len(ls.Proposals)), live: make([]int, len(ls.Proposals))}
	for i, at := range p.order {
		p.pos[at] = i
	}
	return p
}

func (p *unitPlacer) take(now time.Time, x float64, life time.Duration) (int, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.release(now)
	drawn := p.ls.pick(loopNeedAny, x)
	spilled := p.live[drawn] >= p.cap
	if spilled {
		p.spill++
	}
	from := p.pos[drawn]
	for i := range p.order {
		at := p.order[(from+i)%len(p.order)]
		if p.live[at] >= p.cap {
			continue
		}
		p.live[at]++
		p.total++
		p.most = max(p.most, p.live[at])
		p.ends = append(p.ends, unitEnd{at: now.Add(life), proposal: at})
		return at, spilled
	}
	return -1, spilled
}

func (p *unitPlacer) release(now time.Time) {
	for p.at < len(p.ends) && !p.ends[p.at].at.After(now) {
		p.live[p.ends[p.at].proposal]--
		p.total--
		p.at++
	}
}

func (p *unitPlacer) liveAt(now time.Time) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	n := p.total
	for i := p.at; i < len(p.ends) && !p.ends[i].at.After(now); i++ {
		n--
	}
	return n
}

func (p *unitPlacer) mostOnOneProposal() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.most
}

func (p *unitPlacer) spilled() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.spill
}

type unitStart struct {
	N        int
	At       time.Time
	Proposal int
}

func planUnitStarts(rngSeed uint64, rate float64, life time.Duration, p *unitPlacer, start, winStart, winEnd time.Time, fn func(unitStart) bool) {
	n := 0
	openLoopPlan(rngSeed, unitStartStream, ratePlan(rate, start, winStart, nil), winStart, winEnd, func(r *rand.Rand, next time.Time, _ bool) bool {
		x := r.Float64()
		at, _ := p.take(next, x, life)
		if at < 0 {
			return true
		}
		n++
		return fn(unitStart{N: n, At: next, Proposal: at})
	})
}

func driverProposals(ls *loopSeed, n int) []int {
	at := make([]int, len(ls.Proposals))
	for i := range at {
		at[i] = i
	}
	slices.SortStableFunc(at, func(a, b int) int {
		x, y := &ls.Proposals[a], &ls.Proposals[b]
		if x.LiveInDriver != y.LiveInDriver {
			if x.LiveInDriver {
				return -1
			}
			return 1
		}
		if d := len(y.Parts) - len(x.Parts); d != 0 {
			return d
		}
		if d := y.IDs - x.IDs; d != 0 {
			return d
		}
		return a - b
	})
	return at[:min(n, len(at))]
}

type sessionBus interface {
	subscribe(conn int, topic string, h func(busMsg)) (sessionSub, error)
}

type busMsg interface {
	data() []byte
	header(name string) string
	respond(b []byte) error
}

type sessionSub interface {
	unsubscribe() error
}

type natsBus struct{ conns []*nats.Conn }

func (b natsBus) subscribe(conn int, topic string, h func(busMsg)) (sessionSub, error) {
	nc := b.conns[conn%len(b.conns)]
	sub, err := nc.Subscribe(topic, func(m *nats.Msg) { h(natsMsg{m: m}) })
	if err != nil {
		return nil, err
	}
	return natsSub{sub: sub}, nil
}

type natsMsg struct{ m *nats.Msg }

func (m natsMsg) data() []byte              { return m.m.Data }
func (m natsMsg) header(name string) string { return m.m.Header.Get(name) }

func (m natsMsg) respond(b []byte) error {
	if m.m.Reply == "" {
		return fmt.Errorf("the message has no reply subject")
	}
	return m.m.Respond(b)
}

type natsSub struct{ sub *nats.Subscription }

func (s natsSub) unsubscribe() error { return s.sub.Unsubscribe() }

func newLoopListener(url, token string) *listenerclient.Client {
	return &listenerclient.Client{URL: url, Token: token, HTTP: &http.Client{Timeout: loopCallTimeout}}
}

type loopRelay struct {
	epoch   string
	mu      sync.Mutex
	stream  string
	written uint64
	seen    map[uint64]struct{}
}

func newLoopRelay(id string, nonce int64) *loopRelay {
	return &loopRelay{epoch: id + "-" + formatNonce(nonce), seen: map[uint64]struct{}{}}
}

func (r *loopRelay) delivery() *listenerwire.SubscribeDelivery {
	d := &listenerwire.SubscribeDelivery{Consumer: true, Epoch: r.epoch}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stream != "" && r.written > 0 {
		d.Resume = &listenerwire.SubscribeResume{StreamID: r.stream, Seq: new(r.written)}
	}
	return d
}

func (r *loopRelay) answered(ans *listenerwire.SubscribeResponse) {
	if ans == nil || ans.Delivery == nil {
		return
	}
	if ans.Delivery.Mode != sessionDeliveryConsumer || ans.Delivery.StreamID == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if ans.Delivery.StreamID != r.stream {
		r.stream, r.written = ans.Delivery.StreamID, 0
	}
}

func (r *loopRelay) take(seq uint64) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, seen := r.seen[seq]; seen {
		return false
	}
	r.seen[seq] = struct{}{}
	return true
}

func (r *loopRelay) wrote(stream string, seq uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if stream != "" && stream != r.stream {
		r.stream, r.written = stream, 0
	}
	r.written = max(r.written, seq)
}

type loopSession struct {
	class    string
	id       string
	listener *listenerclient.Client
	conn     int
	issues   []string
	topics   []string
	relay    *loopRelay
	ready    chan struct{}
}

func (s *loopSession) fields() listenerwire.SubscribeRequest {
	return listenerwire.SubscribeRequest{SessionID: s.id, Dir: "/work/" + s.id, Title: "load " + s.id,
		Topics: s.topics, SelfSubscribed: true, Capabilities: []string{}, Delivery: s.relay.delivery()}
}

type loopSessions struct {
	cfg       runConfig
	lg        *log.Logger
	nonce     int64
	bus       sessionBus
	receipts  *collector[receipt]
	listeners []*listenerclient.Client
	placer    *unitPlacer
	exit      string

	windows                               *collector[sessionWindow]
	startMs, subscribeMs, unsubscribeMs   *collector[float64]
	concurrent                            *collector[float64]
	started, stopped, startErrors         atomic.Int64
	unsubscribeErrors, unsubscribedTopics atomic.Int64
	heartbeatErrors                       atomic.Int64
	exits, exitErrors                     atomic.Int64
	driverTopics                          int
	driverUp                              atomic.Bool
	wg                                    sync.WaitGroup
}

func newLoopSessions(cfg runConfig, lg *log.Logger, nonce int64, b sessionBus, receipts *collector[receipt]) *loopSessions {
	lp := &loopSessions{cfg: cfg, lg: lg, nonce: nonce, bus: b, receipts: receipts,
		placer: newUnitPlacer(cfg.loop, unitCapPerProposal), exit: unitExitTopic(nonce),
		windows:       newCollector[sessionWindow](1 << 12),
		startMs:       newCollector[float64](1 << 12),
		subscribeMs:   newCollector[float64](1 << 12),
		unsubscribeMs: newCollector[float64](1 << 12),
		concurrent:    newCollector[float64](1 << 10),
	}
	for _, ep := range cfg.loopListeners {
		lp.listeners = append(lp.listeners, newLoopListener(ep, cfg.ep.listenerToken))
	}
	return lp
}

func (st *step) startLoopSessions(ctx context.Context, ns *natsSessions) *loopSessions {
	if st.cfg.unitStarts <= 0 {
		return nil
	}
	lp := newLoopSessions(st.cfg, st.lg, st.nonce, natsBus{conns: ns.conns}, ns.receipts)
	lp.startDriver(ctx)
	st.lg.Printf("loop sessions: driver on %s following %d topics, units starting at %g/s over %d listeners, each living %s (cap %d a proposal), exit topic %s",
		lp.cfg.loopListeners[len(lp.cfg.loopListeners)-1], lp.driverTopics, lp.cfg.unitStarts,
		len(lp.cfg.loopListeners)-1, lp.cfg.unitLife, unitCapPerProposal, lp.exit)
	return lp
}

func (lp *loopSessions) startDriver(ctx context.Context) {
	s := &loopSession{class: deliveryClassDriver, id: "ses-lg-driver", listener: lp.listeners[len(lp.listeners)-1],
		relay: newLoopRelay("ses-lg-driver", lp.nonce), ready: make(chan struct{})}
	for _, at := range driverProposals(lp.cfg.loop, lp.cfg.driverTopics) {
		key := lp.cfg.loop.Proposals[at].Key
		s.issues = append(s.issues, key)
		s.topics = append(s.topics, issueTopicOf(key))
	}
	s.topics = append(s.topics, lp.exit)
	lp.driverTopics = len(s.topics)
	lp.wg.Go(func() { lp.run(ctx, s, time.Time{}) })
	select {
	case <-s.ready:
	case <-ctx.Done():
	}
}

func (lp *loopSessions) runUnits(ctx context.Context, start, winStart, winEnd time.Time) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		stopSampler := lp.sampleConcurrent(ctx)
		defer close(stopSampler)
		planUnitStarts(lp.cfg.rngSeed, lp.cfg.unitStarts, lp.cfg.unitLife, lp.placer, start, winStart, winEnd, func(u unitStart) bool {
			if !sleepUntil(ctx, u.At) {
				return false
			}
			s := lp.unitSession(u)
			end := u.At.Add(lp.cfg.unitLife)
			lp.wg.Go(func() { lp.run(ctx, s, end) })
			return true
		})
	}()
	return done
}

func (lp *loopSessions) unitSession(u unitStart) *loopSession {
	id := fmt.Sprintf("ses-lg-unit-%05d", u.N)
	key := lp.cfg.loop.Proposals[u.Proposal].Key
	return &loopSession{class: deliveryClassUnit, id: id, listener: lp.listeners[u.N%(len(lp.listeners)-1)],
		conn: u.N, issues: []string{key}, topics: []string{issueTopicOf(key)},
		relay: newLoopRelay(id, lp.nonce), ready: make(chan struct{})}
}

func (lp *loopSessions) sampleConcurrent(ctx context.Context) chan struct{} {
	stop := make(chan struct{})
	go func() {
		t := time.NewTicker(time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-stop:
				return
			case now := <-t.C:
				lp.concurrent.add(float64(lp.placer.liveAt(now)))
			}
		}
	}()
	return stop
}

func (lp *loopSessions) stop() { lp.wg.Wait() }

func (lp *loopSessions) run(ctx context.Context, s *loopSession, end time.Time) {
	began := time.Now().UnixNano()
	w := sessionWindow{Class: s.class, ID: s.id, Issues: s.issues}
	defer func() { lp.windows.add(w) }()
	ready := sync.OnceFunc(func() { close(s.ready) })
	defer ready()

	deliver := bus.DeliverSubject(s.id)
	sub, err := lp.bus.subscribe(s.conn, deliver, lp.frames(s))
	if err != nil {
		lp.failedStart(s, fmt.Errorf("subscribe %s: %w", deliver, err))
		return
	}
	defer func() { _ = sub.unsubscribe() }()

	w.SubSent = time.Now().UnixNano()
	answer, err := s.listener.Subscribe(ctx, s.fields())
	if err != nil {
		lp.failedStart(s, fmt.Errorf("subscribe: %w", err))
		return
	}
	w.SubAck = time.Now().UnixNano()
	s.relay.answered(answer)
	lp.subscribeMs.add(msBetween(w.SubSent, w.SubAck))
	lp.startMs.add(msBetween(began, w.SubAck))
	lp.started.Add(1)
	if s.class == deliveryClassDriver {
		lp.driverUp.Store(true)
	}
	ready()

	if !lp.heartbeatUntil(ctx, s, end) {
		return
	}
	if s.class == deliveryClassUnit {
		lp.publishExit(ctx, s)
	}
	w.UnsubSent = time.Now().UnixNano()
	removed, err := lp.unsubscribe(ctx, s)
	w.UnsubAck = time.Now().UnixNano()
	lp.unsubscribeMs.add(msBetween(w.UnsubSent, w.UnsubAck))
	lp.unsubscribedTopics.Add(int64(len(removed)))
	if err != nil {
		if n := lp.unsubscribeErrors.Add(1); n <= loopLogLimit && ctx.Err() == nil {
			lp.lg.Printf("loop sessions: %s unsubscribe: %v", s.id, err)
		}
	}
	lp.stopped.Add(1)
}

func (lp *loopSessions) failedStart(s *loopSession, err error) {
	if n := lp.startErrors.Add(1); n <= loopLogLimit {
		lp.lg.Printf("loop sessions: %s %v", s.id, err)
	}
}

func (lp *loopSessions) heartbeatUntil(ctx context.Context, s *loopSession, end time.Time) bool {
	var stop <-chan time.Time
	if !end.IsZero() {
		timer := time.NewTimer(time.Until(end))
		defer timer.Stop()
		stop = timer.C
	}
	beat := time.NewTicker(loopHeartbeat)
	defer beat.Stop()
	for {
		select {
		case <-ctx.Done():
			return false
		case <-stop:
			return true
		case <-beat.C:
			answer, err := s.listener.Subscribe(ctx, s.fields())
			if err == nil {
				s.relay.answered(answer)
				continue
			}
			if n := lp.heartbeatErrors.Add(1); n <= loopLogLimit && ctx.Err() == nil {
				lp.lg.Printf("loop sessions: %s heartbeat: %v", s.id, err)
			}
		}
	}
}

func (lp *loopSessions) publishExit(ctx context.Context, s *loopSession) {
	exit := listenerwire.PublishRequest{
		MessageBody: listenerwire.MessageBody{Source: "agent", SourceSession: s.id, Message: "unit session " + s.id + " is stopping"},
		Topic:       lp.exit,
	}
	if err := s.listener.Publish(ctx, exit); err != nil {
		if n := lp.exitErrors.Add(1); n <= loopLogLimit && ctx.Err() == nil {
			lp.lg.Printf("loop sessions: %s exit message: %v", s.id, err)
		}
		return
	}
	lp.exits.Add(1)
}

func (lp *loopSessions) unsubscribe(ctx context.Context, s *loopSession) ([]string, error) {
	return s.listener.Unsubscribe(ctx, listenerwire.UnsubscribeRequest{SessionID: s.id, Topics: s.topics})
}

func (lp *loopSessions) frames(s *loopSession) func(busMsg) {
	agentSubject := contracts.LegacyAgentSubject(s.id)
	return func(m busMsg) {
		if m.header(bus.ConnectionProbeHeader) == "1" {
			_ = m.respond(relayReplyDone)
			return
		}
		now := time.Now().UnixNano()
		_ = m.respond(relayReplyReceived)
		seq, _ := strconv.ParseUint(m.header(bus.RelayHeaderStreamSeq), 10, 64)
		var stored int64
		if at, err := time.Parse(time.RFC3339Nano, m.header(bus.RelayHeaderStoredAt)); err == nil {
			stored = at.UnixNano()
		}
		if id, _, ok := envelopeEvent(m.data()); ok && s.relay.take(seq) {
			lp.receipts.add(receipt{EventID: id, Recv: now, Published: stored, Session: s.id,
				Agent: m.header(bus.RelayHeaderSubject) == agentSubject})
		}
		_ = m.respond(relayReplyDone)
		s.relay.wrote(m.header(bus.RelayHeaderStreamID), seq)
	}
}

func msBetween(from, to int64) float64 { return float64(to-from) / 1e6 }

type loopSessionsSummary struct {
	UnitStartsPerS     float64 `json:"unit_starts_per_s"`
	UnitLifeS          float64 `json:"unit_life_s"`
	ReceiptDeadlineMs  float64 `json:"receipt_deadline_ms"`
	Listeners          int     `json:"listeners"`
	Started            int64   `json:"started"`
	Stopped            int64   `json:"stopped"`
	StartErrors        int64   `json:"start_errors"`
	UnsubscribeErrors  int64   `json:"unsubscribe_errors"`
	UnsubscribedTopics int64   `json:"unsubscribed_topics"`
	HeartbeatErrors    int64   `json:"heartbeat_errors"`
	ExitMessages       int64   `json:"exit_messages"`
	ExitErrors         int64   `json:"exit_errors"`
	StartMs            stat    `json:"start_ms"`
	SubscribeMs        stat    `json:"subscribe_ms"`
	UnsubscribeMs      stat    `json:"unsubscribe_ms"`
	Concurrent         stat    `json:"concurrent"`
	MostOnOneProposal  int     `json:"most_on_one_proposal"`
	Spilled            int     `json:"spilled"`
	DriverTopics       int     `json:"driver_topics"`
	DriverSubscribed   bool    `json:"driver_subscribed"`
	ExitTopic          string  `json:"exit_topic"`
}

func (lp *loopSessions) summary() loopSessionsSummary {
	return loopSessionsSummary{
		UnitStartsPerS: lp.cfg.unitStarts, UnitLifeS: lp.cfg.unitLife.Seconds(),
		ReceiptDeadlineMs: float64(lp.cfg.receiptDeadline) / 1e6, Listeners: len(lp.listeners),
		Started: lp.started.Load(), Stopped: lp.stopped.Load(), StartErrors: lp.startErrors.Load(),
		UnsubscribeErrors: lp.unsubscribeErrors.Load(), UnsubscribedTopics: lp.unsubscribedTopics.Load(),
		HeartbeatErrors: lp.heartbeatErrors.Load(),
		ExitMessages:    lp.exits.Load(), ExitErrors: lp.exitErrors.Load(),
		StartMs: mkStat(lp.startMs.snapshot()), SubscribeMs: mkStat(lp.subscribeMs.snapshot()),
		UnsubscribeMs: mkStat(lp.unsubscribeMs.snapshot()), Concurrent: mkStat(lp.concurrent.snapshot()),
		MostOnOneProposal: lp.placer.mostOnOneProposal(), Spilled: lp.placer.spilled(),
		DriverTopics: lp.driverTopics, DriverSubscribed: lp.driverUp.Load(), ExitTopic: lp.exit,
	}
}
