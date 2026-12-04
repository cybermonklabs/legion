// Package listenerfake is the Envoy listener as Dispatch's browser harness stands it up: an
// http.Handler serving the /v1 routes Dispatch's listener client calls (internal/dispatch/envoy,
// client.go) - GET /v1/sessions, GET /v1/interests/ and /v1/interests/<session_id>, POST
// /v1/interests/unsubscribe, GET /v1/roles/<role>, GET /v1/sessions/<session_id>/successors, GET
// /v1/registry/<session_id>, the three GET routes of /v1/legion/agents and POST /v1/messages/send
// - which answer for nothing until a test seeds them through the fixture routes under
// /__fixture/, and /healthz, the harness's readiness probe.
//
// It replaces packages/dispatch/e2e/fake-envoy.ts and keeps that fake's control paths and JSON
// bodies, so the row helpers of e2e/agents.ts send what they sent, with one change: a send is
// held open by a hold a row arms and releases (PATCH /__fixture/sessions/<id> with send_hold), not
// by a fixed delay, and send_delay_ms is gone. Each control body is decoded with unknown members
// refused, and a body that does not decode answers 400 naming the member, so a helper that drifts
// from this fake fails at once.
//
// Each product answer is written from listenerwire's types, the bodies the real listener
// (cmd/listener) writes, and where fake-envoy.ts answered otherwise than the real listener the
// fake takes the real listener's answer. TestTheFakeListenerAnswersAsTheListenerDoes
// (cmd/listener/fake_listener_contract_test.go) holds each product answer to the listener's real
// /v1 handler, and to the member-shape captures under cmd/listener/testdata/fake-listener-answers.
// Every answer the fake writes is declared in fakeAnswers (answers.go), each with the id of its row
// of testdata/answer-inventory.tsv.
//
// With a bus (Config.NATSURLs) the fake also reads what the stack's Dispatch publishes on the
// agent subjects (GET /__fixture/bus-frames), and writes a role's claim into the listener's own
// buckets on the bus (PUT and DELETE /__fixture/role-claims/<role>), since Dispatch's outbox reads
// those buckets itself rather than ask the listener.
//
// It verifies no caller: the real listener's routes take its bearer token, and this fake reads
// none.
package listenerfake

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
)

// Config is what New builds a fake from. Its zero value is a fake with no bus, on the wall clock.
type Config struct {
	// NATSURLs are the servers of the stack's bus, the one its Dispatch publishes through: the
	// launcher passes DISPATCH_E2E_NATS_URLS, split at its commas. None is a stack with no bus,
	// whose bus routes answer 409 (noBus).
	NATSURLs []string
	// Now is the fake's clock: the moment a session seeded with no last_seen reads as seen, and the
	// moment a role claim is stamped with. Nil is time.Now.
	Now func() time.Time
}

// Fake is the fake Envoy listener. It holds every fixture in memory, one state for every caller,
// as fake-envoy.ts did. Each request reads and writes that state under one lock, taken after its
// body is read and given back before its answer is written, so a caller slow to send or to read
// holds no other request. A held send waits with the lock given back, and a bus call is made with
// it given back too.
type Fake struct {
	now func() time.Time
	// bus is the fake's link to the stack's bus, nil with no bus.
	bus *busLink

	mu     sync.Mutex
	state  state
	closed bool
}

// The states of a session's record (SessionPatch.Record): present, the state a seeded session
// starts in; absent, a session that has ended, gone from the store and from the list; and
// unreadable, a store read that does not answer.
const (
	recordPresent    = "present"
	recordAbsent     = "absent"
	recordUnreadable = "unreadable"
)

// The states of the two list reads (Lists.State) and of the Legion agent registry
// (LegionRegistry.State), and the Retry-After of a refilling answer unless a test sets its own:
// the real listener's (listRefillingRetryAfter in cmd/listener).
const (
	stateOK                    = "ok"
	listsRefilling             = "refilling"
	listsDown                  = "down"
	registryUnopened           = "unopened"
	registryUnreadable         = "unreadable"
	refillingRetryAfterSeconds = 5
)

// state is every piece of fixture state the fake holds. PUT /__fixture/reset replaces it whole;
// the session reseed replaces it too, carrying over by name what is to outlive a reseed
// (seedSessions).
type state struct {
	sessions []SessionSeed
	// live is the listener's in-memory list of sessions, which a test drops a session from to model
	// that list refilling (SessionPatch.Live).
	live map[string]bool
	// records is what the session store holds per id; an id named by no entry is present.
	records map[string]string
	// states is the state the listener's record puts each session in; an id named by no entry is
	// live.
	states map[string]listenerwire.SessionState
	// stopped is the ids the listener knows only by a known-session record: no entry of its
	// registry stands for any of them.
	stopped map[string]bool
	// sendStates is what a send to a session with an entry answers of its connection, for an
	// entry whose process had gone by the send; an id named by no entry is connected.
	sendStates   map[string]string
	sendStatuses map[string]int
	// sendHolds is the sessions whose sends are held once recorded (SessionPatch.SendHold).
	sendHolds map[string]bool
	// holds is every send held open now, oldest first.
	holds        []*hold
	interests    []Interest
	legionAgents []LegionAgent
	// legionRegistry is how the three Legion agent registry reads answer.
	legionRegistry string
	sent           []*SentMessage
	// published is the envelope the fake answered first for each (idempotency key, recipient)
	// pair, the stream's own duplicate window for the life of the fixture.
	published        map[string]contracts.Envelope
	unsubscribeCalls []listenerwire.UnsubscribeRequest
	lists            string
	// listsRetryAfter is the Retry-After of a refilling answer, in seconds.
	listsRetryAfter int
	// busFrames is what the stack's Dispatch published on the agent subjects since the last
	// reset, oldest first.
	busFrames []BusFrame
}

func emptyState() state {
	return state{
		sessions:         []SessionSeed{},
		live:             map[string]bool{},
		records:          map[string]string{},
		states:           map[string]listenerwire.SessionState{},
		stopped:          map[string]bool{},
		sendStates:       map[string]string{},
		sendStatuses:     map[string]int{},
		sendHolds:        map[string]bool{},
		interests:        []Interest{},
		legionAgents:     []LegionAgent{},
		legionRegistry:   stateOK,
		sent:             []*SentMessage{},
		published:        map[string]contracts.Envelope{},
		unsubscribeCalls: []listenerwire.UnsubscribeRequest{},
		lists:            stateOK,
		listsRetryAfter:  refillingRetryAfterSeconds,
		busFrames:        []BusFrame{},
	}
}

// New builds a fake listener that answers for no session, its lists and its Legion agent
// registry readable, with a bus when cfg names one. It connects to that bus and subscribes its
// read of the agent subjects before it returns, so the bus holds the subscription before anything
// the harness starts after the fake publishes; a bus it cannot reach is reported by /healthz and
// by every bus route (busLink.unreachable).
func New(cfg Config) *Fake {
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	f := &Fake{now: now, state: emptyState()}
	if len(cfg.NATSURLs) > 0 {
		f.bus = f.connect(cfg.NATSURLs)
	}
	return f
}

// Close releases every send the fake holds open, so each answers, ends its read of the bus and
// closes its bus connection. A send that arrives after Close is not held. Every Close after the
// first does nothing.
func (f *Fake) Close() {
	f.mu.Lock()
	if f.closed {
		f.mu.Unlock()
		return
	}
	f.closed = true
	f.releaseHolds(func(*hold) bool { return true })
	f.mu.Unlock()
	if f.bus != nil && f.bus.conn != nil {
		f.bus.conn.Close()
	}
}

// request is one request as the fake's handlers read it: the request itself, its path as the
// client sent it, percent-encoding kept (as fake-envoy.ts read url.pathname), and its whole body.
type request struct {
	*http.Request
	path string
	body []byte
}

// reply is a handler's answer: its status, the value its JSON body encodes (or text, a plain-text
// body, where it is not nil), and its Retry-After, empty for none.
type reply struct {
	status     int
	body       any
	text       string
	retryAfter string
}

// written is a reply encoded, ready to write: encoded under the fake's lock, so no later request
// changes what it holds.
type written struct {
	status      int
	contentType string
	retryAfter  string
	body        []byte
}

func (r reply) encode() written {
	if r.text != "" {
		return written{status: r.status, contentType: "text/plain;charset=utf-8", retryAfter: r.retryAfter, body: []byte(r.text)}
	}
	// Every body is one of the fake's own types or listenerwire's, each of which marshals.
	encoded, _ := json.Marshal(r.body)
	return written{status: r.status, contentType: "application/json", retryAfter: r.retryAfter, body: append(encoded, '\n')}
}

// ServeHTTP answers one request, matching its method and its path as fake-envoy.ts did: the
// product routes, then the fixture routes, then /healthz for any method, and a plain-text 404 for
// everything else.
func (f *Fake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// A body cut short is answered as what arrived of it: a control body that does not decode is
	// refused, and a product route reads what it can, as it reads a body that is not JSON.
	body, _ := io.ReadAll(r.Body)
	answer, ok := f.answer(request{Request: r, path: r.URL.EscapedPath(), body: body})
	if !ok {
		// A held send whose caller went away before its release: there is nobody to answer.
		return
	}
	if answer.retryAfter != "" {
		w.Header().Set("Retry-After", answer.retryAfter)
	}
	w.Header().Set("Content-Type", answer.contentType)
	w.WriteHeader(answer.status)
	// An error here is the connection's, which leaves nobody to answer.
	_, _ = w.Write(answer.body)
}

// answer is r's answer, and false for a held send whose caller went away (send). The send route
// and the bus routes run outside the lock for as long as they wait; every other route answers
// under it.
func (f *Fake) answer(r request) (written, bool) {
	switch {
	case r.Method == http.MethodPost && r.path == "/v1/messages/send":
		return f.send(r)
	case r.path == "/healthz":
		return f.healthz().encode(), true
	}
	if answer, ok := f.busRoute(r); ok {
		return answer.encode(), true
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	answer, ok := f.product(r)
	if !ok {
		answer, ok = f.fixture(r)
	}
	if !ok {
		answer = reply{status: http.StatusNotFound, text: "not found"}
	}
	return answer.encode(), true
}

// healthz is /healthz's answer: {ok: true}, the harness's readiness probe, once the fake reads its
// bus or has none to read; and 503 naming why while the bus it was given did not answer its
// connect (busLink.unreachable).
func (f *Fake) healthz() reply {
	if refused, ok := f.bus.unreachable(); ok {
		return refused
	}
	return reply{status: http.StatusOK, body: okBody{OK: true}}
}

// okBody is the body of /healthz and of each fixture write that answers nothing else.
type okBody struct {
	OK bool `json:"ok"`
}

// errorBody is a refusal of a fixture route, {error}, as fake-envoy.ts wrote each.
type errorBody struct {
	Error string `json:"error"`
}

func refusal(status int, message string) reply {
	return reply{status: status, body: errorBody{Error: message}}
}

// busLink is the fake's one connection to the stack's bus, which its read of the agent subjects
// and its writes of role claims share, with the reason it has none where its connect failed.
type busLink struct {
	// urls is Config.NATSURLs joined, as an answer names them.
	urls string
	conn *nats.Conn
	// err is why conn is nil: the connect or the subscription failed in New.
	err error
	js  jetstream.JetStream

	// mu guards the role claims' two bucket handles, opened at the first claim (roleBuckets).
	mu       sync.Mutex
	roles    jetstream.KeyValue
	sessions jetstream.KeyValue
}

// connect opens the fake's bus connection on urls and subscribes its read of the agent subjects
// (readFrame), flushed before it returns. nats.go reconnects the connection for as long as the
// fake lives, and the subscription with it.
func (f *Fake) connect(urls []string) *busLink {
	link := &busLink{urls: strings.Join(urls, ",")}
	conn, err := nats.Connect(link.urls, nats.Name("listenerfake"), nats.MaxReconnects(-1))
	if err != nil {
		link.err = err
		return link
	}
	// The core subscription on every agent subject (notifications.agent.>) sees each publish the
	// outbox makes, a repeat the stream drops by its MsgId included, which is the side to be wrong
	// on for a row that counts copies. It never replies: a stored publish and a role forward are
	// each a request the stream answers with its acknowledgement, and a subscriber that answered
	// first would hand the outbox a reply that acknowledges nothing.
	if _, err = conn.Subscribe(contracts.LegacyAgentSubject(">"), f.readFrame); err == nil {
		err = conn.Flush()
	}
	if err == nil {
		link.js, err = jetstream.New(conn)
	}
	if err != nil {
		conn.Close()
		link.err = err
		return link
	}
	link.conn = conn
	return link
}

// readFrame records one message read off an agent subject (BusFrame): its session is the
// subject's last token, and its envelope the message's JSON, or its text where it is not JSON.
func (f *Fake) readFrame(message *nats.Msg) {
	envelope := json.RawMessage(message.Data)
	if !json.Valid(message.Data) {
		// A string always marshals.
		envelope, _ = json.Marshal(string(message.Data))
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.state.busFrames = append(f.state.busFrames, BusFrame{
		Subject:  message.Subject,
		Session:  message.Subject[strings.LastIndex(message.Subject, ".")+1:],
		Envelope: envelope,
	})
}

// unreachable is the answer of /healthz and of every bus route while the bus link holds no
// connection because its connect failed: 503 naming the servers and the failure. A fake with no
// bus (nil) is reachable: its bus routes answer noBus instead.
func (b *busLink) unreachable() (reply, bool) {
	if b == nil || b.err == nil {
		return reply{}, false
	}
	return refusal(http.StatusServiceUnavailable, "this listener could not reach its bus at "+b.urls+": "+b.err.Error()), true
}
