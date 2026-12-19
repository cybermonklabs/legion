package envoyload

import (
	"context"
	"encoding/json"
	"errors"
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
// roles they hold; and each start, end, registration, role send, webhook delivery and question-map
// request the harness made, with the eligible recipients it computed for each stored message
// (recipients.go). MeasureSteadyWindow turns them into the eleven axes of OfferedMeasures over a
// phase's steady window.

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
	// sequence. through is the highest sequence accounted for: lastSeq, or above it a sequence a
	// direct read found the stream no longer holds. advanced is closed and replaced each time
	// through moves (DrainTo).
	stored   []StoredMessage
	lastSeq  uint64
	through  uint64
	advanced chan struct{}
	// unreadable counts messages of the ordered consumer that carried no JetStream metadata.
	unreadable int
	// stream is the stream ObserveStream reads, which DrainTo reads directly when the ordered
	// consumer goes quiet; directReads counts the messages recorded from those reads, and
	// consumerErrors is each error the ordered consumer reported, in order.
	stream         jetstream.Stream
	directReads    int
	consumerErrors []ConsumerError
	// eligible is the eligible recipients of each stored message by kind, by stream sequence.
	eligible      map[uint64]map[string]int
	gauges        []offeredGauge
	starts, ends  []time.Time
	registrations []offeredRegistration
	roleSends     []time.Time
	webhooks      []offeredWebhook
	questionMaps  []time.Time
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

// ConsumerError is one error the ordered consumer reported, such as a missed heartbeat or its
// server-side consumer deleted, after which it re-creates that consumer and resumes.
type ConsumerError struct {
	At    time.Time `json:"at"`
	Error string    `json:"error"`
}

// ObserveStream reads every message streamName holds, from its first, through an ordered consumer
// of the harness's own on js, and records each (RecordStored) until ctx ends, with each error the
// consumer reports (ConsumerErrors). It returns once the consumer runs; an error says it could not
// start.
func (t *OfferedTracker) ObserveStream(ctx context.Context, js jetstream.JetStream, streamName string) error {
	stream, err := js.Stream(ctx, streamName)
	if err != nil {
		return fmt.Errorf("offered: stream %s: %w", streamName, err)
	}
	consumer, err := stream.OrderedConsumer(ctx, jetstream.OrderedConsumerConfig{DeliverPolicy: jetstream.DeliverAllPolicy})
	if err != nil {
		return fmt.Errorf("offered: the ordered consumer of stream %s: %w", streamName, err)
	}
	consumed, err := consumer.Consume(t.recordStreamMsg, jetstream.ConsumeErrHandler(t.recordConsumerError))
	if err != nil {
		return fmt.Errorf("offered: consume stream %s: %w", streamName, err)
	}
	t.mu.Lock()
	t.stream = stream
	t.mu.Unlock()
	go func() {
		<-ctx.Done()
		consumed.Stop()
	}()
	return nil
}

// recordConsumerError records err, an error the ordered consumer reported.
func (t *OfferedTracker) recordConsumerError(_ jetstream.ConsumeContext, err error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.consumerErrors = append(t.consumerErrors, ConsumerError{At: time.Now().UTC(), Error: err.Error()})
}

// ConsumerErrors returns each error the ordered consumer reported, in order.
func (t *OfferedTracker) ConsumerErrors() []ConsumerError {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.consumerErrors)
}

// DirectReads counts the messages DrainTo recorded from reading the stream directly, each one the
// ordered consumer had not delivered when it went quiet.
func (t *OfferedTracker) DirectReads() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.directReads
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
	t.RecordStored(storedMessage(meta.Sequence.Stream, m.Subject(), meta.Timestamp, m.Data()))
}

// storedMessage is the message the stream stored at seq on subject at storedAt with body data,
// with what its envelope says of its sender, its event and its role. A body that is no envelope
// leaves those fields empty.
func storedMessage(seq uint64, subject string, storedAt time.Time, data []byte) StoredMessage {
	stored := StoredMessage{StreamSeq: seq, Subject: subject, StoredAt: storedAt, Bytes: len(data)}
	var env listenerwire.Envelope
	if json.Unmarshal(data, &env) == nil {
		stored.EventID = env.EventID
		stored.SenderSession = env.SourceSession
		if stored.SenderSession == "" && env.Sender != nil {
			stored.SenderSession = env.Sender.SessionID
		}
		if env.Role != "" || strings.HasPrefix(env.Topic, contracts.RoleTopicPrefix) {
			stored.RecipientKind = RecipientRole
		}
	}
	if _, _, kept := bus.ParseKeptRoleSubject(stored.Subject); kept {
		stored.RecipientKind = RecipientRole
	}
	return stored
}

// RecordStored records m, giving it its family by bus.SubjectFamily, and reports whether it was
// new: a message at or below the last sequence accounted for is one the ordered ledger already
// holds, or one the stream no longer held when a direct read reached it, and is recorded no
// second time.
func (t *OfferedTracker) RecordStored(m StoredMessage) bool {
	m.Family = bus.SubjectFamily(m.Subject)
	t.mu.Lock()
	defer t.mu.Unlock()
	if m.StreamSeq <= t.through {
		return false
	}
	t.stored = append(t.stored, m)
	t.lastSeq = m.StreamSeq
	t.advance(m.StreamSeq)
	return true
}

// advance accounts for the stream through seq and wakes each drain waiting (DrainTo). t.mu is held.
func (t *OfferedTracker) advance(seq uint64) {
	t.through = seq
	close(t.advanced)
	t.advanced = make(chan struct{})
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

// drainDeliveryWait is how long DrainTo waits for the ordered consumer to record the next message
// before it reads the rest of the stream through the fence directly. An ordered consumer that
// missed a heartbeat, or whose server-side consumer is gone, re-creates that consumer with a
// backoff of up to 10 seconds a try, without limit, and can stay quiet past a drain's whole bound
// while a busy JetStream API refuses or times out the creation; the stream's own record of each
// message is what the consumer would have delivered.
const drainDeliveryWait = 5 * time.Second

// DrainTo waits until the tracker has accounted for the stream through targetSeq, the run's fence,
// and answers an error naming how far it got when ctx, which bounds the drain, ends first. When
// the ordered consumer of ObserveStream records nothing for drainDeliveryWait, DrainTo reads each
// remaining message through targetSeq from the stream itself (readThrough).
func (t *OfferedTracker) DrainTo(ctx context.Context, targetSeq uint64) error {
	for {
		t.mu.Lock()
		through, advanced, stream := t.through, t.advanced, t.stream
		t.mu.Unlock()
		if through >= targetSeq {
			return nil
		}
		var quiet <-chan time.Time
		var timer *time.Timer
		if stream != nil {
			timer = time.NewTimer(drainDeliveryWait)
			quiet = timer.C
		}
		var err error
		select {
		case <-advanced:
		case <-quiet:
			err = t.readThrough(ctx, stream, targetSeq)
		case <-ctx.Done():
			err = t.drainError(targetSeq, context.Cause(ctx))
		}
		if timer != nil {
			timer.Stop()
		}
		if err != nil {
			return err
		}
	}
}

// readThrough records each message of stream above the last sequence accounted for, through
// targetSeq, read from the stream directly; a sequence the stream no longer holds is accounted for
// with no message recorded. A message the ordered consumer records meanwhile is recorded once.
func (t *OfferedTracker) readThrough(ctx context.Context, stream jetstream.Stream, targetSeq uint64) error {
	for {
		t.mu.Lock()
		seq := t.through + 1
		t.mu.Unlock()
		if seq > targetSeq {
			return nil
		}
		raw, err := stream.GetMsg(ctx, seq)
		switch {
		case errors.Is(err, jetstream.ErrMsgNotFound):
			t.mu.Lock()
			if seq > t.through {
				t.advance(seq)
			}
			t.mu.Unlock()
		case err != nil:
			return t.drainError(targetSeq, fmt.Errorf("read sequence %d from the stream: %w", seq, err))
		default:
			if t.RecordStored(storedMessage(raw.Sequence, raw.Subject, raw.Time, raw.Data)) {
				t.mu.Lock()
				t.directReads++
				t.mu.Unlock()
			}
		}
	}
}

// drainError is DrainTo's answer when cause ends it short of targetSeq: how far the stream is
// accounted for, and what the ordered consumer last reported.
func (t *OfferedTracker) drainError(targetSeq uint64, cause error) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	last := "none"
	if n := len(t.consumerErrors); n > 0 {
		last = fmt.Sprintf("%d, the last %q at %s", n, t.consumerErrors[n-1].Error, t.consumerErrors[n-1].At.Format(time.RFC3339Nano))
	}
	return fmt.Errorf("offered: the stream is accounted for through sequence %d, not %d (%d read directly; consumer errors: %s): %w", t.through, targetSeq, t.directReads, last, cause)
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
// window counted from start.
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
