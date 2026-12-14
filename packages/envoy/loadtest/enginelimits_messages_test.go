package main

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
)

// messageStack is a fake of the stack the agent-message drive runs on: a listener that holds each
// session registered with it, and a Dispatch that hands a message to a session the listener holds
// as a relay frame on that session's relay subject before it answers, and answers a message to any
// other session only after its take-over window, delivering nothing, as Dispatch's queue for an
// unknown session does. Its live socket relays a session's agent stream as Dispatch's agent view
// does: the responder verdict and the replay first, then each frame the session publishes.
type messageStack struct {
	t      *testing.T
	nc     *nats.Conn
	window time.Duration

	mu         sync.Mutex
	registered map[string]listenerwire.SubscribeRequest
	sends      []http.Header
	replies    map[string][]string
}

func newMessageStack(t *testing.T, window time.Duration) (*messageStack, string, *httptest.Server, *httptest.Server) {
	_, url := testnats.Start(t)
	nc, err := nats.Connect(url)
	if err != nil {
		t.Fatalf("connect the fake Dispatch to NATS: %v", err)
	}
	t.Cleanup(nc.Close)
	s := &messageStack{t: t, nc: nc, window: window, registered: map[string]listenerwire.SubscribeRequest{}, replies: map[string][]string{}}
	listener := httptest.NewServer(http.HandlerFunc(s.listen))
	t.Cleanup(listener.Close)
	dispatch := httptest.NewServer(http.HandlerFunc(s.dispatch))
	t.Cleanup(dispatch.Close)
	return s, url, listener, dispatch
}

func (s *messageStack) listen(w http.ResponseWriter, req *http.Request) {
	var registration listenerwire.SubscribeRequest
	if req.URL.Path != "/v1/interests/subscribe" || req.Header.Get("Authorization") != "Bearer listener-token" ||
		json.NewDecoder(req.Body).Decode(&registration) != nil {
		http.Error(w, "refused", http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	s.registered[registration.SessionID] = registration
	s.mu.Unlock()
	_, _ = io.WriteString(w, `{"session_id":"`+registration.SessionID+`","delivery":{"mode":"consumer","stream_id":"stream-1"}}`)
}

func (s *messageStack) dispatch(w http.ResponseWriter, req *http.Request) {
	if req.URL.Path == "/ws/live" {
		s.live(w, req)
		return
	}
	session, ok := strings.CutSuffix(strings.TrimPrefix(req.URL.Path, "/api/v1/agents/"), "/messages")
	var body struct {
		Body string `json:"body"`
	}
	if !ok || req.Method != http.MethodPost || json.NewDecoder(req.Body).Decode(&body) != nil {
		http.NotFound(w, req)
		return
	}
	s.mu.Lock()
	s.sends = append(s.sends, req.Header.Clone())
	_, live := s.registered[session]
	seq := len(s.sends)
	s.mu.Unlock()
	if !live {
		time.Sleep(s.window)
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"id":"queued"}`)
		return
	}
	envelope, _ := json.Marshal(contracts.Envelope{Payload: `{"body":` + strconv.Quote(body.Body) + `}`})
	inbox := nats.NewInbox()
	if _, err := s.nc.Subscribe(inbox, func(m *nats.Msg) {
		s.mu.Lock()
		s.replies[session] = append(s.replies[session], string(m.Data))
		s.mu.Unlock()
	}); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	frame := nats.NewMsg(bus.DeliverSubject(session))
	frame.Reply, frame.Data = inbox, envelope
	frame.Header.Set(relayHeaderStreamSeq, strconv.Itoa(seq))
	frame.Header.Set(relayHeaderStreamID, "stream-1")
	if err := s.nc.PublishMsg(frame); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusCreated)
	_, _ = io.WriteString(w, `{"id":"sent"}`)
}

func (s *messageStack) live(w http.ResponseWriter, req *http.Request) {
	conn, err := (&websocket.Upgrader{}).Upgrade(w, req, nil)
	if err != nil {
		return
	}
	defer conn.Close()
	var write sync.Mutex
	send := func(frame any) {
		write.Lock()
		defer write.Unlock()
		_ = conn.WriteJSON(frame)
	}
	for {
		var subscribe struct {
			Type string `json:"type"`
			Sub  string `json:"sub"`
			View struct {
				Kind      string `json:"kind"`
				SessionID string `json:"session_id"`
			} `json:"view"`
		}
		if err := conn.ReadJSON(&subscribe); err != nil {
			return
		}
		if subscribe.Type != "subscribe" || subscribe.View.Kind != "agent" {
			continue
		}
		agentFrame := func(event string, data []byte) map[string]any {
			return map[string]any{"type": "agent", "sub": subscribe.Sub, "event": event, "data": json.RawMessage(data)}
		}
		sub, err := s.nc.Subscribe(contracts.AgentStreamFramesSubject(subscribe.View.SessionID), func(m *nats.Msg) {
			send(agentFrame("frame", m.Data))
		})
		if err != nil {
			return
		}
		defer func() { _ = sub.Unsubscribe() }()
		replay, err := s.nc.Request(contracts.AgentStreamControlSubject(subscribe.View.SessionID), []byte(`{"v":1,"type":"replay"}`), 2*time.Second)
		send(agentFrame("responder", []byte(`{"v":1,"responding":`+strconv.FormatBool(err == nil)+`}`)))
		if err == nil {
			send(agentFrame("replay", replay.Data))
		}
	}
}

// TestALiveSessionsMessageIsTimedToTheSessionAndTheLiveView: the drive's agent, registered with the
// listener, receives each person's message as a relay frame, answers it received then done, and its
// first output reaches the live view; each message is one request row and two arrival rows, each
// timed from the send. The same agent registered with nobody is the control: its messages answer
// only after the take-over window, and none reaches the agent or the live view, which its rows
// count as failures, and no row of either is amiss.
func TestALiveSessionsMessageIsTimedToTheSessionAndTheLiveView(t *testing.T) {
	const window = 300 * time.Millisecond
	stack, natsURL, listener, dispatch := newMessageStack(t, window)
	r := &elRun{base: dispatch.URL, client: dispatch.Client(), pid: os.Getpid(), lg: log.New(io.Discard, "", 0),
		nats: natsURL, listener: listener.URL, listenerToken: "listener-token", messageWait: 2 * time.Second}
	ctx := context.Background()
	if err := r.agentMessages(ctx, elMessageLive, 2); err != nil {
		t.Fatalf("the live session's messages: %v", err)
	}
	if err := r.agentMessages(ctx, elMessageUnheld, 2); err != nil {
		t.Fatalf("the unheld session's messages: %v", err)
	}

	rows := map[[2]string]elSummary{}
	for _, s := range elSummarize(r.file.Records) {
		rows[[2]string{s.Op, s.Doc}] = s
	}
	for _, want := range []struct {
		op, doc     string
		failures    int
		minP50Milli float64
	}{
		{elMessageOp, elMessageLive, 0, 0},
		{elMessageDeliveredOp, elMessageLive, 0, 0},
		{elMessageOutputOp, elMessageLive, 0, 0},
		{elMessageOp, elMessageUnheld, 0, float64(window.Milliseconds())},
		{elMessageDeliveredOp, elMessageUnheld, 2, 0},
		{elMessageOutputOp, elMessageUnheld, 2, 0},
	} {
		got, ok := rows[[2]string{want.op, want.doc}]
		if !ok || got.N != 2 || got.Failures != want.failures || got.ElapsedP50 < want.minP50Milli {
			t.Errorf("%s to the %s: %+v; want 2 messages, %d failed, p50 at least %.0f ms", want.op, want.doc, got, want.failures, want.minP50Milli)
		}
	}
	if amiss := elMessageRowsAmiss(elSummarize(r.file.Records)); len(amiss) > 0 {
		t.Errorf("rows amiss: %v", amiss)
	}
	for i := 0; i+2 < len(r.file.Records); i += 3 {
		request, delivered, output := r.file.Records[i], r.file.Records[i+1], r.file.Records[i+2]
		if request.StartedAt == nil || delivered.StartedAt == nil || !request.StartedAt.Equal(*delivered.StartedAt) || !delivered.StartedAt.Equal(*output.StartedAt) {
			t.Errorf("message %d's rows were timed from different sends: %v, %v, %v", i/3, request.StartedAt, delivered.StartedAt, output.StartedAt)
		}
		if request.Doc == elMessageLive && delivered.ElapsedMs > output.ElapsedMs {
			t.Errorf("message %d reached the live view %.1f ms after its send, before the agent got it at %.1f ms", i/3, output.ElapsedMs, delivered.ElapsedMs)
		}
	}

	stack.mu.Lock()
	defer stack.mu.Unlock()
	if len(stack.registered) != 1 {
		t.Fatalf("the listener holds %d sessions, want the live one alone", len(stack.registered))
	}
	for id, registration := range stack.registered {
		if registration.Delivery == nil || !registration.Delivery.Consumer || !registration.SelfSubscribed ||
			!slices.Contains(registration.Capabilities, elMessageDelivery) || registration.Topics == nil {
			t.Errorf("the live session registered %+v; want consumer delivery, self-subscribed, advertising %s, following no topic", registration, elMessageDelivery)
		}
		if replies := stack.replies[id]; !slices.Equal(replies, []string{"received", "done", "received", "done"}) {
			t.Errorf("the live session answered its relay frames %v; want received then done for each", replies)
		}
	}
	keys := map[string]bool{}
	for _, header := range stack.sends {
		keys[header.Get(contracts.IdempotencyKeyHeader)] = true
		if header.Get(contracts.DispatchMessageSourceHeader) != contracts.DispatchLiveViewMessageSource || header.Get("X-Dispatch-User") != "person-0" {
			t.Errorf("a message was sent with %v; want person-0's send from the live view", header)
		}
	}
	if len(stack.sends) != 4 || len(keys) != 4 || keys[""] {
		t.Errorf("the drive sent %d messages under the keys %v; want 4, each under a key of its own", len(stack.sends), keys)
	}
}
