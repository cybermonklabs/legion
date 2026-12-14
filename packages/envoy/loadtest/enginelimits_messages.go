package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/loadtest/listenerclient"
)

// The agent-message drive: a person's message to an agent's session, timed from its send to the
// request's answer, to the session's receipt of it, and to the agent's first output in the live
// view a person's page holds open (README.md, "The Markdown engine's costs and limits"). The agent
// is the drive's own: a session on the stack's NATS that answers each message at once with one
// output frame. Its live variant registers with the stack's listener as the pi plugin does, so the
// listener and Dispatch both hold it live; its unheld variant is the same agent registered with
// nobody, Dispatch's take-over window included.

const (
	elMessageLive   = "live session"
	elMessageUnheld = "unheld session"

	elMessageOp          = "agent message"
	elMessageDeliveredOp = "agent message, delivered to the session"
	elMessageOutputOp    = "agent message, first output in the live view"

	// elMessageWait bounds each message's wait for its receipt and its output, from its send: well
	// past Dispatch's 12 s take-over window, so the unheld variant's answer comes inside it.
	elMessageWait = 30 * time.Second
	// elMessageViewOpen bounds the live view's open, to the session's replay.
	elMessageViewOpen = 10 * time.Second
	// elMessageSub is the live socket's subscription of the agent view, as the page names one.
	elMessageSub = "agent"
	// elMessageDelivery is the mode of each message: the first a session listing the delivery
	// capabilities in their contract order offers the page.
	elMessageDelivery = "aside"
)

// elMessageCapabilities are the delivery modes the drive's agent advertises
// (DELIVERY_CAPABILITIES in packages/contracts).
var elMessageCapabilities = []string{"aside", "btw", "steer"}

// elMessageMarker finds the marker each message carries, in the relay frame the agent receives and
// in the output frame the live view relays.
var elMessageMarker = regexp.MustCompile(`elmsg[0-9]{12}x`)

// elArrivals is when each marker first arrived somewhere: at the agent, or in the live view.
type elArrivals struct {
	mu   sync.Mutex
	seen map[string]time.Time
	// wake closes at each first arrival, and a new one takes its place.
	wake chan struct{}
}

func newElArrivals() *elArrivals {
	return &elArrivals{seen: map[string]time.Time{}, wake: make(chan struct{})}
}

// note records marker's arrival at at, and reports whether it is the marker's first.
func (a *elArrivals) note(marker string, at time.Time) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, seen := a.seen[marker]; seen {
		return false
	}
	a.seen[marker] = at
	close(a.wake)
	a.wake = make(chan struct{})
	return true
}

// wait answers marker's first arrival, waiting for it until deadline; false when none came by then.
func (a *elArrivals) wait(ctx context.Context, marker string, deadline time.Time) (time.Time, bool) {
	for {
		a.mu.Lock()
		at, seen := a.seen[marker]
		wake := a.wake
		a.mu.Unlock()
		if seen {
			return at, true
		}
		left := time.Until(deadline)
		if left <= 0 {
			return time.Time{}, false
		}
		timer := time.NewTimer(left)
		select {
		case <-wake:
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return time.Time{}, false
		}
		timer.Stop()
	}
}

// elAgent is the drive's agent session on NATS: its relay subject, where a message reaches it as a
// relay frame of its consumer, and its live view's control subject, where it answers the view's
// replay request with an empty history.
type elAgent struct {
	id        string
	conn      *nats.Conn
	delivered *elArrivals
	seq       atomic.Int64
	// epoch, stream and written are the session's consumer delivery: the random epoch of its
	// connection, and its resume point, the stream and the highest sequence it answered done.
	epoch   string
	mu      sync.Mutex
	stream  string
	written uint64
}

// startElAgent connects the agent to url and subscribes its two subjects.
func startElAgent(url, id string) (*elAgent, error) {
	conn, err := nats.Connect(url, nats.Name("loadgen-engine-limits-agent"))
	if err != nil {
		return nil, fmt.Errorf("connect the agent to NATS: %w", err)
	}
	var epoch [12]byte
	_, _ = rand.Read(epoch[:])
	a := &elAgent{id: id, conn: conn, delivered: newElArrivals(), epoch: hex.EncodeToString(epoch[:])}
	a.seq.Store(time.Now().UnixMilli() * 1000)
	if _, err := conn.Subscribe(bus.DeliverSubject(id), a.frame); err != nil {
		conn.Close()
		return nil, err
	}
	if _, err := conn.Subscribe(contracts.AgentStreamControlSubject(id), a.control); err != nil {
		conn.Close()
		return nil, err
	}
	if err := conn.Flush(); err != nil {
		conn.Close()
		return nil, err
	}
	return a, nil
}

// frame takes one relay frame as the plugin does: the connection probe answered done and nothing
// more, any other frame answered received, then done once the agent has answered each message it
// carries with its first output.
func (a *elAgent) frame(m *nats.Msg) {
	if m.Header.Get(bus.ConnectionProbeHeader) == "1" {
		if m.Reply != "" {
			_ = m.Respond(relayReplyDone)
		}
		return
	}
	at := time.Now()
	if m.Reply != "" {
		_ = m.Respond(relayReplyReceived)
	}
	for _, marker := range elMessageMarker.FindAll(m.Data, -1) {
		if a.delivered.note(string(marker), at) {
			a.answer(string(marker))
		}
	}
	if m.Reply != "" {
		_ = m.Respond(relayReplyDone)
	}
	seq, _ := strconv.ParseUint(m.Header.Get(relayHeaderStreamSeq), 10, 64)
	a.mu.Lock()
	if stream := m.Header.Get(relayHeaderStreamID); stream != "" && stream != a.stream {
		a.stream, a.written = stream, 0
	}
	a.written = max(a.written, seq)
	a.mu.Unlock()
}

// answer publishes the agent's first output to marker's message: the opening of an assistant turn
// that names it (AgentStreamFrame in packages/contracts/src/agent-stream.ts).
func (a *elAgent) answer(marker string) {
	now := time.Now().UnixMilli()
	frame, err := json.Marshal(map[string]any{
		"v": contracts.AgentStreamProtocol, "kind": "message", "seq": a.seq.Add(1), "publishedAt": now,
		"message": map[string]any{
			"id": "answer-" + marker, "role": "assistant", "at": now, "streaming": true,
			"parts": []map[string]string{{"type": "text", "text": "Answering " + marker}},
		},
	})
	if err == nil {
		_ = a.conn.Publish(contracts.AgentStreamFramesSubject(a.id), frame)
	}
}

// control answers the live view's replay request with an empty history, as a session that has said
// nothing yet does; a watch, which asks no answer, gets none.
func (a *elAgent) control(m *nats.Msg) {
	var request struct {
		Type string `json:"type"`
	}
	if m.Reply == "" || json.Unmarshal(m.Data, &request) != nil || request.Type != "replay" {
		return
	}
	replay, err := json.Marshal(map[string]any{"v": contracts.AgentStreamProtocol, "session_id": a.id, "frames": []any{}})
	if err == nil {
		_ = m.Respond(replay)
	}
}

// registration is the agent's registration with the listener, the same at every heartbeat but for
// its resume point: a self-subscribed session following no topic that advertises the delivery modes
// and asks for consumer delivery.
func (a *elAgent) registration() listenerwire.SubscribeRequest {
	delivery := &listenerwire.SubscribeDelivery{Consumer: true, Epoch: a.epoch}
	a.mu.Lock()
	if a.stream != "" && a.written > 0 {
		delivery.Resume = &listenerwire.SubscribeResume{StreamID: a.stream, Seq: new(a.written)}
	}
	a.mu.Unlock()
	return listenerwire.SubscribeRequest{SessionID: a.id, Dir: "/work/" + a.id, Title: "engine-limits agent",
		Topics: []string{}, SelfSubscribed: true, Capabilities: elMessageCapabilities, Delivery: delivery}
}

// register registers the agent with the listener, and refuses an answer that gives it no consumer,
// since nothing else delivers to a session.
func (a *elAgent) register(ctx context.Context, listener *listenerclient.Client) error {
	answer, err := listener.Subscribe(ctx, a.registration())
	if err != nil {
		return fmt.Errorf("register the agent %s with the listener: %w", a.id, err)
	}
	if answer == nil || answer.Delivery == nil || answer.Delivery.Mode != sessionDeliveryConsumer {
		return fmt.Errorf("the listener gave the agent %s no consumer delivery", a.id)
	}
	a.mu.Lock()
	if answer.Delivery.StreamID != "" && answer.Delivery.StreamID != a.stream {
		a.stream, a.written = answer.Delivery.StreamID, 0
	}
	a.mu.Unlock()
	return nil
}

func (a *elAgent) close() { a.conn.Close() }

// elSessionID is a fresh session id: a random UUID, which is all a live view takes.
func elSessionID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// elAgentViewMessage is the part of a live socket frame the agent view reads.
type elAgentViewMessage struct {
	Type    string          `json:"type"`
	Sub     string          `json:"sub"`
	Event   string          `json:"event"`
	Data    json.RawMessage `json:"data"`
	Reason  string          `json:"reason"`
	Code    string          `json:"code"`
	Message string          `json:"message"`
}

// openAgentView opens the live socket as person-0 and subscribes it to sessionID's agent view, as
// the page does, and waits for the view to stand: its responder verdict, then, for a session that
// answers, its replay. From then on it notes in outputs each marker an output frame of the view
// carries, and subscribes the view again whenever Dispatch ends it, as the page does.
func (r *elRun) openAgentView(ctx context.Context, sessionID string, outputs *elArrivals) (*websocket.Conn, error) {
	target, err := liveSocketURL(r.base)
	if err != nil {
		return nil, err
	}
	dialer := &websocket.Dialer{HandshakeTimeout: elMessageViewOpen}
	conn, resp, err := dialer.DialContext(ctx, target, http.Header{"X-Dispatch-User": {"person-0"}})
	if err != nil {
		if resp != nil {
			_ = resp.Body.Close()
			return nil, fmt.Errorf("open the live socket: %d %w", resp.StatusCode, err)
		}
		return nil, fmt.Errorf("open the live socket: %w", err)
	}
	subscribe := map[string]any{"type": "subscribe", "sub": elMessageSub, "view": map[string]string{"kind": "agent", "session_id": sessionID}}
	if err := conn.WriteJSON(subscribe); err != nil {
		_ = conn.Close()
		return nil, err
	}
	_ = conn.SetReadDeadline(time.Now().Add(elMessageViewOpen))
	for standing := false; !standing; {
		_, data, err := conn.ReadMessage()
		if err != nil {
			_ = conn.Close()
			return nil, fmt.Errorf("the agent view of %s did not stand within %s: %w", sessionID, elMessageViewOpen, err)
		}
		var m elAgentViewMessage
		if json.Unmarshal(data, &m) != nil || m.Sub != elMessageSub {
			continue
		}
		switch {
		case m.Type == "error":
			_ = conn.Close()
			return nil, fmt.Errorf("the agent view of %s was refused: %s: %s", sessionID, m.Code, m.Message)
		case m.Type == "agent" && m.Event == "responder":
			var verdict struct {
				Responding bool `json:"responding"`
			}
			standing = json.Unmarshal(m.Data, &verdict) == nil && !verdict.Responding
		case m.Type == "agent" && m.Event == "replay":
			standing = true
		}
	}
	_ = conn.SetReadDeadline(time.Time{})
	go func() {
		for {
			_, data, err := conn.ReadMessage()
			if err != nil {
				return
			}
			at := time.Now()
			var m elAgentViewMessage
			if json.Unmarshal(data, &m) != nil || m.Sub != elMessageSub {
				continue
			}
			switch {
			case m.Type == "agent" && m.Event == "frame":
				for _, marker := range elMessageMarker.FindAll(m.Data, -1) {
					outputs.note(string(marker), at)
				}
			case m.Type == "ended":
				r.lg.Printf("the agent view of %s ended (%s); subscribed again", sessionID, m.Reason)
				_ = conn.WriteJSON(subscribe)
			case m.Type == "error":
				r.lg.Printf("the agent view of %s: %s: %s", sessionID, m.Code, m.Message)
			}
		}
	}()
	return conn, nil
}

// agentMessages times samples messages from person-0 to the drive's agent in variant: registered
// with the stack's listener and kept live by its heartbeat (elMessageLive), or registered with
// nobody (elMessageUnheld). Each message is one request record and the two arrivals after it, each
// timed from the send and bounded by the run's message wait.
func (r *elRun) agentMessages(ctx context.Context, variant string, samples int) error {
	id := elSessionID()
	agent, err := startElAgent(r.nats, id)
	if err != nil {
		return err
	}
	defer agent.close()
	if variant == elMessageLive {
		listener := &listenerclient.Client{URL: r.listener, Token: r.listenerToken, HTTP: &http.Client{Timeout: 10 * time.Second}}
		if err := agent.register(ctx, listener); err != nil {
			return err
		}
		beat, stop := context.WithCancel(ctx)
		defer stop()
		go func() {
			ticker := time.NewTicker(contracts.SessionHeartbeat)
			defer ticker.Stop()
			for {
				select {
				case <-beat.Done():
					return
				case <-ticker.C:
					if err := agent.register(beat, listener); err != nil && beat.Err() == nil {
						r.lg.Printf("heartbeat of the agent %s: %v", id, err)
					}
				}
			}
		}()
	}
	outputs := newElArrivals()
	view, err := r.openAgentView(ctx, id, outputs)
	if err != nil {
		return err
	}
	defer view.Close()
	r.lg.Printf("agent messages to the %s %s", variant, id)
	wait := r.messageWait
	if wait == 0 {
		wait = elMessageWait
	}
	for sample := 1; sample <= samples; sample++ {
		r.marker++
		marker := fmt.Sprintf("elmsg%012dx", r.marker)
		body := "Engine limits: a person's message to the agent, " + marker
		doc := elDocument{Name: variant, Bytes: len(body)}
		var started time.Time
		var delivered, shown time.Time
		var gotDelivered, gotShown bool
		r.measure(ctx, elMessageOp, doc, sample, func(ctx context.Context) elAnswer {
			started = time.Now()
			answer := r.request(ctx, http.MethodPost, "/api/v1/agents/"+id+"/messages", "person-0",
				map[string]any{"body": body, "delivery": elMessageDelivery}, map[string]string{
					contracts.DispatchMessageSourceHeader: contracts.DispatchLiveViewMessageSource,
					contracts.IdempotencyKeyHeader:        "engine-limits-" + marker,
				})
			answer.started = started
			deadline := started.Add(wait)
			delivered, gotDelivered = agent.delivered.wait(ctx, marker, deadline)
			shown, gotShown = outputs.wait(ctx, marker, deadline)
			return answer
		})
		r.arrival(elMessageDeliveredOp, doc, sample, started, delivered, gotDelivered, wait)
		r.arrival(elMessageOutputOp, doc, sample, started, shown, gotShown, wait)
	}
	return nil
}

// arrival records one message's arrival under op, timed from its send, or as a failure where none
// came within wait.
func (r *elRun) arrival(op string, doc elDocument, sample int, started, at time.Time, arrived bool, wait time.Duration) {
	sent := started.UTC()
	rec := elRecord{Op: op, Doc: doc.Name, Bytes: doc.Bytes, Sample: sample, StartedAt: &sent}
	if arrived {
		rec.Status, rec.ElapsedMs = http.StatusOK, float64(at.Sub(started))/1e6
	} else {
		rec.Note = fmt.Sprintf("none within %s of the send", wait)
	}
	r.file.Records = append(r.file.Records, rec)
	r.lg.Printf("%s %s #%d: %d %.0f ms %s", op, doc.Name, sample, rec.Status, rec.ElapsedMs, rec.Note)
}

// elMessageRowsAmiss names each agent-message row that does not measure what it is for: a live
// session's row that counts a failed request or a message that never arrived, and an unheld
// session's arrival row that counts a message that did arrive, which makes it no control.
func elMessageRowsAmiss(summaries []elSummary) []string {
	var amiss []string
	for _, s := range summaries {
		switch {
		case s.Op != elMessageOp && s.Op != elMessageDeliveredOp && s.Op != elMessageOutputOp:
		case s.Doc == elMessageLive && s.Failures > 0:
			amiss = append(amiss, fmt.Sprintf("%s to the %s: %d of %d failed", s.Op, s.Doc, s.Failures, s.N))
		case s.Doc == elMessageUnheld && s.Op != elMessageOp && s.Failures < s.N:
			amiss = append(amiss, fmt.Sprintf("%s to the %s: %d of %d arrived", s.Op, s.Doc, s.N-s.Failures, s.N))
		}
	}
	return amiss
}
