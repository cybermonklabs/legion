package envoyload

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
)

// The offered load of a run, measured from the harness's own record and never from a metric of a
// program under test (README.md, "The axes and their measures"): every message the stream stored,
// read by the harness's own ordered consumer whether or not any session received it, each subject
// given its family by bus.SubjectFamily; the 10-second counts of the simulated sessions and of the
// roles they hold; and each start, end, registration, keep-alive, role send, webhook delivery and
// question-map request the harness made, with the eligible recipients it computed for each stored
// message (recipients.go). MeasureSteadyWindow turns them into the eleven axes of OfferedMeasures
// over a phase's steady window, and the sessions' own keep-alives apart from them.

// StoredMessage is one message the stream stored, as the harness's ordered consumer read it.
type StoredMessage struct {
	// StreamSeq is the message's stream sequence.
	StreamSeq uint64
	// Subject is the subject the stream stored it on.
	Subject string
	// Family is Subject's family, bus.SubjectFamily of the harness's build; the tracker sets it.
	Family string
	// StoredAt is when the stream stored it.
	StoredAt time.Time
	// Bytes is the size of its body.
	Bytes int
	// SenderSession is the session its envelope names as its sender, "" for none.
	SenderSession string
	// EventID is its envelope's event id, "" for a message that is no envelope (a kept lane's
	// cursor, a resume or a takeover record).
	EventID string
	// RecipientKind is RecipientRole for a role message: a role-marked forward on its holder's
	// agent subject, or a role copy kept on its role's kept lane. It is "" for every other message,
	// whose recipients are the followers of its subject.
	RecipientKind string
}

// OfferedTracker is the harness's independent record of the load a run offered. Its methods are
// safe for concurrent use: the ordered consumer, the session driver and the samplers record into
// one tracker at once.
type OfferedTracker struct {
	mu sync.Mutex
	// stored is every message the stream stored, in stream order; lastSeq is the last one's
	// sequence, and advanced is closed and replaced each time lastSeq moves (DrainTo).
	stored   []StoredMessage
	lastSeq  uint64
	advanced chan struct{}
	// unreadable counts messages of the ordered consumer that carried no JetStream metadata.
	unreadable int
	// eligible is the eligible recipients of each stored message by kind, by stream sequence.
	eligible      map[uint64]map[string]int
	gauges        []offeredGauge
	starts, ends  []time.Time
	registrations []offeredRegistration
	keepAlives    []time.Time
	roleSends     []time.Time
	webhooks      []offeredWebhook
	questionMaps  []time.Time
	// onEnvelope, where set before ObserveStream, takes each message of the ordered consumer whose
	// body decodes as an envelope: its subject, its body and the envelope.
	onEnvelope func(subject string, data []byte, env listenerwire.Envelope)
	// consumed is the ordered consumer the tracker observes the stream through, nil before it does.
	consumed jetstream.ConsumeContext
}

// offeredGauge is one 10-second sample: the simulated sessions registered and the roles they hold.
type offeredGauge struct {
	at                      time.Time
	liveSessions, rolesHeld int
}

// offeredRegistration is one registration and the count of the topics it named.
type offeredRegistration struct {
	at     time.Time
	topics int
}

// offeredWebhook is one webhook delivery the harness made, by route and event.
type offeredWebhook struct {
	at           time.Time
	route, event string
}

// NewOfferedTracker returns an empty tracker.
func NewOfferedTracker() *OfferedTracker {
	return &OfferedTracker{advanced: make(chan struct{}), eligible: make(map[uint64]map[string]int)}
}

// ObserveStream reads every message streamName holds, from its first, through an ordered consumer
// of the harness's own on js, and records each (RecordStored) until ctx ends. It returns once the
// consumer runs; an error says it could not start.
func (t *OfferedTracker) ObserveStream(ctx context.Context, js jetstream.JetStream, streamName string) error {
	return t.observeFrom(ctx, js, streamName, jetstream.OrderedConsumerConfig{DeliverPolicy: jetstream.DeliverAllPolicy})
}

// StopStream stops the ordered consumer the tracker observes the stream through, before a warm
// start's restore deletes the stream, so it records nothing of the stream that goes or of the one
// the restore makes until RestartStream.
func (t *OfferedTracker) StopStream() {
	t.mu.Lock()
	consumed := t.consumed
	t.consumed = nil
	t.mu.Unlock()
	if consumed != nil {
		consumed.Stop()
	}
}

// RestartStream forgets every stored message the tracker recorded and observes streamName again,
// from the message after seq, as ObserveStream does; StopStream stopped the consumer before.
func (t *OfferedTracker) RestartStream(ctx context.Context, js jetstream.JetStream, streamName string, seq uint64) error {
	t.mu.Lock()
	t.stored, t.lastSeq, t.eligible = nil, seq, map[uint64]map[string]int{}
	t.mu.Unlock()
	return t.observeFrom(ctx, js, streamName, jetstream.OrderedConsumerConfig{DeliverPolicy: jetstream.DeliverByStartSequencePolicy, OptStartSeq: seq + 1})
}

// observeFrom records each message of streamName that config's ordered consumer reads, until ctx
// ends or StopStream.
func (t *OfferedTracker) observeFrom(ctx context.Context, js jetstream.JetStream, streamName string, config jetstream.OrderedConsumerConfig) error {
	consumer, err := js.OrderedConsumer(ctx, streamName, config)
	if err != nil {
		return fmt.Errorf("offered: the ordered consumer of stream %s: %w", streamName, err)
	}
	consumed, err := consumer.Consume(t.recordStreamMsg)
	if err != nil {
		return fmt.Errorf("offered: consume stream %s: %w", streamName, err)
	}
	t.mu.Lock()
	t.consumed = consumed
	t.mu.Unlock()
	go func() {
		<-ctx.Done()
		consumed.Stop()
	}()
	return nil
}

// recordStreamMsg records m, a message of the ordered consumer, with what its envelope says of
// its sender, its event and its role. A body that is no envelope leaves those fields empty.
func (t *OfferedTracker) recordStreamMsg(m jetstream.Msg) {
	meta, err := m.Metadata()
	if err != nil {
		t.mu.Lock()
		t.unreadable++
		t.mu.Unlock()
		return
	}
	stored := StoredMessage{StreamSeq: meta.Sequence.Stream, Subject: m.Subject(), StoredAt: meta.Timestamp, Bytes: len(m.Data())}
	var env listenerwire.Envelope
	if json.Unmarshal(m.Data(), &env) == nil {
		stored.EventID = env.EventID
		stored.SenderSession = env.SourceSession
		if stored.SenderSession == "" && env.Sender != nil {
			stored.SenderSession = env.Sender.SessionID
		}
		if env.Role != "" || strings.HasPrefix(env.Topic, contracts.RoleTopicPrefix) {
			stored.RecipientKind = RecipientRole
		}
		if t.onEnvelope != nil {
			t.onEnvelope(stored.Subject, m.Data(), env)
		}
	}
	if _, _, kept := bus.ParseKeptRoleSubject(stored.Subject); kept {
		stored.RecipientKind = RecipientRole
	}
	t.RecordStored(stored)
}

// RecordStored records m, giving it its family by bus.SubjectFamily, and reports whether it was
// new: a message at or below the last sequence recorded is one the ordered ledger already holds,
// and is recorded no second time.
func (t *OfferedTracker) RecordStored(m StoredMessage) bool {
	m.Family = bus.SubjectFamily(m.Subject)
	t.mu.Lock()
	defer t.mu.Unlock()
	if m.StreamSeq <= t.lastSeq {
		return false
	}
	t.stored = append(t.stored, m)
	t.lastSeq = m.StreamSeq
	close(t.advanced)
	t.advanced = make(chan struct{})
	return true
}

// Stored returns every stored message recorded, in stream order.
func (t *OfferedTracker) Stored() []StoredMessage {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.stored)
}

// StoredAfter returns the stored messages recorded after stream sequence seq, in stream order.
// RecordStored records only a sequence above the last, so the sequences strictly increase and a
// binary search finds the first one after seq.
func (t *OfferedTracker) StoredAfter(seq uint64) []StoredMessage {
	t.mu.Lock()
	defer t.mu.Unlock()
	i := sort.Search(len(t.stored), func(i int) bool { return t.stored[i].StreamSeq > seq })
	return slices.Clone(t.stored[i:])
}

// storedAfterMatching returns a snapshot of the messages after seq whose subjects match, in stream
// order. matches runs under t.mu, so it must be a cheap, pure subject predicate.
func (t *OfferedTracker) storedAfterMatching(seq uint64, matches func(string) bool) []StoredMessage {
	t.mu.Lock()
	defer t.mu.Unlock()
	i := sort.Search(len(t.stored), func(i int) bool { return t.stored[i].StreamSeq > seq })
	var selected []StoredMessage
	for _, m := range t.stored[i:] {
		if matches(m.Subject) {
			selected = append(selected, m)
		}
	}
	return selected
}

// LastObservedSeq is the stream sequence of the last stored message recorded, 0 before the first.
func (t *OfferedTracker) LastObservedSeq() uint64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.lastSeq
}

// UnreadableMessages counts the ordered consumer's messages that carried no JetStream metadata, so
// no sequence to record them at.
func (t *OfferedTracker) UnreadableMessages() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.unreadable
}

// DrainTo waits until the tracker has recorded the stream through targetSeq, the run's fence, and
// answers an error naming how far it got when ctx, which bounds the drain, ends first.
func (t *OfferedTracker) DrainTo(ctx context.Context, targetSeq uint64) error {
	for {
		t.mu.Lock()
		last, advanced := t.lastSeq, t.advanced
		t.mu.Unlock()
		if last >= targetSeq {
			return nil
		}
		select {
		case <-advanced:
		case <-ctx.Done():
			return fmt.Errorf("offered: the ordered consumer recorded the stream through sequence %d, not %d: %w", last, targetSeq, context.Cause(ctx))
		}
	}
}

// RecordEligibleRecipients records the eligible recipients of the stored message at streamSeq, by
// kind (RecipientLedger.EligibleRecipients). A later record for the same message replaces it.
func (t *OfferedTracker) RecordEligibleRecipients(streamSeq uint64, byKind map[string]int) {
	counts := make(map[string]int, len(byKind))
	for kind, n := range byKind {
		counts[kind] = n
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	t.eligible[streamSeq] = counts
}

// RecordGaugeSample records one 10-second sample: the simulated sessions registered at at, and the
// roles they hold.
func (t *OfferedTracker) RecordGaugeSample(at time.Time, liveSessions, rolesHeld int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.gauges = append(t.gauges, offeredGauge{at, liveSessions, rolesHeld})
}

// RecordSessionStart records a simulated session's start at at.
func (t *OfferedTracker) RecordSessionStart(at time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.starts = append(t.starts, at)
}

// RecordSessionEnd records a simulated session's end at at.
func (t *OfferedTracker) RecordSessionEnd(at time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.ends = append(t.ends, at)
}

// RecordRegistration records a registration sent at at, naming topics topics.
func (t *OfferedTracker) RecordRegistration(at time.Time, topics int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.registrations = append(t.registrations, offeredRegistration{at, topics})
}

// RecordKeepAlive records a session's own keep-alive registration (registerEvery) answered at at,
// which no axis counts.
func (t *OfferedTracker) RecordKeepAlive(at time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.keepAlives = append(t.keepAlives, at)
}

// RecordRoleSend records a send to a role made at at.
func (t *OfferedTracker) RecordRoleSend(at time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.roleSends = append(t.roleSends, at)
}

// RecordWebhookDelivery records a webhook delivery of event on route, made at at.
func (t *OfferedTracker) RecordWebhookDelivery(at time.Time, route, event string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.webhooks = append(t.webhooks, offeredWebhook{at, route, event})
}

// RecordQuestionMap records a question-map request made at at.
func (t *OfferedTracker) RecordQuestionMap(at time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.questionMaps = append(t.questionMaps, at)
}

// MeasureSteadyWindow measures each axis of the offered load over [start, end), a phase's steady
// window, from the tracker's record alone: every stored message counts by its family and in its
// minute, received by a session or not, and the recipients for each are the eligible ones the
// harness computed. A rate is a count over the window's seconds (minutes for turnover), live
// sessions and roles held are the means of their samples, topics per session is the mean of the
// topics each registration named, and burst is the most messages stored in one minute of the
// window counted from start. The sessions' own keep-alives count in KeepAlivesPerS alone.
func (t *OfferedTracker) MeasureSteadyWindow(start, end time.Time) OfferedMeasures {
	m := OfferedMeasures{
		StoredPerSByFamily:         make(map[string]float64),
		RecipientsPerMessageByKind: make(map[string]float64),
		WebhookDeliveriesPerS:      make(map[string]map[string]float64),
	}
	window := end.Sub(start)
	if window <= 0 {
		return m
	}
	seconds := window.Seconds()
	in := func(at time.Time) bool { return !at.Before(start) && at.Before(end) }
	t.mu.Lock()
	defer t.mu.Unlock()

	samples := 0
	for _, g := range t.gauges {
		if in(g.at) {
			samples++
			m.LiveSessions += float64(g.liveSessions)
			m.RolesHeld += float64(g.rolesHeld)
		}
	}
	if samples > 0 {
		m.LiveSessions /= float64(samples)
		m.RolesHeld /= float64(samples)
	}

	m.SessionStartsAndEndsPerMin.Starts = float64(countIn(t.starts, in)) / window.Minutes()
	m.SessionStartsAndEndsPerMin.Ends = float64(countIn(t.ends, in)) / window.Minutes()

	registrations := 0
	for _, r := range t.registrations {
		if in(r.at) {
			registrations++
			m.TopicsPerSession += float64(r.topics)
		}
	}
	if registrations > 0 {
		m.TopicsPerSession /= float64(registrations)
	}
	m.RegistrationsPerS = float64(registrations) / seconds
	m.KeepAlivesPerS = float64(countIn(t.keepAlives, in)) / seconds

	messages := 0
	minutes := make(map[time.Duration]int)
	for _, s := range t.stored {
		if !in(s.StoredAt) {
			continue
		}
		messages++
		m.StoredPerSByFamily[s.Family]++
		minute := s.StoredAt.Sub(start) / time.Minute
		minutes[minute]++
		m.Burst = max(m.Burst, float64(minutes[minute]))
		for kind, n := range t.eligible[s.StreamSeq] {
			m.RecipientsPerMessageByKind[kind] += float64(n)
		}
	}
	for family := range m.StoredPerSByFamily {
		m.StoredPerSByFamily[family] /= seconds
	}
	for kind := range m.RecipientsPerMessageByKind {
		m.RecipientsPerMessageByKind[kind] /= float64(messages)
	}

	m.RoleSendsPerS = float64(countIn(t.roleSends, in)) / seconds
	for _, w := range t.webhooks {
		if !in(w.at) {
			continue
		}
		if m.WebhookDeliveriesPerS[w.route] == nil {
			m.WebhookDeliveriesPerS[w.route] = make(map[string]float64)
		}
		m.WebhookDeliveriesPerS[w.route][w.event]++
	}
	for _, events := range m.WebhookDeliveriesPerS {
		for event := range events {
			events[event] /= seconds
		}
	}
	m.QuestionMapPerS = float64(countIn(t.questionMaps, in)) / seconds
	return m
}

// countIn counts the times of at that in holds.
func countIn(at []time.Time, in func(time.Time) bool) int {
	n := 0
	for _, a := range at {
		if in(a) {
			n++
		}
	}
	return n
}
