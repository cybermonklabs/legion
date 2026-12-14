package envoyload

// events_lifecycle.go is side B's lifecycle and outcome makers (COUNTERS.md, "Side B's event
// catalogue"): the events of h-v-counters that move the lifecycle counts of the statement
// envoy-lifecycle-traffic-counters, and the delivery outcomes no other maker makes.
//
//   - keep_owed_recipient keeps one recipient that follows a topic of its own, reads each frame
//     and answers none, with stated messages owed to it from the start: with state unresponsive its
//     registrations are held, so from its live window on the listener reads it unresponsive, and
//     the messages sends_unresponsive and fanout_unresponsive store for it are owed to it too; with
//     state live it sends its heartbeats. Each owes its messages until the settle, the evidence of
//     the oldest owed age of its state (envoy_session_delivery_owed_oldest_seconds).
//   - sends_unresponsive makes stated sends to that recipient, stated duplicates among them
//     (envoy_sends_unresponsive_total).
//   - fanout_unresponsive stores stated messages on its topic (envoy_fanout_unresponsive_skipped_total).
//   - reap_sessions with sessions silences that many sessions that owe nothing, and a later
//     reap_sessions with await waits for the reaper to delete them at the gone horizon
//     (envoy_sessions_reaped_total).
//   - nak_recipient has one recipient answer each of stated messages nak, then done (nak).
//   - expire_kept_copies keeps stated role copies for a role nobody holds until their keep window,
//     which a test build shortens (roleKeepWindowBuild), has ended; each then ends with an expiry
//     and a dead letter to its sender (expired, dead_letter).
//   - dead_letters keeps stated role copies whose payload asks for a delivery mode, and a claimant
//     that advertises none takes the role inside their window, so each ends with a dead letter to
//     its sender and no expiry (dead_letter).
//
// Each records the harness's own count of what it made under feeds, by the series and labels the
// comparator reads the harness's value as (HarnessValue), with the evidence outside the program:
// the frames the sessions read, the acknowledgement tap's entries, the stream's stored messages and
// each answer the listener gave.
//
// A schedule runs its events one after another, so no maker waits out a live window (5 minutes by
// default) or a gone horizon: keep_owed_recipient and reap_sessions start their sessions and
// return, and the later events find them in the run's own record of them (lifecycleRuns) and act
// once the listener's registry reads them unresponsive or gone. Those sessions are the run's, not
// a step's (LifecycleSessions.StartKept): no later step stops them, none of them answers a frame,
// and none but a live recipient registers again.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
)

// The events of side B's catalogue this file makes, each recorded under events.<name>.
const (
	keepOwedRecipientEvent  = "keep_owed_recipient"
	sendsUnresponsiveEvent  = "sends_unresponsive"
	fanoutUnresponsiveEvent = "fanout_unresponsive"
	reapSessionsEvent       = "reap_sessions"
	nakRecipientEvent       = "nak_recipient"
	expireKeptCopiesEvent   = "expire_kept_copies"
	deadLettersEvent        = "dead_letters"
)

const (
	// lifecyclePoll is how often a lifecycle maker reads a listener's registry or the stream reader
	// again while it waits: each registry read is a request to a listener under load.
	lifecyclePoll = time.Second
	// keptWindowMargin is how long past the end of its copies' keep window expire_kept_copies
	// claims their role, beyond any skew between the listener's clock and the harness's.
	keptWindowMargin = 2 * time.Second
	// deadLetterMode is the delivery mode the copies of dead_letters ask for: one the listener
	// knows, which no session of the harness advertises, since its registrations name no capability.
	deadLetterMode = "btw"
	// The states the listener's registry names a session in.
	registryLive         = "live"
	registryUnresponsive = "unresponsive"
	registryGone         = "gone"
	// registryRoute is the listener's registry route, GET /v1/registry/<session id>: its pattern,
	// which envoy_listener_requests_total counts each read of it under as its path.
	registryRoute = "/v1/registry/"
)

// The series the lifecycle makers feed.
const (
	sendsUnresponsiveSeries  = "envoy_sends_unresponsive_total"
	fanoutUnresponsiveSeries = "envoy_fanout_unresponsive_skipped_total"
	sessionsReapedSeries     = "envoy_sessions_reaped_total"
	sessionEndsSeries        = "envoy_session_ends_total"
	deliveryOutcomesSeries   = "envoy_session_delivery_outcomes_total"
	deliveryExpiriesSeries   = "envoy_session_delivery_expiries_total"
	relayRepliesSeries       = "envoy_relay_replies_total"
	roleDeadLettersSeries    = "envoy_role_dead_letters_total"
	roleKeptExpiredSeries    = "envoy_role_kept_expired_total"
	owedOldestSeries         = "envoy_session_delivery_owed_oldest_seconds"
)

func init() {
	for name, maker := range map[string]EventMaker{
		keepOwedRecipientEvent:  makeKeepOwedRecipient,
		sendsUnresponsiveEvent:  makeSendsUnresponsive,
		fanoutUnresponsiveEvent: makeFanoutUnresponsive,
		reapSessionsEvent:       makeReapSessions,
		nakRecipientEvent:       makeNakRecipient,
		expireKeptCopiesEvent:   makeExpireKeptCopies,
		deadLettersEvent:        makeDeadLetters,
	} {
		RegisterEventMaker(name, "event", maker)
	}
}

// LifecycleSessions is the optional extension of Sessions the lifecycle makers act through, as
// RefusalActions is the refusal makers': workloadSessions, the load workload's driver, carries it.
type LifecycleSessions interface {
	// ListenerRequest sends the request build makes, given the base URL of the listener generation
	// instance and the run's API bearer, to that generation, and answers what it answered, as
	// RefusalActions.ListenerRequest does.
	ListenerRequest(ctx context.Context, instance string, build func(listenerURL, bearer string) (*http.Request, error)) (RefusalAnswer, error)
	// StartKept starts spec's session as StartSession does, as a session of the run rather than of
	// the step that starts it: no later step's start stops it.
	StartKept(ctx context.Context, spec SessionSpec) error
	// ClaimRole claims role for the running session through its listener (POST /v1/roles/set), and
	// records the role as one whose sends with no live holder are kept.
	ClaimRole(ctx context.Context, sessionID, role string) error
}

var _ LifecycleSessions = (*workloadSessions)(nil)

// StartKept is LifecycleSessions' start of a session of the run on the load workload: the driver's
// own start with the keep-alive interval of spec's, recorded as StartSession records a start, and
// kept out of the step's sessions (specs), which a later step's start stops where its schedule
// does not name them.
func (s *workloadSessions) StartKept(ctx context.Context, spec SessionSpec) error {
	start := spec
	start.RegistrationInterval = keepAliveInterval(spec.RegistrationInterval)
	if err := retryTransientListener(ctx, func() error { return s.ListenerSessions.StartSession(ctx, start) }); err != nil {
		return err
	}
	s.work.tracker.RecordSessionStart(time.Now().UTC())
	s.work.ledger.PutSession(SessionRecord{SessionID: spec.ID, Topics: spec.Topics, State: SessionLive, ValidRow: true})
	return nil
}

// ClaimRole is LifecycleSessions' role claim on the load workload: the driver's own, which the
// session's stop hands back, and the role in the recipient ledger. The step's roles (roles) are
// left as they are: a step drops no role a lifecycle maker claims.
func (s *workloadSessions) ClaimRole(ctx context.Context, sessionID, role string) error {
	if err := s.ListenerSessions.BindRole(ctx, sessionID, role); err != nil {
		return err
	}
	s.work.ledger.PutRole(RoleRecord{Role: role, HolderSessionID: sessionID, KeptCopy: true})
	return nil
}

// LifecycleFeed is one series a lifecycle maker's count feeds: its name and labels, as the
// comparator reads the harness's value of it (HarnessValue), and the count the maker made, nil for
// a series the comparator reads from the transcripts of the maker's sessions.
type LifecycleFeed struct {
	Series string            `json:"series"`
	Labels map[string]string `json:"labels"`
	Value  *float64          `json:"value"`
}

// countFeed is the feed of value to series with labels, given as name and value in turn.
func countFeed(series string, value int, labels ...string) LifecycleFeed {
	f := LifecycleFeed{Series: series, Labels: map[string]string{}, Value: new(float64(value))}
	for i := 0; i+1 < len(labels); i += 2 {
		f.Labels[labels[i]] = labels[i+1]
	}
	return f
}

// silencedSession is a session a lifecycle maker started as one of the run's: its id, its
// listener, the topic it follows ("" for none), the time of its first registration's answer, and
// when its registrations were held, after which it sends none, zero for one that keeps its
// heartbeats.
type silencedSession struct {
	SessionID    string    `json:"session_id"`
	Listener     string    `json:"listener"`
	Topic        string    `json:"topic"`
	RegisteredAt time.Time `json:"registered_at"`
	HeldAt       time.Time `json:"held_at"`
}

// lifecycleRun is what a run's makers started, for its later events: the unresponsive recipients
// keep_owed_recipient kept, the sessions reap_sessions silenced that no later reap_sessions has seen
// reaped yet, and the sessions restart_lost with wait_for_alert left without their consumer that no
// later restart_lost with register_after_alert has registered yet.
type lifecycleRun struct {
	mu           sync.Mutex
	unresponsive []silencedSession
	reaping      []silencedSession
	alerts       []*alertRestart
}

// lifecycleRuns is each run's lifecycleRun, by the run's session driver, which every step's event
// context shares.
var lifecycleRuns sync.Map

// lifecycleRunOf is e's run's lifecycleRun.
func lifecycleRunOf(e *EventContext) *lifecycleRun {
	run, _ := lifecycleRuns.LoadOrStore(e.Sessions, &lifecycleRun{})
	return run.(*lifecycleRun)
}

// silence starts spec's session as one of the run's (StartKept), whose first registration its
// listener must answer 200, and, where holds is not nil, holds its registrations for the rest of
// the run, so it sends none again: from its live window on the listener reads it unresponsive,
// and from its gone horizon gone. A session started with no holds keeps its heartbeats.
func silence(ctx context.Context, e *EventContext, sessions LifecycleSessions, holds MakerSessions, event string, spec SessionSpec, topic string) (silencedSession, error) {
	silenced := silencedSession{SessionID: spec.ID, Listener: spec.Listener, Topic: topic}
	from := len(e.Sessions.Registrations())
	if err := sessions.StartKept(ctx, spec); err != nil {
		return silenced, fmt.Errorf("%s: start %s: %w", event, spec.ID, err)
	}
	e.SessionSpecs = append(e.SessionSpecs, spec)
	answer, ok := firstRegistration(e, spec.ID, spec.Listener, from)
	if !ok {
		return silenced, fmt.Errorf("%s: %s has no registration answer from %s", event, spec.ID, spec.Listener)
	}
	if err := accepted(event, answer); err != nil {
		return silenced, err
	}
	silenced.RegisteredAt = answer.At
	if holds == nil {
		return silenced, nil
	}
	if _, err := holds.HoldRegistrations(spec.ID); err != nil {
		return silenced, err
	}
	silenced.HeldAt = e.now()
	return silenced, nil
}

// lifecycleRequest is a request of a lifecycle maker to a listener under the run's bearer, with
// body as its JSON where body is not nil.
func lifecycleRequest(method, target, bearer string, body any) (*http.Request, error) {
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		reader = bytes.NewReader(data)
	}
	h, err := http.NewRequest(method, target, reader)
	if err != nil {
		return nil, err
	}
	if body != nil {
		h.Header.Set("Content-Type", "application/json")
	}
	h.Header.Set("Authorization", "Bearer "+bearer)
	return h, nil
}

// registryRead is one read of a session's state from its listener's registry: the answer to GET
// /v1/registry/<session id>?include=unresponsive, 200 for a live or unresponsive session and 404
// for one that is gone, and the state its body names, "" for none.
type registryRead struct {
	State  string        `json:"state"`
	Answer RefusalAnswer `json:"answer"`
}

// names is the state the read's answer names, and whether it names one: 200 with the state live
// or unresponsive, or 404 with the state gone. Any other answer names none.
func (r registryRead) names() (string, bool) {
	switch {
	case r.Answer.Status == http.StatusOK && (r.State == registryLive || r.State == registryUnresponsive):
		return r.State, true
	case r.Answer.Status == http.StatusNotFound && r.State == registryGone:
		return r.State, true
	}
	return "", false
}

// listenerRequests is the one request of LifecycleSessions a registry read sends.
type listenerRequests interface {
	ListenerRequest(ctx context.Context, instance string, build func(listenerURL, bearer string) (*http.Request, error)) (RefusalAnswer, error)
}

// readRegistry reads s's state from its listener's registry.
func readRegistry(ctx context.Context, sessions listenerRequests, s silencedSession) (registryRead, error) {
	answer, err := sessions.ListenerRequest(ctx, s.Listener, func(listenerURL, bearer string) (*http.Request, error) {
		return lifecycleRequest(http.MethodGet, listenerURL+registryRoute+url.PathEscape(s.SessionID)+"?include=unresponsive", bearer, nil)
	})
	answer.SessionID = s.SessionID
	read := registryRead{Answer: answer}
	if err != nil {
		return read, fmt.Errorf("read %s from the registry of %s: %w", s.SessionID, s.Listener, err)
	}
	var body struct {
		State string `json:"state"`
	}
	if json.Unmarshal([]byte(answer.Body), &body) == nil {
		read.State = body.State
	}
	return read, nil
}

// awaitRegistry reads s from its listener's registry every lifecyclePoll until it names state,
// within the settle bound, and answers the last read. A session that reads gone before it reads
// unresponsive fails at once: nothing makes it unresponsive again.
func awaitRegistry(ctx context.Context, e *EventContext, sessions LifecycleSessions, event string, s silencedSession, state string) (registryRead, error) {
	var read registryRead
	what := fmt.Sprintf("%s: the registry of %s did not read %s %s (last registered at %s)", event, s.Listener, s.SessionID, state, s.RegisteredAt.Format(time.RFC3339))
	err := awaitEvery(ctx, e, lifecyclePoll, e.bound(), what, func() (bool, error) {
		var err error
		if read, err = readRegistry(ctx, sessions, s); err != nil {
			return false, fmt.Errorf("%s: %w", event, err)
		}
		if read.State == registryGone && state != registryGone {
			return false, fmt.Errorf("%s: the registry of %s reads %s gone, not %s", event, s.Listener, s.SessionID, state)
		}
		return read.State == state, nil
	})
	return read, err
}

// lifecycleStored is a message the stream stored, as a lifecycle maker's record keeps it.
type lifecycleStored struct {
	Subject   string    `json:"subject"`
	StreamSeq uint64    `json:"stream_seq"`
	StoredAt  time.Time `json:"stored_at"`
}

func storedOf(m StoredMessage) lifecycleStored {
	return lifecycleStored{Subject: m.Subject, StreamSeq: m.StreamSeq, StoredAt: m.StoredAt}
}

// unresponsiveRecipients is the unresponsive recipients keep_owed_recipient kept in e's run, in
// order, or an error naming event, which needs one.
func unresponsiveRecipients(e *EventContext, event string) ([]silencedSession, error) {
	run := lifecycleRunOf(e)
	run.mu.Lock()
	defer run.mu.Unlock()
	if len(run.unresponsive) == 0 {
		return nil, fmt.Errorf("%s: no %s of this run with state %s kept a recipient before it", event, keepOwedRecipientEvent, registryUnresponsive)
	}
	return slices.Clone(run.unresponsive), nil
}

// owedMessage is a message a recipient owes: where the stream stored it and when, and when the
// recipient's transcript first shows a frame of it, which it answered with nothing.
type owedMessage struct {
	lifecycleStored
	FramedAt *time.Time `json:"framed_at"`
}

// sendOwed sends count messages to s through its listener's send route (POST
// /v1/messages/send), each answered 200, and answers each as the stream reader holds it on s's own
// subject, within the settle bound. The run's StoreMessages reaches only the sessions of its step.
func sendOwed(ctx context.Context, e *EventContext, sessions LifecycleSessions, stream MakerStream, event string, s silencedSession, count int) ([]StoredMessage, error) {
	held, err := stream.StoredFor(s.SessionID)
	if err != nil {
		return nil, err
	}
	var floor uint64
	for _, m := range held {
		floor = max(floor, m.StreamSeq)
	}
	for i := range count {
		body := listenerwire.SendRequest{TargetSession: s.SessionID, MessageBody: listenerwire.MessageBody{Source: "agent", Message: fmt.Sprintf("%s owed %d of %d", event, i+1, count)}}
		answer, err := sessions.ListenerRequest(ctx, s.Listener, func(listenerURL, bearer string) (*http.Request, error) {
			return lifecycleRequest(http.MethodPost, listenerURL+"/v1/messages/send", bearer, body)
		})
		if err == nil && answer.Status != http.StatusOK {
			err = fmt.Errorf("answered %d %s", answer.Status, answer.Body)
		}
		if err != nil {
			return nil, fmt.Errorf("%s: send owed message %d to %s at %s: %w", event, i+1, s.SessionID, s.Listener, err)
		}
	}
	var got []StoredMessage
	err = awaitEvery(ctx, e, lifecyclePoll, e.bound(), fmt.Sprintf("%s: the stream reader holds fewer than %d new messages for %s", event, count, s.SessionID), func() (bool, error) {
		messages, err := stream.StoredFor(s.SessionID)
		got = slices.DeleteFunc(messages, func(m StoredMessage) bool { return m.StreamSeq <= floor })
		return len(got) >= count, err
	})
	return got, err
}

// makeKeepOwedRecipient is the maker of keep_owed_recipient: one fresh session, which follows a
// topic of its own and reads each frame and answers none, starts as a session of the run at the
// next of targetReplicas; with state unresponsive its registrations are held for the rest of the
// run, and with state live it sends its heartbeats. messages messages are sent to it at once, and
// its transcript must show a frame of each: it never completes them, so each is owed to it, the
// oldest of them aged by the listener under the recipient's state, until the settle. An
// unresponsive recipient's state comes from its live window on; the maker waits for nothing, so
// the window passes while the schedule runs on, and sends_unresponsive and fanout_unresponsive
// store more messages for it once the registry reads it unresponsive.
func makeKeepOwedRecipient(ctx context.Context, e *EventContext, event ScheduledEvent) (record EventRecord, err error) {
	record = beginEvent(e, event)
	owed := []owedMessage{}
	state := eventString(event.Params, "state")
	record.Fields["state"], record.Fields["messages"], record.Fields["session_id"], record.Fields["listener"], record.Fields["topic"] = state, 0, "", nil, ""
	record.Fields["registered_at"], record.Fields["held_at"] = nil, nil
	record.Fields["feeds"] = []LifecycleFeed{{Series: owedOldestSeries, Labels: map[string]string{"recipient_state": state}}}
	own := map[string]bool{}
	defer func() {
		record.Fields["owed"] = owed
		e.evidence(&record, "registration_transcripts", e.ownRegistrations(own))
		e.evidence(&record, "recipient_transcripts", e.ownFrames(own))
		record, err = finishEvent(e, record, err)
	}()
	if state != registryUnresponsive && state != registryLive {
		return record, fmt.Errorf("keep_owed_recipient: state %q is neither %s nor %s", state, registryUnresponsive, registryLive)
	}
	messages, err := eventCount(event.Params, "messages", 3)
	if err != nil {
		return record, err
	}
	if messages == 0 && state == registryLive {
		return record, errors.New("keep_owed_recipient: a live recipient is kept to owe messages, and messages is 0")
	}
	record.Fields["messages"] = messages
	sessions, err := makerExtension[LifecycleSessions](e, event.Name, "LifecycleSessions")
	if err != nil {
		return record, err
	}
	stream, err := makerExtension[MakerStream](e, event.Name, "MakerStream")
	if err != nil {
		return record, err
	}
	var holds MakerSessions
	if state == registryUnresponsive {
		if holds, err = makerExtension[MakerSessions](e, event.Name, "MakerSessions"); err != nil {
			return record, err
		}
	}
	replicas := targetReplicas(e)
	if len(replicas) == 0 {
		return record, errors.New("keep_owed_recipient: no live listener replica")
	}
	run := lifecycleRunOf(e)
	run.mu.Lock()
	n := len(run.unresponsive)
	run.mu.Unlock()
	id, err := freshSessionID(e, event.Name, "owed-"+state)
	if err != nil {
		return record, err
	}
	topic := "notifications.team.envoyload-" + id
	spec := SessionSpec{ID: id, Listener: replicas[n%len(replicas)].InstanceID, Topics: []string{topic}, Policy: AnswerPolicy{Silent: true}}
	own[id] = true
	record.Fields["session_id"], record.Fields["listener"], record.Fields["topic"] = id, spec.Listener, topic
	kept, err := silence(ctx, e, sessions, holds, event.Name, spec, topic)
	if err != nil {
		return record, err
	}
	record.Fields["registered_at"] = kept.RegisteredAt
	if holds != nil {
		record.Fields["held_at"] = kept.HeldAt
		run.mu.Lock()
		run.unresponsive = append(run.unresponsive, kept)
		run.mu.Unlock()
	}
	if messages == 0 {
		return record, nil
	}
	stored, err := sendOwed(ctx, e, sessions, stream, event.Name, kept, messages)
	for _, m := range stored {
		owed = append(owed, owedMessage{lifecycleStored: storedOf(m)})
	}
	if err != nil {
		return record, err
	}
	return record, awaitMaker(ctx, e, e.bound(), fmt.Sprintf("keep_owed_recipient: %s did not read a frame of each message owed to it", id), func() (bool, error) {
		frames := e.Sessions.Transcripts()
		framed := 0
		for i := range owed {
			for _, f := range frames {
				if f.SessionID == id && f.StreamSeq == owed[i].StreamSeq && (owed[i].FramedAt == nil || f.ReceivedAt.Before(*owed[i].FramedAt)) {
					owed[i].FramedAt = new(f.ReceivedAt)
				}
			}
			if owed[i].FramedAt != nil {
				framed++
			}
		}
		return framed == len(owed), nil
	})
}

// unresponsiveSend is one send sends_unresponsive made: its target, its idempotency key, whether
// the harness sent it as a repeat of an earlier send's key, and the listener's answer with the
// duplicate, recipient state, state and last registration it names.
type unresponsiveSend struct {
	Target         string        `json:"target"`
	IdempotencyKey string        `json:"idempotency_key"`
	Repeat         bool          `json:"repeat"`
	Duplicate      bool          `json:"duplicate"`
	RecipientState string        `json:"recipient_state"`
	State          string        `json:"state"`
	LastSeen       int64         `json:"last_seen"`
	Answer         RefusalAnswer `json:"answer"`
}

// unresponsive is whether the answer names the recipient unresponsive, or names no state for it as
// one no message reaches now (no_receiver), which the registry read unresponsive before the sends.
func (s unresponsiveSend) unresponsive() bool {
	return s.RecipientState == registryUnresponsive || s.RecipientState == "" && s.State == "no_receiver"
}

// counted is whether the listener counts the send in envoy_sends_unresponsive_total: answered 200,
// not as a duplicate of a message the stream holds, for an unresponsive recipient.
func (s unresponsiveSend) counted() bool {
	return s.Answer.Status == http.StatusOK && !s.Duplicate && s.unresponsive()
}

// makeSendsUnresponsive is the maker of sends_unresponsive: once the registry of each unresponsive
// recipient keep_owed_recipient kept reads it unresponsive, it sends sends messages to them in turn
// (POST /v1/messages/send), the last duplicates of them each under the idempotency key of an
// earlier send to the same recipient. Each answer must be 200, a duplicate exactly where it
// repeats a key, and name its recipient unresponsive, or name no state for a recipient whose
// conversation no message reaches now (no_receiver); the stream must store one message on the
// recipient's own subject for each send that is no duplicate, and the registry must still read
// each recipient unresponsive after them. The listener counts each send it stored for an
// unresponsive recipient, and neither a duplicate nor a send it did not store: the harness's value
// is the sends less their duplicates.
func makeSendsUnresponsive(ctx context.Context, e *EventContext, event ScheduledEvent) (record EventRecord, err error) {
	record = beginEvent(e, event)
	sends, reads, stored := []unresponsiveSend{}, []registryRead{}, []lifecycleStored{}
	record.Fields["sends"], record.Fields["duplicates"], record.Fields["sender"], record.Fields["targets"] = 0, 0, "", []string{}
	defer func() {
		counted := 0
		for _, s := range sends {
			if s.counted() {
				counted++
			}
		}
		record.Fields["answers"], record.Fields["registry"], record.Fields["stored"], record.Fields["counted"] = sends, reads, stored, counted
		record.Fields["feeds"] = []LifecycleFeed{countFeed(sendsUnresponsiveSeries, counted)}
		record, err = finishEvent(e, record, err)
	}()
	total, err := eventCount(event.Params, "sends", 4)
	if err != nil {
		return record, err
	}
	duplicates, err := eventCount(event.Params, "duplicates", 1)
	if err != nil {
		return record, err
	}
	if total == 0 || duplicates >= total {
		return record, fmt.Errorf("sends_unresponsive: %d duplicates among %d sends: each duplicate repeats an earlier send, so the sends must be more", duplicates, total)
	}
	record.Fields["sends"], record.Fields["duplicates"] = total, duplicates
	sessions, err := makerExtension[LifecycleSessions](e, event.Name, "LifecycleSessions")
	if err != nil {
		return record, err
	}
	stream, err := makerExtension[MakerStream](e, event.Name, "MakerStream")
	if err != nil {
		return record, err
	}
	targets, err := unresponsiveRecipients(e, event.Name)
	if err != nil {
		return record, err
	}
	ids := make([]string, len(targets))
	for i, t := range targets {
		ids[i] = t.SessionID
	}
	record.Fields["targets"] = ids
	for _, t := range targets {
		read, err := awaitRegistry(ctx, e, sessions, event.Name, t, registryUnresponsive)
		reads = append(reads, read)
		if err != nil {
			return record, err
		}
	}
	before := map[string]uint64{}
	for _, t := range targets {
		messages, err := stream.StoredFor(t.SessionID)
		if err != nil {
			return record, err
		}
		for _, m := range messages {
			before[t.SessionID] = max(before[t.SessionID], m.StreamSeq)
		}
	}
	sender := "unresponsive-sender-" + uuid.NewString()[:8]
	record.Fields["sender"] = sender
	firsts := total - duplicates
	keys := make([]string, firsts)
	want := map[string]int{}
	for i := range total {
		o, repeat := i, i >= firsts
		if repeat {
			o = (i - firsts) % firsts
		} else {
			keys[i] = strings.ReplaceAll(uuid.NewString(), "-", "")
		}
		target := targets[o%len(targets)]
		body := listenerwire.SendRequest{TargetSession: target.SessionID, MessageBody: listenerwire.MessageBody{Source: "agent", SourceSession: sender,
			Message: fmt.Sprintf("sends_unresponsive %d of %d", i+1, total), IdempotencyKey: keys[o]}}
		answer, err := sessions.ListenerRequest(ctx, target.Listener, func(listenerURL, bearer string) (*http.Request, error) {
			return lifecycleRequest(http.MethodPost, listenerURL+"/v1/messages/send", bearer, body)
		})
		answer.SessionID = target.SessionID
		send := unresponsiveSend{Target: target.SessionID, IdempotencyKey: keys[o], Repeat: repeat, Answer: answer}
		if err != nil {
			sends = append(sends, send)
			return record, fmt.Errorf("sends_unresponsive: send %d to %s at %s: %w", i+1, target.SessionID, target.Listener, err)
		}
		var sent struct {
			RecipientState string `json:"recipient_state"`
			State          string `json:"state"`
			LastSeen       int64  `json:"last_seen"`
			Duplicate      bool   `json:"duplicate"`
		}
		if answer.Status == http.StatusOK {
			if err := json.Unmarshal([]byte(answer.Body), &sent); err != nil {
				sends = append(sends, send)
				return record, fmt.Errorf("sends_unresponsive: send %d to %s answered %q: %w", i+1, target.SessionID, answer.Body, err)
			}
		}
		send.Duplicate, send.RecipientState, send.State, send.LastSeen = sent.Duplicate, sent.RecipientState, sent.State, sent.LastSeen
		sends = append(sends, send)
		switch {
		case answer.Status != http.StatusOK:
			return record, fmt.Errorf("sends_unresponsive: send %d to %s answered %d %s", i+1, target.SessionID, answer.Status, answer.Body)
		case sent.Duplicate != repeat:
			return record, fmt.Errorf("sends_unresponsive: send %d to %s answered duplicate %t, and the harness sent it as a repeat: %t", i+1, target.SessionID, sent.Duplicate, repeat)
		case send.unresponsive():
		default:
			return record, fmt.Errorf("sends_unresponsive: send %d to %s named its recipient %q (state %q), not unresponsive", i+1, target.SessionID, sent.RecipientState, sent.State)
		}
		if !repeat {
			want[target.SessionID]++
		}
	}
	for _, t := range targets {
		var got []StoredMessage
		if err := awaitEvery(ctx, e, lifecyclePoll, e.bound(), fmt.Sprintf("sends_unresponsive: the stream reader holds fewer than %d new messages for %s", want[t.SessionID], t.SessionID), func() (bool, error) {
			messages, err := stream.StoredFor(t.SessionID)
			got = slices.DeleteFunc(messages, func(m StoredMessage) bool { return m.StreamSeq <= before[t.SessionID] })
			return len(got) >= want[t.SessionID], err
		}); err != nil {
			return record, err
		}
		for _, m := range got {
			stored = append(stored, storedOf(m))
		}
		if len(got) != want[t.SessionID] {
			return record, fmt.Errorf("sends_unresponsive: the stream stored %d messages for %s, and the listener answered %d sends to it that are no duplicate", len(got), t.SessionID, want[t.SessionID])
		}
	}
	for _, t := range targets {
		read, err := readRegistry(ctx, sessions, t)
		reads = append(reads, read)
		if err != nil {
			return record, fmt.Errorf("sends_unresponsive: %w", err)
		}
		if read.State != registryUnresponsive {
			return record, fmt.Errorf("sends_unresponsive: after the sends the registry of %s reads %s %q, not unresponsive", t.Listener, t.SessionID, read.State)
		}
	}
	return record, nil
}

// makeFanoutUnresponsive is the maker of fanout_unresponsive: once the registry of each unresponsive
// recipient keep_owed_recipient kept reads it unresponsive, it stores messages messages on that
// recipient's own topic, which no other session follows, as the harness's own NATS user. The
// fan-out of each message skips the one follower past its live window, and its own consumer holds
// the message for it: the harness's value is the messages times the recipients.
func makeFanoutUnresponsive(ctx context.Context, e *EventContext, event ScheduledEvent) (record EventRecord, err error) {
	record = beginEvent(e, event)
	reads, published := []registryRead{}, []lifecycleStored{}
	record.Fields["messages"], record.Fields["followers"], record.Fields["topics"] = 0, []string{}, []string{}
	defer func() {
		record.Fields["registry"], record.Fields["published"], record.Fields["skipped"] = reads, published, len(published)
		record.Fields["feeds"] = []LifecycleFeed{countFeed(fanoutUnresponsiveSeries, len(published))}
		record, err = finishEvent(e, record, err)
	}()
	messages, err := eventCount(event.Params, "messages", 3)
	if err != nil {
		return record, err
	}
	if messages == 0 {
		return record, errors.New("fanout_unresponsive: messages is 0")
	}
	record.Fields["messages"] = messages
	sessions, err := makerExtension[LifecycleSessions](e, event.Name, "LifecycleSessions")
	if err != nil {
		return record, err
	}
	stream, err := makerExtension[MakerStream](e, event.Name, "MakerStream")
	if err != nil {
		return record, err
	}
	followers, err := unresponsiveRecipients(e, event.Name)
	if err != nil {
		return record, err
	}
	ids, topics := make([]string, len(followers)), make([]string, len(followers))
	for i, f := range followers {
		ids[i], topics[i] = f.SessionID, f.Topic
	}
	record.Fields["followers"], record.Fields["topics"] = ids, topics
	for _, f := range followers {
		read, err := awaitRegistry(ctx, e, sessions, event.Name, f, registryUnresponsive)
		reads = append(reads, read)
		if err != nil {
			return record, err
		}
	}
	for _, f := range followers {
		got, err := stream.Publish(ctx, f.Topic, messages)
		for _, m := range got {
			published = append(published, storedOf(m))
		}
		if err != nil {
			return record, fmt.Errorf("fanout_unresponsive: publish to %s: %w", f.Topic, err)
		}
		if len(got) != messages {
			return record, fmt.Errorf("fanout_unresponsive: the stream stored %d messages on %s, want %d", len(got), f.Topic, messages)
		}
	}
	return record, nil
}

// reapedSession is a session reap_sessions silenced: what silence recorded of it and, once a later
// reap_sessions saw it reaped, the registry's read that names it gone, when, and the servers'
// DELETED advisory of its consumer after its hold, nil where the tap shows none.
type reapedSession struct {
	silencedSession
	Gone            *registryRead     `json:"gone"`
	GoneAt          *time.Time        `json:"gone_at"`
	ConsumerDeleted *ConsumerAdvisory `json:"consumer_deleted"`
}

// makeReapSessions is the maker of reap_sessions. With sessions, it starts that many fresh
// direct-only sessions as the run's, at targetReplicas in turn, and holds their registrations for
// the rest of the run; no message is stored for them, so none owes anything when the reaper
// deletes it. With await, it waits, within the settle bound, until the registry reads each session
// an earlier reap_sessions of the run silenced gone, which only the reaper's delete at the gone
// horizon makes of a session the harness never stops (a run's listener build sets
// ENVOY_SESSION_GONE_HORIZON short enough for the run, and ENVOY_SESSION_REAP_INTERVAL). The
// harness's value is the sessions the awaiting events saw reaped.
func makeReapSessions(ctx context.Context, e *EventContext, event ScheduledEvent) (record EventRecord, err error) {
	record = beginEvent(e, event)
	reaped := []reapedSession{}
	count := 0
	record.Fields["await"], record.Fields["sessions"] = false, 0
	own := map[string]bool{}
	defer func() {
		record.Fields["silenced"], record.Fields["reaped"] = reaped, count
		record.Fields["feeds"] = []LifecycleFeed{countFeed(sessionsReapedSeries, count), countFeed(sessionEndsSeries, count, "how", "reaped")}
		e.evidence(&record, "registration_transcripts", e.ownRegistrations(own))
		record, err = finishEvent(e, record, err)
	}()
	await := false
	if raw, ok := event.Params["await"]; ok {
		if await, ok = raw.(bool); !ok {
			return record, fmt.Errorf("reap_sessions: await %v is not true or false", raw)
		}
	}
	_, named := event.Params["sessions"]
	switch {
	case await && named:
		return record, errors.New("reap_sessions: await names no sessions: it waits for those an earlier reap_sessions silenced")
	case !await && !named:
		return record, errors.New("reap_sessions names neither sessions to silence nor await")
	}
	record.Fields["await"] = await
	sessions, err := makerExtension[LifecycleSessions](e, event.Name, "LifecycleSessions")
	if err != nil {
		return record, err
	}
	run := lifecycleRunOf(e)
	if await {
		run.mu.Lock()
		waiting := slices.Clone(run.reaping)
		run.mu.Unlock()
		if len(waiting) == 0 {
			return record, errors.New("reap_sessions: no earlier reap_sessions of this run silenced a session that is not reaped yet")
		}
		record.Fields["sessions"] = len(waiting)
		for _, s := range waiting {
			reaped = append(reaped, reapedSession{silencedSession: s})
		}
		for i := range reaped {
			r := &reaped[i]
			read, err := awaitRegistry(ctx, e, sessions, event.Name, r.silencedSession, registryGone)
			r.Gone = &read
			if err != nil {
				return record, err
			}
			r.GoneAt = new(e.now())
			count++
			run.mu.Lock()
			run.reaping = slices.DeleteFunc(run.reaping, func(w silencedSession) bool { return w.SessionID == r.SessionID })
			run.mu.Unlock()
		}
		deletedAdvisories(e, &record, reaped)
		return record, nil
	}
	n, err := eventCount(event.Params, "sessions", 1)
	if err != nil {
		return record, err
	}
	if n == 0 {
		return record, errors.New("reap_sessions: sessions is 0")
	}
	record.Fields["sessions"] = n
	holds, err := makerExtension[MakerSessions](e, event.Name, "MakerSessions")
	if err != nil {
		return record, err
	}
	replicas := targetReplicas(e)
	if len(replicas) == 0 {
		return record, errors.New("reap_sessions: no live listener replica")
	}
	for i := range n {
		id, err := freshSessionID(e, event.Name, "reap-target")
		if err != nil {
			return record, err
		}
		spec := SessionSpec{ID: id, Listener: replicas[i%len(replicas)].InstanceID, Policy: AnswerPolicy{Silent: true}}
		own[spec.ID] = true
		silenced, err := silence(ctx, e, sessions, holds, event.Name, spec, "")
		reaped = append(reaped, reapedSession{silencedSession: silenced})
		if err != nil {
			return record, err
		}
		run.mu.Lock()
		run.reaping = append(run.reaping, silenced)
		run.mu.Unlock()
	}
	return record, nil
}

// deletedAdvisories sets each of reaped's DELETED advisory of its consumer after its hold, from
// the acknowledgement tap. A driver without MakerAcks, or a tap that fails its read, gives none,
// and the record's evidence says why.
func deletedAdvisories(e *EventContext, record *EventRecord, reaped []reapedSession) {
	acks, ok := e.Sessions.(MakerAcks)
	if !ok {
		e.evidence(record, "consumer_advisories_unread", fmt.Sprintf("the session driver %T has no MakerAcks extension", e.Sessions))
		return
	}
	obs, err := acks.Acks()
	if err != nil {
		e.evidence(record, "consumer_advisories_unread", err.Error())
		return
	}
	for i := range reaped {
		consumer := sessionConsumerNamePrefix + reaped[i].SessionID
		for _, a := range obs.Advisories {
			if a.Consumer == consumer && a.Event == AdvisoryDeleted && !a.Timestamp.Before(reaped[i].HeldAt) {
				reaped[i].ConsumerDeleted = new(a.ConsumerAdvisory)
				break
			}
		}
	}
}

// nakFrame is one frame nak_recipient's session answered nak: the message's stream sequence, the
// frame's delivery count and when the session read it.
type nakFrame struct {
	StreamSeq  uint64    `json:"stream_seq"`
	Delivered  int       `json:"delivered"`
	ReceivedAt time.Time `json:"received_at"`
}

// makeNakRecipient is the maker of nak_recipient: a fresh direct-only session at the first of
// targetReplicas answers every frame nak; messages messages are stored for it, and once it has
// answered a frame of each nak, it answers every later frame done, so the copy each nak earns
// completes its message. The relay sends that copy no sooner than its first nak delay (1 s) after
// the nak, so each message is answered nak once. The harness's value, on every path, is the frames
// the session's transcript shows answered nak; the acknowledgement tap's -NAK entries of its
// consumer are kept beside it.
func makeNakRecipient(ctx context.Context, e *EventContext, event ScheduledEvent) (record EventRecord, err error) {
	record = beginEvent(e, event)
	record.Fields["messages"], record.Fields["session_id"], record.Fields["listener"], record.Fields["stream_seqs"] = 0, "", nil, []uint64{}
	var spec SessionSpec
	defer func() {
		naks := nakTally(e, &record, spec.ID)
		record.Fields["nak_frames"], record.Fields["naks"] = naks, len(naks)
		record.Fields["feeds"] = []LifecycleFeed{countFeed(deliveryOutcomesSeries, len(naks), "outcome", "nak"), countFeed(relayRepliesSeries, len(naks), "word", "nak")}
		e.evidence(&record, "recipient_transcripts", e.ownFrames(map[string]bool{spec.ID: true}))
		record, err = finishEvent(e, record, err)
	}()
	messages, err := eventCount(event.Params, "messages", 5)
	if err != nil {
		return record, err
	}
	if messages == 0 {
		return record, errors.New("nak_recipient: messages is 0")
	}
	record.Fields["messages"] = messages
	if e.StoreMessages == nil {
		return record, errors.New("nak_recipient: no stream observer stores its messages")
	}
	replicas := targetReplicas(e)
	if len(replicas) == 0 {
		return record, errors.New("nak_recipient: no live listener replica")
	}
	id, err := freshSessionID(e, event.Name, "nak-recipient")
	if err != nil {
		return record, err
	}
	start := SessionSpec{ID: id, Listener: replicas[0].InstanceID, Policy: AnswerPolicy{NakShare: 1}}
	record.Fields["session_id"], record.Fields["listener"] = start.ID, start.Listener
	if err := e.Sessions.StartSession(ctx, start); err != nil {
		return record, err
	}
	spec = start
	e.SessionSpecs = append(e.SessionSpecs, spec)
	index := len(e.SessionSpecs) - 1
	stored, err := e.StoreMessages(ctx, []string{spec.ID}, messages)
	if err != nil {
		return record, err
	}
	seqs := make([]uint64, 0, len(stored))
	for _, m := range stored {
		seqs = append(seqs, m.Stored.StreamSeq)
	}
	record.Fields["stream_seqs"] = seqs
	if len(seqs) != messages {
		return record, fmt.Errorf("nak_recipient: the stream stored %d messages, want %d", len(seqs), messages)
	}
	answeredEach := func(word string) func() (bool, error) {
		return func() (bool, error) {
			frames := e.Sessions.Transcripts()
			for _, seq := range seqs {
				if !slices.ContainsFunc(frames, func(f FrameTranscript) bool {
					return f.SessionID == spec.ID && f.StreamSeq == seq && f.AnswerWord == word && f.AnswerErr == ""
				}) {
					return false, nil
				}
			}
			return true, nil
		}
	}
	if err := awaitMaker(ctx, e, e.bound(), fmt.Sprintf("nak_recipient: %s did not answer each message nak", spec.ID), answeredEach(bus.RelayReplyNak)); err != nil {
		return record, err
	}
	done := AnswerPolicy{DoneShare: 1}
	if err := e.Sessions.SetAnswerPolicy(spec.ID, done); err != nil {
		return record, err
	}
	e.SessionSpecs[index].Policy = done
	if err := awaitMaker(ctx, e, e.bound(), fmt.Sprintf("nak_recipient: %s did not answer the copy of each message after its nak done", spec.ID), answeredEach(bus.RelayReplyDone)); err != nil {
		return record, err
	}
	return record, nil
}

// nakTally is the frames session id's transcript shows answered nak, and sets record's done, the
// frames it answered done, and tap_naks, the acknowledgement tap's -NAK entries of its consumer,
// null where the driver has no tap or its read fails, as its evidence says. An empty id, a session
// never started, has none.
func nakTally(e *EventContext, record *EventRecord, id string) []nakFrame {
	naks, completed := []nakFrame{}, 0
	record.Fields["done"], record.Fields["tap_naks"] = 0, nil
	if id == "" {
		return naks
	}
	for _, f := range e.Sessions.Transcripts() {
		switch {
		case f.SessionID != id || f.AnswerErr != "":
		case f.AnswerWord == bus.RelayReplyNak:
			naks = append(naks, nakFrame{StreamSeq: f.StreamSeq, Delivered: f.Delivered, ReceivedAt: f.ReceivedAt})
		case f.AnswerWord == bus.RelayReplyDone:
			completed++
		}
	}
	record.Fields["done"] = completed
	acks, ok := e.Sessions.(MakerAcks)
	if !ok {
		e.evidence(record, "acknowledgement_tap_unread", fmt.Sprintf("the session driver %T has no MakerAcks extension", e.Sessions))
		return naks
	}
	obs, err := acks.Acks()
	if err != nil {
		e.evidence(record, "acknowledgement_tap_unread", err.Error())
		return naks
	}
	tapped := 0
	for _, a := range obs.SessionAcks {
		if a.SessionID == id && a.Kind == AckNegative {
			tapped++
		}
	}
	record.Fields["tap_naks"] = tapped
	return naks
}

// keptCopyPublish is one role publish of a kept-copy maker and the listener's answer: whether it
// kept the copy, why, and until when.
type keptCopyPublish struct {
	Answer     RefusalAnswer `json:"answer"`
	Kept       bool          `json:"kept"`
	KeptReason string        `json:"kept_reason"`
	KeptUntil  *time.Time    `json:"kept_until"`
}

// makeExpireKeptCopies is the maker of expire_kept_copies: copies copies kept for a role nobody
// holds expire at the end of their keep window, each with a dead letter to its sender.
func makeExpireKeptCopies(ctx context.Context, e *EventContext, event ScheduledEvent) (record EventRecord, err error) {
	return makeKeptCopies(ctx, e, event, true)
}

// makeDeadLetters is the maker of dead_letters: letters copies kept for a role nobody holds, each
// asking for a delivery mode, end with a dead letter to their sender when a claimant that
// advertises no mode takes the role inside their window.
func makeDeadLetters(ctx context.Context, e *EventContext, event ScheduledEvent) (record EventRecord, err error) {
	return makeKeptCopies(ctx, e, event, false)
}

// makeKeptCopies makes expire_kept_copies (expire) or dead_letters. A fresh direct-only sender
// that answers every frame done starts at the first of targetReplicas, and publishes the event's
// copies to a fresh role nobody holds, each of which the listener must keep (202, kept); the
// copies of dead_letters carry a payload asking for deadLetterMode. expire_kept_copies then waits
// until the latest copy's window has ended, which a run whose listener keeps a copy longer than
// the settle bound fails at once, naming the build's roleKeepWindowBuild; dead_letters waits for
// nothing. A fresh claimant, which advertises no delivery mode, then takes the role, and the walk
// of its claim ends each copy: past its window with an expiry under kept_hour and a dead letter, or
// inside it, refused for its mode, with a dead letter alone. The harness's value of the expiries is
// the copies it saw kept whose window had ended when it sent the claim, and of the dead letters the
// messages the stream reader holds on the sender's own subject, which receives nothing else.
func makeKeptCopies(ctx context.Context, e *EventContext, event ScheduledEvent, expire bool) (record EventRecord, err error) {
	record = beginEvent(e, event)
	param, prefix := "letters", "dead-letter"
	if expire {
		param, prefix = "copies", "expiry"
	}
	publishes, letters := []keptCopyPublish{}, []lifecycleStored{}
	var claimed time.Time
	record.Fields[param], record.Fields["role"], record.Fields["listener"], record.Fields["sender"], record.Fields["claimant"] = 0, "", nil, "", ""
	record.Fields["claimed_at"] = nil
	own := map[string]bool{}
	defer func() {
		record.Fields["publishes"], record.Fields["dead_letter_messages"], record.Fields["dead_letters"] = publishes, letters, len(letters)
		feeds := []LifecycleFeed{countFeed(deliveryOutcomesSeries, len(letters), "outcome", "dead_letter"), countFeed(roleDeadLettersSeries, len(letters), "result", "stored")}
		if expire {
			expired := 0
			for _, p := range publishes {
				if !claimed.IsZero() && p.Kept && p.KeptUntil != nil && !claimed.Before(*p.KeptUntil) {
					expired++
				}
			}
			record.Fields["expired"] = expired
			feeds = append(feeds, countFeed(deliveryOutcomesSeries, expired, "outcome", "expired"), countFeed(deliveryExpiriesSeries, expired, "reason", "kept_hour"),
				countFeed(roleKeptExpiredSeries, expired, "kept_by", "listener", "stale", "false"))
		}
		record.Fields["feeds"] = feeds
		e.evidence(&record, "recipient_transcripts", e.ownFrames(own))
		record, err = finishEvent(e, record, err)
	}()
	if !expire {
		record.Fields["mode"] = deadLetterMode
	}
	count, err := eventCount(event.Params, param, 3)
	if err != nil {
		return record, err
	}
	if count == 0 {
		return record, fmt.Errorf("%s: %s is 0", event.Name, param)
	}
	record.Fields[param] = count
	sessions, err := makerExtension[LifecycleSessions](e, event.Name, "LifecycleSessions")
	if err != nil {
		return record, err
	}
	stream, err := makerExtension[MakerStream](e, event.Name, "MakerStream")
	if err != nil {
		return record, err
	}
	replicas := targetReplicas(e)
	if len(replicas) == 0 {
		return record, fmt.Errorf("%s: no live listener replica", event.Name)
	}
	listener := replicas[0].InstanceID
	start := func(id string) error {
		spec := SessionSpec{ID: id, Listener: listener, Policy: AnswerPolicy{DoneShare: 1}}
		own[id] = true
		if err := e.Sessions.StartSession(ctx, spec); err != nil {
			return err
		}
		e.SessionSpecs = append(e.SessionSpecs, spec)
		return nil
	}
	sender, err := freshSessionID(e, event.Name, prefix+"-sender")
	if err != nil {
		return record, err
	}
	role := "envoyload-" + prefix + "-" + uuid.NewString()[:8]
	record.Fields["listener"], record.Fields["sender"], record.Fields["role"] = listener, sender, role
	if err := start(sender); err != nil {
		return record, err
	}
	var payload *string
	if !expire {
		payload = new(`{"delivery":{"mode":"` + deadLetterMode + `"}}`)
	}
	var first, last time.Time
	for i := range count {
		body := listenerwire.PublishRequest{Topic: contracts.RoleTopicPrefix + role, MessageBody: listenerwire.MessageBody{Source: "agent", SourceSession: sender,
			Message: fmt.Sprintf("%s copy %d of %d", event.Name, i+1, count), Payload: payload}}
		answer, err := sessions.ListenerRequest(ctx, listener, func(listenerURL, bearer string) (*http.Request, error) {
			return lifecycleRequest(http.MethodPost, listenerURL+"/v1/messages/publish", bearer, body)
		})
		publish := keptCopyPublish{Answer: answer}
		if err != nil {
			publishes = append(publishes, publish)
			return record, fmt.Errorf("%s: publish copy %d to %s at %s: %w", event.Name, i+1, role, listener, err)
		}
		var kept struct {
			Kept       bool   `json:"kept"`
			KeptReason string `json:"kept_reason"`
			KeptUntil  int64  `json:"kept_until"`
		}
		_ = json.Unmarshal([]byte(answer.Body), &kept)
		publish.Kept, publish.KeptReason = kept.Kept, kept.KeptReason
		if kept.KeptUntil > 0 {
			publish.KeptUntil = new(time.UnixMilli(kept.KeptUntil).UTC())
		}
		publishes = append(publishes, publish)
		if answer.Status != http.StatusAccepted || !kept.Kept || publish.KeptUntil == nil {
			return record, fmt.Errorf("%s: the publish of copy %d to %s answered %d %s, not a copy kept with its window's end", event.Name, i+1, role, answer.Status, answer.Body)
		}
		if first.IsZero() || publish.KeptUntil.Before(first) {
			first = *publish.KeptUntil
		}
		if publish.KeptUntil.After(last) {
			last = *publish.KeptUntil
		}
	}
	if expire {
		wait := last.Sub(e.now()) + keptWindowMargin
		if wait > e.bound() {
			return record, fmt.Errorf("expire_kept_copies: the listener keeps the copies until %s, %s from now and past the settle bound %s: the run's listener build sets no short keep window (flags.roleKeepWindowBuild)", last.Format(time.RFC3339), wait, e.bound())
		}
		if err := e.sleep(ctx, wait); err != nil {
			return record, err
		}
	}
	claimant, err := freshSessionID(e, event.Name, prefix+"-claimant")
	if err != nil {
		return record, err
	}
	record.Fields["claimant"] = claimant
	if err := start(claimant); err != nil {
		return record, err
	}
	sent := e.now()
	if err := sessions.ClaimRole(ctx, claimant, role); err != nil {
		return record, fmt.Errorf("%s: %s claim %s: %w", event.Name, claimant, role, err)
	}
	claimed = sent
	record.Fields["claimed_at"] = claimed
	if answered := e.now(); !expire && !answered.Before(first) {
		return record, fmt.Errorf("dead_letters: the claim of %s was answered at %s, once the window of its first copy had ended at %s: its copies expire rather than meet the claimant's delivery modes", role, answered.Format(time.RFC3339), first.Format(time.RFC3339))
	}
	var got []StoredMessage
	if err := awaitEvery(ctx, e, lifecyclePoll, e.bound(), fmt.Sprintf("%s: the stream reader holds fewer than %d dead letters for %s", event.Name, count, sender), func() (bool, error) {
		var err error
		got, err = stream.StoredFor(sender)
		return len(got) >= count, err
	}); err != nil {
		for _, m := range got {
			letters = append(letters, storedOf(m))
		}
		return record, err
	}
	for _, m := range got {
		letters = append(letters, storedOf(m))
	}
	if len(got) != count {
		return record, fmt.Errorf("%s: the stream holds %d messages for %s, whose %d copies each owe it one dead letter", event.Name, len(got), sender, count)
	}
	return record, nil
}
