package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/fixturesession"
	listenersession "github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerclient"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsconn"
)

const sessionWriteTimeout = 10 * time.Second

// natsSessions are the connections that the simulated sessions share. Each session subscribes to its topics and
// to its own mail on the NATS server itself, so a receipt times what Dispatch does and no service behind it.
type natsSessions struct {
	conns       []*nats.Conn
	subs        int
	receipts    *collector[receipt]
	envelopes   envelopeSamples
	undecodable atomic.Int64
	duplicates  atomic.Int64
	mu          sync.Mutex
	seen        map[sessionEvent]struct{}
}

type sessionEvent struct {
	session int
	event   int64
	mail    bool
}

func newNATSSessions() *natsSessions {
	return &natsSessions{receipts: newCollector[receipt](1 << 16), seen: map[sessionEvent]struct{}{},
		envelopes: envelopeSamples{data: map[string][]byte{}, marked: map[string]bool{}}}
}

func (st *step) subscribeSessions() (*natsSessions, error) {
	ns := newNATSSessions()
	for i := range st.cfg.natsConns {
		nc, err := nats.Connect(st.cfg.ep.nats, nats.Name(fmt.Sprintf("loadgen-%d", i)), nats.MaxReconnects(-1))
		if err != nil {
			return ns, fmt.Errorf("nats connect: %w", natsconn.ConnectionError(err))
		}
		ns.conns = append(ns.conns, nc)
	}
	for i := range st.ids {
		subs, err := subscribeTo(ns.conn(i), st.sessionOf(i), func(mail bool) nats.MsgHandler { return ns.receive(i, mail, st.nonce) })
		if err != nil {
			return ns, err
		}
		ns.subs += len(subs)
	}
	for _, nc := range ns.conns {
		if err := nc.Flush(); err != nil {
			return ns, fmt.Errorf("nats flush: %w", err)
		}
	}
	st.lg.Printf("nats: %d subscriptions on %d connections", ns.subs, len(ns.conns))
	return ns, nil
}

func (ns *natsSessions) conn(i int) *nats.Conn { return ns.conns[i%len(ns.conns)] }

func mailSubjects(id string) []string {
	return []string{contracts.LegacyAgentSubject(id), contracts.AgentSubject("*", id), native.DispatchAgentPrefix + "*." + id}
}

func subscribeTo(nc *nats.Conn, s fixturesession.Session, receive func(mail bool) nats.MsgHandler) ([]*nats.Subscription, error) {
	var subs []*nats.Subscription
	for _, of := range []struct {
		subjects []string
		handle   nats.MsgHandler
	}{{s.Topics, receive(false)}, {mailSubjects(s.SessionID), receive(true)}} {
		for _, subject := range of.subjects {
			sub, err := nc.Subscribe(subject, of.handle)
			if err != nil {
				return subs, fmt.Errorf("subscribe %s to %s: %w", s.SessionID, subject, err)
			}
			subs = append(subs, sub)
		}
	}
	return subs, nil
}

// receive counts an event once for each session: Dispatch publishes one again when it got no answer for it.
func (ns *natsSessions) receive(i int, mail bool, nonce int64) nats.MsgHandler {
	return func(m *nats.Msg) {
		now := time.Now().UnixNano()
		id, typ, ok := envelopeEvent(m.Data)
		if !ok {
			ns.undecodable.Add(1)
			return
		}
		if id == 0 {
			return
		}
		key := sessionEvent{session: i, event: id, mail: mail}
		ns.mu.Lock()
		_, seen := ns.seen[key]
		ns.seen[key] = struct{}{}
		ns.mu.Unlock()
		if seen {
			ns.duplicates.Add(1)
			return
		}
		if typ == "" {
			typ = "send"
		}
		if mail {
			typ = "agent." + typ
		}
		ns.envelopes.offer(typ, m.Data, nonce)
		ns.receipts.add(receipt{EventID: id, Recv: now, Agent: mail})
	}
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

// registrar holds the sessions that the listener and Dispatch see: each has its list of topics in the log and a
// presence, and no agent runs it.
type registrar struct {
	sessions      []fixturesession.Session
	registered    []bool
	ok, errs      atomic.Int64
	heartbeatErrs atomic.Int64
}

func standSession(ctx context.Context, nc *nats.Conn, s fixturesession.Session) error {
	ctx, cancel := context.WithTimeout(ctx, sessionWriteTimeout)
	defer cancel()
	if err := s.List(ctx, nc); err != nil {
		return err
	}
	return s.Beat(ctx, nc)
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

func (st *step) sessionOf(i int) fixturesession.Session {
	var topics []string
	if p := st.cfg.listenerPopulation; p != nil {
		n, docs := len(st.ids), st.routeSeed().DocTopics
		for j := i * p.topics / n; j < (i+1)*p.topics/n; j++ {
			at := j % (len(docs) + len(st.sf.Issues))
			if at < len(docs) {
				topics = append(topics, docs[at])
			} else {
				topics = append(topics, projectIssueTopicOf(st.sf.Issues[at-len(docs)]))
			}
		}
	} else {
		for _, p := range st.pops {
			topics = append(topics, p.topics(p.sessions[i])...)
		}
	}
	return fixturesession.New(st.ids[i], topics...)
}

func (st *step) registerSessions(stand func(i int, s fixturesession.Session) error) *registrar {
	reg := &registrar{sessions: make([]fixturesession.Session, len(st.ids)), registered: make([]bool, len(st.ids))}
	for i := range st.ids {
		reg.sessions[i] = st.sessionOf(i)
	}
	var wg sync.WaitGroup
	sem := make(chan struct{}, 16)
	for i, s := range reg.sessions {
		sem <- struct{}{}
		wg.Go(func() {
			defer func() { <-sem }()
			if err := stand(i, s); err != nil {
				if reg.errs.Add(1) <= 5 {
					st.lg.Printf("register %s: %v", s.SessionID, err)
				}
				return
			}
			reg.ok.Add(1)
			reg.registered[i] = true
		})
	}
	wg.Wait()
	st.lg.Printf("registered %d sessions (%d errors)", reg.ok.Load(), reg.errs.Load())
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
	for i, s := range r.sessions {
		if !r.registered[i] {
			continue
		}
		for _, topic := range s.Topics {
			if id, ok := ofTopic(topic); ok {
				return id, s.SessionID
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
		path := verdictHole.ReplaceAllLiteralString(template, id) + "?sort=session_id"
		type subscriber struct {
			SessionID string `json:"session_id"`
		}
		subscribers, err := readList[subscriber](ctx, a, path, who{})
		if refused := (*listRefusal)(nil); errors.As(err, &refused) && reportedSubscriberRefusal(template, "reported", refused.res) {
			st.lg.Printf("subscriber check: not made, GET %s answered %d %s: Dispatch could not ask the listener", path, refused.res.status, refused.res.code)
			continue
		}
		if err != nil {
			return fmt.Errorf("subscriber check: %w", err)
		}
		if !slices.Contains(subscribers, subscriber{session}) {
			return fmt.Errorf("subscriber check: GET %s names %d subscribers but not %s, which registered that %s's topic: the load would not measure reads that find a subscriber",
				path, len(subscribers), session, kind.name)
		}
		st.lg.Printf("subscriber check: GET %s names %s among %d subscribers", path, session, len(subscribers))
	}
	return nil
}

// startHeartbeat repeats each session's presence, and the record of a read service, since none runs beside this
// load: without the record the listener cannot say that a session is gone.
func (st *step) startHeartbeat(ctx context.Context, ns *natsSessions, reg *registrar) {
	write := func(what string, one func(context.Context) error) {
		wctx, cancel := context.WithTimeout(ctx, sessionWriteTimeout)
		defer cancel()
		if err := one(wctx); err != nil && ctx.Err() == nil {
			if reg.heartbeatErrs.Add(1) <= 5 {
				st.lg.Printf("heartbeat of %s: %v", what, err)
			}
		}
	}
	hear := func() {
		write("the read service", func(ctx context.Context) error { return fixturesession.Hear(ctx, ns.conns[0]) })
	}
	hear()
	go func() {
		beat := time.NewTicker(contracts.SessionHeartbeat / time.Duration(len(reg.sessions)))
		defer beat.Stop()
		service := time.NewTicker(fixturesession.BeatEvery)
		defer service.Stop()
		for i := 0; ; {
			select {
			case <-ctx.Done():
				return
			case <-service.C:
				go hear()
			case <-beat.C:
				at := i % len(reg.sessions)
				s := reg.sessions[at]
				go write(s.SessionID, func(ctx context.Context) error { return s.Beat(ctx, ns.conn(at)) })
				i++
			}
		}
	}()
}

// listenerPopulation is how many sessions past the live window stand beside the step's own ones, and how many
// topics those follow together, so that the listener holds what a census counted.
type listenerPopulation struct {
	ranges               listenerCountRanges
	unresponsive, topics int
}

func listenerMidpoint(r listenerCountRange) int { return r.Min + (r.Max-r.Min)/2 }

func readListenerPopulation(path string, live int, duration time.Duration) (*listenerPopulation, error) {
	var census listenerCensusReport
	if err := readJSONFile(path, &census); err != nil {
		return nil, err
	}
	r := census.Ranges
	for _, bounds := range []listenerCountRange{r.LiveSessions, r.UnresponsiveSessions, r.Topics} {
		if bounds.Min < 0 || bounds.Max < bounds.Min {
			return nil, fmt.Errorf("%s: invalid count range %+v", path, bounds)
		}
	}
	p := &listenerPopulation{ranges: r, unresponsive: listenerMidpoint(r.UnresponsiveSessions), topics: listenerMidpoint(r.Topics)}
	if live < max(r.LiveSessions.Min, 1) || live > r.LiveSessions.Max {
		return nil, fmt.Errorf("%s: -sessions %d does not fit the range of the live sessions", path, live)
	}
	if p.unresponsive > 0 && duration+contracts.SessionLiveWindow+time.Minute >= listenersession.GoneHorizon {
		return nil, fmt.Errorf("%s: the unresponsive sessions would be gone by the end of this window", path)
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
		{"topics", c.Topics, p.ranges.Topics},
	} {
		if field.got < field.want.Min || field.got > field.want.Max {
			return fmt.Errorf("%s: got %d, census range %d–%d", field.name, field.got, field.want.Min, field.want.Max)
		}
	}
	return nil
}

// standUnresponsive gives each unresponsive session one presence and waits until it is past the live window.
func (p *listenerPopulation) standUnresponsive(ctx context.Context, stand func(i int, s fixturesession.Session) error) error {
	if p.unresponsive == 0 {
		return nil
	}
	for i := range p.unresponsive {
		s := fixturesession.New(fmt.Sprintf("ses-lg-unresponsive-%d", i))
		if err := stand(i, s); err != nil {
			return fmt.Errorf("register census session %s: %w", s.SessionID, err)
		}
	}
	if !sleepUntil(ctx, time.Now().Add(contracts.SessionLiveWindow+time.Second)) {
		return ctx.Err()
	}
	return nil
}

func (p *listenerPopulation) readBack(ctx context.Context, listener *listenerclient.Client, when string, lg *log.Logger) error {
	counts, err := readListenerCensus(ctx, listener)
	if err != nil {
		return fmt.Errorf("listener census at window %s: %w", when, err)
	}
	lg.Printf("listener census at window %s: %+v", when, counts)
	if err := p.checkCounts(counts); err != nil {
		return fmt.Errorf("listener census at window %s: %w", when, err)
	}
	return nil
}
