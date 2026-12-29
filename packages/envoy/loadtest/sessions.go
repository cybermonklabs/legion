package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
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
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/loadtest/listenerclient"
	"github.com/sjawhar/envoy/natsconn"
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

func envelopeEvent(data []byte) (id int64, typ string, ok bool) {
	var env contracts.Envelope
	if json.Unmarshal(data, &env) != nil {
		return 0, "", false
	}
	var ev framedEvent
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

type registrar struct {
	listener      *listenerclient.Client
	bodies        []listenerwire.SubscribeRequest
	ok, errs      atomic.Int64
	heartbeatErrs atomic.Int64
	relay         *relaySessions
}

// A listener whose bus is slow under many registrations answers one with 503 and asks for it again.
const registrationTries = 6

func (r *registrar) register(ctx context.Context, i, tries int) error {
	body := r.bodies[i]
	body.Delivery = r.relay.delivery(i)
	ans, err := r.listener.Subscribe(ctx, body)
	var refusal *listenerclient.Refusal
	for try := 1; errors.As(err, &refusal); try++ {
		if refusal.Status != http.StatusServiceUnavailable || try == tries {
			return fmt.Errorf("%d %s", refusal.Status, trunc(refusal.Body))
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(try) * time.Second):
		}
		ans, err = r.listener.Subscribe(ctx, body)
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

func (st *step) registrationFields(i int) listenerwire.SubscribeRequest {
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
	reg := &registrar{listener: &listenerclient.Client{URL: st.cfg.ep.listener, Token: st.cfg.ep.listenerToken,
		HTTP: &http.Client{Timeout: 10 * time.Second, Transport: keepingTransport(driverIdleConns)}},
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
			if err := reg.register(ctx, i, registrationTries); err != nil {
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
					if err := reg.register(ctx, i, 1); err != nil && ctx.Err() == nil {
						if reg.heartbeatErrs.Add(1) <= 5 {
							st.lg.Printf("heartbeat %s: %v", st.ids[i], err)
						}
					}
				}(i % len(st.ids))
			}
		}
	}()
}
