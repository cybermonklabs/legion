package envoyload

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/harnessdrop"
	"github.com/sjawhar/envoy/internal/roleframe"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/roleholder"
)

// StoredMessage is one message the stream stored, as the harness's ordered consumer read it. Bytes is
// the size a server counts for a delivery of it: its headers and its body.
type StoredMessage struct {
	StreamSeq     uint64
	Subject       string
	Family        string
	StoredAt      time.Time
	Bytes         int
	SenderSession string
	EventID       string
	RecipientKind string

	// Role names the role of a role message on a session's agent subject or on a kept lane.
	Role string

	// KeepUntil is when the listener stops keeping a role message for the role's next holder.
	KeepUntil time.Time `json:",omitzero"`

	// CopyOf is the stream sequence of the message that this one on a kept lane is a copy of, 0 for a
	// message that the stream holds on the kept lane alone.
	CopyOf uint64 `json:",omitempty"`

	// Control says that the harness sent the message for control (harnessdrop.ControlMarker), or that
	// a listener stored it as the wake of such a message. It is no offered load, and the drop fault
	// counts no delivery of it.
	Control bool `json:",omitempty"`

	// Unreadable says that a listener cannot read the role message on a kept lane: it ends the copy
	// with an ERROR line and hands it to no session.
	Unreadable bool `json:",omitempty"`

	RoleForwards *RoleFrameForward `json:",omitempty"`
}

// RoleFrameForward links a role message to one observed forward of its kept copy: the session whose
// subject the forward is on, and its own sequence and storage time. Previous links the message's
// earlier forwards.
type RoleFrameForward struct {
	SessionID string
	StreamSeq uint64
	StoredAt  time.Time
	Previous  *RoleFrameForward `json:",omitempty"`
}

func (m StoredMessage) controlWake() bool { return m.Control && m.Family == wakeFamily }

func (m StoredMessage) forwards() []RoleFrameForward {
	var all []RoleFrameForward
	for forward := m.RoleForwards; forward != nil; forward = forward.Previous {
		all = append(all, *forward)
	}
	slices.Reverse(all)
	return all
}

func roleKeepUntil(keep bus.Keep, keptAt *int64, storedAt time.Time) time.Time {
	start := storedAt
	switch {
	case !keep.Since.IsZero():
		start = keep.Since
	case keptAt != nil:
		start = time.UnixMilli(*keptAt)
	}
	return start.Add(cmp.Or(keep.For, roleholder.KeptRoleWindow))
}

// A listener names the wake that it stores for a message on a session's agent subject by this
// prefix, the session and the message's own key.
const agentWakeKeyPrefix = "legion.wake.agent."

var wakeFamily = eventline.SubjectFamily(bus.LegionWakeTopic)

type roleCopyIdentity struct {
	role, key string
}

// OfferedTracker is the harness's independent record of the load a run offered. Its methods are
// safe for concurrent use: the ordered consumer, the session driver and the samplers record into
// one tracker at once.
type OfferedTracker struct {
	mu            sync.Mutex
	stored        []StoredMessage
	roleFrames    map[uint64][]int
	roleCopies    map[roleCopyIdentity][]int
	controlWakes  map[string]bool
	lastSeq       uint64
	advanced      chan struct{}
	unreadable    int
	eligible      map[uint64]map[string]int
	gauges        []offeredGauge
	starts, ends  []time.Time
	registrations []offeredRegistration
	keepAlives    []time.Time
	roleSends     []time.Time
	webhooks      []offeredWebhook
	questionMaps  []time.Time
	onEnvelope    func(subject string, data []byte, env listenerwire.Envelope)
}

type offeredGauge struct {
	at                      time.Time
	liveSessions, rolesHeld int
}

type offeredRegistration struct {
	at     time.Time
	topics int
}

type offeredWebhook struct {
	at           time.Time
	route, event string
}

// NewOfferedTracker returns an empty tracker.
func NewOfferedTracker() *OfferedTracker {
	return &OfferedTracker{
		advanced:   make(chan struct{}),
		eligible:   make(map[uint64]map[string]int),
		roleFrames: make(map[uint64][]int),
		roleCopies: make(map[roleCopyIdentity][]int),

		controlWakes: make(map[string]bool),
	}
}

// ObserveStream reads every message streamName holds, from its first, through an ordered consumer
// of the harness's own on js, and records each until ctx ends. It returns once the
// consumer runs; an error says it could not start.
func (t *OfferedTracker) ObserveStream(ctx context.Context, js jetstream.JetStream, streamName string) error {
	consumer, err := js.OrderedConsumer(ctx, streamName, jetstream.OrderedConsumerConfig{DeliverPolicy: jetstream.DeliverAllPolicy})
	if err != nil {
		return fmt.Errorf("offered: the ordered consumer of stream %s: %w", streamName, err)
	}
	consumed, err := consumer.Consume(t.recordStreamMsg)
	if err != nil {
		return fmt.Errorf("offered: consume stream %s: %w", streamName, err)
	}
	go func() {
		<-ctx.Done()
		consumed.Stop()
	}()
	return nil
}

func storedSize(m jetstream.Msg) int {
	size := len(m.Data())
	if len(m.Headers()) == 0 {
		return size
	}
	size += len("NATS/1.0\r\n") + len("\r\n")
	for key, values := range m.Headers() {
		for _, value := range values {
			size += len(key) + len(": ") + len(value) + len("\r\n")
		}
	}
	return size
}

func (t *OfferedTracker) recordStreamMsg(m jetstream.Msg) {
	meta, err := m.Metadata()
	if err != nil {
		t.mu.Lock()
		t.unreadable++
		t.mu.Unlock()
		return
	}
	stored := StoredMessage{StreamSeq: meta.Sequence.Stream, Subject: m.Subject(), StoredAt: meta.Timestamp, Bytes: storedSize(m),
		Control: harnessdrop.Control(m.Data())}
	var env listenerwire.Envelope
	if json.Unmarshal(m.Data(), &env) == nil {
		stored.EventID = env.EventID
		stored.SenderSession = env.SourceSession
		if stored.SenderSession == "" && env.Sender != nil {
			stored.SenderSession = env.Sender.SessionID
		}
		if env.Role != "" || strings.HasPrefix(env.Topic, contracts.RoleTopicPrefix) {
			stored.Role, stored.RecipientKind = roleFromTopicOrMark(env.Topic, env.Role), RecipientRole
		}
		if t.onEnvelope != nil {
			t.onEnvelope(stored.Subject, m.Data(), env)
		}
	} else if role := roleFromRawFrame(m.Data()); role != "" {
		stored.Role = role
		stored.RecipientKind = RecipientRole
	}
	if role, _, kept := bus.ParseKeptRoleSubject(stored.Subject); kept {
		stored.Role, stored.RecipientKind = role, RecipientRole
		_, err := roleframe.Read(m.Data())
		stored.Unreadable = err != nil
	}
	if stored.RecipientKind == RecipientRole {
		stored.KeepUntil = roleKeepUntil(bus.KeepOf(stored.Subject, m.Headers()), env.KeptAt, stored.StoredAt)
	}
	t.recordStored(stored, &env, m.Headers().Get(nats.MsgIdHdr))
}

func roleFromTopicOrMark(topic, mark string) string {
	if rest, ok := strings.CutPrefix(topic, contracts.RoleTopicPrefix); ok {
		if role := store.RoleClaimKeyOf(rest); role != "" {
			return role
		}
	}
	if mark != "" {
		return store.RoleClaimKeyOf(mark)
	}
	return ""
}

func roleFromRawFrame(data []byte) string {
	var fields map[string]json.RawMessage
	if json.Unmarshal(bytes.TrimPrefix(data, []byte("\xef\xbb\xbf")), &fields) != nil {
		return ""
	}
	var topic, mark string
	if raw, ok := fields["topic"]; ok {
		_ = json.Unmarshal(raw, &topic)
	}
	if raw, ok := fields["role"]; ok {
		_ = json.Unmarshal(raw, &mark)
	}
	return roleFromTopicOrMark(topic, mark)
}

func takenRoleFrameSequence(msgID, role string) uint64 {
	suffix := ":" + bus.KeptRoleSubject(role) + ":frame:"
	at := strings.LastIndex(msgID, suffix)
	if at <= 0 {
		return 0
	}
	seq, err := strconv.ParseUint(msgID[at+len(suffix):], 10, 64)
	if err != nil {
		return 0
	}
	return seq
}

func (t *OfferedTracker) recordStored(m StoredMessage, env *listenerwire.Envelope, msgID string) bool {
	m.Family = eventline.SubjectFamily(m.Subject)
	t.mu.Lock()
	defer t.mu.Unlock()
	if m.StreamSeq <= t.lastSeq {
		return false
	}
	if env != nil {
		if session, direct := agentSubjectSession(m.Subject); direct && m.Control {
			t.controlWakes[agentWakeKeyPrefix+session+"."+bus.MsgIDKey(*env).String()] = true
		}
		m.Control = m.Control || t.controlWakes[env.DedupeKey]
	}
	if role, _, kept := bus.ParseKeptRoleSubject(m.Subject); kept {
		m.CopyOf = takenRoleFrameSequence(msgID, role)
		owed := []int{len(t.stored)}
		if m.CopyOf != 0 {
			owed = t.roleFrames[m.CopyOf]
		}
		if env != nil && env.DedupeKey != "" && len(owed) > 0 && (m.CopyOf == 0 || t.stored[owed[0]].Role == role) {
			t.roleCopies[roleCopyIdentity{role, contracts.RoleForwardDedupePrefix + env.DedupeKey}] = owed
			for _, key := range env.MentionDedupeKeys {
				t.roleCopies[roleCopyIdentity{role, key}] = owed
			}
		}
	} else if session, direct := agentSubjectSession(m.Subject); direct && m.RecipientKind == RecipientRole {
		if m.Role == "" && env != nil {
			m.Role = roleFromTopicOrMark(env.Topic, env.Role)
		}
		var owed []int
		if env != nil && env.DedupeKey != "" {
			owed = t.roleCopies[roleCopyIdentity{m.Role, env.DedupeKey}]
		}
		for _, i := range owed {
			t.stored[i].RoleForwards = &RoleFrameForward{SessionID: session, StreamSeq: m.StreamSeq, StoredAt: m.StoredAt, Previous: t.stored[i].RoleForwards}
		}
		t.roleFrames[m.StreamSeq] = append(slices.Clone(owed), len(t.stored))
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
// The tracker records only a sequence above the last, so the sequences strictly increase and a
// binary search finds the first one after seq.
func (t *OfferedTracker) StoredAfter(seq uint64) []StoredMessage {
	t.mu.Lock()
	defer t.mu.Unlock()
	i := sort.Search(len(t.stored), func(i int) bool { return t.stored[i].StreamSeq > seq })
	return slices.Clone(t.stored[i:])
}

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

func (t *OfferedTracker) lastMatching(filters []string) uint64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, m := range slices.Backward(t.stored) {
		if slices.ContainsFunc(filters, func(filter string) bool { return subjectMatches(filter, m.Subject) }) {
			return m.StreamSeq
		}
	}
	return 0
}

// LastObservedSeq is the stream sequence of the last stored message recorded, 0 before the first.
func (t *OfferedTracker) LastObservedSeq() uint64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.lastSeq
}

func (t *OfferedTracker) path(seq uint64) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	i, found := sort.Find(len(t.stored), func(i int) int { return cmp.Compare(seq, t.stored[i].StreamSeq) })
	if !found {
		return ""
	}
	if t.stored[i].RecipientKind == RecipientRole {
		return pathRole
	}
	if _, direct := agentSubjectSession(t.stored[i].Subject); direct {
		return pathDirect
	}
	return pathTopic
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
// topics each registration named. Burst and GitHubBusiestMinute count the busiest start-anchored
// minute of stored messages and GitHub webhook arrivals separately. The sessions' own keep-alives
// count in KeepAlivesPerS alone.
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
		if s.Control || !in(s.StoredAt) {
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
	clear(minutes)
	for _, w := range t.webhooks {
		if !in(w.at) {
			continue
		}
		if m.WebhookDeliveriesPerS[w.route] == nil {
			m.WebhookDeliveriesPerS[w.route] = make(map[string]float64)
		}
		m.WebhookDeliveriesPerS[w.route][w.event]++
		if w.route == "github" {
			minute := w.at.Sub(start) / time.Minute
			minutes[minute]++
			m.GitHubBusiestMinute = max(m.GitHubBusiestMinute, float64(minutes[minute]))
		}
	}
	for _, events := range m.WebhookDeliveriesPerS {
		for event := range events {
			events[event] /= seconds
		}
	}
	m.QuestionMapPerS = float64(countIn(t.questionMaps, in)) / seconds
	return m
}

func countIn(at []time.Time, in func(time.Time) bool) int {
	n := 0
	for _, a := range at {
		if in(a) {
			n++
		}
	}
	return n
}
