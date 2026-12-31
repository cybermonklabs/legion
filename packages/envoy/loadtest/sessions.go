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
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerclient"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natsconn"
	"github.com/sjawhar/envoy/relaywire"
	"github.com/sjawhar/envoy/roleresolution"
)

type natsSessions struct {
	conns     []*nats.Conn
	subs      int
	receipts  *collector[receipt]
	envelopes envelopeSamples
	relay     *relaySessions
	pulls     *pullSpy
}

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
	ns.relay = newRelaySessions(len(st.ids), len(ns.conns), os.Getenv("LOADTEST_NO_RESUME") == "1")
	for i, id := range st.ids {
		nc := ns.conns[i%len(ns.conns)]
		if _, err := nc.Subscribe(relaywire.DeliverSubject(id), ns.relay.handler(ns, i, contracts.LegacyAgentSubject(id), st.nonce)); err != nil {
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

type envelopeSamples struct {
	mu     sync.Mutex
	data   map[string][]byte
	marked map[string]bool
}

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

const listenerSessionsRoute = "/v1/sessions"

const listenerAnswerLimit = 16 << 20

func newListenerClient(url, token string, sender listenerclient.Doer) *listenerclient.Client {
	return &listenerclient.Client{URL: url, Token: token, HTTP: sender, AnswerLimit: listenerAnswerLimit}
}

type registrar struct {
	listener      *listenerclient.Client
	bodies        []listenerwire.SubscribeRequest
	registered    []bool
	ok, errs      atomic.Int64
	heartbeatErrs atomic.Int64
	relay         *relaySessions
}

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
	if ans.Delivery != nil {
		mode, streamID = ans.Delivery.Mode, ans.Delivery.StreamID
	}
	r.relay.answered(i, mode, streamID)
	return nil
}

func projectIssueTopicOf(is seedIssue) string {
	return contracts.DispatchIssueSubject(is.Project, is.Key, ">")
}

func documentTopicOf(project, slug string) string {
	return "notifications.dispatch.document." + project + "." + slug + ".>"
}

func (st *step) routeSeed() *routeSeedIDs {
	for _, p := range st.pops {
		for _, rt := range p.routes.Routes {
			if rt.seedIDs != nil {
				return rt.seedIDs
			}
		}
	}
	return new(routeSeedIDs)
}

func (st *step) registrationFields(i int) listenerwire.SubscribeRequest {
	if p := st.cfg.listenerPopulation; p != nil {
		n, docs := len(st.ids), st.routeSeed().DocTopics
		start, end := i*p.extraTopics/n, (i+1)*p.extraTopics/n
		topics := make([]string, 0, end-start)
		for j := start; j < end; j++ {
			at := j % (len(docs) + len(st.sf.Issues))
			if at < len(docs) {
				topics = append(topics, docs[at])
			} else {
				topics = append(topics, projectIssueTopicOf(st.sf.Issues[at-len(docs)]))
			}
		}
		return registrationFieldsOf(st.ids[i], topics, false)
	}
	topics := []string{}
	for _, p := range st.pops {
		topics = append(topics, p.topics(p.sessions[i])...)
	}
	return registrationFieldsOf(st.ids[i], topics, st.cfg.mentionFrac > 0)
}

func registrationFieldsOf(id string, topics []string, mentions bool) listenerwire.SubscribeRequest {
	capabilities := []string{}
	if mentions {
		capabilities = []string{mentionDelivery}
	}
	return listenerwire.SubscribeRequest{SessionID: id, Dir: "/work/" + id, Title: "load " + id,
		Topics: topics, SelfSubscribed: true, Capabilities: capabilities}
}

func registrationBody(id string, topics []string, mentions bool) []byte {
	b, _ := json.Marshal(registrationFieldsOf(id, topics, mentions))
	return b
}

func (st *step) registerSessions(ctx context.Context, ns *natsSessions) *registrar {
	reg := &registrar{listener: newListenerClient(st.cfg.ep.listener, st.cfg.ep.listenerToken, &http.Client{Timeout: 10 * time.Second}),
		bodies: make([]listenerwire.SubscribeRequest, len(st.ids)), registered: make([]bool, len(st.ids)), relay: ns.relay}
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
			reg.registered[i] = true
		})
	}
	wg.Wait()
	st.lg.Printf("registered %d sessions (%d errors)", reg.ok.Load(), reg.errs.Load())
	d := ns.relay.summary()
	st.lg.Printf("session delivery: %d sessions on consumer delivery, %d with no consumer, %d unanswered",
		d.ConsumerSessions, d.NoConsumerSessions, d.Unanswered)
	return reg
}

func (st *step) reads(path string) bool {
	return slices.ContainsFunc(st.pops, func(p *population) bool {
		return slices.ContainsFunc(p.routes.Routes, func(rt route) bool { return rt.reads(path) })
	})
}

func issueOfTopic(topic string) (key string, ok bool) {
	rest, ok := strings.CutPrefix(topic, contracts.DispatchIssueTopicPrefix)
	rest = strings.TrimSuffix(rest, ".>")
	return rest[strings.LastIndexByte(rest, '.')+1:], ok
}

func (r *registrar) follower(ofTopic func(topic string) (id string, ok bool)) (id, session string) {
	for i, body := range r.bodies {
		if !r.registered[i] {
			continue
		}
		for _, topic := range body.Topics {
			if id, ok := ofTopic(topic); ok {
				return id, body.SessionID
			}
		}
	}
	return "", ""
}

func (st *step) checkSubscribers(ctx context.Context, a *api, reg *registrar) error {
	for _, kind := range []struct {
		name, route string
		ofTopic     func(topic string) (id string, ok bool)
	}{
		{"issue", issueSubscribersRoute, issueOfTopic},
		{"document", documentSubscribersRoute, st.routeSeed().documentOfTopic},
	} {
		if !st.reads(kind.route) {
			continue
		}
		id, session := reg.follower(kind.ofTopic)
		if session == "" {
			st.lg.Printf("subscriber check: not made, no session registered the topic of a seeded %s", kind.name)
			continue
		}
		template := "/api/v2" + kind.route
		path := verdictHole.ReplaceAllLiteralString(template, id)
		subscribers, res, err := a.subscribers(ctx, path)
		if reportedSubscriberRefusal(template, "reported", res) {
			st.lg.Printf("subscriber check: not made, GET %s answered %d %s: Dispatch could not ask the listener", path, res.status, res.code)
			continue
		}
		if err != nil {
			return fmt.Errorf("subscriber check: %w", err)
		}
		if !subscribers[session] {
			return fmt.Errorf("subscriber check: GET %s names %d subscribers but not %s, which registered that %s's topic: the load would not measure reads that find a subscriber",
				path, len(subscribers), session, kind.name)
		}
		st.lg.Printf("subscriber check: GET %s names %s among %d subscribers", path, session, len(subscribers))
	}
	return nil
}

const (
	subscriberPage  = 200
	subscriberWalks = 7
)

func (a *api) subscribers(ctx context.Context, path string) (map[string]bool, callResult, error) {
	for range subscriberWalks {
		sessions := map[string]bool{}
		for offset := 0; ; offset += subscriberPage {
			page := fmt.Sprintf("%s?limit=%d&offset=%d", path, subscriberPage, offset)
			res := a.callRetry(ctx, http.MethodGet, page, who{}, nil)
			if !res.ok() {
				return nil, res, fmt.Errorf("GET %s: %d %s %v, want 200", page, res.status, trunc(res.body), res.err)
			}
			var listed struct {
				Items []struct {
					SessionID string `json:"session_id"`
				} `json:"items"`
				Total *int `json:"total"`
			}
			if err := json.Unmarshal(res.body, &listed); err != nil {
				return nil, res, fmt.Errorf("GET %s: %w", page, err)
			}
			if listed.Items == nil || listed.Total == nil {
				return nil, res, fmt.Errorf("GET %s answered no items with a total: %s", page, trunc(res.body))
			}
			for _, item := range listed.Items {
				sessions[item.SessionID] = true
			}
			if len(listed.Items) == subscriberPage {
				continue
			}
			if len(sessions) == *listed.Total {
				return sessions, res, nil
			}
			break
		}
	}
	return nil, callResult{}, fmt.Errorf("GET %s: the list moved between two pages in each of %d walks", path, subscriberWalks)
}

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
	if err := readJSONFile(path, &census); err != nil {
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
	if p.unresponsive > 0 && duration+contracts.SessionLiveWindow+time.Minute >= roleresolution.GoneHorizon {
		return nil, fmt.Errorf("%s: the unresponsive sessions would be gone by the end of this window", path)
	}
	if !finite(census.EndsPerMinute) || census.EndsPerMinute < 0 || (census.EndsPerMinute == 0 && r.EndedRows.Min > 0) {
		return nil, fmt.Errorf("%s: invalid ends_per_minute %g for ended rows %+v", path, census.EndsPerMinute, r.EndedRows)
	}
	if census.EndsPerMinute > 0 {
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
	if ans.Delivery == nil || ans.Delivery.Mode != "consumer" {
		return fmt.Errorf("register census session %s: no consumer in the listener's answer", id)
	}
	return nil
}

func (r *censusRegistrar) start(ctx context.Context, stopped seedIssue) error {
	p := r.plan
	for i := range p.stopped {
		if err := r.register(ctx, fmt.Sprintf("ses-lg-stopped-%d", i), []string{projectIssueTopicOf(stopped)}); err != nil {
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
		warmup = max(warmup, roleresolution.GoneHorizon+6*time.Minute)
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
	sample, err := readListenerCensus(ctx, r.listener)
	if err != nil {
		return fmt.Errorf("listener census at window %s: %w", when, err)
	}
	r.log.Printf("listener census at window %s: %+v", when, sample.counts)
	if err := r.plan.checkCounts(sample.counts); err != nil {
		return fmt.Errorf("listener census at window %s: %w", when, err)
	}
	return nil
}
