package envoyload

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/loadtest/listenerclient"
)

// makerWorld is a fake of everything side B's makers act through, on the synctest bubble's clock:
// the session driver with a relay that answers each session's frames by its policy (Sessions,
// SessionConnections, MakerSessions), the notification stream, its census and its taps
// (MakerStream, and plant_gap's setup's StoredAt), each listener's log (MakerLog), observation
// control (MakerControl) and scrape (MakerScrapes), the evaluator's alerts (MakerAlerts), the
// listener processes (ReplicaController) and the run (MakerRun), named by a harness connection of
// its own that no request uses. Its knobs make the faults the rows need. calls is every act a
// maker made on it, in order, each after the bubble's time since the world began.
type makerWorld struct {
	mu         sync.Mutex
	began      time.Time
	calls      []string
	conn       *nats.Conn
	identities *sessionIdentityPool

	streamID     string
	last, first  uint64
	stored       []StoredMessage
	floorLag     time.Duration
	floorStuck   bool
	pinTTL       time.Duration
	publishDelay time.Duration
	purgeDelay   time.Duration

	specs          map[string]SessionSpec
	frames         []FrameTranscript
	registrations  []RegistrationTranscript
	kept           map[string]ResumePoint
	lastRegistered map[string]time.Time
	keepAlive      time.Duration
	held           map[string]bool
	gapsTold       map[string]map[ResumePoint]bool

	consumers        map[string]bool
	startOffset      uint64
	deleteDelay      time.Duration
	targetWords      []string
	targetStray      bool
	missingLineAfter time.Duration
	lineAtRepair     bool
	advisories       []AdvisoryObservation
	acks             []AckObservation
	lines            map[string][]MissingConsumerLine
	records          map[string][]RelayRecord
	pending          []makerWorldAction

	relays            map[string]*makerRelay
	noForget          bool
	relayStartBetween bool
	gaugeExtra        int
	endExtra          int

	seq          uint64
	events       map[string][]listenertest.Event
	holds        map[string]*makerHold
	strayReach   string
	censusHolder string
	// censusIdle has every listener but censusHolder reach census-before-fetch too, with no nonce,
	// as a listener whose census holds no count does.
	censusIdle  bool
	startHolds  map[string]*listenertest.StartHoldReport
	ackFault    map[string]string
	neverEngage bool

	fences     KillFences
	scrapeFail map[string]bool

	running          map[string]bool
	replacementBound bool
	readyDelay       time.Duration

	alertFor     time.Duration
	alertFiresAt time.Time
}

// makerWorldAction is something the world does by itself once its time comes: a log line.
type makerWorldAction struct {
	at time.Time
	do func()
}

// makerRelay is one session's relay at its listener: the stream sequences of the frames it holds,
// sent and not acknowledged, each with whether the session answered its last frame, and since
// when its oldest unanswered frame waits.
type makerRelay struct {
	instance  string
	relayID   string
	held      []uint64
	answered  map[uint64]bool
	waitSince time.Time
}

// makerHold is a barrier hold the world's control armed.
type makerHold struct {
	instance, barrier string
	selector          listenertest.Selector
	release           chan struct{}
	released          bool
}

// makerMissingConsumerText is the line the world's listeners log for a session whose relay found
// no consumer.
const makerMissingConsumerText = "session relay paused: the session has no consumer; its next registration creates one"

func newMakerWorld() *makerWorld {
	return &makerWorld{
		began: time.Now(), conn: new(nats.Conn), streamID: "stream-1", first: 1, pinTTL: 20 * time.Second,
		specs: map[string]SessionSpec{}, kept: map[string]ResumePoint{}, lastRegistered: map[string]time.Time{},
		held: map[string]bool{}, gapsTold: map[string]map[ResumePoint]bool{}, consumers: map[string]bool{},
		lines: map[string][]MissingConsumerLine{}, records: map[string][]RelayRecord{}, relays: map[string]*makerRelay{},
		events: map[string][]listenertest.Event{}, holds: map[string]*makerHold{}, startHolds: map[string]*listenertest.StartHoldReport{},
		ackFault: map[string]string{}, scrapeFail: map[string]bool{}, running: map[string]bool{},
		identities: &sessionIdentityPool{prefixes: map[string]sessionIdentityReservation{}},
	}
}

// context is an event context of the world's live replicas r0, r1 and r2, each of its own
// machine m0, m1 and m2, on the bubble's clock.
func (w *makerWorld) context() *EventContext {
	e := &EventContext{Sessions: w, ReplicaController: w, SettleBound: 2 * time.Minute, ObserverServer: "nats-0"}
	for i := range 3 {
		id := fmt.Sprintf("r%d", i)
		w.running[id] = true
		e.Replicas = append(e.Replicas, ReplicaProcess{MachineID: fmt.Sprintf("m%d", i), InstanceID: id, Address: fmt.Sprintf("127.0.0.1:1808%d", i), InboxPrefix: "_INBOX." + id})
	}
	e.StoreMessages = w.storeMessages
	return e
}

// act records one act a maker made, after the time since the world began. Under mu.
func (w *makerWorld) act(format string, args ...any) {
	w.calls = append(w.calls, time.Since(w.began).String()+" "+fmt.Sprintf(format, args...))
}

// callAt is the time since the world began of the first act that begins with prefix, and whether
// there is one.
func (w *makerWorld) callAt(prefix string) (time.Duration, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, c := range w.calls {
		at, rest, _ := strings.Cut(c, " ")
		if strings.HasPrefix(rest, prefix) {
			d, err := time.ParseDuration(at)
			if err != nil {
				panic(err)
			}
			return d, true
		}
	}
	return 0, false
}

// acted is the acts without their times.
func (w *makerWorld) acted() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := make([]string, len(w.calls))
	for i, c := range w.calls {
		_, out[i], _ = strings.Cut(c, " ")
	}
	return out
}

// advance does every act whose time has come: a pending action, a session's keep-alive
// registration, and a relay's pause relayReceiptWait after its oldest unanswered frame, which
// forgets every frame it holds and sends each again. Under mu.
func (w *makerWorld) advance() {
	now := time.Now()
	slices.SortStableFunc(w.pending, func(a, b makerWorldAction) int { return a.at.Compare(b.at) })
	for len(w.pending) > 0 && !w.pending[0].at.After(now) {
		next := w.pending[0]
		w.pending = w.pending[1:]
		next.do()
	}
	if w.keepAlive > 0 {
		for _, id := range slices.Sorted(maps.Keys(w.specs)) {
			if !w.held[id] && now.Sub(w.lastRegistered[id]) >= w.keepAlive {
				w.answer(w.specs[id], w.kept[id], "keep-alive")
			}
		}
	}
	for _, id := range slices.Sorted(maps.Keys(w.relays)) {
		r := w.relays[id]
		if w.noForget || r.waitSince.IsZero() || now.Before(r.waitSince.Add(3*time.Second)) {
			continue
		}
		at := r.waitSince.Add(3 * time.Second)
		w.records[r.instance] = append(w.records[r.instance], RelayRecord{At: at, Event: "forget", SessionID: id, RelayID: r.relayID, Cause: "pause", StreamSeqs: slices.Clone(r.held)})
		if w.relayStartBetween {
			w.records[r.instance] = append(w.records[r.instance], RelayRecord{At: at, Event: "relay_start", SessionID: id, RelayID: r.relayID + "-again", Cause: "cache"})
		}
		r.waitSince, r.answered = time.Time{}, map[uint64]bool{}
		for _, seq := range slices.Clone(r.held) {
			w.frame(id, seq, w.word(w.specs[id].Policy))
		}
	}
}

// word is the word the world's sessions answer each frame with under policy, "" for none.
func (w *makerWorld) word(policy AnswerPolicy) string {
	switch {
	case policy.Silent:
		return ""
	case policy.DoneShare == 1:
		return bus.RelayReplyDone
	case policy.NakShare == 1:
		return bus.RelayReplyNak
	default:
		return bus.RelayReplyReceived
	}
}

// store stores one message on subject. Under mu.
func (w *makerWorld) store(subject string) StoredMessage {
	w.last++
	message := StoredMessage{StreamSeq: w.last, Subject: subject, StoredAt: time.Now()}
	w.stored = append(w.stored, message)
	return message
}

// frame has session id read a frame of seq and answer it with word, "" for none: done acknowledges
// it on the session's consumer, and the session's client keeps it as its resume point. Under mu.
func (w *makerWorld) frame(id string, seq uint64, word string) {
	spec := w.specs[id]
	w.frames = append(w.frames, FrameTranscript{SessionID: id, ListenerInstance: spec.Listener, ReplyInbox: "_INBOX." + spec.Listener,
		Subject: "notifications.agent." + id, StreamSeq: seq, StreamID: w.streamID, ReceivedAt: time.Now(), AnswerWord: word})
	r := w.relays[id]
	if r != nil && !slices.Contains(r.held, seq) {
		r.held = append(r.held, seq)
	}
	switch word {
	case "":
		if r != nil && r.waitSince.IsZero() {
			r.waitSince = time.Now()
		}
	case bus.RelayReplyDone:
		w.acks = append(w.acks, AckObservation{Kind: AckPositive, AckSubject: AckSubject{Stream: bus.Stream, Consumer: "s-" + id, StreamSeq: seq, Delivered: 1, ConsumerSeq: seq}})
		w.kept[id] = ResumePoint{StreamID: w.streamID, Seq: max(w.kept[id].Seq, seq)}
		if r != nil {
			r.held = slices.DeleteFunc(r.held, func(s uint64) bool { return s == seq })
		}
	default:
		if r != nil {
			r.answered[seq] = true
		}
	}
}

// deliver stores a message on session id's own subject and has the session read it and answer
// word, "" for none.
func (w *makerWorld) deliver(id, word string) uint64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	message := w.store("notifications.agent." + id)
	w.frame(id, message.StreamSeq, word)
	return message.StreamSeq
}

// storeUndelivered stores a message on session id's own subject that reaches no frame.
func (w *makerWorld) storeUndelivered(id string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.store("notifications.agent." + id)
}

// storeMessages is the event context's StoreMessages: each message on its session's own subject,
// read and answered by the session's policy where it reads frames. A restart target reads a frame
// of it for each of targetWords and answers it that word, where targetWords is set, and then has a
// message more stored for it that reaches no frame, where targetStray is set.
func (w *makerWorld) storeMessages(_ context.Context, ids []string, count int) ([]MovedMessage, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.advance()
	out := make([]MovedMessage, 0, count)
	for i := range count {
		id := ids[i%len(ids)]
		message := w.store("notifications.agent." + id)
		w.act("store %s %d", id, message.StreamSeq)
		target := strings.HasPrefix(id, "restart-target-")
		switch spec, ok := w.specs[id]; {
		case !ok || spec.Policy.Absent || !w.consumers[id]:
		case target && w.targetWords != nil:
			for _, word := range w.targetWords {
				w.frame(id, message.StreamSeq, word)
			}
		default:
			w.frame(id, message.StreamSeq, w.word(spec.Policy))
		}
		if target && w.targetStray {
			w.store("notifications.agent." + id)
		}
		out = append(out, MovedMessage{SessionID: id, Stored: message})
	}
	return out, nil
}

// answer records spec's registration at its listener with resume, through path: a missing
// consumer is made again, starting after resume, and a resume point below the stream's first
// sequence is told as a gap once. Under mu.
func (w *makerWorld) answer(spec SessionSpec, resume ResumePoint, path string) RegistrationTranscript {
	rec := RegistrationTranscript{SessionID: spec.ID, ListenerInstance: spec.Listener, ListenerAddr: "http://" + spec.Listener, At: time.Now(),
		Topics: slices.Clone(spec.Topics), ResumeSeq: resume.Seq, ResumeStreamID: resume.StreamID, Status: 200}
	if resume.Seq > 0 && resume.Seq+1 < w.first {
		told := w.gapsTold[spec.ID]
		if told == nil {
			told = map[ResumePoint]bool{}
			w.gapsTold[spec.ID] = told
		}
		rec.GapAnswer, told[resume] = !told[resume], true
	}
	if !w.consumers[spec.ID] {
		w.consumers[spec.ID] = true
		w.advisories = append(w.advisories, AdvisoryObservation{Event: AdvisoryCreated, ConsumerAdvisory: ConsumerAdvisory{Stream: bus.Stream, Consumer: "s-" + spec.ID, Action: "create", Timestamp: time.Now()}})
		rec.ConsumerStart = max(resume.Seq+1, w.first) + w.startOffset
	}
	w.lastRegistered[spec.ID] = time.Now()
	w.registrations = append(w.registrations, rec)
	w.act("register %s %s %s resume=%d", path, spec.ID, spec.Listener, resume.Seq)
	return rec
}

// confirm holds a registration of id at registration-before-confirm where a hold armed there
// selects it, until the hold is released or ctx ends. Under mu, which it gives up while it waits.
func (w *makerWorld) confirm(ctx context.Context, id string) error {
	listener := w.specs[id].Listener
	for _, holdID := range slices.Sorted(maps.Keys(w.holds)) {
		h := w.holds[holdID]
		if h.released || h.instance != listener || h.barrier != listenertest.BarrierRegistrationBeforeConfirm || h.selector.SessionID != id {
			continue
		}
		w.event(listener, listenertest.Event{Kind: listenertest.EventReached, Barrier: h.barrier, Hold: holdID, Point: listenertest.Point{SessionID: id}})
		w.mu.Unlock()
		select {
		case <-h.release:
		case <-ctx.Done():
		}
		w.mu.Lock()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if w.lineAtRepair {
			w.lines[listener] = append(w.lines[listener], MissingConsumerLine{At: time.Now(), SessionID: id, Line: makerMissingConsumerText})
		}
	}
	return nil
}

// event adds event to instance's control stream, numbered in the one order of the world. Under mu.
func (w *makerWorld) event(instance string, event listenertest.Event) {
	w.seq++
	event.Seq = w.seq
	w.events[instance] = append(w.events[instance], event)
}

func (w *makerWorld) StartSession(_ context.Context, spec SessionSpec) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.advance()
	if _, ok := w.specs[spec.ID]; ok {
		return errors.New("duplicate session")
	}
	w.specs[spec.ID] = spec
	w.relays[spec.ID] = &makerRelay{instance: spec.Listener, relayID: "relay-" + spec.ID, answered: map[uint64]bool{}}
	w.records[spec.Listener] = append(w.records[spec.Listener], RelayRecord{At: time.Now(), Event: "relay_start", SessionID: spec.ID, RelayID: "relay-" + spec.ID, Cause: "registration"})
	for _, report := range w.startHolds {
		for i := range report.Holds {
			if report.Holds[i].SessionID == spec.ID && !w.neverEngage {
				report.Holds[i].Engaged, report.Holds[i].Attempts = true, report.Holds[i].Attempts+1
				report.Holds[i].FirstAttempt = new(time.Now())
			}
		}
	}
	w.answer(spec, ResumePoint{}, "start")
	return nil
}

func (w *makerWorld) StopSession(_ context.Context, id string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.advance()
	spec, ok := w.specs[id]
	if !ok {
		return errors.New("unknown session")
	}
	open := w.endExtra
	if r := w.relays[id]; r != nil {
		for _, seq := range r.held {
			if r.answered[seq] {
				open++
			}
		}
	}
	w.records[spec.Listener] = append(w.records[spec.Listener], RelayRecord{At: time.Now(), Event: "relay_end", SessionID: id, RelayID: "relay-" + id, Cause: "session_gone", OpenReceipts: open})
	delete(w.specs, id)
	delete(w.relays, id)
	w.act("stop %s", id)
	return nil
}

func (w *makerWorld) FollowTopics(context.Context, string, []string) error { return nil }

func (w *makerWorld) SendDirect(context.Context, string, string, string) error { return nil }

func (w *makerWorld) SendRole(context.Context, string, string, string) error { return nil }

func (w *makerWorld) PublishTopic(context.Context, string, string, string) error { return nil }

func (w *makerWorld) SetAnswerPolicy(id string, policy AnswerPolicy) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.advance()
	spec, ok := w.specs[id]
	if !ok {
		return errors.New("unknown session")
	}
	spec.Policy = policy
	w.specs[id] = spec
	w.act("policy %s absent=%t silent=%t done=%g", id, policy.Absent, policy.Silent, policy.DoneShare)
	return nil
}

func (w *makerWorld) Transcripts() []FrameTranscript {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.advance()
	return slices.Clone(w.frames)
}

func (w *makerWorld) Registrations() []RegistrationTranscript {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.advance()
	return slices.Clone(w.registrations)
}

func (w *makerWorld) Close() error { return nil }

func (w *makerWorld) DisconnectSession(_ context.Context, id string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.act("disconnect %s", id)
	return nil
}

// ReconnectSession closes the session's connection and registers it again at its listener, with
// the resume point its client keeps.
func (w *makerWorld) ReconnectSession(ctx context.Context, id string) error {
	if err := w.DisconnectSession(ctx, id); err != nil {
		return err
	}
	w.mu.Lock()
	listener := w.specs[id].Listener
	w.mu.Unlock()
	return w.MoveSession(ctx, id, listener)
}

func (w *makerWorld) MoveSession(_ context.Context, id, listener string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.advance()
	spec, ok := w.specs[id]
	if !ok {
		return errors.New("unknown session")
	}
	spec.Listener = listener
	w.specs[id] = spec
	w.answer(spec, w.kept[id], "move")
	return nil
}

func (w *makerWorld) RegisterListener(id, address, _ string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.act("listener %s %s", id, address)
	return nil
}

func (w *makerWorld) HoldRegistrations(id string) (func(), error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.advance()
	w.held[id] = true
	w.act("hold-registrations %s", id)
	return func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.held[id] = false
		w.lastRegistered[id] = time.Now()
		w.act("release-registrations %s", id)
	}, nil
}

func (w *makerWorld) Register(ctx context.Context, id string, resume ResumePoint) (RegistrationTranscript, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.advance()
	spec, ok := w.specs[id]
	if !ok {
		return RegistrationTranscript{}, errors.New("unknown session")
	}
	w.act("register-begin %s", id)
	if err := w.confirm(ctx, id); err != nil {
		return RegistrationTranscript{}, err
	}
	return w.answer(spec, resume, "maker"), nil
}

func (w *makerWorld) StartResumed(_ context.Context, spec SessionSpec, resume ResumePoint) (RegistrationTranscript, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.advance()
	if _, ok := w.specs[spec.ID]; ok {
		return RegistrationTranscript{}, errors.New("duplicate session")
	}
	w.specs[spec.ID] = spec
	w.relays[spec.ID] = &makerRelay{instance: spec.Listener, relayID: "relay-" + spec.ID, answered: map[uint64]bool{}}
	return w.answer(spec, resume, "resumed"), nil
}

func (w *makerWorld) StreamState(context.Context) (StreamState, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.advance()
	return StreamState{StreamID: w.streamID, FirstSeq: w.first, LastSeq: w.last, At: time.Now()}, nil
}

// CensusFloor is the last of the stream's messages, in order, that the census counted: each one
// floorLag after it was stored, and none while the floor is stuck.
func (w *makerWorld) CensusFloor(context.Context) (uint64, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.advance()
	var floor uint64
	for _, m := range w.stored {
		if w.floorStuck || time.Now().Before(m.StoredAt.Add(w.floorLag)) {
			break
		}
		floor = m.StreamSeq
	}
	return floor, nil
}

func (w *makerWorld) CensusPinTTL(context.Context) (time.Duration, error) { return w.pinTTL, nil }

func (w *makerWorld) Publish(_ context.Context, subject string, count int) ([]StoredMessage, error) {
	time.Sleep(w.publishDelay)
	w.mu.Lock()
	defer w.mu.Unlock()
	w.advance()
	out := make([]StoredMessage, 0, count)
	for range count {
		out = append(out, w.store(subject))
	}
	w.act("publish %s %d", subject, count)
	return out, nil
}

func (w *makerWorld) DeleteMessage(_ context.Context, seq uint64) (APIAnswer, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.advance()
	w.stored = slices.DeleteFunc(w.stored, func(m StoredMessage) bool { return m.StreamSeq == seq })
	if seq == w.first {
		w.first = w.last + 1
		if len(w.stored) > 0 {
			w.first = w.stored[0].StreamSeq
		}
	}
	w.act("delete-message %d", seq)
	return APIAnswer{At: time.Now(), Subject: "$JS.API.STREAM.MSG.DELETE." + bus.Stream}, nil
}

// StoredAt is plant_gap's setup's read of the message the world's stream holds at seq.
func (w *makerWorld) StoredAt(_ context.Context, seq uint64) (StoredMessage, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.advance()
	for _, m := range w.stored {
		if m.StreamSeq == seq {
			return m, nil
		}
	}
	return StoredMessage{}, fmt.Errorf("no message at %d", seq)
}

// EffectiveRun is MakerRun's run: the world names none, so no stream reader reads around its
// events.
func (w *makerWorld) EffectiveRun() *EffectiveRun { return nil }

// HarnessConn is MakerRun's connection: the world's own, which names its run.
func (w *makerWorld) HarnessConn() *nats.Conn { return w.conn }

func (w *makerWorld) Purge(_ context.Context, subject string) (APIAnswer, uint64, error) {
	time.Sleep(w.purgeDelay)
	w.mu.Lock()
	defer w.mu.Unlock()
	w.advance()
	before := len(w.stored)
	w.stored = slices.DeleteFunc(w.stored, func(m StoredMessage) bool { return m.Subject == subject })
	w.act("purge %s", subject)
	return APIAnswer{At: time.Now(), Subject: "$JS.API.STREAM.PURGE." + bus.Stream}, uint64(before - len(w.stored)), nil
}

func (w *makerWorld) SessionConsumer(_ context.Context, id string) (ConsumerRead, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.advance()
	read := ConsumerRead{Consumer: "s-" + id, At: time.Now()}
	for _, f := range w.frames {
		if f.SessionID == id {
			read.Delivered = max(read.Delivered, f.StreamSeq)
		}
	}
	w.act("consumer-info %s", id)
	return read, nil
}

// DeleteSessionConsumer deletes s-<id>; the listener logs the session's missing-consumer line
// missingLineAfter later where its next registration has not made the consumer again first, and
// never where missingLineAfter is negative.
func (w *makerWorld) DeleteSessionConsumer(_ context.Context, id string) (APIAnswer, error) {
	time.Sleep(w.deleteDelay)
	w.mu.Lock()
	defer w.mu.Unlock()
	w.advance()
	w.consumers[id] = false
	w.advisories = append(w.advisories, AdvisoryObservation{Event: AdvisoryDeleted, ConsumerAdvisory: ConsumerAdvisory{Stream: bus.Stream, Consumer: "s-" + id, Action: "delete", Timestamp: time.Now()}})
	listener := w.specs[id].Listener
	if w.missingLineAfter >= 0 {
		w.pending = append(w.pending, makerWorldAction{at: time.Now().Add(w.missingLineAfter), do: func() {
			if !w.consumers[id] {
				w.lines[listener] = append(w.lines[listener], MissingConsumerLine{At: time.Now(), SessionID: id, Line: makerMissingConsumerText})
				w.act("missing-consumer-line %s", id)
			}
		}})
	}
	w.act("delete-consumer %s", id)
	return APIAnswer{At: time.Now(), Subject: "$JS.API.CONSUMER.DELETE." + bus.Stream + ".s-" + id}, nil
}

func (w *makerWorld) StoredFor(id string) ([]StoredMessage, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.advance()
	var out []StoredMessage
	for _, m := range w.stored {
		if m.Subject == "notifications.agent."+id {
			out = append(out, m)
		}
	}
	return out, nil
}

func (w *makerWorld) Acks() (AckTapObservation, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.advance()
	return ObserveAcks(slices.Clone(w.acks), slices.Clone(w.advisories))
}

func (w *makerWorld) MissingConsumerLines(_ context.Context, instance string) ([]MissingConsumerLine, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.advance()
	return slices.Clone(w.lines[instance]), nil
}

func (w *makerWorld) RelayRecords(_ context.Context, instance string) ([]RelayRecord, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.advance()
	return slices.Clone(w.records[instance]), nil
}

func (w *makerWorld) Seq(context.Context, string) (uint64, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.advance()
	return w.seq, nil
}

// Arm arms a hold; the census holder reaches census-before-fetch at once with its record's nonce,
// and with censusIdle every other listener reaches it with none; strayReach is reported reached at
// registration-before-confirm on the new hold before any registration.
func (w *makerWorld) Arm(_ context.Context, instance, barrier string, selector listenertest.Selector) (listenertest.Hold, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.advance()
	id := fmt.Sprintf("h%d", len(w.holds)+1)
	w.holds[id] = &makerHold{instance: instance, barrier: barrier, selector: selector, release: make(chan struct{})}
	w.act("arm %s %s %s", barrier, instance, selector.SessionID)
	if w.strayReach != "" && barrier == listenertest.BarrierRegistrationBeforeConfirm {
		w.event(instance, listenertest.Event{Kind: listenertest.EventReached, Barrier: barrier, Hold: id, Point: listenertest.Point{SessionID: w.strayReach}})
	}
	if barrier == listenertest.BarrierCensusBeforeFetch && instance == w.censusHolder {
		w.event(instance, listenertest.Event{Kind: listenertest.EventReached, Barrier: barrier, Hold: id, Census: &listenertest.CensusReport{Nonce: "census-nonce"}})
	} else if barrier == listenertest.BarrierCensusBeforeFetch && w.censusIdle {
		w.event(instance, listenertest.Event{Kind: listenertest.EventReached, Barrier: barrier, Hold: id, Census: &listenertest.CensusReport{}})
	}
	return listenertest.Hold{ID: id, Barrier: barrier, Selector: selector}, nil
}

func (w *makerWorld) Release(_ context.Context, instance, id string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.advance()
	h := w.holds[id]
	if h == nil || h.instance != instance || h.released {
		return fmt.Errorf("no hold %s at %s", id, instance)
	}
	h.released = true
	close(h.release)
	w.event(instance, listenertest.Event{Kind: listenertest.EventReleased, Barrier: h.barrier, Hold: id})
	w.act("release %s %s", instance, id)
	return nil
}

func (w *makerWorld) Events(_ context.Context, instance string, after uint64) ([]listenertest.Event, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.advance()
	var out []listenertest.Event
	for _, event := range w.events[instance] {
		if event.Seq > after {
			out = append(out, event)
		}
	}
	return out, nil
}

// ArmStartHolds holds ids at instance and acknowledges them, unless ackFault names a fault of
// instance's acknowledgement: missing, wrong-process or partial.
func (w *makerWorld) ArmStartHolds(_ context.Context, instance string, ids []string) (listenertest.StartHoldAck, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.advance()
	w.act("arm-start %s %d", instance, len(ids))
	held := slices.Sorted(slices.Values(ids))
	report := &listenertest.StartHoldReport{Gate: listenertest.GateRelayBeforeFirstStart, Instance: instance, ProcessID: "process-" + instance}
	for _, id := range held {
		report.Holds = append(report.Holds, listenertest.StartHold{SessionID: id})
	}
	w.startHolds[instance] = report
	ack := listenertest.StartHoldAck{Gate: report.Gate, Instance: instance, ProcessID: report.ProcessID, SessionIDs: held, Count: len(held)}
	switch w.ackFault[instance] {
	case "missing":
		return listenertest.StartHoldAck{}, errors.New("the control did not answer")
	case "wrong-process":
		ack.Instance = "another-" + instance
	case "partial":
		ack.SessionIDs, ack.Count = held[1:], len(held)-1
	}
	return ack, nil
}

func (w *makerWorld) StartHolds(_ context.Context, instance string) (listenertest.StartHoldReport, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.advance()
	report := w.startHolds[instance]
	if report == nil {
		return listenertest.StartHoldReport{Gate: listenertest.GateRelayBeforeFirstStart, Instance: instance}, nil
	}
	out := *report
	out.Holds = slices.Clone(report.Holds)
	return out, nil
}

// gauge is instance's /metrics: its open-receipts gauge over its relays' frames answered and
// not acknowledged, and gaugeExtra more. Under mu.
func (w *makerWorld) gauge(instance string) string {
	open := w.gaugeExtra
	for _, r := range w.relays {
		if r.instance != instance {
			continue
		}
		for _, seq := range r.held {
			if r.answered[seq] {
				open++
			}
		}
	}
	return fmt.Sprintf("# TYPE %s gauge\n%s %d\n", openReceiptsSeries, openReceiptsSeries, open)
}

func (w *makerWorld) ScrapeListener(_ context.Context, replica ReplicaProcess) (ListenerScrape, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.advance()
	w.act("scrape %s", replica.InstanceID)
	if w.scrapeFail[replica.InstanceID] {
		return ListenerScrape{}, errors.New("connection refused")
	}
	return ListenerScrape{Instance: replica.InstanceID, At: time.Now(), Status: 200, Body: w.gauge(replica.InstanceID)}, nil
}

func (w *makerWorld) SnapshotTaps(context.Context) (TapsSnapshot, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.act("snapshot")
	return TapsSnapshot{At: time.Now(), Taken: map[string]int{"acknowledgements": len(w.acks)}}, nil
}

func (w *makerWorld) KillFences() *KillFences { return &w.fences }

func (w *makerWorld) AlertFor(string) (time.Duration, error) { return w.alertFor, nil }

// AlertFiredAt is when the world's alert fired, once that time has come and where it is at or
// after since.
func (w *makerWorld) AlertFiredAt(_ context.Context, _ string, since time.Time) (*time.Time, error) {
	if w.alertFiresAt.IsZero() || time.Now().Before(w.alertFiresAt) || w.alertFiresAt.Before(since) {
		return nil, nil
	}
	return new(w.alertFiresAt), nil
}

// StartReplacement starts generation id beside old; where replacementBound is set, the
// replacement writes a bind record before it answers on /v1.
func (w *makerWorld) StartReplacement(_ context.Context, old ReplicaProcess, id string) (ReplicaProcess, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.act("start-process %s", id)
	w.running[id] = true
	if w.replacementBound {
		w.records[id] = append(w.records[id], RelayRecord{At: time.Now(), Event: "bind", Branch: "holder"})
	}
	return ReplicaProcess{MachineID: old.MachineID, InstanceID: id, Address: "127.0.0.1:18099", InboxPrefix: "_INBOX." + id}, nil
}

func (w *makerWorld) WaitReady(_ context.Context, replica ReplicaProcess) error {
	time.Sleep(w.readyDelay)
	w.mu.Lock()
	defer w.mu.Unlock()
	w.act("ready %s", replica.InstanceID)
	return nil
}

func (w *makerWorld) SIGKILL(_ context.Context, replica ReplicaProcess) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.running[replica.InstanceID] = false
	w.act("SIGKILL %s", replica.InstanceID)
	return nil
}

func (w *makerWorld) SIGTERM(_ context.Context, replica ReplicaProcess) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.running[replica.InstanceID] = false
	w.act("SIGTERM %s", replica.InstanceID)
	return nil
}

func (w *makerWorld) Wait(_ context.Context, replica ReplicaProcess) (ReplicaWaitResult, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.act("wait %s", replica.InstanceID)
	if w.running[replica.InstanceID] {
		return ReplicaWaitResult{}, errors.New("still running")
	}
	return ReplicaWaitResult{InstanceID: replica.InstanceID, StdoutEOF: true, StderrEOF: true}, nil
}

func (w *makerWorld) AssignedSessions(_ context.Context, replica ReplicaProcess) ([]string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	var ids []string
	for id, spec := range w.specs {
		if spec.Listener == replica.InstanceID {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids, nil
}

// session starts a session of the world at listener with policy and topics, and adds it to e.
func (w *makerWorld) session(t *testing.T, e *EventContext, id, listener string, policy AnswerPolicy, topics ...string) {
	t.Helper()
	spec := SessionSpec{ID: id, Listener: listener, Topics: topics, Policy: policy}
	if err := w.StartSession(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	e.SessionSpecs = append(e.SessionSpecs, spec)
}

// makerDoneOnly answers every frame done; makerReceivedOnly answers every frame received.
var (
	makerDoneOnly     = AnswerPolicy{DoneShare: 1}
	makerReceivedOnly = AnswerPolicy{ReceivedShare: 1}
)

// runMakerEvent runs the event name with params on e, in its phase.
func runMakerEvent(e *EventContext, name string, params map[string]any) (EventRecord, error) {
	event := ScheduledEvent{Name: name, Phase: "one", Params: params}
	reserveMakerEvent(e, event)
	return RunEvent(context.Background(), e, event)
}

// makerField is the record's field key as a value of type T, failing the test where it is another.
func makerField[T any](t *testing.T, record EventRecord, key string) T {
	t.Helper()
	value, ok := record.Fields[key].(T)
	if !ok {
		t.Fatalf("%s's field %s is %T (%v), want %T", record.Name, key, record.Fields[key], record.Fields[key], value)
	}
	return value
}

// makerFailed holds a maker's record to a failed step whose error names want.
func makerFailed(t *testing.T, record EventRecord, err error, want string) {
	t.Helper()
	if err == nil || record.Outcome != "failed" || !strings.Contains(err.Error(), want) {
		t.Fatalf("want a failed step naming %q, got outcome %s and error %v", want, record.Outcome, err)
	}
}

// makerBefore holds that the act beginning with first comes before the one beginning with second.
func makerBefore(t *testing.T, w *makerWorld, first, second string) {
	t.Helper()
	a, okA := w.callAt(first)
	b, okB := w.callAt(second)
	if !okA || !okB || a > b {
		t.Fatalf("want %q before %q; the acts were\n%s", first, second, strings.Join(w.acted(), "\n"))
	}
}

func TestHvCountersRefusesAPhaseThatLetsASilencedSessionAnswerAgain(t *testing.T) {
	t.Parallel()
	answerAgain := counterTestEvent("pause_relays", "8m", "share: 0.1", "answer_again_after: 2m")
	for _, silenced := range []struct {
		kind, events, fault string
	}{
		{"absent recipients", counterTestEvent("absent_recipients", "6m", "share: 0.1"), ""},
		{"the absent share of count_at_send", "", "fault: count_at_send\n      absent_share: 0.1"},
		{"the sessions pause_relays stops", counterTestEvent("pause_relays", "6m", "share: 0.1"), ""},
	} {
		t.Run(silenced.kind, func(t *testing.T) {
			t.Parallel()
			stays := counterTestRun(t, counterRunOptions{checks: "[h-v-counters]", tags: "[envoyharnessfault]", events: silenced.events, fault: silenced.fault})
			if _, err := ValidateRunFile(stays, nil); err != nil {
				t.Fatalf("a run of h-v-counters whose silenced sessions stay silent until the settle is refused: %v", err)
			}
			again := counterTestRun(t, counterRunOptions{checks: "[h-v-counters]", tags: "[envoyharnessfault]", events: silenced.events + answerAgain, fault: silenced.fault})
			requireRuleRefusal(t, again, "counters-silenced-sessions-stay-silent")
		})
	}
	t.Run("the forget case's session answers again inside its maker", func(t *testing.T) {
		t.Parallel()
		rf := counterTestRun(t, counterRunOptions{checks: "[h-v-counters]", events: counterTestEvent("forget_then_complete", "11m", "machine_id: machine-2", "messages: 11")})
		if _, err := ValidateRunFile(rf, nil); err != nil {
			t.Fatalf("forget_then_complete, the one exception, is refused in a run of h-v-counters: %v", err)
		}
	})
	t.Run("a paused session stays absent until the settle", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			w := newMakerWorld()
			e := w.context()
			for i := range 4 {
				w.session(t, e, fmt.Sprintf("s%d", i), "r0", makerReceivedOnly)
			}
			record, err := runMakerEvent(e, "pause_relays", map[string]any{"share": 0.5})
			if err != nil {
				t.Fatal(err)
			}
			if got := makerField[[]string](t, record, "session_ids"); !slices.Equal(got, []string{"s0", "s1"}) {
				t.Fatalf("paused %v, want the first half", got)
			}
			if record.Fields["answered_again_at"] != nil || !w.specs["s0"].Policy.Absent || !w.specs["s1"].Policy.Absent || w.specs["s2"].Policy.Absent {
				t.Fatalf("a paused session must stay absent until the settle: %+v %+v", record.Fields, w.specs)
			}
			requireFaultRecordSchema(t, "pause_relays_event", record)
		})
	})
	t.Run("a paused session told to answer again does so after its pause", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			w := newMakerWorld()
			e := w.context()
			w.session(t, e, "s0", "r0", makerReceivedOnly)
			record, err := runMakerEvent(e, "pause_relays", map[string]any{"share": 1, "answer_again_after": "2m"})
			if err != nil {
				t.Fatal(err)
			}
			paused, _ := w.callAt("policy s0 absent=true")
			again, ok := w.callAt("policy s0 absent=false")
			if !ok || again-paused != 2*time.Minute || w.specs["s0"].Policy != makerReceivedOnly || record.Fields["answered_again_at"] == nil {
				t.Fatalf("the session answers again %s after its pause (found %t), policy %+v, want 2m and its own policy", again-paused, ok, w.specs["s0"].Policy)
			}
			requireFaultRecordSchema(t, "pause_relays_event", record)
		})
	})
	t.Run("an answer-again within the relay's receipt wait is refused", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			w := newMakerWorld()
			e := w.context()
			w.session(t, e, "s0", "r0", makerReceivedOnly)
			record, err := runMakerEvent(e, "pause_relays", map[string]any{"share": 1, "answer_again_after": "2s"})
			makerFailed(t, record, err, "relayReceiptWait")
			if _, paused := w.callAt("policy s0"); paused {
				t.Fatal("a pause that cannot pause the relay was made")
			}
		})
	})
}

// restartTargetOf is the restart target the record's first restart named, failing the test where
// it names none.
func restartTargetOf(t *testing.T, record EventRecord, key string) string {
	t.Helper()
	switch restarts := record.Fields[key].(type) {
	case []lostRestart:
		if len(restarts) > 0 {
			return restarts[0].SessionID
		}
	case []repairRestart:
		if len(restarts) > 0 {
			return restarts[0].SessionID
		}
	}
	t.Fatalf("%s's record names no restart target: %+v", record.Name, record.Fields[key])
	return ""
}

func TestRestartLostDeletesOnlyAConsumerThatOwesNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		knob  func(w *makerWorld)
		wants string
	}{
		{"a target whose frame is left unanswered", func(w *makerWorld) { w.targetWords = []string{""} }, "not answered done"},
		{"a target with a stored message after its last receipt", func(w *makerWorld) { w.targetStray = true }, "after its last receipt"},
		{"a target whose last frame is answered received and not done", func(w *makerWorld) {
			w.targetWords = []string{bus.RelayReplyDone, bus.RelayReplyReceived}
		}, "not answered done"},
		{"a target with no done", func(w *makerWorld) { w.targetWords = []string{bus.RelayReplyReceived} }, "did not answer"},
	} {
		t.Run(row.name+" is refused, and its consumer is not deleted", func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				w := newMakerWorld()
				e := w.context()
				row.knob(w)
				record, err := runMakerEvent(e, "restart_lost", map[string]any{"count": 1})
				makerFailed(t, record, err, row.wants)
				target := restartTargetOf(t, record, "restarts")
				if _, deleted := w.callAt("delete-consumer " + target); deleted {
					t.Fatalf("the consumer of %s, which owes, was deleted", target)
				}
				requireFaultRecordSchema(t, "restart_lost_event", record)
			})
		})
	}
	t.Run("a fresh target that owes nothing is deleted, then registered after the line with its resume point", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			w := newMakerWorld()
			e := w.context()
			w.missingLineAfter = 4 * time.Second
			w.session(t, e, "s0", "r1", makerReceivedOnly)
			record, err := runMakerEvent(e, "restart_lost", map[string]any{"count": 1})
			if err != nil {
				t.Fatal(err)
			}
			restart := makerField[[]lostRestart](t, record, "restarts")[0]
			target := restart.SessionID
			if spec := w.specs[target]; restart.Listener != "r1" || spec.Listener != "r1" || len(spec.Topics) != 0 || spec.Policy != makerDoneOnly {
				t.Fatalf("the restart target %+v is not a direct-only session answering done where the run's sessions are, r1", spec)
			}
			makerBefore(t, w, "register start "+target, "store "+target)
			makerBefore(t, w, "store "+target, "consumer-info "+target)
			makerBefore(t, w, "consumer-info "+target, "delete-consumer "+target)
			makerBefore(t, w, "delete-consumer "+target, "missing-consumer-line "+target)
			makerBefore(t, w, "missing-consumer-line "+target, "register maker "+target)
			last := restart.MessageStreamSeq
			if restart.Owed != 0 || restart.DeliveredStreamSeq != last || restart.MissingConsumerLine == nil || restart.ConsumerCreated == nil {
				t.Fatalf("the record lacks its owed count, delivered sequence, line or advisory: %+v", restart)
			}
			reg := restart.Registration
			if reg == nil || reg.ResumeSeq != last || reg.ResumeStreamID != "stream-1" || len(reg.Topics) != 0 || reg.ConsumerStart != last+1 || reg.Status != 200 {
				t.Fatalf("the registration does not carry the session's own body and its last done: %+v", reg)
			}
			requireFaultRecordSchema(t, "restart_lost_event", record)
		})
	})
	t.Run("a wait past 30 s for the line fails, and registers nothing", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			w := newMakerWorld()
			e := w.context()
			w.missingLineAfter = 31 * time.Second
			record, err := runMakerEvent(e, "restart_lost", map[string]any{"count": 1})
			makerFailed(t, record, err, "missing-consumer line")
			if _, registered := w.callAt("register maker " + restartTargetOf(t, record, "restarts")); registered {
				t.Fatal("the maker registered the session before the listener logged its line")
			}
			requireFaultRecordSchema(t, "restart_lost_event", record)
		})
	})
	t.Run("an answer whose consumer start is not the last done's sequence plus one fails", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			w := newMakerWorld()
			e := w.context()
			w.startOffset = 3
			record, err := runMakerEvent(e, "restart_lost", map[string]any{"count": 1})
			makerFailed(t, record, err, "consumer_start")
		})
	})
	for _, row := range []struct {
		name       string
		firesAfter time.Duration
		completeAt time.Duration
		wants      string
	}{
		{"once the rule has fired, keeping when it fired", 3 * time.Minute, 4 * time.Minute, ""},
		{"once its for plus 60 s has passed", 0, 11*time.Minute + time.Second, ""},
		{"from a later completion where an earlier one comes before both", 0, 5 * time.Minute, "schedule it later"},
	} {
		t.Run("the alert's session is left without its consumer and registers "+row.name+", with no heartbeat meanwhile", func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				w := newLifecycleWorld()
				e := w.context()
				w.alertFor = 10 * time.Minute
				if row.firesAfter > 0 {
					w.alertFiresAt = time.Now().Add(row.firesAfter)
				}
				w.session(t, e, "s0", "r1", makerReceivedOnly)
				first, err := runMakerEvent(e, "restart_lost", map[string]any{"count": 1, "wait_for_alert": true})
				requireFaultRecordSchema(t, "restart_lost_event", first)
				if err != nil {
					t.Fatal(err)
				}
				target := restartTargetOf(t, first, "restarts")
				deleted, _ := w.callAt("delete-consumer " + target)
				left := makerField[[]lostRestart](t, first, "restarts")[0]
				if _, registered := w.callAt("register maker " + target); registered || left.Registration != nil || left.MissingConsumerLine == nil || !w.run[target] {
					t.Fatalf("the first event registered %t, recorded %+v, and its target is of the run %t: want a session of the run left without its consumer after its line, unregistered", registered, left, w.run[target])
				}
				if returned := time.Since(w.began); returned-deleted > time.Minute {
					t.Fatalf("the first event returned %s after the delete: it waits for the alert", returned-deleted)
				}
				time.Sleep(row.completeAt - (time.Since(w.began) - deleted))
				completion, err := runMakerEvent(e, "restart_lost", map[string]any{"register_after_alert": true})
				requireFaultRecordSchema(t, "restart_lost_event", completion)
				if row.wants != "" {
					makerFailed(t, completion, err, row.wants)
					if _, registered := w.callAt("register maker " + target); registered {
						t.Fatal("a completion before the alert and its for registered the session")
					}
					time.Sleep(7 * time.Minute)
					if completion, err = runMakerEvent(e, "restart_lost", map[string]any{"register_after_alert": true}); err != nil {
						t.Fatalf("the later completion of the session the early one left: %v", err)
					}
				} else if err != nil {
					t.Fatal(err)
				}
				restart := makerField[[]lostRestart](t, completion, "restarts")[0]
				reg := restart.Registration
				if restart.SessionID != target || reg == nil || reg.ConsumerStart != restart.Resume.Seq+1 || restart.Alert == nil || restart.Delete == nil || restart.ConsumerCreated == nil {
					t.Fatalf("the completion's restart %+v: want the target's delete, alert wait, registration from its last done and new consumer", restart)
				}
				switch fired := restart.Alert.FiredAt; {
				case row.firesAfter > 0 && (fired == nil || !fired.Equal(w.alertFiresAt)):
					t.Fatalf("the alert fired at %s, recorded %v", w.alertFiresAt, fired)
				case row.firesAfter == 0 && fired != nil:
					t.Fatalf("the alert never fired, recorded %v", fired)
				}
				registered, _ := w.callAt("register maker " + target)
				if got := registered - deleted; got < row.completeAt {
					t.Fatalf("the alert's session registered %s after its delete, before its completion at %s", got, row.completeAt)
				}
				for _, c := range w.acted() {
					if strings.HasPrefix(c, "register keep-alive "+target) {
						t.Fatalf("the alert's session sent a heartbeat during its wait:\n%s", strings.Join(w.acted(), "\n"))
					}
					if strings.HasPrefix(c, "register maker "+target) {
						break
					}
				}
			})
		})
	}
	for _, row := range []struct {
		name   string
		params map[string]any
		wants  string
	}{
		{"a completion with no session left without its consumer is refused", map[string]any{"register_after_alert": true}, "no earlier restart_lost"},
		{"a completion that names a count is refused", map[string]any{"register_after_alert": true, "count": 1}, "names no count"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				w := newLifecycleWorld()
				record, err := runMakerEvent(w.context(), "restart_lost", row.params)
				makerFailed(t, record, err, row.wants)
			})
		})
	}
}

// plantGapSetupRun is a run file whose first phase names plant_gap, with the settle bound of the
// maker world's event context, as plant_gap's setup hook reads it.
func plantGapSetupRun() RunFile {
	return RunFile{Settle: RunSettle{Bound: "2m"}, Phases: []RunPhase{{Name: "one", Events: []PhaseEvent{{Event: plantGapEvent, At: "1m"}}}}}
}

// runPlantGapSetup runs plant_gap's setup on the world's stream, as its setup hook runs it before
// the run's first session starts, in a run that names plant_gap and that the world's harness
// connection names.
func runPlantGapSetup(t *testing.T, w *makerWorld) error {
	t.Helper()
	return plantGapSetupOn(context.Background(), &SetupContext{Run: plantGapSetupRun(), Conn: w.HarnessConn()}, w)
}

// runNamedSessions is a session driver around another that names its run (MakerRun): the run as
// the driver applies it and the harness's connection.
type runNamedSessions struct {
	Sessions
	run  *EffectiveRun
	conn *nats.Conn
}

func (s runNamedSessions) EffectiveRun() *EffectiveRun { return s.run }
func (s runNamedSessions) HarnessConn() *nats.Conn     { return s.conn }

func TestPlantGapRegistersBelowTheStreamsFirstSequence(t *testing.T) {
	t.Parallel()
	t.Run("the setup deletes the 20 before any session registers, then the session registers below the stream's first sequence", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			w := newMakerWorld()
			w.floorLag = 5 * time.Second
			e := w.context()
			if err := runPlantGapSetup(t, w); err != nil {
				t.Fatal(err)
			}
			record, err := runMakerEvent(e, "plant_gap", nil)
			if err != nil {
				t.Fatal(err)
			}
			sequences := makerField[[]uint64](t, record, "sequences")
			if len(sequences) != 20 || sequences[0] != 1 || sequences[19] != 20 {
				t.Fatalf("stored %v, want the stream's first 20", sequences)
			}
			makerBefore(t, w, "delete-message 20", "register resumed")
			resume := makerField[*ResumePoint](t, record, "resume")
			if resume == nil || resume.Seq != sequences[4] || resume.StreamID != "stream-1" {
				t.Fatalf("the resume point %+v is not the fifth of the deleted 20", resume)
			}
			if first := makerField[*uint64](t, record, "first_seq_after"); first == nil || *first <= 20 {
				t.Fatalf("the stream's first sequence after the deletes is %v", first)
			}
			makerBefore(t, w, "register maker", "store plant-gap")
			heartbeats := 0
			for _, c := range w.acted() {
				if strings.HasPrefix(c, "store plant-gap") {
					break
				}
				if strings.HasPrefix(c, "register maker plant-gap") && strings.HasSuffix(c, fmt.Sprintf("resume=%d", sequences[4])) {
					heartbeats++
				}
			}
			if heartbeats != 2 {
				t.Fatalf("%d heartbeats with the gap's resume point came before the first message, want 2:\n%s", heartbeats, strings.Join(w.acted(), "\n"))
			}
			if notices := countGapNotices(w.registrations, w.frames); notices != 1 || makerField[int](t, record, "gap_notices") != 1 {
				t.Fatalf("the answer and its heartbeats count %d gap notices, want the answer's one", notices)
			}
			requireFaultRecordSchema(t, "plant_gap_event", record)
		})
	})
	t.Run("with no setup of plant_gap in its run, plant_gap refuses, naming the setup hook", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			w := newMakerWorld()
			e := w.context()
			record, err := runMakerEvent(e, "plant_gap", nil)
			makerFailed(t, record, err, "setup hook")
			if _, published := w.callAt("publish"); published {
				t.Fatal("plant_gap stored its 20 outside the setup")
			}
			requireFaultRecordSchema(t, "plant_gap_event", record)
		})
	})
	for _, row := range []struct {
		name, wants string
		knob        func(t *testing.T, w *makerWorld)
		forbidden   string
	}{
		{"a census floor that does not pass the twentieth fails before any delete", "census floor", func(_ *testing.T, w *makerWorld) {
			w.floorStuck = true
		}, "delete-message"},
		{"a stream whose first sequence did not move fails, naming its first stored message", "first stored message 1 on notifications.agent.earlier", func(_ *testing.T, w *makerWorld) {
			w.storeUndelivered("earlier")
		}, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				w := newMakerWorld()
				e := w.context()
				row.knob(t, w)
				if err := runPlantGapSetup(t, w); err == nil || !strings.Contains(err.Error(), row.wants) {
					t.Fatalf("the setup answered %v, want a failure naming %q", err, row.wants)
				}
				if _, done := w.callAt(row.forbidden); row.forbidden != "" && done {
					t.Fatalf("the setup went on to %s after its failure", row.forbidden)
				}
				record, err := runMakerEvent(e, "plant_gap", nil)
				makerFailed(t, record, err, row.wants)
				if _, registered := w.callAt("register resumed"); registered {
					t.Fatal("the gap's session registered after a failed setup")
				}
				requireFaultRecordSchema(t, "plant_gap_event", record)
			})
		})
	}
}

// plant_gap's setup is a setup hook registered with workload.go, which runs once in every load
// run, here on a real notification stream whose census durable acknowledges each message. In a run
// whose phases name no plant_gap it returns at once, storing nothing and adding no evidence, and a
// plant_gap event of that run refuses, naming the setup hook. In a run that names plant_gap it
// stores its 20 messages, waits for the census floor to pass them, deletes them and adds what it
// did to its entry of the setup section, and the run's plant_gap event finds that setup by the
// run's harness connection. The wake reports the listeners stored as they started, before any
// setup hook can run, it deletes too, naming each. Where the stream held any other message before
// the setup, the setup fails, naming that first stored message.
func TestPlantGapsSetupHookRunsOnlyInARunThatNamesIt(t *testing.T) {
	t.Parallel()
	hooks, err := setupHooksOf(nil)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(hooks, func(h NamedSetupHook) bool { return h.Name == plantGapEvent })
	if i < 0 {
		t.Fatalf("the registered setup hooks %+v hold none named %s", hooks, plantGapEvent)
	}
	hook := hooks[i].Hook
	// notifications is a real notification stream of identity stream-a, with a census durable that
	// acknowledges each message it is sent, and the harness's connection and JetStream client.
	notifications := func(t *testing.T) (*nats.Conn, jetstream.JetStream) {
		t.Helper()
		_, uri := testnats.Start(t)
		conn := testnats.Connect(t, uri)
		js, err := jetstream.New(conn)
		if err != nil {
			t.Fatal(err)
		}
		ctx := testwait.Context(t)
		if _, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"},
			Metadata: map[string]string{bus.StreamIDMetadataKey: "stream-a"}}); err != nil {
			t.Fatal(err)
		}
		census, err := js.CreateConsumer(ctx, bus.Stream, jetstream.ConsumerConfig{Durable: bus.CensusDurable, AckPolicy: jetstream.AckExplicitPolicy})
		if err != nil {
			t.Fatal(err)
		}
		consuming, err := census.Consume(func(m jetstream.Msg) { _ = m.Ack() })
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(consuming.Stop)
		return conn, js
	}
	state := func(t *testing.T, js jetstream.JetStream) jetstream.StreamState {
		t.Helper()
		stream, err := js.Stream(testwait.Context(t), bus.Stream)
		if err != nil {
			t.Fatal(err)
		}
		info, err := stream.Info(testwait.Context(t))
		if err != nil {
			t.Fatal(err)
		}
		return info.State
	}
	detail := func(t *testing.T, s *SetupContext) plantGapSetupDetail {
		t.Helper()
		if len(s.evidence) != 1 || s.evidence[0].Kind != plantGapSetupEvidence {
			t.Fatalf("the setup's evidence is %+v, want one entry of kind %s", s.evidence, plantGapSetupEvidence)
		}
		var d plantGapSetupDetail
		if err := json.Unmarshal([]byte(s.evidence[0].Detail), &d); err != nil {
			t.Fatal(err)
		}
		return d
	}
	plantGap := ScheduledEvent{Name: plantGapEvent, Phase: "one"}

	t.Run("in a run that names no plant_gap it does nothing, and in one that does, the run's plant_gap finds what it did", func(t *testing.T) {
		t.Parallel()
		conn, js := notifications(t)
		ctx := testwait.Context(t)
		e, s, _ := newEventTestContext(t, 0)
		e.Sessions = runNamedSessions{Sessions: s, conn: conn}

		quiet := &SetupContext{Run: RunFile{Settle: RunSettle{Bound: "2m"}, Phases: []RunPhase{{Name: "one"}}}, JetStream: js, Conn: conn}
		if err := hook(ctx, quiet); err != nil || len(quiet.evidence) != 0 {
			t.Fatalf("the setup of a run with no plant_gap answered %v with evidence %+v, want nothing", err, quiet.evidence)
		}
		if got := state(t, js); got.LastSeq != 0 {
			t.Fatalf("the stream's last sequence is %d after the setup of a run with no plant_gap, want nothing stored", got.LastSeq)
		}
		record, err := RunEvent(ctx, e, plantGap)
		makerFailed(t, record, err, "setup hook")

		planted := &SetupContext{Run: plantGapSetupRun(), JetStream: js, Conn: conn}
		if err := hook(ctx, planted); err != nil {
			t.Fatal(err)
		}
		if got := state(t, js); got.Msgs != 0 || got.FirstSeq != 21 {
			t.Fatalf("the stream holds %d messages from %d after the setup, want none, from 21", got.Msgs, got.FirstSeq)
		}
		d := detail(t, planted)
		if len(d.Sequences) != 20 || d.Sequences[0] != 1 || d.Sequences[19] != 20 || d.CensusFloor == nil || *d.CensusFloor < 20 || len(d.Deletes) != 20 ||
			slices.ContainsFunc(d.Deletes, func(a APIAnswer) bool { return a.Error != "" }) || d.StreamID != "stream-a" ||
			d.FirstSeqAfter == nil || *d.FirstSeqAfter != 21 || d.FirstMessage != nil {
			t.Fatalf("the setup's evidence is %+v, want the 20 stored at 1 to 20, the floor past them, 20 deletes and stream-a's first sequence 21", d)
		}
		// The event takes its run's setup, and goes on to the session driver's MakerSessions, which
		// this driver lacks.
		record, err = RunEvent(ctx, e, plantGap)
		makerFailed(t, record, err, "MakerSessions")
		if got := makerField[[]uint64](t, record, "sequences"); !slices.Equal(got, d.Sequences) {
			t.Fatalf("the event's record holds the sequences %v, want its setup's %v", got, d.Sequences)
		}
	})
	t.Run("on a stream that held a message before the setup it fails, naming the first stored message", func(t *testing.T) {
		t.Parallel()
		conn, js := notifications(t)
		ctx := testwait.Context(t)
		if _, err := js.Publish(ctx, "notifications.team.earlier", []byte(`{}`)); err != nil {
			t.Fatal(err)
		}
		s := &SetupContext{Run: plantGapSetupRun(), JetStream: js, Conn: conn}
		if err := hook(ctx, s); err == nil || !strings.Contains(err.Error(), "first sequence is 1") || !strings.Contains(err.Error(), "first stored message 1 on notifications.team.earlier") {
			t.Fatalf("the setup answered %v, want a failure naming the stream's first sequence 1 and its message on notifications.team.earlier", err)
		}
		if d := detail(t, s); d.FirstMessage == nil || d.FirstMessage.Seq != 1 || d.FirstMessage.Subject != "notifications.team.earlier" {
			t.Fatalf("the setup's evidence is %+v, want the first stored message, 1 on notifications.team.earlier", d)
		}
	})
	t.Run("it deletes the wake reports the listeners stored as they started, and passes", func(t *testing.T) {
		t.Parallel()
		conn, js := notifications(t)
		ctx := testwait.Context(t)
		for range 2 {
			if _, err := js.Publish(ctx, bus.LegionWakeTopic, []byte(`{"kind":"listener_ready"}`)); err != nil {
				t.Fatal(err)
			}
		}
		s := &SetupContext{Run: plantGapSetupRun(), JetStream: js, Conn: conn}
		if err := hook(ctx, s); err != nil {
			t.Fatal(err)
		}
		if got := state(t, js); got.Msgs != 0 || got.FirstSeq != 23 {
			t.Fatalf("the stream holds %d messages from %d after the setup, want none, from 23", got.Msgs, got.FirstSeq)
		}
		d := detail(t, s)
		if len(d.WakeDeletes) != 2 || d.WakeDeletes[0].Seq != 1 || d.WakeDeletes[1].Seq != 2 || d.WakeDeletes[0].Subject != bus.LegionWakeTopic ||
			slices.ContainsFunc(d.WakeDeletes, func(w plantGapWakeDelete) bool { return w.Answer.Error != "" }) || d.FirstSeqAfter == nil || *d.FirstSeqAfter != 23 || d.FirstMessage != nil {
			t.Fatalf("the setup's evidence is %+v, want the wake reports at 1 and 2 deleted and the first sequence 23", d)
		}
	})
}

func TestForgetThenCompleteEndsWithNoOpenReceipts(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		knob  func(w *makerWorld)
		wants string
	}{
		{"F1 to F6: forgotten, sent again in the same relay, completed and ended with none open", nil, ""},
		{"F3: a relay start between a message's two frames fails", func(w *makerWorld) { w.relayStartBetween = true }, "relay_start"},
		{"F5: a gauge other than 0 at the next scrape fails", func(w *makerWorld) { w.gaugeExtra = 1 }, "gauge"},
		{"F6: a relay end counting open receipts fails", func(w *makerWorld) { w.endExtra = 1 }, "relay_end"},
		{"F7: no forget record by 10 s after the messages fails", func(w *makerWorld) { w.noForget = true }, "forget record"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				w := newMakerWorld()
				e := w.context()
				w.session(t, e, "s0", "r0", makerReceivedOnly)
				if row.knob != nil {
					row.knob(w)
				}
				record, err := runMakerEvent(e, "forget_then_complete", map[string]any{"machine_id": "m2"})
				requireFaultRecordSchema(t, "forget_then_complete_event", record)
				if row.wants != "" {
					makerFailed(t, record, err, row.wants)
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				id := makerField[string](t, record, "session_id")
				seqs := makerField[[]uint64](t, record, "stream_seqs")
				if len(seqs) != 11 {
					t.Fatalf("stored %v for the forget case, want 11", seqs)
				}
				var first []FrameTranscript
				for _, f := range w.frames {
					if f.SessionID == id && len(first) < 11 {
						first = append(first, f)
					}
				}
				for i, f := range first {
					want := bus.RelayReplyReceived
					if i == 10 {
						want = ""
					}
					if f.AnswerWord != want || f.ListenerInstance != "r2" {
						t.Fatalf("F1: frame %d of the first pass answered %q at %s, want %q at r2", i, f.AnswerWord, f.ListenerInstance, want)
					}
				}
				forget := makerField[*RelayRecord](t, record, "forget")
				if forget == nil || forget.Cause != "pause" || !slices.Equal(forget.StreamSeqs, seqs) {
					t.Fatalf("F2: the forget record %+v does not name the 11", forget)
				}
				if makerField[int](t, record, "acked") != 11 || *makerField[*float64](t, record, "open_receipts_gauge") != 0 || *makerField[*int](t, record, "relay_end_open_receipts") != 0 {
					t.Fatalf("F4 to F6: %+v", record.Fields)
				}
				makerBefore(t, w, "scrape r2", "stop "+id)
			})
		})
	}
	t.Run("a replica that relays another session is refused", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			w := newMakerWorld()
			e := w.context()
			w.session(t, e, "s0", "r2", makerReceivedOnly)
			record, err := runMakerEvent(e, "forget_then_complete", map[string]any{"machine_id": "m2"})
			makerFailed(t, record, err, "alone")
		})
	})
}

func TestRepairAtConfirmDeletesOnlyAtTheBarrier(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		knob  func(w *makerWorld)
		wants string
	}{
		{"the delete goes only after the barrier's report for that session", nil, ""},
		{"a report for another session is not acted on", func(w *makerWorld) { w.strayReach = "another" }, ""},
		{"a hold over 1 s fails", func(w *makerWorld) { w.deleteDelay = 1500 * time.Millisecond }, "over 1s"},
		{"the relay's missing-consumer line fails", func(w *makerWorld) { w.lineAtRepair = true }, "missing-consumer line"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				w := newMakerWorld()
				e := w.context()
				w.missingLineAfter = -1
				if row.knob != nil {
					row.knob(w)
				}
				record, err := runMakerEvent(e, "repair_at_confirm", map[string]any{"count": 1})
				requireFaultRecordSchema(t, "repair_at_confirm_event", record)
				if hold := w.holds["h1"]; hold == nil || !hold.released {
					t.Fatal("the maker left its hold armed")
				}
				if row.wants != "" {
					makerFailed(t, record, err, row.wants)
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				target := restartTargetOf(t, record, "repairs")
				want := []string{"hold-registrations " + target, "arm registration-before-confirm r0 " + target, "register-begin " + target, "delete-consumer " + target, "release r0 h1"}
				var got []string
				for _, c := range w.acted() {
					if slices.ContainsFunc(want, func(p string) bool { return strings.HasPrefix(c, p) }) {
						got = append(got, c)
					}
				}
				if !slices.Equal(got, want) {
					t.Fatalf("the repair's acts were %v, want %v", got, want)
				}
				makerBefore(t, w, "register start "+target, "hold-registrations "+target)
				repair := makerField[[]repairRestart](t, record, "repairs")[0]
				if repair.Owed != 0 || repair.Reached == nil || repair.Reached.SessionID != target || repair.HoldMS == nil || *repair.HoldMS > 1000 || repair.Registration == nil || repair.Registration.Status != 200 || repair.ConsumerCreated == nil {
					t.Fatalf("the record lacks the report, the hold, the answer or the advisory: %+v", repair)
				}
			})
		})
	}
	t.Run("a listener build without the tag is refused before any load", func(t *testing.T) {
		t.Parallel()
		requireRuleRefusal(t, counterTestRun(t, counterRunOptions{checks: "[h-v-counters]", events: counterTestEvent("repair_at_confirm", "1m", "count: 51")}), "counters-barriers-need-observed-listeners")
	})
}

func TestTheUncountedWindowHoldsTheCensusBeforeAFetch(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		knob  func(w *makerWorld, e *EventContext)
		wants string
	}{
		{"the messages go after the holder's report and the purge before the release", nil, ""},
		{"a reach with no nonce, of a listener that holds no count, comes first and is not the holder", func(w *makerWorld, _ *EventContext) { w.censusIdle = true }, ""},
		{"a hold that reaches the pin's length fails", func(w *makerWorld, _ *EventContext) { w.publishDelay = 21 * time.Second }, "pin"},
		{"a hold that reaches the settle bound fails", func(w *makerWorld, e *EventContext) {
			w.pinTTL, e.SettleBound, w.purgeDelay = time.Hour, 10*time.Second, 11*time.Second
		}, "settle bound"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				w := newMakerWorld()
				w.censusHolder = "r1"
				e := w.context()
				if row.knob != nil {
					row.knob(w, e)
				}
				record, err := runMakerEvent(e, "uncounted_window", map[string]any{"messages": 3})
				requireFaultRecordSchema(t, "uncounted_window_event", record)
				for id, h := range w.holds {
					if !h.released {
						t.Fatalf("the hold %s was left armed", id)
					}
				}
				if row.wants != "" {
					makerFailed(t, record, err, row.wants)
					return
				}
				if err != nil {
					t.Fatal(err)
				}
				for _, r := range []string{"r0", "r1", "r2"} {
					makerBefore(t, w, "arm census-before-fetch "+r, "publish")
				}
				makerBefore(t, w, "publish", "purge")
				makerBefore(t, w, "purge", "release")
				holder := makerField[*string](t, record, "holder")
				if holder == nil || *holder != "r1" || len(makerField[[]uint64](t, record, "published")) != 3 || *makerField[*uint64](t, record, "purged") != 3 {
					t.Fatalf("the record lacks its holder, or the count published and purged: %+v", record.Fields)
				}
			})
		})
	}
	t.Run("no holder's report within the bound fails, and publishes nothing", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			w := newMakerWorld()
			e := w.context()
			record, err := runMakerEvent(e, "uncounted_window", map[string]any{"messages": 3})
			makerFailed(t, record, err, "reached")
			if _, published := w.callAt("publish"); published {
				t.Fatal("messages were published with no holder's report")
			}
		})
	})
	t.Run("a listener build without the tag is refused before any load", func(t *testing.T) {
		t.Parallel()
		requireRuleRefusal(t, counterTestRun(t, counterRunOptions{checks: "[h-v-counters]", events: counterTestEvent("uncounted_window", "11m", "messages: 3")}), "counters-barriers-need-observed-listeners")
	})
}

func TestEveryRemovalInACensusRunWaitsForTheCensusFloor(t *testing.T) {
	t.Parallel()
	t.Run("a delete goes only once the census floor passes the last sequence it removes", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			w := newMakerWorld()
			w.floorLag = 7 * time.Second
			e := w.context()
			if err := runPlantGapSetup(t, w); err != nil {
				t.Fatal(err)
			}
			if _, err := runMakerEvent(e, "plant_gap", nil); err != nil {
				t.Fatal(err)
			}
			published, _ := w.callAt("publish")
			deleted, _ := w.callAt("delete-message 1")
			if deleted-published < 7*time.Second {
				t.Fatalf("the first delete went %s after the 20 were stored, before the census floor passed them", deleted-published)
			}
		})
	})
	t.Run("a floor that does not pass within the settle bound fails the step", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			w := newMakerWorld()
			w.floorLag = 3 * time.Minute
			e := w.context()
			if err := runPlantGapSetup(t, w); err == nil || !strings.Contains(err.Error(), "census floor") {
				t.Fatalf("the setup answered %v, want a failure naming the census floor", err)
			}
			record, err := runMakerEvent(e, "plant_gap", nil)
			makerFailed(t, record, err, "census floor")
			if _, deleted := w.callAt("delete-message"); deleted {
				t.Fatal("a message was deleted before the census floor passed it")
			}
		})
	})
	t.Run("a removal that does not wait for the floor is refused in a census run", func(t *testing.T) {
		t.Parallel()
		requireRuleRefusal(t, counterTestRun(t, counterRunOptions{checks: "[h-v-recipients]", fault: "fault: expired_or_restored_stream"}), "counters-census-removals-wait-for-the-floor")
		if _, err := ValidateRunFile(counterTestRun(t, counterRunOptions{checks: "[h-v-event-faults]", fault: "fault: expired_or_restored_stream"}), nil); err != nil {
			t.Fatalf("a run of side A's faults is refused its stream expiry: %v", err)
		}
	})
	t.Run("uncounted_window, a declared exception, purges under its holds without the floor", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			w := newMakerWorld()
			w.floorStuck, w.censusHolder = true, "r0"
			e := w.context()
			if _, err := runMakerEvent(e, "uncounted_window", map[string]any{"messages": 2}); err != nil {
				t.Fatal(err)
			}
			if _, purged := w.callAt("purge"); !purged {
				t.Fatal("uncounted_window did not purge under its holds")
			}
		})
		if _, err := ValidateRunFile(counterTestRun(t, counterRunOptions{checks: "[h-v-counters]", tags: "[envoy_observation_test]", events: counterTestEvent("uncounted_window", "11m", "messages: 3")}), nil); err != nil {
			t.Fatalf("uncounted_window is refused in a census run: %v", err)
		}
	})
}

// resumeAnswerWorld is a maker world whose reconnects leave the registration answers changed by
// change, as a listener that answers a resume wrongly, or not at all, would leave them.
type resumeAnswerWorld struct {
	*makerWorld
	change func([]RegistrationTranscript) []RegistrationTranscript
}

func (w *resumeAnswerWorld) ReconnectSession(ctx context.Context, id string) error {
	if err := w.makerWorld.ReconnectSession(ctx, id); err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.registrations = w.change(w.registrations)
	return nil
}

func TestAResumeRegistrationOwesNothingAndKeepsItsListener(t *testing.T) {
	t.Parallel()
	setup := func(t *testing.T) (*makerWorld, *EventContext) {
		w := newMakerWorld()
		e := w.context()
		w.session(t, e, "topics", "r0", makerDoneOnly, "notifications.load.topic.0", "notifications.load.topic.1")
		w.session(t, e, "owing", "r0", makerDoneOnly, "notifications.load.topic.0", "notifications.load.topic.1")
		w.session(t, e, "clear", "r1", makerDoneOnly, "notifications.load.topic.0", "notifications.load.topic.1")
		w.deliver("topics", bus.RelayReplyDone)
		w.deliver("owing", bus.RelayReplyDone)
		w.deliver("owing", "")
		w.deliver("clear", bus.RelayReplyDone)
		w.deliver("clear", bus.RelayReplyDone)
		return w, e
	}
	t.Run("twenty fresh direct-only sessions resume where the topic-following population is relayed", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			w, e := setup(t)
			record, err := runMakerEvent(e, "resume_session", map[string]any{"sessions": 20})
			if err != nil {
				t.Fatal(err)
			}
			resumed := makerField[[]resumedSession](t, record, "resumed")
			if len(resumed) != 20 || len(e.SessionSpecs) != 23 {
				t.Fatalf("resumed %d sessions with %d run specs, want 20 fresh sessions beside the original 3", len(resumed), len(e.SessionSpecs))
			}
			for i, r := range resumed {
				listener := []string{"r0", "r1"}[i%2]
				seq := uint64(i + 6)
				if slices.Contains([]string{"topics", "owing", "clear"}, r.SessionID) || r.Listener != listener || r.Resume != (ResumePoint{StreamID: "stream-1", Seq: seq}) {
					t.Fatalf("resumed %+v, want a fresh session at %s from stream-1 %d", r, listener, seq)
				}
				spec := e.SessionSpecs[i+3]
				if spec.ID != r.SessionID || spec.Listener != listener || len(spec.Topics) != 0 || spec.Policy != makerDoneOnly {
					t.Fatalf("the run's resume target is not direct-only and answering done at %s: %+v", listener, spec)
				}
				answer := r.Registration
				if answer.Status != 200 || answer.ListenerInstance != listener || answer.ResumeStreamID != "stream-1" || answer.ResumeSeq != seq || len(answer.Topics) != 0 {
					t.Fatalf("the registration does not carry the fresh session's last done to its own listener: %+v", answer)
				}
				frames := slices.DeleteFunc(w.Transcripts(), func(f FrameTranscript) bool { return f.SessionID != r.SessionID })
				if len(frames) != 1 || frames[0].StreamSeq != seq || frames[0].AnswerWord != bus.RelayReplyDone || frames[0].AnswerErr != "" {
					t.Fatalf("the resume target has no single completed message at %d: %+v", seq, frames)
				}
				makerBefore(t, w, "register start "+r.SessionID, "store "+r.SessionID)
				makerBefore(t, w, "store "+r.SessionID, "disconnect "+r.SessionID)
				makerBefore(t, w, "disconnect "+r.SessionID, fmt.Sprintf("register move %s %s resume=%d", r.SessionID, listener, seq))
				if !w.consumers[r.SessionID] {
					t.Fatalf("the resumed session %s lost its consumer", r.SessionID)
				}
			}
			for _, id := range []string{"topics", "owing", "clear"} {
				if _, disconnected := w.callAt("disconnect " + id); disconnected {
					t.Fatalf("the population session %s was reconnected", id)
				}
			}
			if got := evidenceRegistrations(record, "registration_transcripts"); len(got) != 40 || len(ownSessions(record)) != 20 {
				t.Fatalf("the event's evidence holds %d registrations of %d sessions, want both registrations of all 20 targets", len(got), len(ownSessions(record)))
			}
			if refused := makerField[[]refusedSession](t, record, "refused"); len(refused) != 0 {
				t.Fatalf("fresh sessions were refused: %+v", refused)
			}
			if _, deleted := w.callAt("delete-consumer"); deleted {
				t.Fatal("resuming deleted a consumer")
			}
			requireFaultRecordSchema(t, "resume_session_event", record)
		})
	})
	for _, row := range []struct {
		name  string
		knob  func(w *makerWorld)
		wants string
	}{
		{"no completed frame by the settle bound", func(w *makerWorld) { w.targetWords = []string{} }, "did not answer"},
		{"an unanswered frame before the last done", func(w *makerWorld) { w.targetWords = []string{"", bus.RelayReplyDone} }, "not answered done"},
		{"a frame not completed after the last done", func(w *makerWorld) { w.targetWords = []string{bus.RelayReplyDone, bus.RelayReplyReceived} }, "not answered done"},
		{"a stored message after the last receipt", func(w *makerWorld) { w.targetStray = true }, "after its last receipt"},
	} {
		t.Run(row.name+" leaves too few eligible sessions and fails without reconnecting", func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				w, e := setup(t)
				row.knob(w)
				record, err := runMakerEvent(e, "resume_session", map[string]any{"sessions": 2})
				makerFailed(t, record, err, row.wants)
				if got := makerField[[]resumedSession](t, record, "resumed"); len(got) != 0 {
					t.Fatalf("resumed ineligible sessions: %+v", got)
				}
				refused := makerField[[]refusedSession](t, record, "refused")
				if len(refused) != 1 || !strings.Contains(refused[0].Reason, row.wants) {
					t.Fatalf("the failed target is absent from the refusal record: %+v", refused)
				}
				if _, reconnected := w.callAt("disconnect"); reconnected {
					t.Fatal("a session was reconnected before it owed nothing")
				}
				if elapsed := time.Since(w.began); elapsed > e.SettleBound {
					t.Fatalf("the receipt wait took %s, beyond the settle bound %s", elapsed, e.SettleBound)
				}
				requireFaultRecordSchema(t, "resume_session_event", record)
			})
		})
	}
	for _, row := range []struct {
		name   string
		change func([]RegistrationTranscript) []RegistrationTranscript
		wants  string
	}{
		{"no registration answer", func(answers []RegistrationTranscript) []RegistrationTranscript {
			return answers[:len(answers)-1]
		}, "no registration answer"},
		{"an answer from another listener", func(answers []RegistrationTranscript) []RegistrationTranscript {
			answers[len(answers)-1].ListenerInstance = "r2"
			return answers
		}, "no registration answer"},
		{"a refused registration", func(answers []RegistrationTranscript) []RegistrationTranscript {
			answers[len(answers)-1].Status = 503
			return answers
		}, "answered 503"},
		{"a registration error", func(answers []RegistrationTranscript) []RegistrationTranscript {
			answers[len(answers)-1].Err = "registration failed"
			return answers
		}, "registration failed"},
		{"a wrong resume stream", func(answers []RegistrationTranscript) []RegistrationTranscript {
			answers[len(answers)-1].ResumeStreamID = "another-stream"
			return answers
		}, "not its last done"},
		{"a wrong resume sequence", func(answers []RegistrationTranscript) []RegistrationTranscript {
			answers[len(answers)-1].ResumeSeq++
			return answers
		}, "not its last done"},
	} {
		t.Run(row.name+" fails the step", func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				w, e := setup(t)
				e.Sessions = &resumeAnswerWorld{makerWorld: w, change: row.change}
				record, err := runMakerEvent(e, "resume_session", map[string]any{"sessions": 1})
				makerFailed(t, record, err, row.wants)
				requireFaultRecordSchema(t, "resume_session_event", record)
			})
		})
	}
}

// plantWorld is a world whose three replicas each relay one ordinary session, with r0 of m0 the
// old holder plant_unrelayed_at_bind replaces with r3.
func plantWorld(t *testing.T) (*makerWorld, *EventContext) {
	w := newMakerWorld()
	e := w.context()
	for i := range 3 {
		w.session(t, e, fmt.Sprintf("s%d", i), fmt.Sprintf("r%d", i), makerDoneOnly)
	}
	return w, e
}

func plantParams() map[string]any {
	return map[string]any{"machine_id": "m0", "new_instance_id": "r3", "planted": 4}
}

// U4 and U5 are the listener's gate, held by TestEveryNewRelayIdentityHonorsAnArmedStartHold and
// its real-process rows; U9 to U16 are the population's admission after the final drain, held by
// the tests of r7_evidence.go on the captured spool manifests.
func TestPlantUnrelayedAtBindRegistersBeforeTheBind(t *testing.T) {
	t.Parallel()
	t.Run("U1 to U3, U6, U8 and U17: armed at every earlier process, registered at the replacement alone, fenced before SIGTERM", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			w, e := plantWorld(t)
			record, err := runMakerEvent(e, "plant_unrelayed_at_bind", plantParams())
			if err != nil {
				t.Fatal(err)
			}
			planted := makerField[[]string](t, record, "planted")
			if len(planted) != 4 {
				t.Fatalf("planted %v, want 4 fresh ids", planted)
			}
			for _, id := range planted {
				if slices.Contains([]string{"s0", "s1", "s2"}, id) {
					t.Fatalf("planted id %s is not fresh", id)
				}
			}
			for _, r := range []string{"r0", "r1", "r2"} {
				makerBefore(t, w, "arm-start "+r+" 4", "start-process r3")
			}
			if slices.Contains(w.acted(), "arm-start r3 4") {
				t.Fatal("U1: the replacement is in the arm set")
			}
			for _, id := range planted {
				makerBefore(t, w, "ready r3", "register start "+id+" r3")
				makerBefore(t, w, "register start "+id+" r3", "scrape r0")
			}
			makerBefore(t, w, "scrape r0", "snapshot")
			makerBefore(t, w, "snapshot", "SIGTERM r0")
			for _, c := range w.acted() {
				if strings.HasPrefix(c, "store ") || strings.HasPrefix(c, "release ") || strings.HasPrefix(c, "policy ") {
					t.Fatalf("U3, U6, U8: the maker stored a message, released a hold or changed an ordinary session before the SIGTERM: %s", c)
				}
				if c == "SIGTERM r0" {
					break
				}
			}
			engaged := makerField[*listenertest.StartHoldReport](t, record, "engaged")
			for _, id := range planted {
				if hold, _ := engaged.Hold(id); !hold.Engaged {
					t.Fatalf("U3: the old holder has no engaged report for %s", id)
				}
			}
			fence, ok := w.fences.Last("r0")
			if !ok || fence.Signal != "SIGTERM" || fence.Scrape.Status != 200 {
				t.Fatalf("U17: no fence of the old holder before its SIGTERM: %+v", fence)
			}
			requireFaultRecordSchema(t, "plant_unrelayed_at_bind_event", record)
		})
	})
	for _, row := range []struct {
		name  string
		knob  func(w *makerWorld, e *EventContext)
		wants string
		start bool
	}{
		{"U1: an earlier process with no ordinary session fails", func(_ *makerWorld, e *EventContext) {
			e.SessionSpecs = slices.DeleteFunc(e.SessionSpecs, func(s SessionSpec) bool { return s.Listener == "r2" })
		}, "no ordinary session", false},
		{"U2: a missing acknowledgement fails", func(w *makerWorld, _ *EventContext) { w.ackFault["r1"] = "missing" }, "r1", false},
		{"U2: an acknowledgement of another process fails", func(w *makerWorld, _ *EventContext) { w.ackFault["r2"] = "wrong-process" }, "another-r2", false},
		{"U2: a partial acknowledgement fails", func(w *makerWorld, _ *EventContext) { w.ackFault["r0"] = "partial" }, "planted set", false},
		{"U7: an engaged report missing at the bound fails", func(w *makerWorld, _ *EventContext) { w.neverEngage = true }, "engaged", true},
		{"U7: a replacement bound before the old holder's SIGTERM fails", func(w *makerWorld, _ *EventContext) { w.replacementBound = true }, "bound before", true},
		{"U7: a setup past 45 s of the replacement's start fails", func(w *makerWorld, _ *EventContext) { w.readyDelay = 46 * time.Second }, "45s", true},
		{"U17: a fence scrape that fails fails, and sends no SIGTERM", func(w *makerWorld, _ *EventContext) { w.scrapeFail["r0"] = true }, "kill fence", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				w, e := plantWorld(t)
				row.knob(w, e)
				record, err := runMakerEvent(e, "plant_unrelayed_at_bind", plantParams())
				makerFailed(t, record, err, row.wants)
				if _, started := w.callAt("start-process r3"); started != row.start {
					t.Fatalf("the replacement started: %t, want %t", started, row.start)
				}
				if _, sigterm := w.callAt("SIGTERM r0"); sigterm {
					t.Fatal("the old holder got its SIGTERM after a failed setup")
				}
				requireFaultRecordSchema(t, "plant_unrelayed_at_bind_event", record)
			})
		})
	}
}

func TestTheKillFenceKeepsTheVictimsLastScrape(t *testing.T) {
	t.Parallel()
	fenced := func(t *testing.T) (*EventContext, *eventTestSessions, *fencedSessions) {
		e, s, _ := newEventTestContext(t, 6)
		f := &fencedSessions{eventTestSessions: s, fail: map[string]bool{}}
		e.Sessions = f
		return e, s, f
	}
	kill := ScheduledEvent{Name: "kill_delivering_replica", Params: map[string]any{"machine_id": "m0"}}
	t.Run("the driver scrapes the victim and snapshots the taps just before the kill", func(t *testing.T) {
		t.Parallel()
		e, s, f := fenced(t)
		if _, err := RunEvent(context.Background(), e, kill); err != nil {
			t.Fatal(err)
		}
		if want := []string{"scrape r0", "snapshot", "SIGKILL r0"}; !slices.Equal(s.calls[:3], want) {
			t.Fatalf("the kill's first acts were %v, want %v", s.calls[:3], want)
		}
		if fence, ok := f.fences.Last("r0"); !ok || fence.Signal != "SIGKILL" || fence.Taps.Taken == nil || fence.Scrape.Body != fencedBody("r0") {
			t.Fatalf("the fence kept %+v for the victim", fence)
		}
	})
	t.Run("the comparison sums each process's last scrape, the victim's from its fence", func(t *testing.T) {
		t.Parallel()
		e, _, f := fenced(t)
		if _, err := RunEvent(context.Background(), e, kill); err != nil {
			t.Fatal(err)
		}
		live := []ListenerScrape{{Instance: "r2", Status: 200, Body: "x 2\n"}, {Instance: "r1", Status: 200, Body: "x 1\n"}}
		last := f.fences.LastScrapes(live)
		var got []string
		for _, scrape := range last {
			got = append(got, scrape.Instance+": "+scrape.Body)
		}
		if want := []string{"r0: " + fencedBody("r0"), "r1: x 1\n", "r2: x 2\n"}; !slices.Equal(got, want) {
			t.Fatalf("the last scrapes are %q, want the victim's fence beside each live one, %q", got, want)
		}
	})
	t.Run("a kill whose fence scrape failed fails the step and kills nothing", func(t *testing.T) {
		t.Parallel()
		e, s, f := fenced(t)
		f.fail["r0"] = true
		record, err := RunEvent(context.Background(), e, kill)
		makerFailed(t, record, err, "kill fence")
		if slices.Contains(s.calls, "SIGKILL r0") {
			t.Fatal("the victim was killed with no fence")
		}
	})
	t.Run("a rolling restart's old process is scraped before its SIGTERM", func(t *testing.T) {
		t.Parallel()
		e, s, f := fenced(t)
		if _, err := RunEvent(context.Background(), e, ScheduledEvent{Name: "rolling_restart", Params: map[string]any{"machine_id": "m0", "new_instance_id": "r3"}}); err != nil {
			t.Fatal(err)
		}
		at := slices.Index(s.calls, "SIGTERM r0")
		if at < 2 || s.calls[at-2] != "scrape r0" || s.calls[at-1] != "snapshot" {
			t.Fatalf("the rolling restart's acts were %v", s.calls)
		}
		if fence, ok := f.fences.Last("r0"); !ok || fence.Signal != "SIGTERM" {
			t.Fatalf("no SIGTERM fence of the old process: %+v", fence)
		}
	})
	t.Run("a run without side B's reads keeps no fence and kills as before", func(t *testing.T) {
		t.Parallel()
		e, s, _ := newEventTestContext(t, 6)
		if _, err := RunEvent(context.Background(), e, kill); err != nil {
			t.Fatal(err)
		}
		if s.calls[0] != "SIGKILL r0" {
			t.Fatalf("a core run's kill began with %v", s.calls)
		}
	})
}

// fencedSessions is side A's event fake with side B's scrapes: each scrape and snapshot joins its
// calls, and a scrape of an instance in fail fails.
type fencedSessions struct {
	*eventTestSessions
	fail   map[string]bool
	fences KillFences
}

func fencedBody(instance string) string { return "scraped " + instance + "\n" }

func (f *fencedSessions) ScrapeListener(_ context.Context, replica ReplicaProcess) (ListenerScrape, error) {
	f.calls = append(f.calls, "scrape "+replica.InstanceID)
	if f.fail[replica.InstanceID] {
		return ListenerScrape{}, errors.New("connection refused")
	}
	return ListenerScrape{Instance: replica.InstanceID, At: f.now(), Status: 200, Body: fencedBody(replica.InstanceID)}, nil
}

func (f *fencedSessions) SnapshotTaps(context.Context) (TapsSnapshot, error) {
	f.calls = append(f.calls, "snapshot")
	return TapsSnapshot{At: f.now(), Taken: map[string]int{"acknowledgements": 0}}, nil
}

func (f *fencedSessions) KillFences() *KillFences { return &f.fences }

// listenertestControl is MakerControl on internal/listenertest's client of each listener
// generation's control server, by instance, for a test that runs a maker against listener
// processes of the observation build.
type listenertestControl struct {
	t        testing.TB
	controls map[string]*listenertest.Control
}

var _ MakerControl = listenertestControl{}

func (c listenertestControl) control(instance string) (*listenertest.Control, error) {
	control := c.controls[instance]
	if control == nil {
		return nil, fmt.Errorf("no observation control of listener %s", instance)
	}
	return control, nil
}

func (c listenertestControl) Seq(_ context.Context, instance string) (uint64, error) {
	control, err := c.control(instance)
	if err != nil {
		return 0, err
	}
	return control.Seq(c.t), nil
}

func (c listenertestControl) Arm(_ context.Context, instance, barrier string, selector listenertest.Selector) (listenertest.Hold, error) {
	control, err := c.control(instance)
	if err != nil {
		return listenertest.Hold{}, err
	}
	return control.Arm(c.t, barrier, selector), nil
}

func (c listenertestControl) Release(_ context.Context, instance, id string) error {
	control, err := c.control(instance)
	if err != nil {
		return err
	}
	control.Release(c.t, id)
	return nil
}

func (c listenertestControl) Events(_ context.Context, instance string, after uint64) ([]listenertest.Event, error) {
	control, err := c.control(instance)
	if err != nil {
		return nil, err
	}
	return control.Events(c.t, after), nil
}

func (c listenertestControl) ArmStartHolds(_ context.Context, instance string, ids []string) (listenertest.StartHoldAck, error) {
	control, err := c.control(instance)
	if err != nil {
		return listenertest.StartHoldAck{}, err
	}
	return control.ArmStartHolds(c.t, ids...), nil
}

func (c listenertestControl) StartHolds(_ context.Context, instance string) (listenertest.StartHoldReport, error) {
	control, err := c.control(instance)
	if err != nil {
		return listenertest.StartHoldReport{}, err
	}
	return control.StartHolds(c.t), nil
}

// The load workload's hold of a session's registrations (workloadSessions.HoldRegistrations) holds
// its registration interval past any run and, in a run whose counters observer keeps the run's
// book of holds, keeps the hold there: the session, the listener it registers with and the start,
// on the session driver's clock; while the session runs, its listener and own client for the
// observer's reads, and none once it stops; and the time of the release's first call, after which
// the session is held no more and its interval is back. One run keeps one book, and a run whose
// book no observer keeps holds the session and keeps nothing.
func TestTheWorkloadKeepsEachHoldOfARegistrationInTheRunsBook(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	now := t0
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	at := func(d time.Duration) {
		mu.Lock()
		defer mu.Unlock()
		now = t0.Add(d)
	}
	client := &listenerclient.Client{URL: "http://m0a.example", Token: "run-bearer"}
	run := &EffectiveRun{}
	workload := func() (*workloadSessions, *listenerSession) {
		sess := &listenerSession{id: "ses_held", listener: "m0a", client: client, interval: 15 * time.Second, wake: make(chan struct{}, 1)}
		return &workloadSessions{ListenerSessions: &ListenerSessions{now: clock, sessions: map[string]*listenerSession{"ses_held": sess}},
			work: &loadWorkload{oc: &ObserverContext{Run: run}}}, sess
	}
	interval := func(sess *listenerSession) time.Duration {
		sess.mu.Lock()
		defer sess.mu.Unlock()
		return sess.interval
	}

	book, stop, err := keepRegistrationHolds(run)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	if _, _, err := keepRegistrationHolds(run); err == nil {
		t.Error("a second book of one run's holds was kept")
	}
	s, sess := workload()
	release, err := s.HoldRegistrations("ses_held")
	if err != nil {
		t.Fatal(err)
	}
	if got := interval(sess); got != heldRegistrationInterval {
		t.Errorf("the held session registers every %s, want %s", got, heldRegistrationInterval)
	}
	held := book.held()
	if len(held) != 1 || held[0].SessionID != "ses_held" || held[0].Listener != "m0a" || !held[0].HeldAt.Equal(t0) || held[0].ReleasedAt != nil {
		t.Fatalf("the book holds %+v, want ses_held's hold at m0a from %s", held, t0)
	}
	listener, requests, running := held[0].listener()
	if own, ok := requests.(sessionClient); listener != "m0a" || !running || !ok || own.client != client {
		t.Errorf("the held session's listener is %q (running %v) through %#v, want m0a through its own client", listener, running, requests)
	}
	at(time.Minute)
	release()
	at(2 * time.Minute)
	release()
	if got := interval(sess); got != 15*time.Second {
		t.Errorf("the released session registers every %s, want its 15s back", got)
	}
	if record := book.record(); len(record) != 1 || record[0].ReleasedAt == nil || !record[0].ReleasedAt.Equal(t0.Add(time.Minute)) || len(book.held()) != 0 {
		t.Errorf("the book records %+v and holds %+v, want ses_held's hold released at %s and held no more", record, book.held(), t0.Add(time.Minute))
	}
	s.ListenerSessions.mu.Lock()
	delete(s.ListenerSessions.sessions, "ses_held")
	s.ListenerSessions.mu.Unlock()
	if _, _, running := held[0].listener(); running {
		t.Error("a session that stopped is read at its listener")
	}

	stop()
	unkept, sess := workload()
	if _, err := unkept.HoldRegistrations("ses_held"); err != nil {
		t.Fatal(err)
	}
	if got := interval(sess); got != heldRegistrationInterval || registrationHoldsOf(run) != nil || len(book.record()) != 1 {
		t.Errorf("a run whose book no observer keeps: interval %s, book %v, the stopped book's %d holds", got, registrationHoldsOf(run), len(book.record()))
	}
}

func reserveMakerEvent(e *EventContext, event ScheduledEvent) {
	counts, err := counterEventSessionCounts(event)
	if err != nil {
		return
	}
	if sessions, ok := e.Sessions.(interface{ sessionIdentityPool() *sessionIdentityPool }); ok {
		pool := sessions.sessionIdentityPool()
		pool.mu.Lock()
		defer pool.mu.Unlock()
		if pool.prefixes == nil {
			pool.prefixes = map[string]sessionIdentityReservation{}
		}
		for prefix, count := range counts {
			reservation := pool.prefixes[prefix]
			reservation.count += count
			pool.prefixes[prefix] = reservation
		}
	}
}

func (w *makerWorld) sessionIdentityPool() *sessionIdentityPool { return w.identities }

func (w *makerWorld) NextSessionID(prefix string) (string, error) {
	return w.identities.next(prefix)
}

func TestEveryMakerSessionIdentityIsAdmittedBeforeTheRunStarts(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	events := []ScheduledEvent{
		{Name: restartLostEvent, Params: map[string]any{"count": 2}},
		{Name: restartLostEvent, Params: map[string]any{"wait_for_alert": true}},
		{Name: restartLostEvent, Params: map[string]any{"register_after_alert": true}},
		{Name: repairAtConfirmEvent},
		{Name: resumeSessionEvent, Params: map[string]any{"sessions": 3}},
		{Name: plantGapEvent},
		{Name: forgetThenCompleteEvent},
		{Name: plantUnrelayedAtBindEvent, Params: map[string]any{"planted": 2}},
		{Name: keepOwedRecipientEvent, Params: map[string]any{"state": "unresponsive"}},
		{Name: keepOwedRecipientEvent, Params: map[string]any{"state": "live"}},
		{Name: reapSessionsEvent, Params: map[string]any{"sessions": 2}},
		{Name: reapSessionsEvent, Params: map[string]any{"await": true}},
		{Name: nakRecipientEvent},
		{Name: expireKeptCopiesEvent},
		{Name: deadLettersEvent},
		{Name: relayRefusalEvent, Params: map[string]any{"reason": relayRefusalTooLarge, "count": 99}},
		{Name: sendsUnresponsiveEvent},
	}
	run := newWorkloadTestRun(ctx, t, events)
	phase := run.effective.Phases[0]
	phase.Name = "again"
	run.effective.Phases = append(run.effective.Phases, phase)
	sourcePhase := run.effective.Run.Phases[0]
	sourcePhase.Name = "again"
	run.effective.Run.Phases = append(run.effective.Run.Phases, sourcePhase)
	w := newLoadWorkload(&ObserverContext{
		Run: run.effective, WorkDir: t.TempDir(),
		Recorder: startedRecorder(t, run.store, "maker-identities", "pod-1", time.Now().UTC(), ExecutorLoad),
	}, run.options)
	w.secret, w.apiToken = authTestPassword, "maker-identities-token"
	w.opts.HTTP = http.DefaultClient
	if _, err := w.prepareCluster(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(w.conn.Close)
	broker, _, err := w.startBroker()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = broker.Close() })
	want := map[string]int{
		"restart-target": 14, "plant-gap": 2, "forget-then-complete": 2, "unrelayed": 4,
		"owed-unresponsive": 2, "owed-live": 2, "reap-target": 4, "nak-recipient": 2,
		"expiry-sender": 2, "expiry-claimant": 2, "dead-letter-sender": 2, "dead-letter-claimant": 2,
		"relay-refusal": 2,
	}
	sessions := &workloadSessions{work: w}
	e := &EventContext{Sessions: sessions}
	seen := map[string]bool{}
	for _, prefix := range slices.Sorted(maps.Keys(want)) {
		for i := range want[prefix] {
			id, err := freshSessionID(e, "identity-admission", prefix)
			expected := fmt.Sprintf("%s-%08d", prefix, i+1)
			if err != nil || id != expected || seen[id] {
				t.Fatalf("allocate %s: id=%q error=%v reused=%t, want %s", prefix, id, err, seen[id], expected)
			}
			seen[id] = true
			conn, err := nats.Connect(w.natsURLs("session-"+id), nats.Name(sessionConnectionName(id)), nats.NoReconnect())
			if err != nil {
				t.Fatalf("NATS admission of %s: %v", id, err)
			}
			sub, err := conn.SubscribeSync(bus.DeliverSubject(id))
			if err == nil {
				err = conn.FlushWithContext(ctx)
			}
			if err == nil {
				err = w.conn.Publish(bus.DeliverSubject(id), []byte(id))
			}
			if err != nil {
				conn.Close()
				t.Fatalf("prepare %s's delivery: %v", id, err)
			}
			msg, err := sub.NextMsgWithContext(ctx)
			conn.Close()
			if err != nil || string(msg.Data) != id {
				t.Fatalf("%s's delivery: %v %v", id, msg, err)
			}
			if _, ok := w.broker.Answer(id); !ok {
				t.Fatalf("the broker has no predeclared identity for %s", id)
			}
		}
		if _, err := freshSessionID(e, "identity-admission", prefix); err == nil {
			t.Fatalf("%s allocated beyond its declared population", prefix)
		}
	}
	for _, prefix := range []string{"undeclared", "unresponsive-sender", "envoyload-expiry", "envoyload-dead-letter"} {
		if _, err := freshSessionID(e, "identity-admission", prefix); err == nil {
			t.Errorf("%s allocated a session without a reservation", prefix)
		}
	}
	for _, user := range w.auth.Users {
		if user.Program == ProgramSession && !strings.HasPrefix(user.InstanceID, scheduleSessionPrefix) && !seen[user.InstanceID] {
			t.Errorf("preflight provisioned an unused extra session %s", user.InstanceID)
		}
	}
}

func TestKeptMakerSessionsUseDistinctPredeclaredUsersAcrossPhases(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	run := newWorkloadTestRun(ctx, t, []ScheduledEvent{
		{Name: reapSessionsEvent, At: 100 * time.Millisecond, Params: map[string]any{"sessions": 1}},
		{Name: reapSessionsEvent, At: 200 * time.Millisecond, Params: map[string]any{"sessions": 1}},
	})
	second := run.effective.Phases[0]
	second.Name = "again"
	run.effective.Phases = append(run.effective.Phases, second)
	sourcePhase := run.effective.Run.Phases[0]
	sourcePhase.Name = "again"
	run.effective.Run.Phases = append(run.effective.Run.Phases, sourcePhase)
	end := run.run(ctx, t, "kept-maker-identities")
	if end.Status != StatusComplete {
		t.Fatalf("status=%s failures=%s", end.Status, workloadRaw(end.Failures))
	}
	for _, id := range []string{"reap-target-00000001", "reap-target-00000002", "reap-target-00000003", "reap-target-00000004"} {
		if len(run.rig.subscribeTimes(id)) == 0 {
			t.Errorf("%s never registered under its own predeclared NATS user", id)
		}
	}
}

func TestResumeTargetsUsePredeclaredUsersOnTheRealListener(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	run := newWorkloadTestRun(ctx, t, []ScheduledEvent{
		{Name: resumeSessionEvent, At: 100 * time.Millisecond, Params: map[string]any{"sessions": 2}},
	})
	run.effective.Settle = 10 * time.Second
	run.options.ReadyTimeout = 90 * time.Second
	driverTestUseRealListeners(t, run, listenertest.Binary(t, listenertest.Build{}))
	end := run.run(ctx, t, "resume-target-identities")
	if end.Status != StatusComplete {
		t.Fatalf("status=%s failures=%s", end.Status, workloadRaw(end.Failures))
	}
	var events map[string][]struct {
		Outcome string           `json:"outcome"`
		Resumed []resumedSession `json:"resumed"`
	}
	if err := json.Unmarshal(end.Events, &events); err != nil {
		t.Fatal(err)
	}
	resumes := events[resumeSessionEvent]
	if len(resumes) != 1 || resumes[0].Outcome != "made" || len(resumes[0].Resumed) != 2 {
		t.Fatalf("resume_session did not admit and resume both fresh targets: %s", end.Events)
	}
	for i, resumed := range resumes[0].Resumed {
		if resumed.SessionID != fmt.Sprintf("restart-target-%08d", i+1) || resumed.Resume.Seq == 0 ||
			resumed.Registration.Status != http.StatusOK || resumed.Registration.ResumeSeq != resumed.Resume.Seq {
			t.Errorf("target %d did not resume its admitted session from its done: %+v", i, resumed)
		}
	}
}

func TestTheCountersRunEdgeListenerUsesItsGrantedInbox(t *testing.T) {
	run := readCommittedRun(t, "runs/h-v-counters.yaml")
	index := slices.IndexFunc(run.Programs, func(program RunProgram) bool { return program.Edge })
	if index < 0 {
		t.Fatal("the counter run has no edge listener")
	}
	testEdgeListenerServesProject(t, run.Programs[index])
}

type identityCoverageWorld struct {
	*lifecycleWorld
	refused map[string]uint64
}

func (w *identityCoverageWorld) MaxPayload() int64 { return 1024 }

func (w *identityCoverageWorld) PublishSized(_ context.Context, subject string, _ int) (StoredMessage, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	stored := w.store(subject)
	w.refused[strings.TrimPrefix(subject, "notifications.agent.")] = stored.StreamSeq
	return stored, nil
}

func (w *identityCoverageWorld) SessionConsumer(ctx context.Context, id string) (ConsumerRead, error) {
	w.mu.Lock()
	floor, refused := w.refused[id]
	w.mu.Unlock()
	if refused {
		return ConsumerRead{Consumer: "s-" + id, Delivered: floor, AckFloor: floor, At: time.Now()}, nil
	}
	return w.makerWorld.SessionConsumer(ctx, id)
}

func TestEveryCommittedRunReservesTheSessionsItsMakersActuallyAllocate(t *testing.T) {
	t.Parallel()
	checks := sideBChecks()
	for _, pattern := range []string{"runs/*.yaml", "runs/controls/*.yaml"} {
		files, err := filepath.Glob(pattern)
		if err != nil {
			t.Fatal(err)
		}
		for _, file := range files {
			runFile := readCommittedRun(t, file)
			if !slices.ContainsFunc(runFile.Checks, func(check string) bool { return slices.Contains(checks, check) }) {
				continue
			}
			t.Run(file, func(t *testing.T) {
				data, err := os.ReadFile(file)
				if err != nil {
					t.Fatal(err)
				}
				staged, err := resolveBuildCommits(data, testHarnessCommit, func(string) (string, error) { return strings.Repeat("b", 40), nil })
				if err != nil {
					t.Fatal(err)
				}
				planned, err := ParseRunFile(staged)
				if err != nil {
					t.Fatal(err)
				}
				planned.Harness.Commit = testHarnessCommit
				run, err := ValidateRunFile(planned, nil)
				if err != nil {
					t.Fatal(err)
				}
				reservations, err := sessionIdentitiesOf(run)
				if err != nil {
					t.Fatal(err)
				}
				synctest.Test(t, func(t *testing.T) {
					w := &identityCoverageWorld{lifecycleWorld: newLifecycleWorld(), refused: map[string]uint64{}}
					pool := &sessionIdentityPool{prefixes: reservations}
					w.identities = pool
					defer lifecycleRuns.Delete(w)
					defer plantGapSetups.Delete(w.conn)
					for _, build := range run.Builds {
						if raw := build.Settings["ENVOY_SESSION_GONE_HORIZON"]; raw != "" {
							w.goneHorizon, err = time.ParseDuration(raw)
							if err != nil {
								t.Fatal(err)
							}
						}
					}
					e := &EventContext{Sessions: w, ReplicaController: w, StoreMessages: w.storeMessages, SettleBound: run.Settle}
					for _, program := range run.Run.Programs {
						if program.Program != programListener || program.Edge {
							continue
						}
						generation := program.Generations[0]
						replica := ReplicaProcess{MachineID: program.MachineID, InstanceID: generation.InstanceID,
							Address: generation.Address, InboxPrefix: generation.InboxPrefix}
						e.Replicas = append(e.Replicas, replica)
						w.running[replica.InstanceID] = true
						if slices.ContainsFunc(run.Run.Sessions, func(share SessionShare) bool { return share.MachineID == program.MachineID }) {
							w.session(t, e, "ordinary-"+program.MachineID, replica.InstanceID, makerDoneOnly)
						}
					}
					if err := plantGapSetupOn(context.Background(), &SetupContext{Run: run.Run, Conn: w.conn}, w.makerWorld); err != nil {
						t.Fatal(err)
					}
					phaseStart := time.Now()
					for _, phase := range run.Phases {
						e = &EventContext{Sessions: w, ReplicaController: w, StoreMessages: w.storeMessages,
							SettleBound: run.Settle, Replicas: e.Replicas, SessionSpecs: e.SessionSpecs}
						for _, event := range phase.Events {
							switch event.Name {
							case restartLostEvent, repairAtConfirmEvent, resumeSessionEvent, plantGapEvent, forgetThenCompleteEvent,
								plantUnrelayedAtBindEvent, keepOwedRecipientEvent, reapSessionsEvent, nakRecipientEvent,
								expireKeptCopiesEvent, deadLettersEvent, relayRefusalEvent:
							default:
								continue
							}
							if remaining := phaseStart.Add(event.At).Sub(time.Now()); remaining > 0 {
								time.Sleep(remaining)
							}
							w.missingLineAfter = 0
							if event.Name == repairAtConfirmEvent {
								w.missingLineAfter = -1
							}
							record, err := RunEvent(context.Background(), e, event)
							if err != nil || record.Outcome != "made" {
								t.Fatalf("%s/%s did not execute its allocations: %v (%s)", phase.Name, event.Name, err, workloadRaw(record))
							}
						}
						phaseStart = phaseStart.Add(phase.Length)
						if remaining := phaseStart.Sub(time.Now()); remaining > 0 {
							time.Sleep(remaining)
						}
					}
					for prefix, reservation := range pool.prefixes {
						if reservation.taken != reservation.count {
							t.Errorf("%s allocated %d of %d declared sessions", prefix, reservation.taken, reservation.count)
						}
					}
				})
			})
		}
	}
}
