package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math/rand/v2"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fixturesession"
	"github.com/sjawhar/envoy/listenerclient"
	"github.com/sjawhar/envoy/listenerwire"
)

const unitCapPerProposal = 30

const unitStartStream = 3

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
	driverTopics int
	deadline     time.Duration
}

func (f loopSessionFlags) check(loopSeed bool) error {
	switch {
	case f.unitStarts < 0 || !finite(f.unitStarts):
		return fmt.Errorf("-unit-starts is the rate the unit sessions start at and must be 0 or more")
	case f.unitStarts > 0 && !loopSeed:
		return fmt.Errorf("-unit-starts applies only with -loop-seed: a unit session follows one of its proposals")
	case f.unitLife <= 0:
		return fmt.Errorf("-unit-life is how long a unit session lives and must be more than 0")
	case f.driverTopics < 1:
		return fmt.Errorf("-driver-topics is how many issue topics the driver session follows and must be at least 1")
	case f.deadline <= 0:
		return fmt.Errorf("-receipt-deadline is the deadline a receipt is expected by and must be more than 0")
	}
	return nil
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

type loopSession struct {
	class   string
	session fixturesession.Session
	conn    *nats.Conn
	issues  []string
	ready   chan struct{}
}

func (lp *loopSessions) session(class, id string, conn *nats.Conn, issues []string, other ...string) *loopSession {
	topics := make([]string, 0, len(issues)+len(other))
	for _, key := range issues {
		topics = append(topics, contracts.DispatchIssueSubject(lp.cfg.loop.Project, key, ">"))
	}
	return &loopSession{class: class, session: fixturesession.New(id, append(topics, other...)...), conn: conn,
		issues: issues, ready: make(chan struct{})}
}

type loopSessions struct {
	cfg      runConfig
	lg       *log.Logger
	ns       *natsSessions
	listener *listenerclient.Client
	placer   *unitPlacer
	exit     string

	windows                       *collector[sessionWindow]
	concurrent                    *collector[float64]
	started, stopped, startErrors atomic.Int64
	stopErrors, heartbeatErrors   atomic.Int64
	exits, exitErrors             atomic.Int64
	driverTopics                  int
	driverUp                      atomic.Bool
	wg                            sync.WaitGroup
}

func (st *step) startLoopSessions(ctx context.Context, ns *natsSessions) *loopSessions {
	if st.cfg.unitStarts <= 0 {
		return nil
	}
	lp := &loopSessions{cfg: st.cfg, lg: st.lg, ns: ns,
		listener: newListenerClient(st.cfg.ep.listener, st.cfg.ep.listenerToken, noRedirectClient(sessionWriteTimeout)),
		placer:   newUnitPlacer(st.cfg.loop, unitCapPerProposal), exit: unitExitTopic(st.nonce),
		windows: newCollector[sessionWindow](1 << 12), concurrent: newCollector[float64](1 << 10)}
	lp.startDriver(ctx)
	st.lg.Printf("loop sessions: driver following %d topics, units starting at %g/s, each living %s (cap %d a proposal), exit topic %s",
		lp.driverTopics, lp.cfg.unitStarts, lp.cfg.unitLife, unitCapPerProposal, lp.exit)
	return lp
}

func (lp *loopSessions) startDriver(ctx context.Context) {
	var issues []string
	for _, at := range driverProposals(lp.cfg.loop, lp.cfg.driverTopics) {
		issues = append(issues, lp.cfg.loop.Proposals[at].Key)
	}
	s := lp.session(deliveryClassDriver, "ses-lg-driver", lp.ns.conn(0), issues, lp.exit)
	lp.driverTopics = len(s.session.Topics)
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
	return lp.session(deliveryClassUnit, fmt.Sprintf("ses-lg-unit-%05d", u.N), lp.ns.conn(u.N),
		[]string{lp.cfg.loop.Proposals[u.Proposal].Key})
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
	id := s.session.SessionID
	w := sessionWindow{Class: s.class, ID: id, Issues: s.issues}
	defer func() { lp.windows.add(w) }()
	ready := sync.OnceFunc(func() { close(s.ready) })
	defer ready()

	if err := standSession(ctx, s.conn, s.session); err != nil {
		lp.failed(ctx, &lp.startErrors, id, err)
		return
	}
	w.SubSent = time.Now().UnixNano()
	subs, err := subscribeTo(s.conn, s.session, func(mail bool) nats.MsgHandler { return lp.receive(id, mail) })
	if err == nil {
		err = flush(ctx, s.conn)
	}
	if err != nil {
		lp.failed(ctx, &lp.startErrors, id, err)
		_ = unsubscribe(subs)
		return
	}
	w.SubAck = time.Now().UnixNano()
	lp.started.Add(1)
	if s.class == deliveryClassDriver {
		lp.driverUp.Store(true)
	}
	ready()

	if !lp.heartbeatUntil(ctx, s, end) {
		return
	}
	if s.class == deliveryClassUnit {
		lp.publishExit(ctx, id)
	}
	w.UnsubSent = time.Now().UnixNano()
	err = errors.Join(unsubscribe(subs), flush(ctx, s.conn))
	w.UnsubAck = time.Now().UnixNano()
	endCtx, cancel := context.WithTimeout(ctx, sessionWriteTimeout)
	defer cancel()
	if err = errors.Join(err, s.session.End(endCtx, s.conn)); err != nil {
		lp.failed(ctx, &lp.stopErrors, id, err)
	}
	lp.stopped.Add(1)
}

// flush returns once the server has taken the subscriptions that the connection sent or removed.
func flush(ctx context.Context, nc *nats.Conn) error {
	ctx, cancel := context.WithTimeout(ctx, sessionWriteTimeout)
	defer cancel()
	return nc.FlushWithContext(ctx)
}

func unsubscribe(subs []*nats.Subscription) error {
	var errs []error
	for _, sub := range subs {
		errs = append(errs, sub.Unsubscribe())
	}
	return errors.Join(errs...)
}

func (lp *loopSessions) failed(ctx context.Context, count *atomic.Int64, id string, err error) {
	if n := count.Add(1); n <= loopLogLimit && ctx.Err() == nil {
		lp.lg.Printf("loop sessions: %s: %v", id, err)
	}
}

func (lp *loopSessions) heartbeatUntil(ctx context.Context, s *loopSession, end time.Time) bool {
	var stop <-chan time.Time
	if !end.IsZero() {
		timer := time.NewTimer(time.Until(end))
		defer timer.Stop()
		stop = timer.C
	}
	beat := time.NewTicker(contracts.SessionHeartbeat)
	defer beat.Stop()
	for {
		select {
		case <-ctx.Done():
			return false
		case <-stop:
			return true
		case <-beat.C:
			beatCtx, cancel := context.WithTimeout(ctx, sessionWriteTimeout)
			err := s.session.Beat(beatCtx, s.conn)
			cancel()
			if err != nil {
				lp.failed(ctx, &lp.heartbeatErrors, s.session.SessionID, err)
			}
		}
	}
}

func (lp *loopSessions) publishExit(ctx context.Context, id string) {
	err := lp.listener.Publish(ctx, listenerwire.PublishRequest{
		MessageBody: listenerwire.MessageBody{Source: "agent", SourceSession: id, Message: "unit session " + id + " is stopping"},
		Topic:       lp.exit,
	})
	if err != nil {
		lp.failed(ctx, &lp.exitErrors, id, err)
		return
	}
	lp.exits.Add(1)
}

func (lp *loopSessions) receive(id string, mail bool) nats.MsgHandler {
	return func(m *nats.Msg) {
		now := time.Now().UnixNano()
		if event, _, ok := envelopeEvent(m.Data); ok {
			lp.ns.receipts.add(receipt{EventID: event, Recv: now, Session: id, Agent: mail})
		}
	}
}

type loopSessionsSummary struct {
	UnitStartsPerS    float64 `json:"unit_starts_per_s"`
	UnitLifeS         float64 `json:"unit_life_s"`
	ReceiptDeadlineMs float64 `json:"receipt_deadline_ms"`
	Started           int64   `json:"started"`
	Stopped           int64   `json:"stopped"`
	StartErrors       int64   `json:"start_errors"`
	StopErrors        int64   `json:"stop_errors"`
	HeartbeatErrors   int64   `json:"heartbeat_errors"`
	ExitMessages      int64   `json:"exit_messages"`
	ExitErrors        int64   `json:"exit_errors"`
	Concurrent        stat    `json:"concurrent"`
	MostOnOneProposal int     `json:"most_on_one_proposal"`
	Spilled           int     `json:"spilled"`
	DriverTopics      int     `json:"driver_topics"`
	DriverSubscribed  bool    `json:"driver_subscribed"`
	ExitTopic         string  `json:"exit_topic"`
}

func (lp *loopSessions) summary() loopSessionsSummary {
	return loopSessionsSummary{
		UnitStartsPerS: lp.cfg.unitStarts, UnitLifeS: lp.cfg.unitLife.Seconds(),
		ReceiptDeadlineMs: float64(lp.cfg.receiptDeadline) / 1e6,
		Started:           lp.started.Load(), Stopped: lp.stopped.Load(),
		StartErrors: lp.startErrors.Load(), StopErrors: lp.stopErrors.Load(), HeartbeatErrors: lp.heartbeatErrors.Load(),
		ExitMessages: lp.exits.Load(), ExitErrors: lp.exitErrors.Load(), Concurrent: mkStat(lp.concurrent.snapshot()),
		MostOnOneProposal: lp.placer.mostOnOneProposal(), Spilled: lp.placer.spilled(),
		DriverTopics: lp.driverTopics, DriverSubscribed: lp.driverUp.Load(), ExitTopic: lp.exit,
	}
}
