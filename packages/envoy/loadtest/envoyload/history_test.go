package envoyload

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/loadtest/listenerclient"
)

const (
	historySeeds    = 400
	historySettle   = 10 * time.Second
	historyKeep     = time.Hour
	historySweep    = 5 * time.Minute
	historyRetry    = 25*time.Second + 137*time.Microsecond
	historyListener = "listener-a"
	historyURL      = "http://listener-a"
)

// historyMix says which kinds of step a history draws.
type historyMix struct {
	roles, follows, restarts, refusals bool
}

// Each history is random and short: messages are stored, sessions change what they follow, claim
// roles, stop reading, read again and restart, and the listener refuses calls, loses messages,
// delivers them late or twice, and forwards role messages at once, late or never. The driver's own
// calls make each step against a stand-in for the listener and its stream. The phase's count must
// then be the one that a second, simple count takes from what the stand-in saw.
func TestThePhaseCountsWhatTheListenerSawInRandomHistories(t *testing.T) {
	t.Parallel()
	for _, mix := range []struct {
		name string
		historyMix
	}{
		{"roles", historyMix{roles: true}},
		{"restarts", historyMix{restarts: true}},
		{"refused follows", historyMix{follows: true, refusals: true}},
		{"all", historyMix{roles: true, follows: true, restarts: true, refusals: true}},
	} {
		t.Run(mix.name, func(t *testing.T) {
			t.Parallel()
			failed, seen := 0, map[string]int{}
			for seed := range uint64(historySeeds) {
				var problems []string
				synctest.Test(t, func(t *testing.T) {
					problems = playHistory(t, seed, mix.historyMix, seen)
				})
				if len(problems) == 0 {
					continue
				}
				if failed++; failed <= 5 {
					t.Errorf("seed %d:\n%s", seed, strings.Join(problems, "\n"))
				}
			}
			t.Logf("%d of %d histories differ; the simple count's outcomes: %v", failed, historySeeds, seen)
			for _, outcome := range []string{"received", "lost", "absent", "undecided"} {
				if seen[outcome] == 0 {
					t.Errorf("no history has a delivery that is %s", outcome)
				}
			}
			if failed > 5 {
				t.Errorf("%d of %d histories differ", failed, historySeeds)
			}
		})
	}
}

type historyStep struct {
	at       time.Time
	kind     string
	session  string
	role     string
	topics   []string
	accepted bool
	message  *historyMessage
}

type historyMessage struct {
	seq       uint64
	topic     string
	session   string
	role      string
	kept      bool
	copyOf    *historyMessage
	forwardOf *historyMessage
	key       string
	storedAt  time.Time
}

// origins are m and each message that it carries on: the kept message it forwards, and the message
// that one is a copy of.
func (m *historyMessage) origins() []*historyMessage {
	all := []*historyMessage{}
	for m != nil {
		all = append(all, m)
		if m.forwardOf != nil {
			m = m.forwardOf
			continue
		}
		m = m.copyOf
	}
	return all
}

// keptUntil is when the listener stops keeping m for its role's next holder: a copy and a forward
// name the origin's time, in milliseconds.
func (m *historyMessage) keptUntil() time.Time {
	all := m.origins()
	if len(all) == 1 {
		return m.storedAt.Add(historyKeep)
	}
	return all[len(all)-1].storedAt.Truncate(time.Millisecond).Add(historyKeep)
}

func (m *historyMessage) String() string {
	switch {
	case m.kept && m.copyOf != nil:
		return fmt.Sprintf("%d (role %s, the kept copy of %d)", m.seq, m.role, m.copyOf.seq)
	case m.kept:
		return fmt.Sprintf("%d (role %s, on the kept lane alone)", m.seq, m.role)
	case m.forwardOf != nil:
		return fmt.Sprintf("%d (role %s, to %s, the forward of %d)", m.seq, m.role, m.session, m.forwardOf.seq)
	case m.role != "":
		return fmt.Sprintf("%d (role %s, to %s)", m.seq, m.role, m.session)
	case m.session != "":
		return fmt.Sprintf("%d (direct, to %s)", m.seq, m.session)
	}
	return fmt.Sprintf("%d (topic %s)", m.seq, m.topic)
}

type historyDelivery struct {
	message *historyMessage
	due     time.Time
	times   int
}

type historySession struct {
	topics     []string
	registered bool
	revoked    bool
	absent     bool
	queue      []*historyDelivery
}

type historyForward struct {
	message *historyMessage
	due     time.Time
	never   bool
}

// historyLock is a lock that a goroutine can hold while virtual time passes: a wait for it is one
// that synctest counts as blocked, which a wait for a sync.Mutex is not.
type historyLock chan struct{}

func (l historyLock) Lock()   { l <- struct{}{} }
func (l historyLock) Unlock() { <-l }

// historyHub stands in for the listener and its stream. Its log holds what it saw, in order.
type historyHub struct {
	t        *testing.T
	mu       historyLock
	rng      *rand.Rand
	mix      historyMix
	seq      uint64
	logMu    sync.Mutex
	log      []historyStep
	sessions map[string]*historySession
	holders  map[string]string
	former   map[string]string
	kept     []*historyForward
	scripted bool
	refuse   int
	w        *loadWorkload
	driver   *ListenerSessions
}

func (h *historyHub) saw(step historyStep) {
	h.logMu.Lock()
	defer h.logMu.Unlock()
	step.at = time.Now()
	h.log = append(h.log, step)
}

func (h *historyHub) chance(p float64) bool { return h.rng.Float64() < p }

// pause lets virtual time pass inside a call, so that what is asked and what is answered never
// share a moment with a store.
func (h *historyHub) pause() {
	time.Sleep(time.Duration(1+h.rng.IntN(4))*time.Millisecond + time.Duration(1+h.rng.IntN(900))*time.Microsecond)
}

type historyMsg struct {
	jetstream.Msg
	subject string
	data    []byte
	header  nats.Header
	seq     uint64
	at      time.Time
}

func (m historyMsg) Subject() string      { return m.subject }
func (m historyMsg) Data() []byte         { return m.data }
func (m historyMsg) Headers() nats.Header { return m.header }
func (m historyMsg) Metadata() (*jetstream.MsgMetadata, error) {
	return &jetstream.MsgMetadata{Sequence: jetstream.SequencePair{Stream: m.seq}, Timestamp: m.at}, nil
}

func (h *historyHub) subject(m *historyMessage) string {
	switch {
	case m.kept:
		return bus.KeptRoleSubject(m.role)
	case m.session != "":
		return contracts.LegacyAgentSubject(m.session)
	}
	return m.topic
}

// store has the stream hold m, tells the run's own reader of the stream, and queues m for each
// session that the listener would relay it to.
func (h *historyHub) store(m *historyMessage) *historyMessage {
	h.seq++
	m.seq, m.storedAt = h.seq, time.Now()
	envelope := listenerwire.Envelope{EventID: fmt.Sprintf("event-%d", m.seq), Topic: m.topic, DedupeKey: m.key, Source: "agent", SourceSession: "ses-sender"}
	if envelope.DedupeKey == "" {
		envelope.DedupeKey = fmt.Sprintf("publish.%d", m.seq)
	}
	m.key = envelope.DedupeKey
	header := nats.Header{}
	header.Set(nats.MsgIdHdr, m.key)
	if m.role != "" {
		envelope.Topic, envelope.Role = contracts.RoleTopicPrefix+m.role, m.role
	}
	if all := m.origins(); len(all) > 1 {
		envelope.KeptAt = new(all[len(all)-1].storedAt.UnixMilli())
	}
	if m.kept {
		header.Set(nats.MsgIdHdr, bus.KeptMsgID(m.key, m.role))
	}
	if m.copyOf != nil {
		header.Set(nats.MsgIdHdr, fmt.Sprintf("%s:%s:frame:%d", m.copyOf.key, bus.KeptRoleSubject(m.role), m.copyOf.seq))
	}
	data, err := json.Marshal(envelope)
	if err != nil {
		h.t.Fatal(err)
	}
	h.w.tracker.recordStreamMsg(historyMsg{subject: h.subject(m), data: data, header: header, seq: m.seq, at: m.storedAt})
	h.saw(historyStep{kind: "stored", message: m})
	if m.kept {
		return m
	}
	for _, id := range slices.Sorted(maps.Keys(h.sessions)) {
		s := h.sessions[id]
		if m.session == id || m.session == "" && slices.Contains(s.topics, m.topic) {
			d := &historyDelivery{message: m, due: m.storedAt.Add(time.Duration(1+h.rng.IntN(20)) * time.Millisecond), times: 1}
			switch p := h.rng.Float64(); {
			case p < 0.2:
				d.times = 0
			case p < 0.3:
				d.times = 2
			case p < 0.4:
				d.due = m.storedAt.Add(time.Duration(1+h.rng.IntN(30)) * time.Second)
			}
			s.queue = append(s.queue, d)
		}
	}
	return m
}

// send stores a role message as the listener would: on the holder's subject, or on the role's kept
// lane with no holder or with a claim it cannot read. A send can also have read the claim before
// the role moved.
func (h *historyHub) send(role string) {
	holder := h.holders[role]
	if former := h.former[role]; former != "" && former != holder && h.chance(0.15) {
		holder = former
	}
	if holder == "" {
		h.keep(&historyMessage{role: role, kept: true}, 20*time.Second)
		return
	}
	if h.chance(0.08) {
		h.keep(&historyMessage{role: role, kept: true}, historySweep)
		return
	}
	h.store(&historyMessage{role: role, session: holder})
}

func (h *historyHub) keep(m *historyMessage, within time.Duration) {
	f := &historyForward{message: h.store(m), never: h.chance(0.25)}
	if h.chance(0.6) {
		f.due = m.storedAt.Add(time.Duration(h.rng.Int64N(int64(within))))
	}
	h.kept = append(h.kept, f)
}

// forward hands each kept message that is due to its role's holder, on that session's subject.
func (h *historyHub) forward(role string) {
	holder := h.holders[role]
	if holder == "" {
		return
	}
	h.kept = slices.DeleteFunc(h.kept, func(f *historyForward) bool {
		if f.message.role != role || f.never || f.due.After(time.Now()) {
			return false
		}
		if time.Now().Before(f.message.keptUntil()) {
			time.Sleep(time.Duration(1+h.rng.IntN(500)) * time.Microsecond)
			h.store(&historyMessage{role: role, session: holder, forwardOf: f.message, key: contracts.RoleForwardDedupePrefix + f.message.key})
		}
		return true
	})
}

// takeOver copies what the former holder has not received of role's messages to the kept lane.
func (h *historyHub) takeOver(role, former string) {
	s := h.sessions[former]
	if s == nil {
		return
	}
	var unread []*historyMessage
	s.queue = slices.DeleteFunc(s.queue, func(d *historyDelivery) bool {
		if d.message.role != role || h.chance(0.1) {
			return false
		}
		if time.Now().Before(d.message.keptUntil()) {
			unread = append(unread, d.message)
		}
		return true
	})
	for _, m := range unread {
		h.keep(&historyMessage{role: role, kept: true, copyOf: m}, 20*time.Second)
	}
}

func (h *historyHub) inside() {
	if h.scripted {
		h.pause()
		if h.chance(0.4) {
			h.storeAny()
			h.pause()
		}
	}
}

func (h *historyHub) refused() bool {
	if !h.mix.refusals || h.refuse == 0 {
		return false
	}
	h.refuse--
	return true
}

// RoundTrip answers the driver's calls to the listener, one at a time. The log holds each call from
// when it was sent, which can be before the listener takes it up.
func (h *historyHub) RoundTrip(request *http.Request) (*http.Response, error) {
	var body struct {
		SessionID string   `json:"session_id"`
		Topics    []string `json:"topics"`
		Role      string   `json:"role"`
	}
	if request.Body != nil {
		if err := json.NewDecoder(request.Body).Decode(&body); err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
	}
	id, answer := body.SessionID, any(map[string]any{})
	released, releases := "", false
	switch request.URL.Path {
	case "/v1/interests/subscribe":
		h.saw(historyStep{kind: "follow", session: id, topics: body.Topics})
	case "/v1/interests/unsubscribe":
		if released, releases = strings.CutPrefix(body.Topics[0], contracts.RoleTopicPrefix); releases {
			h.saw(historyStep{kind: "claim", role: released})
		} else {
			h.saw(historyStep{kind: "unfollow", session: id, topics: body.Topics})
		}
	case "/v1/roles/set":
		h.saw(historyStep{kind: "claim", role: body.Role, session: id})
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.sessions[id] == nil && id != "" {
		h.sessions[id] = &historySession{}
	}
	s, accepted := h.sessions[id], true
	switch path := request.URL.Path; {
	case path == "/v1/interests/subscribe":
		h.inside()
		if accepted = !h.refused(); accepted {
			s.topics, s.registered = body.Topics, true
		}
		h.inside()
		h.saw(historyStep{kind: "followed", session: id, topics: body.Topics, accepted: accepted})
	case path == "/v1/interests/unsubscribe" && releases:
		h.inside()
		if h.holders[released] == id {
			h.holders[released], h.former[released] = "", id
			h.takeOver(released, id)
		}
		h.inside()
		h.saw(historyStep{kind: "claimed", role: released, accepted: true})
		answer = listenerwire.UnsubscribeResponse{Removed: body.Topics}
	case path == "/v1/interests/unsubscribe":
		h.inside()
		if accepted = !h.refused(); accepted {
			s.topics = slices.DeleteFunc(slices.Clone(s.topics), func(topic string) bool { return slices.Contains(body.Topics, topic) })
		}
		h.inside()
		h.saw(historyStep{kind: "unfollowed", session: id, topics: body.Topics, accepted: accepted})
		answer = listenerwire.UnsubscribeResponse{Removed: body.Topics}
	case path == "/v1/roles/set":
		role := body.Role
		h.inside()
		if former := h.holders[role]; former != id {
			if former != "" {
				h.former[role] = former
			}
			h.holders[role] = id
			h.takeOver(role, h.former[role])
			if h.chance(0.7) {
				h.forward(role)
			}
		}
		h.inside()
		h.saw(historyStep{kind: "claimed", role: role, session: id, accepted: true})
	case strings.HasPrefix(path, listenerclient.SessionsRoute+"/"):
		id, _ = url.PathUnescape(strings.TrimPrefix(path, listenerclient.SessionsRoute+"/"))
		h.sessions[id].registered = false
		answer = listenerwire.DeleteSessionResponse{Deleted: new(true)}
	default:
		return nil, fmt.Errorf("the stand-in serves no %s", path)
	}
	status := http.StatusOK
	if !accepted {
		status, answer = http.StatusServiceUnavailable, map[string]any{"error": "consumer_error"}
	}
	data, err := json.Marshal(answer)
	if err != nil {
		return nil, err
	}
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(data)), Request: request}, nil
}

// deliver hands each session what is due to it, in stream order: a message that is late holds back
// the later ones, and one that a session does not read stays at the head.
func (h *historyHub) deliver() {
	for _, id := range slices.Sorted(maps.Keys(h.sessions)) {
		s := h.sessions[id]
		for len(s.queue) > 0 && !s.queue[0].due.After(time.Now()) && s.registered && !s.absent && !s.revoked {
			d := s.queue[0]
			if d.message.role != "" && h.holders[d.message.role] != id && h.chance(0.8) {
				s.queue = s.queue[1:]
				h.keep(&historyMessage{role: d.message.role, kept: true, copyOf: d.message}, 20*time.Second)
				continue
			}
			sess, err := h.driver.running(id)
			if err != nil {
				break
			}
			s.queue = s.queue[1:]
			for range d.times {
				frame := &nats.Msg{Header: nats.Header{}, Data: []byte("{}")}
				frame.Header.Set(listenerclient.HeaderSubject, h.subject(d.message))
				frame.Header.Set(listenerclient.HeaderStreamSeq, fmt.Sprint(d.message.seq))
				frame.Header.Set(listenerclient.HeaderStoredAt, d.message.storedAt.Format(time.RFC3339Nano))
				h.driver.frameHandler(sess)(frame)
				h.saw(historyStep{kind: "received", session: id, message: d.message})
			}
		}
	}
}

// run lets d pass, with the deliveries, the forwards and the sweeps that come due in it.
func (h *historyHub) run(d time.Duration) {
	until := time.Now().Add(d)
	for {
		h.mu.Lock()
		next := until
		for _, s := range h.sessions {
			if len(s.queue) > 0 && s.queue[0].due.After(time.Now()) && s.queue[0].due.Before(next) {
				next = s.queue[0].due
			}
		}
		for _, f := range h.kept {
			if f.due.After(time.Now()) && f.due.Before(next) {
				next = f.due
			}
		}
		h.mu.Unlock()
		time.Sleep(time.Until(next) + time.Duration(1+h.rng.IntN(90))*time.Microsecond)
		synctest.Wait()
		h.mu.Lock()
		for _, role := range slices.Sorted(maps.Keys(h.holders)) {
			h.forward(role)
		}
		h.deliver()
		h.mu.Unlock()
		if !time.Now().Before(until) {
			return
		}
	}
}

var (
	historySessions = []string{"ses-a", "ses-b", "ses-c", "ses-d"}
	historyTopics   = []string{"notifications.team.t0", "notifications.team.t1", "notifications.team.t2"}
	historyRoles    = []string{"role-x", "role-y"}
)

func pick[T any](rng *rand.Rand, all []T) T { return all[rng.IntN(len(all))] }

func (h *historyHub) storeAny() {
	switch p := h.rng.Float64(); {
	case h.mix.roles && p < 0.6:
		h.send(pick(h.rng, historyRoles))
	case p < 0.8:
		h.store(&historyMessage{topic: pick(h.rng, historyTopics)})
	default:
		h.store(&historyMessage{session: pick(h.rng, historySessions)})
	}
}

func (h *historyHub) someTopics() []string {
	topics := []string{}
	for _, topic := range historyTopics {
		if h.chance(0.5) {
			topics = append(topics, topic)
		}
	}
	return topics
}

func playHistory(t *testing.T, seed uint64, mix historyMix, seen map[string]int) []string {
	ctx := t.Context()
	rng := rand.New(rand.NewPCG(seed, 8500))
	w := &loadWorkload{oc: &ObserverContext{}, tracker: NewOfferedTracker(), ledger: NewRecipientLedger()}
	h := &historyHub{t: t, mu: make(historyLock, 1), rng: rng, mix: mix, sessions: map[string]*historySession{}, holders: map[string]string{}, former: map[string]string{}, w: w}
	driver, err := NewListenerSessions(ListenerSessionsConfig{
		Connect:   func(string) (*nats.Conn, error) { return nil, errCredentialRevoked },
		Listeners: map[string]*listenerclient.Client{historyListener: {URL: historyURL, HTTP: &http.Client{Transport: h}}}, Seed: 731,
		registrationRetry: func() time.Duration { return historyRetry }, recipients: w.ledger,
	})
	if err != nil {
		t.Fatal(err)
	}
	h.driver = driver
	sessions := &workloadSessions{ListenerSessions: driver, work: w, specs: map[string]SessionSpec{}, roles: map[string]string{}}
	defer func() {
		stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Hour)
		defer cancel()
		h.refuse = 0
		for _, id := range historySessions {
			_ = sessions.StopSession(stopCtx, id)
		}
		synctest.Wait()
	}()
	e := &EventContext{Sessions: sessions}
	must := func(err error) {
		if err != nil {
			t.Fatalf("seed %d: %v", seed, err)
		}
	}
	for _, id := range historySessions {
		spec := SessionSpec{ID: id, Listener: historyListener, Topics: h.someTopics(), Policy: AnswerPolicy{Settles: true}, RegistrationInterval: time.Minute}
		must(sessions.StartSession(ctx, spec))
		e.SessionSpecs = append(e.SessionSpecs, spec)
		h.pause()
	}
	if mix.roles {
		for _, role := range historyRoles {
			if h.chance(0.7) {
				must(w.bindRole(ctx, sessions, role, pick(rng, historySessions)))
				h.pause()
			}
		}
	}
	rampEnd := time.Now()
	h.run(time.Millisecond)
	settable := func(id string, change func(*SessionSpec)) {
		i := e.specIndex(id)
		spec := e.SessionSpecs[i]
		change(&spec)
		e.setSpec(i, spec)
	}
	load := func() context.Context { return context.WithValue(ctx, loadOutcomeKey{}, &loadOutcome{}) }
	for range 12 + rng.IntN(20) {
		h.scripted = true
		h.pause()
		id := pick(rng, historySessions)
		s := h.sessions[id]
		switch p := rng.Float64(); {
		case p < 0.45:
			h.mu.Lock()
			h.storeAny()
			h.mu.Unlock()
		case p < 0.6 && mix.roles:
			must(w.bindRole(ctx, sessions, pick(rng, historyRoles), id))
		case p < 0.75 && mix.follows:
			h.refuse = rng.IntN(4)
			topics := h.someTopics()
			if err := sessions.FollowTopics(load(), id, topics); err == nil {
				e.loadFollowed(id, topics)
			}
			e.takeSpecs()
			h.refuse = rng.IntN(2)
		case p < 0.85:
			if s.revoked {
				break
			}
			h.saw(historyStep{kind: map[bool]string{false: "away", true: "back"}[s.absent], session: id})
			s.absent = !s.absent
			settable(id, func(spec *SessionSpec) {
				spec.Policy.Absent = s.absent
				must(sessions.SetAnswerPolicy(id, spec.Policy))
			})
		case p < 0.88:
			if s.revoked {
				break
			}
			if !s.absent {
				h.saw(historyStep{kind: "away", session: id})
			}
			s.revoked = true
			sessions.revoked(id, time.Now())
			settable(id, func(spec *SessionSpec) { spec.Revoked = true })
		case mix.restarts:
			must(e.churn(load(), id))
		}
		h.scripted = false
		h.run([]time.Duration{time.Millisecond, 200 * time.Millisecond, 3 * time.Second, 25 * time.Second, 4 * time.Minute, 40 * time.Minute}[min(rng.IntN(7), 5-rng.IntN(2))])
	}
	ended := time.Now()
	h.run(historySettle)
	cut := time.Now()
	counts := countPhase(phaseWindow{rampEnd: rampEnd, ended: ended, settled: cut, cut: cut, onTheWay: historySettle}, w.tracker.Stored(),
		sessions.Transcripts(), nil, sessions.awaySessions(), w.ledger)
	want := simpleCount(h.log, rampEnd, ended, cut)
	return historyProblems(h.log, counts, want, seen, PhaseMeasures{RampEndAt: rampEnd, EndedAt: ended, SettledAt: &cut, ComparisonCutAt: cut,
		LostDeliveries: counts.lost, UndecidedDeliveries: counts.undecided, UnowedReceipts: counts.unowed, RoleForwards: counts.forwarded}.recount(nil, sessions.Transcripts()))
}

func historyProblems(log []historyStep, counts phaseCounts, want map[historyKey]string, seen map[string]int, again StorageToReceiptSummary) []string {
	messages := map[uint64]*historyMessage{}
	for _, step := range log {
		if step.kind == "stored" {
			messages[step.message.seq] = step.message
		}
	}
	got := map[historyKey]string{}
	for _, d := range counts.owed {
		got[historyKey{d.StreamSeq, d.SessionID}] = "received"
	}
	for _, d := range counts.lost {
		got[historyKey{d.StreamSeq, d.SessionID}] = "lost"
	}
	for _, d := range counts.undecided {
		got[historyKey{d.StreamSeq, d.SessionID}] = "undecided"
	}
	var problems []string
	total := map[string]int{}
	for _, key := range slices.SortedFunc(maps.Keys(want), historyKey.compare) {
		outcome := want[key]
		seen[outcome]++
		total[outcome]++
		if have := got[key]; have != outcome && (outcome != "absent" || have != "") {
			problems = append(problems, fmt.Sprintf("  message %v for %s: the phase counts it %q, the history shows it %s", messages[key.seq], key.session, have, outcome))
		}
	}
	for _, key := range slices.SortedFunc(maps.Keys(got), historyKey.compare) {
		if want[key] == "" {
			problems = append(problems, fmt.Sprintf("  message %v for %s: the phase counts it %q, and nobody owes it to that session", messages[key.seq], key.session, got[key]))
		}
	}
	have := map[string]int{"received": counts.summary.Delivered, "lost": counts.summary.Lost, "absent": counts.summary.Absent, "undecided": counts.summary.Undecided}
	for _, outcome := range slices.Sorted(maps.Keys(have)) {
		if have[outcome] != total[outcome] {
			problems = append(problems, fmt.Sprintf("  the phase counts %d %s, the history shows %d", have[outcome], outcome, total[outcome]))
		}
	}
	if again.Delivered != counts.summary.Delivered || again.DeliveredTwice != counts.summary.DeliveredTwice || again.Lost != counts.summary.Lost+counts.summary.Undecided {
		problems = append(problems, fmt.Sprintf("  the judge counts %+v from the record of %+v", again, counts.summary))
	}
	if len(problems) > 0 {
		for i, step := range log {
			line := fmt.Sprintf("    %d %s %s %s%s", i, step.at.Format("04:05.000000"), step.kind, step.session, step.role)
			if step.message != nil {
				line += " " + step.message.String()
			}
			if step.topics != nil {
				line += " " + strings.Join(step.topics, " ")
			}
			if step.accepted {
				line += " accepted"
			}
			problems = append(problems, line)
		}
	}
	return problems
}

type historyKey struct {
	seq     uint64
	session string
}

func (k historyKey) compare(other historyKey) int {
	return cmp.Or(cmp.Compare(k.seq, other.seq), cmp.Compare(k.session, other.session))
}

// simpleCount walks the log once for each message that the stream stored in [from, to), and says
// what became of it for each session that it was owed to.
func simpleCount(log []historyStep, from, to, cut time.Time) map[historyKey]string {
	want := map[historyKey]string{}
	for i, step := range log {
		if step.kind != "stored" || step.at.Before(from) || !step.at.Before(to) {
			continue
		}
		m := step.message
		switch {
		case m.kept && m.copyOf != nil:
		case m.role != "":
			if owner, outcome := roleOutcome(log, i, from, to, cut); owner != "" {
				want[historyKey{m.seq, owner}] = outcome
			}
		default:
			for _, id := range historySessions {
				follows, changing := m.session == id, false
				if m.session == "" {
					follows, changing = followsAt(log, i, id, m.topic)
				}
				if !follows && !changing {
					continue
				}
				outcome := "lost"
				left, away := leftAt(log, id)
				switch {
				case wasReceived(log, m.seq, id, cut):
					outcome = "received"
				case away && !m.storedAt.Before(left):
					outcome = "absent"
				case changing, away && reading(log, id, m.storedAt, left) <= historySettle && !receivedAfter(log, m.seq, id, cut):
					outcome = "undecided"
				}
				want[historyKey{m.seq, id}] = outcome
			}
		}
	}
	return want
}

func wasReceived(log []historyStep, seq uint64, id string, cut time.Time) bool {
	return slices.ContainsFunc(log, func(s historyStep) bool {
		return s.kind == "received" && s.session == id && s.message.seq == seq && !s.at.After(cut)
	})
}

func receivedAfter(log []historyStep, seq uint64, id string, cut time.Time) bool {
	return slices.ContainsFunc(log, func(s historyStep) bool {
		return s.kind == "received" && s.session == id && s.message.seq > seq && !s.at.After(cut)
	})
}

// followsAt says whether session id followed topic when step i was stored, and whether the listener
// was being asked to change that and had not said yes.
func followsAt(log []historyStep, i int, id, topic string) (follows, changing bool) {
	for _, s := range log[:i] {
		if s.session != id {
			continue
		}
		named := slices.Contains(s.topics, topic)
		switch s.kind {
		case "unfollow":
			changing = changing || named && follows
		case "unfollowed":
			if s.accepted && named {
				follows, changing = false, false
			}
		case "follow":
			changing = changing || named != follows
		case "followed":
			if s.accepted {
				follows, changing = named, false
			}
		}
	}
	return follows && !changing, changing
}

// leftAt is when session id stopped reading for good, if it did.
func leftAt(log []historyStep, id string) (left time.Time, away bool) {
	for _, s := range log {
		switch {
		case s.session != id:
		case s.kind == "away" && !away:
			left, away = s.at, true
		case s.kind == "back":
			away = false
		}
	}
	return left, away
}

// reading is how long session id read its messages between from and to.
func reading(log []historyStep, id string, from, to time.Time) time.Duration {
	total, since, reads := time.Duration(0), from, true
	for _, s := range log {
		if s.session != id || s.kind != "away" && s.kind != "back" || !s.at.Before(to) {
			continue
		}
		if at := s.at; at.After(since) {
			if reads {
				total += at.Sub(since)
			}
			since = at
		}
		reads = s.kind == "back"
	}
	if reads && to.After(since) {
		total += to.Sub(since)
	}
	return total
}

// holdersAt gives role's holder at step i and the session that was claiming it.
func holdersAt(log []historyStep, i int, role string) (holder, claiming string) {
	for _, s := range log[:i] {
		switch {
		case s.role != role:
		case s.kind == "claim":
			claiming = s.session
		case s.kind == "claimed":
			holder, claiming = s.session, ""
		}
	}
	return holder, claiming
}

// rightful is the session that the role message stored at step i was owed to: the one whose subject
// it is on where that one holds the role or is claiming it, else the role's holder.
func rightful(log []historyStep, i int) string {
	m := log[i].message
	holder, claiming := holdersAt(log, i, m.role)
	if m.session != "" && m.session == claiming {
		return claiming
	}
	return holder
}

// roleOutcome follows the role message of step i from holder to holder, to the last one that took
// the role before its keep time ended.
func roleOutcome(log []historyStep, i int, from, to, cut time.Time) (first, outcome string) {
	m := log[i].message
	owner, received := rightful(log, i), false
	since, moved := m.storedAt, m.kept || owner != m.session
	if m.kept {
		since = since.Add(historySweep)
	}
	first = owner
	carrier := uint64(0)
	if m.session != "" && owner == m.session {
		carrier, received = m.seq, wasReceived(log, m.seq, owner, cut)
	}
	late, asked, lost := false, time.Time{}, false
	missed := func(until time.Time) bool { return owner != "" && reading(log, owner, since, until) > historySettle }
	for j := i + 1; j < len(log); j++ {
		s := log[j]
		switch {
		case s.kind == "stored" && s.message.forwardOf != nil && slices.Contains(s.message.origins(), m):
			if m.kept && !s.at.Before(from) && s.at.Before(to) {
				return "", ""
			}
			if to := s.message.session; rightful(log, j) == to {
				if wasReceived(log, s.message.seq, to, cut) {
					received = true
				}
				if holder, claiming := holdersAt(log, j, m.role); to == claiming && to != holder {
					carrier = s.message.seq
				} else if to == owner {
					since, carrier = s.at, s.message.seq
				}
			}
		case s.role != m.role || s.at.After(cut) || late:
		case s.kind == "claim":
			if asked = s.at; s.session != owner && asked.Before(m.keptUntil()) {
				carrier = 0
			}
		case s.kind == "claimed":
			lost = lost || missed(s.at)
			if late = !asked.Before(m.keptUntil()); late {
				continue
			}
			owner, since, moved = s.session, s.at, true
			received = received || owner != "" && owner == m.session && wasReceived(log, m.seq, owner, cut)
			if first == "" {
				first = owner
			}
		}
	}
	left, away := leftAt(log, owner)
	switch {
	case first == "":
		return "", ""
	case received:
		return first, "received"
	case lost:
		return first, "lost"
	case owner == "", away && !since.Before(left):
		return first, "absent"
	case away && reading(log, owner, since, left) <= historySettle && (carrier == 0 || !receivedAfter(log, carrier, owner, cut)):
		return first, "undecided"
	case !away && moved && cut.Sub(since) < historySettle:
		return first, "undecided"
	}
	return first, "lost"
}
