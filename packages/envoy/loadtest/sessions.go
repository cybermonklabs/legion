package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	envoysession "github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/loadtest/listenerclient"
	"github.com/sjawhar/envoy/natsconn"
)

// The simulated sessions: on NATS, each subscribes its relay subject, as the pi plugin does
// before it registers (relay.go); on the listener, each registers, asks for consumer delivery and
// sends its heartbeat. It subscribes nothing else: a session is delivered to by the relay of its
// own consumer alone (INFRA-771), so a registration the listener can give no consumer is refused
// and counted an error, and a core subscription here would credit such a session with deliveries
// no plugin receives.

// natsSessions is the sessions' NATS side: the shared connections and their subscriptions, every
// receipt, and one sample envelope per event type.
type natsSessions struct {
	conns     []*nats.Conn
	subs      int
	receipts  *collector[receipt]
	envelopes envelopeSamples
	// relay is the consumer-delivery side: every session's frames, answers and resume points.
	relay *relaySessions
	// pulls counts the pull requests on the stream's consumers (pullSpy); nil when the spy could
	// not subscribe.
	pulls *pullSpy
}

// subscribeSessions connects natsConns connections the sessions share; each session subscribes
// its relay subject, as the pi plugin does before it registers, and nothing else: every message
// a session gets arrives as a relay frame of its own consumer. The connections it made are
// closed by close, also when it fails.
func (st *step) subscribeSessions() (*natsSessions, error) {
	ns := &natsSessions{receipts: newCollector[receipt](1 << 16), envelopes: envelopeSamples{data: map[string][]byte{}, marked: map[string]bool{}}}
	for i := range st.cfg.natsConns {
		nc, err := nats.Connect(st.cfg.ep.nats, nats.Name(fmt.Sprintf("loadgen-%d", i)), nats.MaxReconnects(-1))
		if err != nil {
			return ns, fmt.Errorf("nats connect: %w", natsconn.ConnectionError(err))
		}
		ns.conns = append(ns.conns, nc)
	}
	if spy, err := startPullSpy(st.cfg.ep.nats); err != nil {
		st.lg.Printf("pull spy: %v; the pull-request rate stays empty", err)
	} else {
		ns.pulls = spy
	}
	ns.relay = newRelaySessions(len(st.ids), len(ns.conns))
	for i, id := range st.ids {
		nc := ns.conns[i%len(ns.conns)]
		if _, err := nc.Subscribe(bus.DeliverSubject(id), ns.relay.handler(ns, i, contracts.LegacyAgentSubject(id), st.nonce)); err != nil {
			return ns, err
		}
		ns.subs++
	}
	for _, nc := range ns.conns {
		_ = nc.Flush()
	}
	st.lg.Printf("nats: %d subscriptions on %d connections", ns.subs, len(ns.conns))
	return ns, nil
}

// envelopeEvent is the id and the type of the Dispatch event an envelope carries, as a session
// reads them off a relay frame of its own consumer; ok is false when the bytes are no envelope,
// or its payload is no event of Dispatch's (internal/contracts envelope.go).
func envelopeEvent(data []byte) (id int64, typ string, ok bool) {
	var env contracts.Envelope
	if json.Unmarshal(data, &env) != nil {
		return 0, "", false
	}
	var ev struct {
		ID   int64  `json:"id"`
		Type string `json:"type"`
	}
	if json.Unmarshal([]byte(env.Payload), &ev) != nil {
		return 0, "", false
	}
	return ev.ID, ev.Type, true
}

func (ns *natsSessions) close() {
	for _, nc := range ns.conns {
		nc.Close()
	}
	if ns.pulls != nil {
		ns.pulls.close()
	}
}

// envelopeSamples keeps one envelope per event type (agent topics apart), for envelope-*.json.
type envelopeSamples struct {
	mu     sync.Mutex
	data   map[string][]byte
	marked map[string]bool // whether each kept envelope carries the run's marker
}

// offer keeps the first envelope of key, then replaces it once with one that carries the run's
// marker.
func (e *envelopeSamples) offer(key string, data []byte, nonce int64) {
	e.mu.Lock()
	defer e.mu.Unlock()
	_, seen := e.data[key]
	if seen && e.marked[key] {
		return
	}
	_, marked := findMarker(data, nonce)
	if seen && !marked {
		return
	}
	e.data[key] = bytes.Clone(data)
	e.marked[key] = marked
}

// write saves each kept envelope as envelope-<key>.json in dir.
func (e *envelopeSamples) write(dir string, lg *log.Logger) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for key, data := range e.data {
		name := "envelope-" + strings.Map(func(r rune) rune {
			if r == '.' || r == '-' || r == '_' || (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
				return r
			}
			return '_'
		}, key) + ".json"
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			lg.Printf("write %s: %v", name, err)
		}
	}
}

// registrar registers the sessions with the listener as the pi plugin does. Each session's body
// is the same at every heartbeat, but for its delivery field, which carries the session's current
// resume point.
type registrar struct {
	listener      *listenerclient.Client
	bodies        []listenerwire.SubscribeRequest
	ok, errs      atomic.Int64 // the first registration of each session
	heartbeatErrs atomic.Int64
	// relay hears each answer's delivery mode and holds the resume point each body asks from.
	relay *relaySessions
}

// register sends session i's registration. The listener answers every registration it takes with
// a delivery field naming consumer; an answer that carries none, another mode or does not decode
// is counted a session with no consumer (relaySessions.answered). A refusal is its status and what
// the listener said.
func (r *registrar) register(ctx context.Context, i int) error {
	body := r.bodies[i]
	body.Delivery = r.relay.delivery(i)
	ans, err := r.listener.Subscribe(ctx, body)
	var refusal *listenerclient.Refusal
	if errors.As(err, &refusal) {
		return fmt.Errorf("%d %s", refusal.Status, trunc(refusal.Body))
	}
	if err != nil {
		return err
	}
	mode, streamID := "", ""
	if ans != nil && ans.Delivery != nil {
		mode, streamID = ans.Delivery.Mode, ans.Delivery.StreamID
	}
	r.relay.answered(i, mode, streamID)
	return nil
}

// registrationFields is one session's registration with the listener: its directory, title and
// the topics it watches, which are the issue topics it follows in each of the step's
// populations. With -mention-frac, it advertises the default mention delivery, so Dispatch
// delivers a mention of the session. registrar.register adds the delivery field asking for
// consumer delivery.
func (st *step) registrationFields(i int) listenerwire.SubscribeRequest {
	if p := st.cfg.listenerPopulation; p != nil {
		// Each stable row has distinct issue topics in addition to its own inbox.
		n := len(st.ids)
		start, end := i*p.extraTopics/n, (i+1)*p.extraTopics/n
		topics := make([]string, 0, end-start)
		for j := start; j < end; j++ {
			is := st.sf.Issues[j%len(st.sf.Issues)]
			topics = append(topics, contracts.DispatchIssueSubject(strings.ToLower(is.Project), is.Key, ">"))
		}
		return registrationFieldsOf(st.ids[i], topics, false)
	}
	topics := []string{}
	for _, p := range st.pops {
		topics = append(topics, p.topics(p.sessions[i])...)
	}
	return registrationFieldsOf(st.ids[i], topics, st.cfg.mentionFrac > 0)
}

// registrationFieldsOf is that registration for a session id and the topics it follows, which
// the replay's roster builds one of before the session is laid out (newReplayStep). mentions
// advertises the default mention delivery, which is what -mention-frac needs of a session.
func registrationFieldsOf(id string, topics []string, mentions bool) listenerwire.SubscribeRequest {
	capabilities := []string{}
	if mentions {
		capabilities = []string{mentionDelivery}
	}
	return listenerwire.SubscribeRequest{SessionID: id, Dir: "/work/" + id, Title: "load " + id,
		Topics: topics, SelfSubscribed: true, Capabilities: capabilities}
}

// registrationBody is registrationFieldsOf encoded, as the listener receives it.
func registrationBody(id string, topics []string, mentions bool) []byte {
	b, _ := json.Marshal(registrationFieldsOf(id, topics, mentions))
	return b
}

// registerSessions registers every session, 16 at a time. Each body asks for consumer delivery
// with the epoch of the session's NATS connection and, once the session has one, its resume point
// (relaySessions.delivery).
func (st *step) registerSessions(ctx context.Context, ns *natsSessions) *registrar {
	reg := &registrar{listener: &listenerclient.Client{URL: st.cfg.ep.listener, Token: st.cfg.ep.listenerToken, HTTP: &http.Client{Timeout: 10 * time.Second}},
		bodies: make([]listenerwire.SubscribeRequest, len(st.ids)), relay: ns.relay}
	for i := range st.ids {
		reg.bodies[i] = st.registrationFields(i)
	}
	var wg sync.WaitGroup
	sem := make(chan struct{}, 16)
	for i, id := range st.ids {
		sem <- struct{}{}
		wg.Go(func() {
			defer func() { <-sem }()
			if err := reg.register(ctx, i); err != nil {
				if reg.errs.Add(1) <= 5 {
					st.lg.Printf("register %s: %v", id, err)
				}
				return
			}
			reg.ok.Add(1)
		})
	}
	wg.Wait()
	st.lg.Printf("registered %d sessions (%d errors)", reg.ok.Load(), reg.errs.Load())
	d := ns.relay.summary()
	st.lg.Printf("session delivery: %d sessions on consumer delivery, %d with no consumer, %d unanswered",
		d.ConsumerSessions, d.NoConsumerSessions, d.Unanswered)
	return reg
}

// startHeartbeat re-registers one session at a time, so that each one's heartbeat
// (contracts.SessionHeartbeat) is spread evenly, until ctx ends.
func (st *step) startHeartbeat(ctx context.Context, reg *registrar) {
	go func() {
		t := time.NewTicker(contracts.SessionHeartbeat / time.Duration(len(st.ids)))
		defer t.Stop()
		for i := 0; ; i++ {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				go func(i int) {
					if err := reg.register(ctx, i); err != nil && ctx.Err() == nil {
						if reg.heartbeatErrs.Add(1) <= 5 {
							st.lg.Printf("heartbeat %s: %v", st.ids[i], err)
						}
					}
				}(i % len(st.ids))
			}
		}
	}()
}

const listenerChurnWarmup = 22 * time.Minute

type listenerPopulation struct {
	ranges                                          listenerCountRanges
	live, churn, unresponsive, stopped, extraTopics int
	endEvery                                        time.Duration
	endsPerMinute                                   float64
}

func listenerMidpoint(r listenerCountRange) int { return r.Min + (r.Max-r.Min)/2 }

func readListenerPopulation(path string, live int, duration time.Duration) (*listenerPopulation, error) {
	var census listenerCensusReport
	if err := readVerdictJSON(path, &census); err != nil {
		return nil, err
	}
	r := census.Ranges
	for _, bounds := range []listenerCountRange{r.LiveSessions, r.UnresponsiveSessions, r.ListedRows, r.EndedRows, r.StoppedRows, r.Topics} {
		if bounds.Min < 0 || bounds.Max < bounds.Min {
			return nil, fmt.Errorf("%s: invalid count range %+v", path, bounds)
		}
	}
	p := &listenerPopulation{ranges: r, live: live, unresponsive: listenerMidpoint(r.UnresponsiveSessions),
		stopped: listenerMidpoint(r.StoppedRows), endsPerMinute: census.EndsPerMinute}
	listed := live + p.unresponsive
	if live < max(r.LiveSessions.Min, 1) || live > r.LiveSessions.Max || listed < r.ListedRows.Min || listed > r.ListedRows.Max {
		return nil, fmt.Errorf("%s: -sessions %d plus %d unresponsive sessions does not fit the live/listed ranges", path, live, p.unresponsive)
	}
	if p.unresponsive > 0 && duration+contracts.SessionLiveWindow+time.Minute >= envoysession.GoneHorizon {
		return nil, fmt.Errorf("%s: the unresponsive sessions would be gone by the end of this window", path)
	}
	if !finite(census.EndsPerMinute) || census.EndsPerMinute < 0 || (census.EndsPerMinute == 0 && r.EndedRows.Min > 0) {
		return nil, fmt.Errorf("%s: invalid ends_per_minute %g for ended rows %+v", path, census.EndsPerMinute, r.EndedRows)
	}
	if census.EndsPerMinute > 0 {
		// A rotating session lives for about three minutes: long enough to heartbeat, but
		// shorter than InterestRefreshAge. Its inbox-only row can be reaped without being kept.
		churn := math.Ceil(census.EndsPerMinute * (2 * contracts.SessionHeartbeat).Minutes())
		if churn >= float64(live) {
			return nil, fmt.Errorf("%s: %g ends/minute needs %g rotating slots, but there are only %d live sessions", path, census.EndsPerMinute, churn, live)
		}
		p.churn = int(churn)
		p.endEvery = time.Duration(float64(time.Minute) / census.EndsPerMinute)
		if p.endEvery <= 0 {
			return nil, fmt.Errorf("%s: ends_per_minute %g cannot be used as a timer interval", path, p.endsPerMinute)
		}
	}
	// Each registration automatically gets its own inbox topic. A stopped row instead
	// keeps its one public topic. Put the remaining topics on sessions that do not rotate.
	p.extraTopics = listenerMidpoint(r.Topics) - listed - listenerMidpoint(r.EndedRows) - p.stopped
	if p.extraTopics < 0 {
		return nil, fmt.Errorf("%s: the topic range does not accommodate the session rows", path)
	}
	return p, nil
}

func (p *listenerPopulation) checkCounts(c listenerCounts) error {
	for _, field := range []struct {
		name string
		got  int
		want listenerCountRange
	}{
		{"live_sessions", c.LiveSessions, p.ranges.LiveSessions},
		{"unresponsive_sessions", c.UnresponsiveSessions, p.ranges.UnresponsiveSessions},
		{"listed_rows", c.ListedRows, p.ranges.ListedRows},
		{"ended_rows", c.EndedRows, p.ranges.EndedRows},
		{"stopped_rows", c.StoppedRows, p.ranges.StoppedRows},
		{"topics", c.Topics, p.ranges.Topics},
	} {
		if field.got < field.want.Min || field.got > field.want.Max {
			return fmt.Errorf("%s: got %d, census range %d–%d", field.name, field.got, field.want.Min, field.want.Max)
		}
	}
	return nil
}

// censusRegistrar holds the registrations that aren't assigned a delivery-measurement slot.
// Serializing rotation with the pair of reads keeps a stopped session from appearing live in
// one list and gone in the other solely because the generator changed it between the reads.
type censusRegistrar struct {
	plan     *listenerPopulation
	listener *listenerclient.Client
	log      *log.Logger
	mu       sync.Mutex
	err      error
}

func (r *censusRegistrar) register(ctx context.Context, id string, topics []string) error {
	body := registrationFieldsOf(id, topics, false)
	body.Delivery = &listenerwire.SubscribeDelivery{Consumer: true, Epoch: id}
	ans, err := r.listener.Subscribe(ctx, body)
	if err != nil {
		return fmt.Errorf("register census session %s: %w", id, err)
	}
	if ans == nil || ans.Delivery == nil || ans.Delivery.Mode != "consumer" {
		return fmt.Errorf("register census session %s: no consumer in the listener's answer", id)
	}
	return nil
}

func (r *censusRegistrar) start(ctx context.Context, stoppedTopic string) error {
	p := r.plan
	for i := range p.stopped {
		if err := r.register(ctx, fmt.Sprintf("ses-lg-stopped-%d", i), []string{stoppedTopic}); err != nil {
			return err
		}
	}
	slots := make([]string, p.churn)
	for i := range slots {
		slots[i] = fmt.Sprintf("ses-lg-rotate-%d", i)
		if err := r.register(ctx, slots[i], nil); err != nil {
			return err
		}
	}
	warmup := time.Duration(0)
	if len(slots) != 0 {
		warmup = listenerChurnWarmup
		go r.rotate(ctx, slots)
	}
	if p.stopped != 0 {
		// Leave these sessions without another heartbeat. After the gone horizon and one
		// five-minute sweep their public topic, but not their inbox, is kept in a stopped row.
		warmup = max(warmup, envoysession.GoneHorizon+6*time.Minute)
	}
	stall := time.Duration(0)
	if p.unresponsive != 0 {
		stall = contracts.SessionLiveWindow + time.Second
		warmup = max(warmup, stall)
	}
	r.log.Printf("listener census: %d stable live, %d rotating, %d unresponsive, %d stopped; %.3f ends/minute; setup %s",
		p.live-p.churn, p.churn, p.unresponsive, p.stopped, p.endsPerMinute, warmup)
	if !sleepUntil(ctx, time.Now().Add(warmup-stall)) {
		return ctx.Err()
	}
	for i := range p.unresponsive {
		if err := r.register(ctx, fmt.Sprintf("ses-lg-unresponsive-%d", i), nil); err != nil {
			return err
		}
	}
	if !sleepUntil(ctx, time.Now().Add(stall)) {
		return ctx.Err()
	}
	return nil
}

func (r *censusRegistrar) rotate(ctx context.Context, slots []string) {
	ends := time.NewTicker(r.plan.endEvery)
	defer ends.Stop()
	beats := time.NewTicker(contracts.SessionHeartbeat / time.Duration(len(slots)))
	defer beats.Stop()
	for ended, beat := 0, 0; ; {
		select {
		case <-ctx.Done():
			return
		case <-ends.C:
			r.mu.Lock()
			i := ended % len(slots)
			err := r.listener.EndSession(ctx, slots[i])
			if err == nil {
				slots[i] = fmt.Sprintf("ses-lg-rotate-%d", ended+len(slots))
				err = r.register(ctx, slots[i], nil)
			}
			if err != nil {
				r.err = fmt.Errorf("rotate listener session: %w", err)
			}
			r.mu.Unlock()
			if err != nil {
				return
			}
			ended++
		case <-beats.C:
			if err := r.register(ctx, slots[beat%len(slots)], nil); err != nil {
				r.mu.Lock()
				r.err = err
				r.mu.Unlock()
				return
			}
			beat++
		}
	}
}

func (r *censusRegistrar) readBack(ctx context.Context, when string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err != nil {
		return r.err
	}
	sessions, err := r.listener.SessionList(ctx)
	if err != nil {
		return fmt.Errorf("listener census at window %s: %w", when, err)
	}
	interests, err := r.listener.InterestList(ctx)
	if err != nil {
		return fmt.Errorf("listener census at window %s: %w", when, err)
	}
	sample, err := listenerCensus(sessions, interests)
	if err != nil {
		return fmt.Errorf("listener census at window %s: %w", when, err)
	}
	r.log.Printf("listener census at window %s: %+v", when, sample.counts)
	if err := r.plan.checkCounts(sample.counts); err != nil {
		return fmt.Errorf("listener census at window %s: %w", when, err)
	}
	return nil
}
