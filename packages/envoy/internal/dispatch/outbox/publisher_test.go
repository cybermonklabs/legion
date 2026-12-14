package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// answered is a channel already holding err, the outcome of a test publisher that answers each
// publish before it returns: the outbox reads such an answer the moment it sends, as it reads one
// a bus.Client.WindowUntil window's PublishAsync decides before anything is sent.
func answered(err error) <-chan error {
	answer := make(chan error, 1)
	answer <- err
	return answer
}

// publishOnly completes Publisher and bus.Sender for a test publisher the outbox only publishes
// through: a Request answers that it is not served, and the publisher is always connected, so its
// connection never changes. A test publisher that takes role forwards serves Request itself.
type publishOnly struct{}

func (publishOnly) Request(subject string, _ contracts.Envelope, _ bus.RequestOptions) <-chan error {
	return answered(fmt.Errorf("test publisher serves no Request (to %q)", subject))
}

func (publishOnly) PublishStoredAsync(subject string, _ contracts.Envelope, _ string) <-chan error {
	return answered(fmt.Errorf("test publisher serves no stored publish (to %q)", subject))
}

func (publishOnly) Probe(time.Duration) error { return nil }

func (publishOnly) Connected() bool { return true }

func (publishOnly) ConnectionChanged() <-chan struct{} { return nil }

// deadlineWindow is the window of a stand-in publisher, as a bus window with no window clock is.
// passed compares the deadline with the default hold clock. That is right for the two kinds of
// row that send through one: a row that runs its hold on the default clock (Outbox.holdClock
// unset), whose deadline is on that clock, and a row that sends under a stub fence and runs no
// hold (unfenced, fenceAfterFirstSend and their kin), whose fixed deadline, passedDeadline or
// openDeadline, is passed or open on any clock that reads the present. Tests that send under a
// fake hold use a bus.Client with its window clock set to the hold's clock.
type deadlineWindow struct {
	bus.Sender
	deadline func() time.Time
}

func (w deadlineWindow) passed() bool {
	return w.deadline != nil && !defaultHoldClock().Now().Before(w.deadline())
}

// defaultHoldClock is the clock an outbox's publisher hold runs on when no test sets
// Outbox.holdClock, read through holdTime as the outbox reads its own hold's deadline.
func defaultHoldClock() clock.Clock { return (&Outbox{}).holdTime() }

func (w deadlineWindow) PublishAsync(item contracts.Envelope) <-chan error {
	if w.passed() {
		return answered(fmt.Errorf("test window: %w", bus.ErrWindowDeadline))
	}
	return w.Sender.PublishAsync(item)
}

func (w deadlineWindow) Request(subject string, item contracts.Envelope, opts bus.RequestOptions) <-chan error {
	if w.passed() {
		return answered(fmt.Errorf("test window: %w", bus.ErrWindowDeadline))
	}
	return w.Sender.Request(subject, item, opts)
}

func (w deadlineWindow) PublishStoredAsync(subject string, item contracts.Envelope, msgID string) <-chan error {
	if w.passed() {
		return answered(fmt.Errorf("test window: %w", bus.ErrWindowDeadline))
	}
	return w.Sender.PublishStoredAsync(subject, item, msgID)
}

// fixtureTime dates test data that does not need a live clock.
var fixtureTime = time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)

// Stub fences switch between these two deadlines without waiting for time to pass.
var (
	passedDeadline = time.Unix(0, 0).UTC()
	openDeadline   = time.Date(9999, time.December, 31, 0, 0, 0, 0, time.UTC)
)

// unfenced is a publisher hold whose deadline never comes, for a test that scans without one. The
// record's back-offs need the hold's row too (recordBatch): holding gives an outbox one.
type unfenced struct{}

func (unfenced) Deadline() time.Time { return openDeadline }

// errMentionPending is what publish returns when the event's destinations held a copy back for a
// mention still being sent - a mentioned session's own (destinations.leftToMention), or a role
// route's copy waiting for the mention its key comes from (resolveRoleHolders) - and nothing
// else kept the event from finishing: the batch blocks such an event for mentionPendingDelay
// (settleEvent).
var errMentionPending = errors.New("a mention's delivery is still undecided")

// publish sends event to each of its destinations not in delivered, as a batch of that one event
// would, one at a time - a role route forwarded to its holder as deps resolves it - and returns
// every failure, each named by its destination, or errMentionPending when there is none and a
// mentioned session's copy was held back.
func publish(ctx context.Context, deps Deps, event model.Event, slug string, routing routing, delivered map[string]struct{}) error {
	if event.IssueKey == nil && event.ArtifactID == nil && event.Project == "" {
		return nil
	}
	item, err := envelope(event, slug)
	if err != nil {
		return err
	}
	single := &batchEvent{
		pendingEvent: pendingEvent{event: event, slug: slug, routing: routing},
		item:         item,
		delivered:    delivered,
	}
	want := newWanted()
	_, _ = eventDestinations(ctx, deps, single, want)
	found, err := loadLookups(ctx, deps.Store.Pool, want)
	if err != nil {
		return err
	}
	// As a batch does before it reads any destination, and the roles it resolved there are the
	// ones its own role routes read (resolveDestinations, resolveRoleHolders).
	resolvedRoles := resolveUnpinnedRoleMentions(ctx, deps, found.readings()...)
	hearingFor(deps, []*batchEvent{single}, found).hear(ctx)
	to, resolveErr := eventDestinations(ctx, deps, single, found)
	single.destinationsOf, single.mentionPending = to.list, to.mentionPending
	resolveRoleHolders(ctx, deps, []*batchEvent{single}, resolvedRoles)
	sender := deps.Publisher.WindowUntil(nil)
	var failures []error
	for _, dest := range single.destinationsOf {
		if _, ok := delivered[dest.subject]; ok {
			continue
		}
		if dest.waiting {
			// A role copy waiting on a mention sends nothing this read, as a batch's own plan
			// sends nothing for it (destination.waiting, planChains); it holds its key there,
			// which one event has nothing to hold.
			continue
		}
		routed := item
		routed.Topic = dest.subject
		if dest.dedupeKey != "" {
			routed.DedupeKey = dest.dedupeKey
		}
		var answer <-chan error
		switch {
		case dest.forward == nil:
			answer = sender.PublishAsync(routed)
		case dest.forward.skip != "":
			continue
		case dest.forward.err != nil:
			answer = failedAnswer(dest.forward.err)
		default:
			answer = dest.forward.send(ctx, deps, sender, routed, newKeptHandovers())
		}
		answerErr, err := testwait.ReceiveInHelper("publish", "the answer to "+dest.subject, answer)
		if err != nil {
			return err
		}
		if err := answerErr; err != nil && !errors.Is(err, bus.ErrRefused) {
			failures = append(failures, fmt.Errorf("%s %q: %w", dest.label, dest.id, err))
		}
	}
	if err := errors.Join(append(failures, resolveErr)...); err != nil {
		return err
	}
	if single.mentionPending {
		return errMentionPending
	}
	return nil
}

// routeTopics runs add, one of an event's route rules, over event with the followers and authors
// it asks for read as a batch reads them, and returns the subjects it added. The event's issue
// has no route and no claimant here (routing), as none of these events' issues is claimed.
func routeTopics(t *testing.T, database *store.Store, event model.Event, add func(model.Event, routing, lookup, *destinations) error) []string {
	t.Helper()
	want := newWanted()
	_ = add(event, routing{}, want, &destinations{seen: map[string]struct{}{}})
	found, err := loadLookups(context.Background(), database.Pool, want)
	if err != nil {
		t.Fatalf("read the lookups: %v", err)
	}
	d := &destinations{seen: map[string]struct{}{}}
	if err := add(event, routing{}, found, d); err != nil {
		t.Fatalf("add the routes: %v", err)
	}
	topics := []string{}
	for _, dest := range d.list {
		topics = append(topics, dest.subject)
	}
	return topics
}

type recordingPublisher struct {
	publishOnly
	mu          sync.Mutex
	items       []contracts.Envelope
	failures    int
	failTopic   string
	failSummary string
	attempt     chan struct{}
}

func (p *recordingPublisher) Publish(item contracts.Envelope) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.failures > 0 || item.Topic == p.failTopic || (p.failSummary != "" && item.PayloadSummary == p.failSummary) {
		if p.failures > 0 {
			p.failures--
		}
		select {
		case p.attempt <- struct{}{}:
		default:
		}
		return errors.New("publisher unavailable")
	}
	p.items = append(p.items, item)
	return nil
}

func (p *recordingPublisher) WindowUntil(deadline func() time.Time) bus.Sender {
	return deadlineWindow{Sender: p, deadline: deadline}
}

// PublishAsync answers a topic the stream does not capture as a window does (bus.ErrNotCaptured),
// so a role route the outbox published to its role topic, rather than forwarding it, fails here.
func (p *recordingPublisher) PublishAsync(item contracts.Envelope) <-chan error {
	if !bus.StreamCaptures(item.Topic) {
		return answered(fmt.Errorf("%w: %q", bus.ErrNotCaptured, item.Topic))
	}
	return answered(p.Publish(item))
}

// Request takes a role forward to roleHolder's subject under the forward's dedupe key as the
// stream's acknowledgement of the copy it stored answers it, recording the envelope, whose topic
// is still the role's.
func (p *recordingPublisher) Request(subject string, item contracts.Envelope, _ bus.RequestOptions) <-chan error {
	if subject != contracts.LegacyAgentSubject(roleHolder) || !strings.HasPrefix(item.DedupeKey, contracts.RoleForwardDedupePrefix) {
		return answered(fmt.Errorf("a Request to %q with dedupe key %q is no role forward to %s", subject, item.DedupeKey, roleHolder))
	}
	return answered(p.Publish(item))
}

func (p *recordingPublisher) all() []contracts.Envelope {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]contracts.Envelope(nil), p.items...)
}

func (p *recordingPublisher) setFailTopic(topic string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.failTopic = topic
}

type blockingFailPublisher struct {
	publishOnly
	started chan struct{}
	release chan struct{}
	calls   atomic.Int64
}

func (p *blockingFailPublisher) Publish(contracts.Envelope) error {
	if p.calls.Add(1) == 1 {
		close(p.started)
		<-p.release
	}
	return errors.New("publisher unavailable")
}

func (p *blockingFailPublisher) WindowUntil(deadline func() time.Time) bus.Sender {
	return deadlineWindow{Sender: p, deadline: deadline}
}

func (p *blockingFailPublisher) PublishAsync(item contracts.Envelope) <-chan error {
	return answered(p.Publish(item))
}

func (p *blockingFailPublisher) Request(_ string, item contracts.Envelope, _ bus.RequestOptions) <-chan error {
	return answered(p.Publish(item))
}

func TestRunPublishesAskAnswerEnvelope(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	askID := seedAsk(t, database, "T-1", model.Actor{Kind: "session", ID: "session-asker"}, "Should the dispatcher publish this answer?")
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"),
		Type:     "ask.answered",
		Actor:    model.Actor{Kind: "user", ID: "alice"},
		Payload: model.Ask{
			ID:       askID,
			IssueKey: new("T-1"),
			Question: "Should the dispatcher publish this answer?",
			Urgency:  "blocking",
			State:    "answered",
			Answer:   &model.AskAnswer{User: "alice", Selected: []string{"Keep the limits"}, Text: new("No, agents are stuffing too much text into asks.")},
		},
	})
	publisher := &recordingPublisher{}
	stop := run(t, database, publisher, broker)
	defer stop()

	// The issue topic and, because the asker follows its own ask, the asker's own topic.
	waitFor(t, "ask answer publication", func() bool {
		return len(publisher.all()) == 3 && publishedAt(t, database, event.ID) != nil
	})
	if asker := publisher.all()[1]; asker.Topic != "notifications.agent.session-asker" || asker.InReplyTo != askID || asker.Urgency != "" {
		t.Fatalf("asker route = (%q, %q, urgency %q), want no urgency", asker.Topic, asker.InReplyTo, asker.Urgency)
	}
	item := publisher.all()[0]
	if item.EventID != fmt.Sprintf("dispatch-%d", event.ID) || item.SourceEventID != fmt.Sprint(event.ID) {
		t.Fatalf("event identity = (%q, %q)", item.EventID, item.SourceEventID)
	}
	if item.Source != "dispatch" || item.Topic != "notifications.dispatch.issue.T-1.ask.answered" {
		t.Fatalf("source/topic = (%q, %q)", item.Source, item.Topic)
	}
	// The ask's own urgency is for the person it asks, so the answer goes at the default.
	if item.InReplyTo != askID || item.Urgency != "" {
		t.Fatalf("answer metadata = (%q, %q), want no urgency", item.InReplyTo, item.Urgency)
	}
	var payload model.Event
	if err := json.Unmarshal([]byte(item.Payload), &payload); err != nil {
		t.Fatalf("decode event payload: %v", err)
	}
	if payload.ID != event.ID || payload.Seq != event.Seq || payload.Type != event.Type || payload.Actor != event.Actor {
		t.Fatalf("payload event = %#v, want id=%d seq=%d type=%q actor=%#v", payload, event.ID, event.Seq, event.Type, event.Actor)
	}
	if item.PayloadSummary != "T-1 ask answered: Keep the limits - No, agents are stuffing too much text into asks." {
		t.Fatalf("payload summary = %q", item.PayloadSummary)
	}
	if err := item.Validate(); err != nil {
		t.Fatalf("published envelope does not validate: %v", err)
	}
}

// urgencyCheck is one event of an urgency test and the urgency every copy of it must carry ("" for
// the default). topics, where set, are the topics its copies must reach and no other; reaches are
// topics its copies must reach among any others, for an event whose type the test reads from the
// contract's list (dispatchEventTypes) and whose every route it does not name.
type urgencyCheck struct {
	event   model.Event
	urgency string
	topics  []string
	reaches []string
}

// checkUrgencies runs the outbox over the checks' events, which an issue's owner chain publishes in
// order, and fails unless each event's copies reached exactly its topics, or its reaches among
// others, each copy at its urgency. It returns every copy the outbox sent.
func checkUrgencies(t *testing.T, database *store.Store, broker *events.Broker, checks []urgencyCheck) []contracts.Envelope {
	t.Helper()
	publisher := &recordingPublisher{}
	stop := run(t, database, publisher, broker)
	defer stop()
	waitFor(t, "every event published", func() bool {
		for _, check := range checks {
			if publishedAt(t, database, check.event.ID) == nil {
				return false
			}
		}
		return true
	})
	items := publisher.all()
	copies := map[string][]contracts.Envelope{}
	for _, item := range items {
		copies[item.SourceEventID] = append(copies[item.SourceEventID], item)
	}
	for _, check := range checks {
		var topics []string
		for _, item := range copies[fmt.Sprint(check.event.ID)] {
			topics = append(topics, item.Topic)
			if item.Urgency != check.urgency {
				t.Errorf("%s by %s reached %s at urgency %q, want %q", check.event.Type, check.event.Actor.ID, item.Topic, item.Urgency, check.urgency)
			}
		}
		slices.Sort(topics)
		if check.topics != nil {
			if want := slices.Sorted(slices.Values(check.topics)); !slices.Equal(topics, want) {
				t.Errorf("%s by %s reached %v, want %v", check.event.Type, check.event.Actor.ID, topics, want)
			}
		}
		for _, topic := range check.reaches {
			if !slices.Contains(topics, topic) {
				t.Errorf("%s by %s reached %v, not %s", check.event.Type, check.event.Actor.ID, topics, topic)
			}
		}
	}
	return items
}

// lowByR5 is R5 of dispatch://INFRA-3686 in the test's own words: Dispatch sends an event of
// eventType whose actor is the Legion daemon's session at urgency low, apart from an ask.* event, an
// issue.released and an issue.closed, which go at the default. The tests hold the outbox's rule
// (daemonEventGoesLow) to it for every type of the contract, so a type the rule sends at the
// default by mistake fails them by name.
func lowByR5(eventType string) bool {
	return !strings.HasPrefix(eventType, "ask.") && eventType != "issue.released" && eventType != "issue.closed"
}

// The Legion daemon's session (legion-daemon:<PROJECT>) tells each role that must act on an
// issue's change through a text of its own, so Dispatch sends an event of that session's at urgency
// low to every destination it reaches: an issue.updated, a child.status and a message.created, the
// child.status forwarded to the issue's role route among them. The same events by a person or by
// another session go at the default, to the route where they notify. An issue.released by the
// daemon's session goes at the default to every destination, the copy to the session that lost
// the claim among them, and so does an issue.closed by it (daemonEventGoesLow).
//
// Then every event type of the contract's DispatchEvent union (dispatchEventTypes), so that a type
// added there is held to R5 with no edit here (lowByR5): an event of each type by the daemon's
// session, by another session and by a person, built on the issue as the events above are, reaches
// both of its issue's subjects, and each of its copies carries low where the daemon's session
// wrote it and R5 sends that type at low, and the default everywhere else. Its payload names an
// ask session-asker follows and a comment, as an ask's event and a comment in that ask's thread
// name them (addFollowerRoutes), and the claim session-one held, as a claim's change names it
// (addPreviousClaimant), so each type that a rule of the outbox takes to a session's own topic is
// sent there too; an ask.* event carries the ask itself, as the broker requires of ask.opened. The
// daemon's events of every type reach the role route, the session that lost a claim and the ask's
// asker among them. No type is skipped: the outbox sends every event of an owner to that owner's
// topic whatever its type (eventDestinations), so each type built on the issue has a route, and the
// rule reads the event's actor and type alone.
func TestAnEventOfTheDaemonsSessionGoesAtLow(t *testing.T) {
	database := storetest.Open(t)
	broker := events.NewBroker()
	const role = "legion-architect-t1"
	seedIssue(t, database, "T-1", new("role:"+role))
	daemon := model.Actor{Kind: "session", ID: model.LegionDaemonSessionPrefix + "TT"}
	person := model.Actor{Kind: "user", ID: "alice"}
	other := model.Actor{Kind: "session", ID: "session-other"}
	// Each event reaches both of its issue's subjects, the project-keyed one at the urgency the
	// key-only one carries.
	issueTopics := func(eventType string) []string {
		return []string{contracts.LegacyDispatchIssueSubject("T-1", eventType), contracts.DispatchIssueSubject("TT", "T-1", eventType)}
	}
	roleTopic := contracts.RoleTopicPrefix + role
	appendIssueEvent := func(eventType string, actor model.Actor, payload any) model.Event {
		return appendEvent(t, database, broker, model.Event{IssueKey: new("T-1"), Type: eventType, Actor: actor, Payload: payload})
	}
	previousClaim := map[string]any{
		"actor": map[string]any{"kind": "session", "id": "session-one"},
		"at":    "2026-11-18T05:00:00Z",
	}
	var checks []urgencyCheck
	for _, actor := range []model.Actor{daemon, person, other} {
		urgency := ""
		if actor.ID == daemon.ID {
			urgency = "low"
		}
		// Only a person's issue.updated and message.created notify, so only theirs reach the route;
		// a child.status reaches it whoever acts (events.Broker.Notify).
		notified := func(eventType string) []string {
			if actor.Kind == "user" {
				return append(issueTopics(eventType), roleTopic)
			}
			return issueTopics(eventType)
		}
		checks = append(checks,
			urgencyCheck{
				event:   appendIssueEvent("issue.updated", actor, map[string]any{"title": "A new title"}),
				urgency: urgency, topics: notified("issue.updated"),
			},
			urgencyCheck{
				event:   appendIssueEvent("child.status", actor, map[string]any{"child": "T-2", "status": "done"}),
				urgency: urgency, topics: append(issueTopics("child.status"), roleTopic),
			},
			urgencyCheck{
				event: appendIssueEvent("message.created", actor, model.MessageEventPayload{
					Message: model.Message{ID: "message-" + actor.ID, IssueKey: new("T-1"), Body: "The phase moved."},
				}),
				urgency: urgency, topics: notified("message.created"),
			},
		)
	}
	released := appendIssueEvent("issue.released", daemon, map[string]any{"reason": "released", "previous_claim": previousClaim})
	closed := appendIssueEvent("issue.closed", daemon, map[string]any{"status": "done"})
	checks = append(checks,
		urgencyCheck{event: released, topics: append(issueTopics("issue.released"), contracts.LegacyAgentSubject("session-one"))},
		urgencyCheck{event: closed, topics: issueTopics("issue.closed")},
	)

	asker := model.Actor{Kind: "session", ID: "session-asker"}
	askID := seedAsk(t, database, "T-1", asker, "Which region goes first?")
	ask := model.AskEventPayload{Ask: model.Ask{ID: askID, IssueKey: new("T-1"), Question: "Which region goes first?"}}
	payload := map[string]any{
		"id":             seedComment(t, database, "T-1", person, "East first.", nil),
		"ask_id":         askID,
		"previous_claim": previousClaim,
	}
	daemonsEvents := map[string]bool{}
	for _, eventType := range dispatchEventTypes(t) {
		// A message.withdrawn is for Dispatch's own readers: the broker settles it as it appends it,
		// with no destination (events.Broker's insert sets its published_at), so the outbox never
		// publishes it and no reader's urgency applies.
		if eventType == "message.withdrawn" {
			continue
		}
		var carried any = payload
		if strings.HasPrefix(eventType, "ask.") {
			carried = ask
		}
		for _, actor := range []model.Actor{daemon, person, other} {
			urgency := ""
			if actor.ID == daemon.ID && lowByR5(eventType) {
				urgency = "low"
			}
			event := appendIssueEvent(eventType, actor, carried)
			if actor.ID == daemon.ID {
				daemonsEvents[fmt.Sprint(event.ID)] = true
			}
			checks = append(checks, urgencyCheck{event: event, urgency: urgency, reaches: issueTopics(eventType)})
		}
	}
	reached := map[string]bool{}
	for _, item := range checkUrgencies(t, database, broker, checks) {
		if daemonsEvents[item.SourceEventID] {
			reached[item.Topic] = true
		}
	}
	for _, topic := range []string{roleTopic, contracts.LegacyAgentSubject("session-one"), contracts.LegacyAgentSubject(asker.ID)} {
		if !reached[topic] {
			t.Errorf("no event of the daemon's session of the contract's types reached %s, so no copy on that route was held to R5", topic)
		}
	}
}

// An ask's own urgency is for the person it asks, so no ask.* event carries it: an ask asked at
// urgency low and answered by a person reaches both of the issue's subjects and the asker at the
// default, while each copy carries the ask with its own urgency in the event's payload. An
// ask.resolved by the Legion daemon's session goes at the default too, since every ask.* event
// does (daemonEventGoesLow). So does every ask.* type of the contract's DispatchEvent union
// (dispatchEventTypes), by a person and by the daemon's session, each carrying the ask at its own
// low, and each actor's events reach the asker among them.
func TestAnAskEventGoesAtTheDefaultUrgency(t *testing.T) {
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	asker := model.Actor{Kind: "session", ID: "session-asker"}
	person := model.Actor{Kind: "user", ID: "alice"}
	daemon := model.Actor{Kind: "session", ID: model.LegionDaemonSessionPrefix + "TT"}
	askID := seedAsk(t, database, "T-1", asker, "Which region goes first?")
	if _, err := database.Pool.Exec(context.Background(), `update asks set urgency = 'low' where id = $1`, askID); err != nil {
		t.Fatalf("ask %s at urgency low: %v", askID, err)
	}
	ask := model.Ask{ID: askID, IssueKey: new("T-1"), Question: "Which region goes first?", Urgency: "low"}
	answeredAsk := ask
	answeredAsk.State = "answered"
	answeredAsk.Answer = &model.AskAnswer{User: "alice", Selected: []string{"East"}}
	answered := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "ask.answered", Actor: person, Payload: answeredAsk,
	})
	resolvedAsk := ask
	resolvedAsk.State = "resolved"
	resolved := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "ask.resolved", Actor: daemon, Payload: resolvedAsk,
	})
	askerTopic := contracts.LegacyAgentSubject(asker.ID)
	issueTopics := func(eventType string) []string {
		return []string{contracts.LegacyDispatchIssueSubject("T-1", eventType), contracts.DispatchIssueSubject("TT", "T-1", eventType)}
	}
	checks := []urgencyCheck{
		{event: answered, topics: append(issueTopics("ask.answered"), askerTopic)},
		{event: resolved, topics: append(issueTopics("ask.resolved"), askerTopic)},
	}
	actorOf := map[string]string{}
	for _, eventType := range dispatchEventTypes(t) {
		if !strings.HasPrefix(eventType, "ask.") {
			continue
		}
		for _, actor := range []model.Actor{person, daemon} {
			event := appendEvent(t, database, broker, model.Event{
				IssueKey: new("T-1"), Type: eventType, Actor: actor, Payload: model.AskEventPayload{Ask: ask},
			})
			actorOf[fmt.Sprint(event.ID)] = actor.ID
			checks = append(checks, urgencyCheck{event: event, reaches: issueTopics(eventType)})
		}
	}
	reachedTheAsker := map[string]bool{}
	for _, item := range checkUrgencies(t, database, broker, checks) {
		var event struct {
			Payload struct {
				Urgency string `json:"urgency"`
			} `json:"payload"`
		}
		if err := json.Unmarshal([]byte(item.Payload), &event); err != nil {
			t.Fatalf("decode the payload of the copy to %s: %v", item.Topic, err)
		}
		if event.Payload.Urgency != "low" {
			t.Fatalf("the copy to %s carries the ask at urgency %q, want the ask's own low", item.Topic, event.Payload.Urgency)
		}
		if actor, ranged := actorOf[item.SourceEventID]; ranged && item.Topic == askerTopic {
			reachedTheAsker[actor] = true
		}
	}
	for _, actor := range []model.Actor{person, daemon} {
		if !reachedTheAsker[actor.ID] {
			t.Errorf("no ask.* event of the contract's types by %s reached the asker, so no copy to a session of it was held to the default", actor.ID)
		}
	}
}

// TestRunPublishesTheDeployedEventOnTheIssueSubject: issue.deployed, which the delivery timeline
// appends with a system actor (delivery.RecordDeployedEvents), is quiet (Notify false) and still
// publishes on the issue's own subject, notifications.dispatch.issue.<KEY>.issue.deployed, as
// every issue event does: the Legion daemon's intake reads it there. The issue's route is not a
// destination, since nobody is woken by it.
func TestRunPublishesTheDeployedEventOnTheIssueSubject(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	route := "role:legion-controller-x"
	seedIssue(t, database, "T-1", &route)
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"),
		Type:     "issue.deployed",
		Actor:    model.Actor{Kind: "system", ID: "delivery-timeline"},
		Payload: map[string]any{
			"repo": "acme/widgets", "number": 501, "run_id": 900, "completed_at": "2024-01-01T02:10:00Z",
		},
	})
	if event.Notify {
		t.Fatal("issue.deployed by the system actor must not notify")
	}
	publisher := &recordingPublisher{}
	stop := run(t, database, publisher, broker)
	defer stop()

	waitFor(t, "issue.deployed publication", func() bool {
		return publishedAt(t, database, event.ID) != nil
	})
	items := publisher.all()
	if len(items) != 2 {
		t.Fatalf("published %d envelopes, want only the two issue subjects: %#v", len(items), items)
	}
	item := items[0]
	if item.Source != "dispatch" || item.Topic != "notifications.dispatch.issue.T-1.issue.deployed" {
		t.Fatalf("source/topic = (%q, %q), want dispatch on notifications.dispatch.issue.T-1.issue.deployed", item.Source, item.Topic)
	}
	if item.PayloadSummary != "T-1 issue deployed" {
		t.Fatalf("payload summary = %q", item.PayloadSummary)
	}
	if err := item.Validate(); err != nil {
		t.Fatalf("published envelope does not validate: %v", err)
	}
	var payload struct {
		model.Event
		Payload struct {
			Repo        string `json:"repo"`
			Number      int    `json:"number"`
			RunID       int64  `json:"run_id"`
			CompletedAt string `json:"completed_at"`
		} `json:"payload"`
	}
	if err := json.Unmarshal([]byte(item.Payload), &payload); err != nil {
		t.Fatalf("decode event payload: %v", err)
	}
	if payload.ID != event.ID || payload.Seq != event.Seq || payload.Type != "issue.deployed" || payload.Actor != event.Actor || payload.Notify {
		t.Fatalf("payload event = %#v, want id=%d seq=%d type=issue.deployed actor=%#v notify=false", payload.Event, event.ID, event.Seq, event.Actor)
	}
	if payload.Payload.Repo != "acme/widgets" || payload.Payload.Number != 501 || payload.Payload.RunID != 900 || payload.Payload.CompletedAt != "2024-01-01T02:10:00Z" {
		t.Fatalf("event payload = %+v, want acme/widgets#501 shipped by run 900 at 2024-01-01T02:10:00Z", payload.Payload)
	}
}

func TestRunRoutesAskEventsToEveryFollowerRegardlessOfNotify(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		eventType  string
		actor      model.Actor
		payload    func(askID string) any
		wantTopics []string
	}{
		{
			name:      "human answer reaches both followers",
			eventType: "ask.answered",
			actor:     model.Actor{Kind: "user", ID: "alice"},
			payload: func(askID string) any {
				return model.Ask{ID: askID, IssueKey: new("T-1"), Question: "Ship it?", State: "answered"}
			},
			wantTopics: []string{
				"notifications.dispatch.issue.T-1.ask.answered",
				"notifications.agent.session-asker",
				"notifications.agent.session-replier",
			},
		},
		{
			name:      "session reply reaches the other followers and skips its author",
			eventType: "comment.created",
			actor:     model.Actor{Kind: "session", ID: "session-replier"},
			payload: func(askID string) any {
				return model.CommentEventPayload{Comment: model.Comment{
					ID: "8f14e45f-ceea-467a-9c1e-1b4d9a3f1c2b", IssueKey: new("T-1"), Body: "I would hold.", AskID: &askID,
				}}
			},
			wantTopics: []string{
				"notifications.dispatch.issue.T-1.comment.created",
				"notifications.agent.session-asker",
			},
		},
		{
			name:      "session edit reaches the other followers",
			eventType: "ask.edited",
			actor:     model.Actor{Kind: "session", ID: "session-asker"},
			payload: func(askID string) any {
				return model.AskEditEventPayload{Ask: model.Ask{ID: askID, IssueKey: new("T-1"), Question: "Ship it now?", State: "open"}}
			},
			wantTopics: []string{
				"notifications.dispatch.issue.T-1.ask.edited",
				"notifications.agent.session-replier",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			broker := events.NewBroker()
			seedIssue(t, database, "T-1", nil)
			askID := seedAsk(t, database, "T-1", model.Actor{Kind: "session", ID: "session-asker"}, "Ship it?")
			seedFollower(t, database, askID, "session-replier")
			event := appendEvent(t, database, broker, model.Event{
				IssueKey: new("T-1"), Type: tc.eventType, Actor: tc.actor, Payload: tc.payload(askID),
			})
			if tc.actor.Kind == "session" && event.Notify {
				t.Fatalf("a session-authored %s must not notify", tc.eventType)
			}
			publisher := &recordingPublisher{}
			stop := run(t, database, publisher, broker)
			defer stop()

			wantTopics := append(tc.wantTopics, contracts.DispatchIssueSubject("TT", "T-1", event.Type))
			waitFor(t, "follower publication", func() bool {
				return len(publisher.all()) == len(wantTopics) && publishedAt(t, database, event.ID) != nil
			})
			items := publisher.all()
			for index, topic := range wantTopics {
				if items[index].Topic != topic {
					t.Fatalf("publication %d topic = %q, want %q", index, items[index].Topic, topic)
				}
			}
		})
	}
}

func TestRunSkipsAnUnfollowedSession(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	askID := seedAsk(t, database, "T-1", model.Actor{Kind: "session", ID: "session-asker"}, "Ship it?")
	seedFollower(t, database, askID, "session-replier")
	unfollow, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin the unfollow: %v", err)
	}
	if unfollowed, err := asks.Unfollow(context.Background(), unfollow, askID, "session-asker", model.Actor{Kind: "session", ID: "session-asker"}, time.Now()); err != nil || !unfollowed.Removed {
		t.Fatalf("unfollow: removed=%t err=%v", unfollowed.Removed, err)
	}
	if err := unfollow.Commit(context.Background()); err != nil {
		t.Fatalf("commit the unfollow: %v", err)
	}
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"),
		Type:     "comment.created",
		Actor:    model.Actor{Kind: "user", ID: "alice"},
		Payload: model.CommentEventPayload{Comment: model.Comment{
			ID: "8f14e45f-ceea-467a-9c1e-1b4d9a3f1c2b", IssueKey: new("T-1"), Body: "Hold.", AskID: &askID,
		}},
	})
	publisher := &recordingPublisher{}
	stop := run(t, database, publisher, broker)
	defer stop()

	waitFor(t, "reply publication", func() bool {
		return publishedAt(t, database, event.ID) != nil
	})
	items := publisher.all()
	if got, want := topicsOf(items), []string{
		"notifications.dispatch.issue.T-1.comment.created",
		"notifications.agent.session-replier",
		"notifications.dispatch.issue.TT.T-1.comment.created",
	}; !slices.Equal(got, want) {
		t.Fatalf("publications after the asker unfollowed = %v, want %v", got, want)
	}
}

// A human adding or removing a follower is told to that session directly: with no
// whole-issue subscription (the default), its own topic is the only place it listens.
func TestAddAuthorRoutesNotifiesTheAddedOrRemovedFollowerDirectly(t *testing.T) {
	t.Parallel()
	for _, eventType := range []string{"ask.follower_added", "ask.follower_removed"} {
		t.Run(eventType, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			seedIssue(t, database, "T-1", nil)
			event := model.Event{
				Type:    eventType,
				Actor:   model.Actor{Kind: "user", ID: "alice"},
				Payload: map[string]any{"ask_id": "5a660655-04ad-4ce0-8a9b-93dd03c412b7", "session_id": "session-asker"},
			}
			if got := routeTopics(t, database, event, addAuthorRoutes); !reflect.DeepEqual(got, []string{"notifications.agent.session-asker"}) {
				t.Fatalf("%s routes = %#v, want the named session's own topic only", eventType, got)
			}
		})
	}
}

// A session that loses an issue's claim hears about it on its own topic, whoever acted and
// whatever the issue's route: a takeover (its session was no longer live) and a release
// somebody else made. A session that releases its own claim is not told about itself.
func TestPublishPreviousClaimantTellsTheSessionThatLostTheClaim(t *testing.T) {
	t.Parallel()
	previous := map[string]any{
		"actor": map[string]any{"kind": "session", "id": "session-one"},
		"at":    "2026-09-24T05:00:00Z",
	}
	for _, tc := range []struct {
		name      string
		eventType string
		actor     model.Actor
		payload   map[string]any
		want      []string
	}{
		{
			name:      "takeover",
			eventType: "issue.claimed",
			actor:     model.Actor{Kind: "session", ID: "session-two"},
			payload:   map[string]any{"reason": "takeover", "previous_claim": previous},
			want:      []string{"notifications.agent.session-one"},
		},
		{
			name:      "human release",
			eventType: "issue.released",
			actor:     model.Actor{Kind: "user", ID: "alice"},
			payload:   map[string]any{"reason": "released", "previous_claim": previous},
			want:      []string{"notifications.agent.session-one"},
		},
		{
			name:      "holder releases its own claim",
			eventType: "issue.released",
			actor:     model.Actor{Kind: "session", ID: "session-one"},
			payload:   map[string]any{"reason": "released", "previous_claim": previous},
			want:      []string{},
		},
		{
			name:      "first claim on an unclaimed issue",
			eventType: "issue.claimed",
			actor:     model.Actor{Kind: "session", ID: "session-one"},
			payload:   map[string]any{"reason": "claimed"},
			want:      []string{},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			seedIssue(t, database, "T-1", nil)
			event := model.Event{Type: tc.eventType, Actor: tc.actor, Payload: tc.payload}
			previousClaimant := func(event model.Event, _ routing, _ lookup, d *destinations) error {
				addPreviousClaimant(event, d)
				return nil
			}
			if got := routeTopics(t, database, event, previousClaimant); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("topics = %#v, want %#v", got, tc.want)
			}
		})
	}
}

func topicsOf(items []contracts.Envelope) []string {
	topics := make([]string, 0, len(items))
	for _, item := range items {
		topics = append(topics, item.Topic)
	}
	return topics
}
func TestRunRoutesDocumentEventsToTheDocumentTopicAndTheirAuthor(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	var artifactID string
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (project_key, slug, name, kind, created_by)
		values ('TT', 'notes-md', 'notes.md', 'doc', '{"kind":"user","id":"alice"}')
		returning id::text
	`).Scan(&artifactID); err != nil {
		t.Fatalf("create unlinked artifact: %v", err)
	}
	var askID string
	if err := database.Pool.QueryRow(ctx, `
		insert into asks (artifact_id, author, question)
		values ($1, '{"kind":"session","id":"session-asker"}', 'Ship it?')
		returning id::text
	`, artifactID).Scan(&askID); err != nil {
		t.Fatalf("create document ask: %v", err)
	}
	seedFollower(t, database, askID, "session-asker")
	event := appendEvent(t, database, broker, model.Event{
		ArtifactID: new(artifactID),
		Type:       "comment.created",
		Actor:      model.Actor{Kind: "user", ID: "alice"},
		Payload: model.CommentEventPayload{Comment: model.Comment{
			ID:    "8f14e45f-ceea-467a-9c1e-1b4d9a3f1c2b",
			AskID: &askID,
			Body:  "Ship it.",
		}},
	})
	publisher := &recordingPublisher{}
	stop := run(t, database, publisher, broker)
	defer stop()

	// Project documents have no route, so the follower route is the only way the
	// asking session ever learns about this human reply.
	waitFor(t, "document event publication", func() bool {
		return len(publisher.all()) == 2 && publishedAt(t, database, event.ID) != nil
	})
	items := publisher.all()
	if items[0].Topic != "notifications.dispatch.document.TT.notes-md.comment.created" {
		t.Fatalf("document topic = %q", items[0].Topic)
	}
	if !strings.HasPrefix(items[0].PayloadSummary, "TT/notes-md comment created") {
		t.Fatalf("document payload summary = %q", items[0].PayloadSummary)
	}
	var payload model.Event
	if err := json.Unmarshal([]byte(items[0].Payload), &payload); err != nil {
		t.Fatalf("decode event payload: %v", err)
	}
	if payload.IssueKey != nil || payload.ArtifactID == nil || *payload.ArtifactID != artifactID || payload.Project != "TT" {
		t.Fatalf("document event payload owner = issue %v artifact %v project %q, want nil issue %q artifact and TT project", payload.IssueKey, payload.ArtifactID, payload.Project, artifactID)
	}
	if items[1].Topic != "notifications.agent.session-asker" {
		t.Fatalf("document ask author route topic = %q, want %q", items[1].Topic, "notifications.agent.session-asker")
	}
	if items[1].InReplyTo != askID {
		t.Fatalf("document ask author route in_reply_to = %q, want %q", items[1].InReplyTo, askID)
	}
}

func TestRunSummarizesCommentBody(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"),
		Type:     "comment.created",
		Actor:    model.Actor{Kind: "user", ID: "alice"},
		Payload: model.CommentEventPayload{
			Comment: model.Comment{
				ID:       "8f14e45f-ceea-467a-9c1e-1b4d9a3f1c2b",
				IssueKey: new("T-1"),
				Body:     "Tighten this paragraph",
			},
			ArtifactName: "spec.md",
		},
	})
	publisher := &recordingPublisher{}
	stop := run(t, database, publisher, broker)
	defer stop()

	waitFor(t, "comment publication", func() bool { return len(publisher.all()) == 2 })
	if summary := publisher.all()[0].PayloadSummary; summary != "T-1 comment created: Tighten this paragraph" {
		t.Fatalf("payload summary = %q", summary)
	}
}

// A correction's summary is the first thing a reader of its envelope sees. An edit's carries the
// head of the body the edit gave the post. A delete's payload is built from the post after its
// body is cleared (Dispatch's deleteComment and deleteMessage), so the summary names the issue and
// the kind and carries no text of the post.
func TestRunSummarizesAnEditByItsNewBodyAndADeleteByNoText(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	alice := model.Actor{Kind: "user", ID: "alice"}
	commentID := seedComment(t, database, "T-1", alice, "Tighten this paragraph", nil)
	messageID := seedMessage(t, database, "T-1", alice, "The staging run is green", nil)
	editedAt := time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)
	commentEditedAt := editedAt.Format(time.RFC3339Nano)
	deletedAt := editedAt.Add(time.Minute)
	var written []model.Event
	for _, event := range []model.Event{
		{Type: "comment.edited", Payload: model.CommentEventPayload{Comment: model.Comment{
			ID: commentID, IssueKey: new("T-1"), Author: alice, Body: "Tighten the second paragraph instead", EditedAt: &commentEditedAt,
		}}},
		{Type: "comment.deleted", Payload: model.CommentEventPayload{Comment: model.Comment{
			ID: commentID, IssueKey: new("T-1"), Author: alice, EditedAt: &commentEditedAt, DeletedAt: &deletedAt, DeletedBy: &alice,
		}}},
		{Type: "message.edited", Payload: model.MessageEventPayload{Message: model.Message{
			ID: messageID, IssueKey: new("T-1"), Author: alice, Body: "The staging run is green again", EditedAt: &editedAt,
		}}},
		{Type: "message.deleted", Payload: model.MessageEventPayload{Message: model.Message{
			ID: messageID, IssueKey: new("T-1"), Author: alice, EditedAt: &editedAt, DeletedAt: &deletedAt, DeletedBy: &alice,
		}}},
	} {
		event.IssueKey, event.Actor = new("T-1"), alice
		written = append(written, appendEvent(t, database, broker, event))
	}
	publisher := &recordingPublisher{}
	stop := run(t, database, publisher, broker)
	defer stop()

	waitFor(t, "the corrections' publication", func() bool {
		return len(publisher.all()) == 2*len(written) && publishedAt(t, database, written[len(written)-1].ID) != nil
	})
	want := map[string]string{
		"notifications.dispatch.issue.T-1.comment.edited":     "T-1 comment edited: Tighten the second paragraph instead",
		"notifications.dispatch.issue.T-1.comment.deleted":    "T-1 comment deleted",
		"notifications.dispatch.issue.T-1.message.edited":     "T-1 message edited: The staging run is green again",
		"notifications.dispatch.issue.T-1.message.deleted":    "T-1 message deleted",
		"notifications.dispatch.issue.TT.T-1.comment.edited":  "T-1 comment edited: Tighten the second paragraph instead",
		"notifications.dispatch.issue.TT.T-1.comment.deleted": "T-1 comment deleted",
		"notifications.dispatch.issue.TT.T-1.message.edited":  "T-1 message edited: The staging run is green again",
		"notifications.dispatch.issue.TT.T-1.message.deleted": "T-1 message deleted",
	}
	for _, item := range publisher.all() {
		if summary, held := want[item.Topic]; !held || item.PayloadSummary != summary {
			t.Errorf("%s payload summary = %q, want %q", item.Topic, item.PayloadSummary, summary)
		}
	}
}

// The outbox publishes each row of events as it was written: the Design keeps it ("An outbox
// row that carries such an event is published as recorded"). A comment.created row still
// unpublished when its author deleted the comment is published with the body it recorded, and
// the comment.deleted row the delete appended follows it to every destination the create
// reached, after it on each, so no reader is handed the delete before the post it withdraws.
func TestRunPublishesADeletedCommentsCreateAsRecordedAndItsDeleteAfterIt(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	route := "session:5a660655-04ad-4ce0-8a9b-93dd03c412b7"
	seedIssue(t, database, "T-1", &route)
	alice := model.Actor{Kind: "user", ID: "alice"}
	const body = "Hold the deploy until the rollback is rehearsed."
	commentID := seedComment(t, database, "T-1", alice, body, nil)
	created := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "comment.created", Actor: alice,
		Payload: model.CommentEventPayload{Comment: model.Comment{ID: commentID, IssueKey: new("T-1"), Author: alice, Body: body}},
	})
	// The delete, before the outbox has run: the row's body cleared and marked, as
	// clearDeletedPostBody leaves it, and the delete's own event appended.
	var deletedAt time.Time
	if err := database.Pool.QueryRow(context.Background(), `
		update comments set body = '', deleted_at = now(), deleted_by = '{"kind":"user","id":"alice"}'
		where id = $1 returning deleted_at
	`, commentID).Scan(&deletedAt); err != nil {
		t.Fatalf("delete the comment: %v", err)
	}
	deleted := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "comment.deleted", Actor: alice,
		Payload: model.CommentEventPayload{Comment: model.Comment{
			ID: commentID, IssueKey: new("T-1"), Author: alice, DeletedAt: &deletedAt, DeletedBy: &alice,
		}},
	})
	publisher := &recordingPublisher{}
	stop := run(t, database, publisher, broker)
	defer stop()

	waitFor(t, "the create's and the delete's publication", func() bool {
		return publishedAt(t, database, created.ID) != nil && publishedAt(t, database, deleted.ID) != nil
	})
	// Where each event reached, by destination, and the order each destination was handed them
	// in. Each form of the issue topic names the event's type.
	reached := map[int64][]string{}
	order := map[string][]int64{}
	for _, item := range publisher.all() {
		var event struct {
			ID      int64                     `json:"id"`
			Payload model.CommentEventPayload `json:"payload"`
		}
		if err := json.Unmarshal([]byte(item.Payload), &event); err != nil {
			t.Fatalf("decode the envelope published to %s: %v", item.Topic, err)
		}
		if event.ID == created.ID && (event.Payload.Body != body || event.Payload.DeletedAt != nil) {
			t.Errorf("comment.created reached %s with body %q and deleted_at %v, want the body it recorded and no mark",
				item.Topic, event.Payload.Body, event.Payload.DeletedAt)
		}
		destination := item.Topic
		if strings.HasPrefix(destination, "notifications.dispatch.issue.T-1.") {
			destination = "notifications.dispatch.issue.T-1"
		} else if strings.HasPrefix(destination, "notifications.dispatch.issue.TT.T-1.") {
			destination = "notifications.dispatch.issue.TT.T-1"
		}
		reached[event.ID] = append(reached[event.ID], destination)
		order[destination] = append(order[destination], event.ID)
	}
	destinations := []string{contracts.LegacyAgentSubject(strings.TrimPrefix(route, "session:")), "notifications.dispatch.issue.T-1", "notifications.dispatch.issue.TT.T-1"}
	for _, event := range []model.Event{created, deleted} {
		got := append([]string(nil), reached[event.ID]...)
		slices.Sort(got)
		if !slices.Equal(got, destinations) {
			t.Fatalf("%s reached %v, want %v", event.Type, got, destinations)
		}
	}
	for _, destination := range destinations {
		if !slices.Equal(order[destination], []int64{created.ID, deleted.ID}) {
			t.Errorf("%s was handed events %v, want comment.created %d and then comment.deleted %d",
				destination, order[destination], created.ID, deleted.ID)
		}
	}
}

func TestRunCorrelatesAskReplyCommentToItsAsk(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	askID := "5a660655-04ad-4ce0-8a9b-93dd03c412b7"
	commentID := "8f14e45f-ceea-467a-9c1e-1b4d9a3f1c2b"
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"),
		Type:     "comment.created",
		Actor:    model.Actor{Kind: "user", ID: "alice"},
		Payload: model.CommentEventPayload{
			Comment: model.Comment{
				ID:       commentID,
				IssueKey: new("T-1"),
				Body:     "I'd go with option A.",
				AskID:    &askID,
			},
			ArtifactName: "spec.md",
		},
	})
	publisher := &recordingPublisher{}
	stop := run(t, database, publisher, broker)
	defer stop()

	waitFor(t, "ask reply publication", func() bool {
		return len(publisher.all()) == 2 && publishedAt(t, database, event.ID) != nil
	})
	item := publisher.all()[0]
	if !event.Notify {
		t.Fatalf("human ask reply must notify")
	}
	if item.InReplyTo != askID {
		t.Fatalf("in_reply_to = %q, want %q", item.InReplyTo, askID)
	}
	if err := item.Validate(); err != nil {
		t.Fatalf("published envelope does not validate: %v", err)
	}
}

func TestRunRoutesAskReplyToAuthorEvenWhenIssueRoutedElsewhere(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	route := "role:legion-controller-x"
	seedIssue(t, database, "T-1", &route)
	askID := seedAsk(t, database, "T-1", model.Actor{Kind: "session", ID: "session-asker"}, "Ship it?")
	commentID := "8f14e45f-ceea-467a-9c1e-1b4d9a3f1c2b"
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"),
		Type:     "comment.created",
		Actor:    model.Actor{Kind: "user", ID: "alice"},
		Payload: model.CommentEventPayload{
			Comment: model.Comment{
				ID:       commentID,
				IssueKey: new("T-1"),
				Body:     "Ship it.",
				AskID:    &askID,
			},
			ArtifactName: "spec.md",
		},
	})
	publisher := &recordingPublisher{}
	stop := run(t, database, publisher, broker)
	defer stop()

	waitFor(t, "ask author route publication", func() bool {
		return len(publisher.all()) == 4 && publishedAt(t, database, event.ID) != nil
	})
	items := publisher.all()
	if items[0].Topic != "notifications.dispatch.issue.T-1.comment.created" {
		t.Fatalf("issue topic = %q", items[0].Topic)
	}
	if items[1].Topic != "notifications.role.legion-controller-x" {
		t.Fatalf("issue route topic = %q, want the issue's own route", items[1].Topic)
	}
	if items[2].Topic != "notifications.agent.session-asker" {
		t.Fatalf("routed copy in-reply-to = %q, want %q", items[2].Topic, "notifications.agent.session-asker")
	}
	if items[2].InReplyTo != askID {
		t.Fatalf("ask author route in_reply_to = %q, want %q", items[2].InReplyTo, askID)
	}
}

func TestRunRoutesHumanReplyToCommentAuthor(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	rootID := seedComment(t, database, "T-1", model.Actor{Kind: "session", ID: "session-writer"}, "Draft done.", nil)
	replyID := "8f14e45f-ceea-467a-9c1e-1b4d9a3f1c2b"
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"),
		Type:     "comment.created",
		Actor:    model.Actor{Kind: "user", ID: "alice"},
		Payload: model.CommentEventPayload{Comment: model.Comment{
			ID:       replyID,
			IssueKey: new("T-1"),
			Body:     "Looks great, ship it.",
			ReplyTo:  &rootID,
		}},
	})
	publisher := &recordingPublisher{}
	stop := run(t, database, publisher, broker)
	defer stop()

	// The root author is not subscribed to the issue's route (there is none here), so
	// without a direct author route the session that wrote the root comment never
	// learns a human replied to it.
	waitFor(t, "comment author route publication", func() bool {
		return len(publisher.all()) == 3 && publishedAt(t, database, event.ID) != nil
	})
	items := publisher.all()
	if items[0].Topic != "notifications.dispatch.issue.T-1.comment.created" {
		t.Fatalf("issue topic = %q", items[0].Topic)
	}
	if items[1].Topic != "notifications.agent.session-writer" {
		t.Fatalf("comment author route topic = %q, want %q", items[1].Topic, "notifications.agent.session-writer")
	}
}

func TestRunRoutesHumanReplyToMessageAuthor(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	rootID := seedMessage(t, database, "T-1", model.Actor{Kind: "session", ID: "session-writer"}, "Draft done.", nil)
	replyID := "8f14e45f-ceea-467a-9c1e-1b4d9a3f1c2b"
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"),
		Type:     "message.created",
		Actor:    model.Actor{Kind: "user", ID: "alice"},
		Payload: model.MessageEventPayload{
			Message:   model.Message{ID: replyID, IssueKey: new("T-1"), Body: "Looks great, ship it.", InReplyTo: &rootID},
			ReplyBody: "Draft done.",
		},
	})
	publisher := &recordingPublisher{}
	stop := run(t, database, publisher, broker)
	defer stop()

	// The root author is not subscribed to the issue's route (there is none here), so
	// without a direct author route the session that wrote the root message never
	// learns a human replied to it.
	waitFor(t, "message author route publication", func() bool {
		return len(publisher.all()) == 3 && publishedAt(t, database, event.ID) != nil
	})
	items := publisher.all()
	if items[0].InReplyTo != rootID {
		t.Fatalf("message reply in_reply_to = %q, want %q", items[0].InReplyTo, rootID)
	}
	if items[1].Topic != "notifications.agent.session-writer" {
		t.Fatalf("message author route topic = %q, want %q", items[1].Topic, "notifications.agent.session-writer")
	}
}

// The server records a human's reply to an untargeted agent message as `message.answered`
// (never `message.created`); it must wake the agent exactly like a fresh human message would:
// the issue topic, the issue's route, and the root author's own topic, correlated to the root.
func TestRunRoutesHumanAnsweredReplyToRouteAndMessageAuthor(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	route := "role:legion-controller-x"
	seedIssue(t, database, "T-1", &route)
	rootID := seedMessage(t, database, "T-1", model.Actor{Kind: "session", ID: "session-writer"}, "Draft done.", nil)
	replyID := "8f14e45f-ceea-467a-9c1e-1b4d9a3f1c2b"
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"),
		Type:     "message.answered",
		Actor:    model.Actor{Kind: "user", ID: "alice"},
		Payload: model.MessageEventPayload{
			Message:   model.Message{ID: replyID, IssueKey: new("T-1"), Body: "Looks great, ship it.", InReplyTo: &rootID},
			ReplyBody: "Draft done.",
		},
	})
	if !event.Notify {
		t.Fatalf("a human's message.answered reply must notify")
	}
	publisher := &recordingPublisher{}
	stop := run(t, database, publisher, broker)
	defer stop()

	waitFor(t, "answered reply publication", func() bool {
		return len(publisher.all()) == 4 && publishedAt(t, database, event.ID) != nil
	})
	items := publisher.all()
	wantTopics := []string{
		"notifications.dispatch.issue.T-1.message.answered",
		"notifications.role.legion-controller-x",
		"notifications.agent.session-writer",
		"notifications.dispatch.issue.TT.T-1.message.answered",
	}
	for index, want := range wantTopics {
		if items[index].Topic != want {
			t.Fatalf("publication %d topic = %q, want %q", index, items[index].Topic, want)
		}
		if items[index].InReplyTo != rootID {
			t.Fatalf("publication %d in_reply_to = %q, want %q", index, items[index].InReplyTo, rootID)
		}
		if !strings.Contains(items[index].PayloadSummary, "Looks great, ship it.") {
			t.Fatalf("publication %d payload_summary = %q, want the reply body", index, items[index].PayloadSummary)
		}
	}

	// An agent's own answer through a targeted attempt stays quiet: the card shows it and the
	// asker already reads the issue stream.
	target := "session:session-writer"
	quiet := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"),
		Type:     "message.answered",
		Actor:    model.Actor{Kind: "session", ID: "session-writer"},
		Payload: model.MessageEventPayload{
			Message: model.Message{ID: "5a660655-04ad-4ce0-8a9b-93dd03c412b7", IssueKey: new("T-1"), Body: "Shipping.", Target: &target, InReplyTo: &replyID},
		},
	})
	if quiet.Notify {
		t.Fatalf("a targeted answer must not notify")
	}
	broker.Publish(quiet)
	waitFor(t, "targeted answer publication", func() bool {
		return len(publisher.all()) == 6 && publishedAt(t, database, quiet.ID) != nil
	})
	if got, want := topicsOf(publisher.all()[4:]), []string{"notifications.dispatch.issue.T-1.message.answered", "notifications.dispatch.issue.TT.T-1.message.answered"}; !slices.Equal(got, want) {
		t.Fatalf("targeted answer reached %v, want only %v", got, want)
	}
}

func TestRunRoutesReplyToReplyToBothTheRootAndParentAuthors(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	rootID := seedComment(t, database, "T-1", model.Actor{Kind: "session", ID: "session-writer"}, "Draft done.", nil)
	midID := seedComment(t, database, "T-1", model.Actor{Kind: "session", ID: "session-editor"}, "One nit.", &rootID)
	replyID := "8f14e45f-ceea-467a-9c1e-1b4d9a3f1c2b"
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"),
		Type:     "comment.created",
		Actor:    model.Actor{Kind: "user", ID: "alice"},
		Payload: model.CommentEventPayload{Comment: model.Comment{
			ID:       replyID,
			IssueKey: new("T-1"),
			Body:     "Fixed the nit.",
			ReplyTo:  &midID,
		}},
	})
	publisher := &recordingPublisher{}
	stop := run(t, database, publisher, broker)
	defer stop()

	// A reply to a reply must still reach the thread root's author (the comment
	// humans reply under), not just the comment it directly targets.
	waitFor(t, "nested reply author route publication", func() bool {
		return len(publisher.all()) == 4 && publishedAt(t, database, event.ID) != nil
	})
	items := publisher.all()
	if items[1].Topic != "notifications.agent.session-writer" {
		t.Fatalf("root author route topic = %q, want %q", items[1].Topic, "notifications.agent.session-writer")
	}
	if items[2].Topic != "notifications.agent.session-editor" {
		t.Fatalf("parent author route topic = %q, want %q", items[2].Topic, "notifications.agent.session-editor")
	}
}

func TestRunRoutesCommentResolutionToRootAuthor(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	rootID := seedComment(t, database, "T-1", model.Actor{Kind: "session", ID: "session-writer"}, "Please confirm the approach.", nil)
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"),
		Type:     "comment.resolved",
		Actor:    model.Actor{Kind: "user", ID: "alice"},
		Payload: model.CommentEventPayload{Comment: model.Comment{
			ID:       rootID,
			IssueKey: new("T-1"),
			Body:     "Please confirm the approach.",
			Resolved: true,
		}},
	})
	publisher := &recordingPublisher{}
	stop := run(t, database, publisher, broker)
	defer stop()

	// A resolved root comment carries neither reply_to nor ask_id, so the root
	// author route must key off the resolved comment's own id.
	waitFor(t, "comment resolution author route publication", func() bool {
		return len(publisher.all()) == 3 && publishedAt(t, database, event.ID) != nil
	})
	items := publisher.all()
	if items[1].Topic != "notifications.agent.session-writer" {
		t.Fatalf("comment resolution author route topic = %q, want %q", items[1].Topic, "notifications.agent.session-writer")
	}
}

func TestAddAuthorRoutesSkipsAgentReplyingToItself(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	rootID := seedComment(t, database, "T-1", model.Actor{Kind: "session", ID: "session-writer"}, "Draft done.", nil)
	event := model.Event{
		Type:    "comment.created",
		Actor:   model.Actor{Kind: "session", ID: "session-writer"},
		Payload: map[string]any{"reply_to": rootID},
	}
	if got := routeTopics(t, database, event, addAuthorRoutes); len(got) != 0 {
		t.Fatalf("added %d author route(s) for an agent replying to itself, want 0: %#v", len(got), got)
	}
}

func TestAddAuthorRoutesNotifiesTheUnsubscribedSessionDirectly(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	event := model.Event{
		Type:  "subscription.removed",
		Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: map[string]any{
			"session_id": "planner",
			"by":         map[string]any{"kind": "user", "id": "alice"},
			"topics":     []any{"notifications.dispatch.issue.T-1.>"},
		},
	}
	if got := routeTopics(t, database, event, addAuthorRoutes); !reflect.DeepEqual(got, []string{"notifications.agent.planner"}) {
		t.Fatalf("author routes = %#v, want a single notice to notifications.agent.planner", got)
	}
}

func TestAddAuthorRoutesSkipsSubscriptionRemovedWithoutASessionID(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	event := model.Event{
		Type:    "subscription.removed",
		Actor:   model.Actor{Kind: "user", ID: "alice"},
		Payload: map[string]any{"by": map[string]any{"kind": "user", "id": "alice"}, "topics": []any{}},
	}
	if got := routeTopics(t, database, event, addAuthorRoutes); len(got) != 0 {
		t.Fatalf("added %d author route(s) with no session_id, want 0: %#v", len(got), got)
	}
}

func TestRunPublishesSubscriptionRemovedAndRoutesItDirectlyToTheUnsubscribedSession(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"),
		Type:     "subscription.removed",
		Actor:    model.Actor{Kind: "user", ID: "alice"},
		Payload: map[string]any{
			"session_id": "planner",
			"by":         map[string]any{"kind": "user", "id": "alice"},
			"topics":     []any{"notifications.dispatch.issue.T-1.>"},
		},
	})
	publisher := &recordingPublisher{}
	stop := run(t, database, publisher, broker)
	defer stop()

	waitFor(t, "subscription.removed publication", func() bool {
		return len(publisher.all()) == 3 && publishedAt(t, database, event.ID) != nil
	})
	items := publisher.all()
	if items[0].Topic != "notifications.dispatch.issue.T-1.subscription.removed" {
		t.Fatalf("issue topic = %q", items[0].Topic)
	}
	if items[1].Topic != "notifications.agent.planner" {
		t.Fatalf("author route topic = %q, want notifications.agent.planner", items[1].Topic)
	}
}

func TestRunRetriesSubscriptionRemovedWhenTheAuthorRoutePublishFails(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"),
		Type:     "subscription.removed",
		Actor:    model.Actor{Kind: "user", ID: "alice"},
		Payload: map[string]any{
			"session_id": "planner",
			"by":         map[string]any{"kind": "user", "id": "alice"},
			"topics":     []any{"notifications.dispatch.issue.T-1.>"},
		},
	})
	// The notice IS the feature for subscription.removed (unlike ask/comment
	// author routes, where a failed notice is merely logged): a failed
	// author-route publish must leave the event unpublished so the outbox
	// retries, rather than losing the removed session's only notice for good.
	publisher := &recordingPublisher{failTopic: "notifications.agent.planner"}
	stop, retryNow := startRetryTest(t, outboxOn(database, publisher, broker))
	defer stop()

	waitFor(t, "issue-topic publication despite the failing author route", func() bool {
		return len(publisher.all()) == 2
	})
	if publishedAt(t, database, event.ID) != nil {
		t.Fatal("event was marked published while its author-route notice failed")
	}

	publisher.setFailTopic("")
	retryNow(event.ID)
	waitFor(t, "retried publication once the author route succeeds", func() bool {
		return publishedAt(t, database, event.ID) != nil
	})
	items := publisher.all()
	if len(items) != 3 {
		t.Fatalf("published items after retry = %#v, want both issue subjects and the author route once each", items)
	}
	if items[0].Topic != "notifications.dispatch.issue.T-1.subscription.removed" {
		t.Fatalf("issue topic = %q, want notifications.dispatch.issue.T-1.subscription.removed", items[0].Topic)
	}
	if items[2].Topic != "notifications.agent.planner" {
		t.Fatalf("retried author route topic = %q, want notifications.agent.planner", items[2].Topic)
	}
}

func TestLoadRootCommentAuthorsTerminatesOnACycle(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	commentID := seedComment(t, database, "T-1", model.Actor{Kind: "session", ID: "session-writer"}, "Draft done.", nil)
	// comments.reply_to carries no acyclicity constraint; a comment can end up pointing
	// at itself (or a longer cycle). The walk must terminate promptly rather than spin
	// the recursive query and stall the outbox scan.
	if _, err := database.Pool.Exec(context.Background(), `update comments set reply_to = $1 where id = $1`, commentID); err != nil {
		t.Fatalf("create self-referential comment: %v", err)
	}

	done := make(chan struct{})
	var ok bool
	var err error
	go func() {
		defer close(done)
		var found *lookups
		if found, err = loadLookups(context.Background(), database.Pool, &wanted{comments: map[string]struct{}{commentID: {}}}); err == nil {
			_, ok, err = found.rootCommentAuthor(commentID)
		}
	}()
	testwait.Receive(t, "loadRootCommentAuthors ending on a cyclic reply_to chain", done)
	if err != nil {
		t.Fatalf("load the comment's root author: %v", err)
	}
	if ok {
		t.Fatal("loadRootCommentAuthors reported a root for a cyclic reply_to chain, want none")
	}
}

func TestRunStillPublishesWhenTheRootWalkHitsAReplyToCycle(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	commentID := seedComment(t, database, "T-1", model.Actor{Kind: "session", ID: "session-writer"}, "Draft done.", nil)
	if _, err := database.Pool.Exec(context.Background(), `update comments set reply_to = $1 where id = $1`, commentID); err != nil {
		t.Fatalf("create self-referential comment: %v", err)
	}
	replyID := "8f14e45f-ceea-467a-9c1e-1b4d9a3f1c2b"
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"),
		Type:     "comment.created",
		Actor:    model.Actor{Kind: "user", ID: "alice"},
		Payload: model.CommentEventPayload{Comment: model.Comment{
			ID:       replyID,
			IssueKey: new("T-1"),
			Body:     "Ship it.",
			ReplyTo:  &commentID,
		}},
	})
	publisher := &recordingPublisher{}
	stop := run(t, database, publisher, broker)
	defer stop()

	// A malformed cycle must not stop the event from reaching its own issue topic or the
	// author of the comment it replies to, which the bounded walk up visited; only the
	// thread root, which the walk cannot find, is missing.
	waitFor(t, "cyclic reply_to publication", func() bool {
		return len(publisher.all()) == 3 && publishedAt(t, database, event.ID) != nil
	})
	items := publisher.all()
	if items[1].Topic != "notifications.agent.session-writer" {
		t.Fatalf("parent author route topic = %q, want %q", items[1].Topic, "notifications.agent.session-writer")
	}
}

// A human resolution takes the issue route and reaches the asker; a session resolution
// skips the route (notify is false) but still reaches the asker, who follows the ask.
func TestRunRoutesAskResolutionToTheAskerAndHumanResolutionToTheRoute(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name            string
		actor           model.Actor
		wantTopics      []string
		wantRouteNotify bool
	}{
		{
			name:            "human resolution",
			actor:           model.Actor{Kind: "user", ID: "alice"},
			wantTopics:      []string{"notifications.dispatch.issue.T-1.ask.resolved", "notifications.role.legion-controller-x", "notifications.agent.session-asker", "notifications.dispatch.issue.TT.T-1.ask.resolved"},
			wantRouteNotify: true,
		},
		{
			name:            "session resolution",
			actor:           model.Actor{Kind: "session", ID: "session-closer"},
			wantTopics:      []string{"notifications.dispatch.issue.T-1.ask.resolved", "notifications.agent.session-asker", "notifications.dispatch.issue.TT.T-1.ask.resolved"},
			wantRouteNotify: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			broker := events.NewBroker()
			route := "role:legion-controller-x"
			seedIssue(t, database, "T-1", &route)
			askID := seedAsk(t, database, "T-1", model.Actor{Kind: "session", ID: "session-asker"}, "Ship it?")
			event := appendEvent(t, database, broker, model.Event{
				IssueKey: new("T-1"),
				Type:     "ask.resolved",
				Actor:    tc.actor,
				Payload:  model.Ask{ID: askID, IssueKey: new("T-1"), Question: "Ship it?", State: "resolved"},
			})
			publisher := &recordingPublisher{}
			stop := run(t, database, publisher, broker)
			defer stop()

			waitFor(t, "ask resolution publication", func() bool {
				return len(publisher.all()) == len(tc.wantTopics) && publishedAt(t, database, event.ID) != nil
			})
			items := publisher.all()
			for index, topic := range tc.wantTopics {
				if items[index].Topic != topic {
					t.Fatalf("publication %d topic = %q, want %q", index, items[index].Topic, topic)
				}
			}
			if items[0].InReplyTo != askID {
				t.Fatalf("issue event in_reply_to = %q, want %q", items[0].InReplyTo, askID)
			}
			if tc.wantRouteNotify && items[2].InReplyTo != askID {
				t.Fatalf("author route in_reply_to = %q, want %q", items[2].InReplyTo, askID)
			}
		})
	}
}

// On a closed issue, a document's delete rewrites each ask the close withdrew to
// document_deleted, and its restore rewrites each back to withdrawn, each with an ask.resolved by
// the person who deleted or restored it, marked quiet (model.AskEventPayload.Quiet): the ask was
// closed and stays closed. Published as the scan publishes it - its Notify decided by the broker's
// own rule when it was written, its payload decoded from JSON - on an issue with a route, a
// claimant and a session following the ask, that event reaches the issue's topic alone. The same
// resolution not marked quiet, a person's close of an open ask, reaches the route, the claimant
// and the follower, so the issue is one where a resolution reaches all three.
func TestAQuietAskResolutionReachesOnlyItsIssuesTopic(t *testing.T) {
	t.Parallel()
	const (
		issueTopic    = "notifications.dispatch.issue.T-1.ask.resolved"
		routeTopic    = "notifications.agent.session-routed"
		claimantTopic = "notifications.agent.session-claimant"
		askerTopic    = "notifications.agent.session-asker"
	)
	for _, tc := range []struct {
		name  string
		quiet bool
		want  []string
	}{
		{name: "a closed ask's rewrite, marked quiet", quiet: true, want: []string{issueTopic}},
		{name: "a person's close of an open ask", quiet: false, want: []string{issueTopic, routeTopic, claimantTopic, askerTopic}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			route := "session:session-routed"
			seedIssue(t, database, "T-1", &route)
			claimIssue(t, database, "T-1", model.Actor{Kind: "session", ID: "session-claimant"})
			askID := seedAsk(t, database, "T-1", model.Actor{Kind: "session", ID: "session-asker"}, "Ship it?")
			alice := model.Actor{Kind: "user", ID: "alice"}
			payload := model.NewAskEventPayload(model.Ask{
				ID: askID, IssueKey: new("T-1"), Question: "Ship it?", State: "resolved",
				Resolution: &model.AskResolution{Kind: model.AskResolutionDocumentDeleted, Reason: "Withdrawn by the delete of design.md.", Actor: alice, At: fixtureTime},
			}, model.ReferenceChanges{}, "")
			payload.Quiet = tc.quiet
			payload.ThreadLogins = []string{}
			event := model.Event{ID: 100, IssueKey: new("T-1"), Type: "ask.resolved", Actor: alice, CreatedAt: fixtureTime, Payload: payload}
			event.Notify = events.NewBroker().Notify(event)
			raw, err := json.Marshal(event.Payload)
			if err != nil {
				t.Fatalf("encode payload: %v", err)
			}
			event.Payload = nil
			if err := json.Unmarshal(raw, &event.Payload); err != nil {
				t.Fatalf("decode payload: %v", err)
			}
			publisher := &recordingPublisher{}
			if err := publish(context.Background(), Deps{Store: database, Publisher: publisher, Broker: events.NewBroker()}, event, "",
				routing{route: &route, claimant: "session-claimant"}, map[string]struct{}{}); err != nil {
				t.Fatalf("publish ask.resolved: %v", err)
			}
			if got := topicsOf(publisher.all()); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("topics = %#v, want %#v", got, tc.want)
			}
			var published struct {
				Notify bool `json:"notify"`
				Quiet  bool `json:"quiet"`
			}
			if err := json.Unmarshal([]byte(publisher.all()[0].Payload), &published); err != nil {
				t.Fatalf("decode the published event: %v", err)
			}
			if published.Quiet != tc.quiet || published.Notify == tc.quiet {
				t.Fatalf("published quiet = %t and notify = %t, want quiet %t and notify %t", published.Quiet, published.Notify, tc.quiet, !tc.quiet)
			}
		})
	}
}

// A person who declines an ask closes it like any other resolution, so the decline takes the same
// road out: the issue topic, the issue's route, and every session following the ask on its own
// topic, the asker among them. Each copy names the ask it answers, and carries the four sentences
// Dispatch writes (model.DeclineDispatchWords) and the person's note in parts of their own, so the
// reader never has to cut one out of the other.
func TestADeclineTellsEveryFollowingSessionInDispatchsOwnWords(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	route := "role:legion-controller-x"
	seedIssue(t, database, "T-1", &route)
	askID := seedAsk(t, database, "T-1", model.Actor{Kind: "session", ID: "session-asker"}, "Ship it?")
	seedFollower(t, database, askID, "session-replier")
	person := model.Actor{Kind: "user", ID: "alice"}
	note := "The vendor owns that date; I do not."
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"),
		Type:     "ask.resolved",
		Actor:    person,
		Payload: model.Ask{
			ID: askID, IssueKey: new("T-1"), Question: "Ship it?", State: "resolved",
			Resolution: &model.AskResolution{
				Kind:          "declined",
				Reason:        note,
				DispatchWords: model.DeclineDispatchWords,
				Actor:         person,
				At:            time.Unix(1, 0).UTC(),
			},
		},
	})
	wantTopics := []string{
		"notifications.dispatch.issue.T-1.ask.resolved",
		"notifications.role.legion-controller-x",
		"notifications.agent.session-asker",
		"notifications.agent.session-replier",
		"notifications.dispatch.issue.TT.T-1.ask.resolved",
	}
	publisher := &recordingPublisher{}
	stop := run(t, database, publisher, broker)
	defer stop()

	waitFor(t, "decline publication", func() bool {
		return len(publisher.all()) == len(wantTopics) && publishedAt(t, database, event.ID) != nil
	})
	items := publisher.all()
	if topics := topicsOf(items); !reflect.DeepEqual(topics, wantTopics) {
		t.Fatalf("published to %#v, want %#v", topics, wantTopics)
	}
	for index, item := range items {
		if item.InReplyTo != askID {
			t.Fatalf("publication %d (%s) in_reply_to = %q, want the declined ask %q", index, item.Topic, item.InReplyTo, askID)
		}
		var payload struct {
			Payload struct {
				Resolution model.AskResolution `json:"resolution"`
			} `json:"payload"`
		}
		if err := json.Unmarshal([]byte(item.Payload), &payload); err != nil {
			t.Fatalf("decode event payload %s: %v", item.Payload, err)
		}
		resolution := payload.Payload.Resolution
		if resolution.Kind != "declined" {
			t.Fatalf("publication %d (%s) resolution kind = %q, want declined", index, item.Topic, resolution.Kind)
		}
		if resolution.DispatchWords != model.DeclineDispatchWords {
			t.Fatalf("publication %d (%s) dispatch_words = %q, want %q", index, item.Topic, resolution.DispatchWords, model.DeclineDispatchWords)
		}
		if resolution.Reason != note {
			t.Fatalf("publication %d (%s) reason = %q, want the person's note %q alone", index, item.Topic, resolution.Reason, note)
		}
	}
}

func TestRunAddsBoundRoutePublication(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, route, wantTopic string
	}{
		{"role", "role:legion-controller-x", "notifications.role.legion-controller-x"},
		{"session", "session:5a660655-04ad-4ce0-8a9b-93dd03c412b7", "notifications.agent.5a660655-04ad-4ce0-8a9b-93dd03c412b7"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			broker := events.NewBroker()
			seedIssue(t, database, "T-1", &tc.route)
			event := appendEvent(t, database, broker, model.Event{
				IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
				Payload: model.Message{ID: "5a660655-04ad-4ce0-8a9b-93dd03c412b7", IssueKey: new("T-1"), Body: "Route this update"},
			})
			publisher := &recordingPublisher{}
			stop := run(t, database, publisher, broker)
			defer stop()

			waitFor(t, "route publication", func() bool {
				return len(publisher.all()) == 3 && publishedAt(t, database, event.ID) != nil
			})
			items := publisher.all()
			if items[0].Topic != "notifications.dispatch.issue.T-1.message.created" {
				t.Fatalf("issue topic = %q", items[0].Topic)
			}
			if items[1].Topic != tc.wantTopic {
				t.Fatalf("route topic = %q, want %q", items[1].Topic, tc.wantTopic)
			}
		})
	}
}

func TestRunPublishesTargetedMessageToIssueSubscribersOnly(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	route := "role:legion-controller-x"
	target := "session:ses_target"
	seedIssue(t, database, "T-1", &route)
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"),
		Type:     "message.created",
		Actor:    model.Actor{Kind: "user", ID: "alice"},
		Payload: model.Message{
			ID: "5a660655-04ad-4ce0-8a9b-93dd03c412b7", IssueKey: new("T-1"), Body: "Target this update", Target: &target,
		},
	})
	publisher := &recordingPublisher{}
	stop := run(t, database, publisher, broker)
	defer stop()

	waitFor(t, "targeted issue publication", func() bool {
		return len(publisher.all()) == 2 && publishedAt(t, database, event.ID) != nil
	})
	if got, want := topicsOf(publisher.all()), []string{"notifications.dispatch.issue.T-1.message.created", "notifications.dispatch.issue.TT.T-1.message.created"}; !slices.Equal(got, want) {
		t.Fatalf("targeted message reached %v, want only %v", got, want)
	}
}

func TestRunPublishesQuietAnchorRefreshEventsOnlyToTheIssueTopic(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	route := "role:legion-controller-x"
	seedIssue(t, database, "T-1", &route)
	eventsToPublish := []model.Event{
		appendEvent(t, database, broker, model.Event{
			IssueKey: new("T-1"), Type: "comment.anchor_refreshed", Actor: model.Actor{Kind: "user", ID: "alice"},
			Payload: map[string]any{"id": "comment-1", "body": "Now orphaned"},
		}),
		appendEvent(t, database, broker, model.Event{
			IssueKey: new("T-1"), Type: "ask.anchor_refreshed", Actor: model.Actor{Kind: "user", ID: "alice"},
			Payload: map[string]any{"id": "ask-1", "question": "Now orphaned"},
		}),
	}
	publisher := &recordingPublisher{}
	stop := run(t, database, publisher, broker)
	defer stop()

	waitFor(t, "anchor refresh issue publications", func() bool {
		return len(publisher.all()) == 2*len(eventsToPublish) && publishedAt(t, database, eventsToPublish[1].ID) != nil
	})
	items := publisher.all()
	for index, event := range eventsToPublish {
		want := []string{
			contracts.LegacyDispatchIssueSubject("T-1", event.Type),
			contracts.DispatchIssueSubject("TT", "T-1", event.Type),
		}
		for form, topic := range want {
			item := items[2*index+form]
			if item.Topic != topic || sourceEventID(t, item) != event.ID {
				t.Fatalf("%s publication = %s (event %s), want %s (event %d)", event.Type, item.Topic, item.SourceEventID, topic, event.ID)
			}
			var payload model.Event
			if err := json.Unmarshal([]byte(item.Payload), &payload); err != nil {
				t.Fatalf("decode %s payload: %v", event.Type, err)
			}
			if payload.Notify {
				t.Fatalf("%s notify = true, want false", event.Type)
			}
		}
	}
}

func TestRunPublishesEveryEventButRoutesOnlyNotifyingEvents(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	route := "role:legion-controller-x"
	seedIssue(t, database, "T-1", &route)
	silent := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "message.created",
		Actor:   model.Actor{Kind: "session", ID: "5a660655-04ad-4ce0-8a9b-93dd03c412b7"},
		Payload: model.Message{ID: "d7657c0d-71b9-43d5-8783-a5d98f7812e0", IssueKey: new("T-1"), Body: "Agent-only update"},
	})
	notifying := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.Message{ID: "5a660655-04ad-4ce0-8a9b-93dd03c412b7", IssueKey: new("T-1"), Body: "Notify listeners"},
	})
	publisher := &recordingPublisher{}
	stop := run(t, database, publisher, broker)
	defer stop()

	waitFor(t, "all event publication", func() bool {
		return len(publisher.all()) == 5 && publishedAt(t, database, silent.ID) != nil && publishedAt(t, database, notifying.ID) != nil
	})
	// Each issue subject takes the events in id order. The role route gets only the notifying event.
	var issueTopic, projectTopic, roleRoute []contracts.Envelope
	for _, item := range publisher.all() {
		switch item.Topic {
		case "notifications.dispatch.issue.T-1.message.created":
			issueTopic = append(issueTopic, item)
		case "notifications.dispatch.issue.TT.T-1.message.created":
			projectTopic = append(projectTopic, item)
		case "notifications.role.legion-controller-x":
			roleRoute = append(roleRoute, item)
		}
	}
	for _, items := range [][]contracts.Envelope{issueTopic, projectTopic} {
		if len(items) != 2 || items[0].SourceEventID != fmt.Sprint(silent.ID) || items[1].SourceEventID != fmt.Sprint(notifying.ID) {
			t.Fatalf("issue subject copies = %+v, want the silent event and then the notifying one", items)
		}
	}
	if len(roleRoute) != 1 || roleRoute[0].SourceEventID != fmt.Sprint(notifying.ID) {
		t.Fatalf("the role route carried %d envelopes, want the notifying event's alone", len(roleRoute))
	}
	for _, tc := range []struct {
		name string
		item contracts.Envelope
		want bool
	}{
		{name: "silent issue event", item: issueTopic[0], want: false},
		{name: "notifying issue event", item: issueTopic[1], want: true},
		{name: "silent project-keyed issue event", item: projectTopic[0], want: false},
		{name: "notifying project-keyed issue event", item: projectTopic[1], want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var payload model.Event
			if err := json.Unmarshal([]byte(tc.item.Payload), &payload); err != nil {
				t.Fatalf("decode event payload: %v", err)
			}
			if payload.Notify != tc.want {
				t.Fatalf("payload notify = %t, want %t", payload.Notify, tc.want)
			}
		})
	}
}

// What a reader following an owner topic is given to decide on. `notify` is false for every
// event an agent wrote, so a reader that skipped on it never saw an agent's comment on an issue
// it had subscribed to; `quiet` says whether the event carries anything at all. An issue.updated
// of the resolved fields alone, which a person's write to another issue appends on each issue
// whose resolved priority it moved (dispatch://INFRA-5793/spec#b-j-events), carries nothing to
// act on.
func TestEnvelopePayloadStatesWhetherTheEventIsQuiet(t *testing.T) {
	t.Parallel()
	agent := model.Actor{Kind: "session", ID: "5a660655-04ad-4ce0-8a9b-93dd03c412b7"}
	person := model.Actor{Kind: "user", ID: "alice"}
	for _, tc := range []struct {
		name  string
		event model.Event
		quiet bool
	}{
		{
			name: "an agent's comment on an issue",
			event: model.Event{
				ID: 1, IssueKey: new("T-1"), Type: "comment.created", Actor: agent,
				Payload: map[string]any{"id": "comment-9", "body": "Slice 3 is pushed."},
			},
			quiet: false,
		},
		{
			name: "the delivery receipt of that comment",
			event: model.Event{
				ID: 2, IssueKey: new("T-1"), Type: "comment.delivery", Actor: agent,
				Payload: map[string]any{"id": "comment-9", "state": "delivered"},
			},
			quiet: true,
		},
		{
			name: "a person's write to T-1 moving the resolved priority of T-2, as the outbox scanned it",
			event: model.Event{
				ID: 3, IssueKey: new("T-2"), Type: "issue.updated", Actor: person,
				Payload: map[string]any{
					"key": "T-2", "priority": nil, "resolved_priority": 0, "priority_from": "T-1",
					"changed": []any{"resolved_priority", "priority_from"},
				},
			},
			quiet: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			item, err := envelope(tc.event, "")
			if err != nil {
				t.Fatalf("envelope: %v", err)
			}
			var payload struct {
				Type   string `json:"type"`
				Notify bool   `json:"notify"`
				Quiet  bool   `json:"quiet"`
			}
			if err := json.Unmarshal([]byte(item.Payload), &payload); err != nil {
				t.Fatalf("decode event payload %s: %v", item.Payload, err)
			}
			if payload.Type != tc.event.Type {
				t.Fatalf("payload type = %q, want %q", payload.Type, tc.event.Type)
			}
			if payload.Quiet != tc.quiet {
				t.Fatalf("payload quiet = %t, want %t", payload.Quiet, tc.quiet)
			}
			if payload.Notify {
				t.Fatalf("payload notify = true, want false: neither an agent's event nor a quiet one wakes a route")
			}
		})
	}

	// What a reader is actually given: the outbox answers Quiet for the event it scanned out of
	// Postgres, whose payload decoded into a map rather than the typed value the append held, and
	// a targeted message is quiet either way - the session it names already had it through the
	// synchronous listener send, so the issue's followers are not shown it a second time.
	t.Run("a targeted message the outbox scanned out of Postgres", func(t *testing.T) {
		t.Parallel()
		database := storetest.Open(t)
		broker := events.NewBroker()
		seedIssue(t, database, "T-1", nil)
		target := "session:ses_target"
		appendEvent(t, database, broker, model.Event{
			IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
			Payload: model.MessageEventPayload{Message: model.Message{
				ID: "5a660655-04ad-4ce0-8a9b-93dd03c412b7", IssueKey: new("T-1"),
				Body: "Target this update", Target: &target,
			}},
		})
		publisher := &recordingPublisher{}
		deps := Deps{Store: database, Publisher: publisher}
		if _, err := scanBatch(context.Background(), deps, unfenced{}, holding(t, deps).instance); err != nil {
			t.Fatalf("scan the batch: %v", err)
		}

		items := publisher.all()
		if len(items) != 2 {
			t.Fatalf("published %#v, want only the two issue subjects", topicsOf(items))
		}
		var payload struct {
			Quiet bool `json:"quiet"`
		}
		if err := json.Unmarshal([]byte(items[0].Payload), &payload); err != nil {
			t.Fatalf("decode event payload %s: %v", items[0].Payload, err)
		}
		if !payload.Quiet {
			t.Fatalf("payload quiet = false for a targeted message: %s", items[0].Payload)
		}
	})
}

func TestRunRetriesEventWhenRequiredRoleRouteFails(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	route := "role:legion-controller-x"
	seedIssue(t, database, "T-1", &route)
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.Message{ID: "5a660655-04ad-4ce0-8a9b-93dd03c412b7", IssueKey: new("T-1"), Body: "Retry role delivery"},
	})
	publisher := &recordingPublisher{failTopic: "notifications.role.legion-controller-x"}
	stop, retryNow := startRetryTest(t, outboxOn(database, publisher, broker))
	defer stop()

	waitFor(t, "issue topic publication despite a failing role route", func() bool {
		return len(publisher.all()) == 2 && publishedAt(t, database, event.ID) == nil
	})
	publisher.setFailTopic("")
	retryNow(event.ID)
	waitFor(t, "retried publication once the role route succeeds", func() bool {
		return publishedAt(t, database, event.ID) != nil
	})
	items := publisher.all()
	if len(items) != 3 {
		t.Fatalf("published items after retry = %#v, want both issue subjects and the role route once each", items)
	}
	if items[0].Topic != "notifications.dispatch.issue.T-1.message.created" {
		t.Fatalf("issue topic = %q, want notifications.dispatch.issue.T-1.message.created", items[0].Topic)
	}
	if items[2].Topic != "notifications.role.legion-controller-x" {
		t.Fatalf("retried route topic = %q, want notifications.role.legion-controller-x", items[2].Topic)
	}
}

func TestRunRetriesEventWhenRequiredAuthorRouteFails(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	root := seedComment(t, database, "T-1", model.Actor{Kind: "session", ID: "writer"}, "Draft", nil)
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"),
		Type:     "comment.created",
		Actor:    model.Actor{Kind: "user", ID: "alice"},
		Payload: model.CommentEventPayload{Comment: model.Comment{
			ID: "reply", IssueKey: new("T-1"), Body: "Reviewed", ReplyTo: &root,
		}},
	})
	publisher := &recordingPublisher{failTopic: "notifications.agent.writer"}
	stop, retryNow := startRetryTest(t, outboxOn(database, publisher, broker))
	defer stop()

	waitFor(t, "issue topic publication despite a failing author route", func() bool {
		return len(publisher.all()) == 2 && publishedAt(t, database, event.ID) == nil
	})
	publisher.setFailTopic("")
	retryNow(event.ID)
	waitFor(t, "retried publication once the author route succeeds", func() bool {
		return publishedAt(t, database, event.ID) != nil
	})
	items := publisher.all()
	if len(items) != 3 {
		t.Fatalf("published items after retry = %#v, want both issue subjects and the author route once each", items)
	}
	if items[0].Topic != "notifications.dispatch.issue.T-1.comment.created" {
		t.Fatalf("issue topic = %q, want notifications.dispatch.issue.T-1.comment.created", items[0].Topic)
	}
	if items[2].Topic != "notifications.agent.writer" {
		t.Fatalf("retried author route = %q, want notifications.agent.writer", items[2].Topic)
	}
}

func TestRunRetriesFailedIssuePublication(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.Message{ID: "5a660655-04ad-4ce0-8a9b-93dd03c412b7", IssueKey: new("T-1"), Body: "Retry me"},
	})
	publisher := &recordingPublisher{failures: 1, attempt: make(chan struct{}, 1)}
	stop, retryNow := startRetryTest(t, outboxOn(database, publisher, broker))
	defer stop()

	testwait.Receive(t, "the initial publication attempt", publisher.attempt)
	if publishedAt(t, database, event.ID) != nil {
		t.Fatal("event was marked published after failed issue publication")
	}
	retryNow(event.ID)
	waitFor(t, "the back-off's retry publication", func() bool {
		return len(publisher.all()) == 2 && publishedAt(t, database, event.ID) != nil
	})
	if publishedAt(t, database, event.ID) == nil {
		t.Fatal("event remained unpublished after successful retry")
	}
}

// A full batch of events that fail every attempt holds back only their own issue: the event that
// failed first is backed off, every later one of its issue is held behind it on the issue's topic
// family without an attempt of its own, and an event of another issue is published by the same
// scan, which returns rather than read the failing batch again and again.
func TestAFullBatchOfFailingEventsHoldsBackOnlyItsOwnIssue(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	if _, err := database.Pool.Exec(context.Background(), `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('T-2', 'TT', 2, 'Other issue', '{"kind":"user","id":"alice"}', 'V')
	`); err != nil {
		t.Fatalf("create the other issue: %v", err)
	}
	var poison []model.Event
	for range batchSize {
		poison = append(poison, appendEvent(t, database, broker, model.Event{
			IssueKey: new("T-1"),
			Type:     "message.created",
			Actor:    model.Actor{Kind: "session", ID: "worker"},
			Payload:  model.Message{ID: "message", IssueKey: new("T-1"), Body: "poison"},
		}))
	}
	valid := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-2"),
		Type:     "message.created",
		Actor:    model.Actor{Kind: "session", ID: "worker"},
		Payload:  model.Message{ID: "valid", IssueKey: new("T-2"), Body: "deliver"},
	})
	publisher := &recordingPublisher{failSummary: "T-1 message created: poison"}

	// A scan that left failed rows due would read the same full batch again and never return; the
	// test binary's deadline less testwait's margin turns that into a named failure instead of a
	// package timeout.
	ctx := testwait.Context(t)
	frozenStore, frozen := frozenDatabaseClock(t, database)
	holding(t, Deps{Store: frozenStore, Publisher: publisher, Broker: broker}).scan(ctx, unfenced{})
	if ctx.Err() != nil {
		t.Fatal("scan did not return before the test binary's deadline: the failed rows keep refilling every batch")
	}

	if publishedAt(t, database, valid.ID) == nil {
		t.Fatal("the other issue's event was not published")
	}
	if items := publisher.all(); len(items) != 2 || items[0].SourceEventID != fmt.Sprint(valid.ID) || items[1].SourceEventID != fmt.Sprint(valid.ID) {
		t.Fatalf("published items = %#v, want only the other issue's event %d", items, valid.ID)
	}
	var first time.Time
	var attempts int
	if err := database.Pool.QueryRow(context.Background(),
		`select next_attempt_at, attempt_count from events where id = $1`, poison[0].ID).Scan(&first, &attempts); err != nil {
		t.Fatalf("read the first failing event: %v", err)
	}
	if attempts != 1 {
		t.Fatalf("the first failing event counted %d attempts, want 1", attempts)
	}
	if want := frozen.Add(retry.Delay(1)); !first.Equal(want) {
		t.Fatalf("the first failing event retries at %s, want %s", first, want)
	}
	var held, heldAttempts int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) filter (where next_attempt_at = $2), count(*) filter (where attempt_count <> 0)
		from events where id = any($1)
	`, idsOf(poison[1:]), first).Scan(&held, &heldAttempts); err != nil {
		t.Fatalf("read the held events: %v", err)
	}
	if held != len(poison)-1 || heldAttempts != 0 {
		t.Fatalf("%d of the %d later events wait on the first one's retry and %d counted an attempt, want all of them and none",
			held, len(poison)-1, heldAttempts)
	}
}

func idsOf(events []model.Event) []int64 {
	ids := make([]int64, 0, len(events))
	for _, event := range events {
		ids = append(ids, event.ID)
	}
	return ids
}

// A row the scan cannot read must not stop the outbox. It can never be published, so it is backed
// off with its attempt and the reason recorded, and it holds back none of its issue's later
// events: the event behind it is published by the same scan.
func TestScanPublishesTheEventBehindAnUnreadableRow(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	unreadable := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"),
		Type:     "message.created",
		Actor:    model.Actor{Kind: "session", ID: "worker"},
		Payload:  model.Message{ID: "unreadable", IssueKey: new("T-1"), Body: "unreadable"},
	})
	behind := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"),
		Type:     "message.created",
		Actor:    model.Actor{Kind: "session", ID: "worker"},
		Payload:  model.Message{ID: "behind", IssueKey: new("T-1"), Body: "deliver"},
	})
	// A null element of published_destinations is a destination the code cannot read, which is how
	// a column the code cannot read looks from here.
	if _, err := database.Pool.Exec(context.Background(), `
		update events set published_destinations = array[null]::text[] where id = $1
	`, unreadable.ID); err != nil {
		t.Fatalf("make the row unreadable: %v", err)
	}

	publisher := &recordingPublisher{}
	holding(t, Deps{Store: database, Publisher: publisher, Broker: broker}).scan(context.Background(), unfenced{})
	if items := publisher.all(); len(items) != 2 || items[0].SourceEventID != fmt.Sprint(behind.ID) || items[1].SourceEventID != fmt.Sprint(behind.ID) {
		t.Fatalf("published items = %#v, want only event %d", items, behind.ID)
	}
	if publishedAt(t, database, behind.ID) == nil {
		t.Fatal("event behind the unreadable row was not published")
	}
	if publishedAt(t, database, unreadable.ID) != nil {
		t.Fatal("unreadable row was marked published")
	}
	var nextAttempt *time.Time
	var attempts int
	var failure *string
	if err := database.Pool.QueryRow(context.Background(),
		`select next_attempt_at, attempt_count, publish_error from events where id = $1`, unreadable.ID).Scan(&nextAttempt, &attempts, &failure); err != nil {
		t.Fatalf("read the unreadable row's retry state: %v", err)
	}
	if nextAttempt == nil || attempts != 1 || failure == nil || !strings.Contains(*failure, "read event") {
		t.Fatalf("unreadable row: next_attempt_at %v, attempt_count %d, publish_error %v, want it backed off with the read's failure",
			nextAttempt, attempts, failure)
	}
}

func TestRunReplacesOverflowedSubscriptionWithoutBusyLoop(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"),
		Type:     "message.created",
		Actor:    model.Actor{Kind: "user", ID: "alice"},
		Payload:  model.Message{ID: "message-1", IssueKey: new("T-1"), Body: "Retry me"},
	})
	publisher := &blockingFailPublisher{started: make(chan struct{}), release: make(chan struct{})}
	outbox := outboxOn(database, publisher, broker)
	stop, atRest := runResting(t, outbox, clocktest.New(time.Time{}))
	defer stop()

	testwait.Receive(t, "the initial outbox scan starting", publisher.started)
	for range 65 {
		broker.Publish(model.Event{})
	}
	close(publisher.release)
	atRest("the holder to rest after its overflowed subscription is replaced")
	if calls := publisher.calls.Load(); calls > 70 {
		t.Fatalf("overflowed subscription caused %d scans, want a bounded number", calls)
	}
}

func TestRunMarksIssueLessTargetedMessagesPublishedWithoutRepublishing(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	target := "session:planner-session"
	created := appendEvent(t, database, broker, model.Event{
		Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.MessageEventPayload{Message: model.Message{
			ID: "5a660655-04ad-4ce0-8a9b-93dd03c412b7", Body: "Review this", Target: &target,
		}},
	})
	delivery := appendEvent(t, database, broker, model.Event{
		Type: "message.delivery", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.MessageDeliveryEventPayload{
			MessageID: "5a660655-04ad-4ce0-8a9b-93dd03c412b7", Attempt: 1, Delivery: "btw", SessionID: "planner-session", Target: target, State: "sent",
		},
	})
	answered := appendEvent(t, database, broker, model.Event{
		Type: "message.answered", Actor: model.Actor{Kind: "session", ID: "planner-session"},
		Payload: model.MessageEventPayload{Message: model.Message{
			ID: "8f14e45f-ceea-467a-9c1e-1b4d9a3f1c2b", Body: "Ready.", Target: &target,
		}},
	})
	publisher := &recordingPublisher{}
	stop := run(t, database, publisher, broker)
	defer stop()

	waitFor(t, "ownerless message publication settlement", func() bool {
		return publishedAt(t, database, created.ID) != nil &&
			publishedAt(t, database, delivery.ID) != nil &&
			publishedAt(t, database, answered.ID) != nil
	})
	if items := publisher.all(); len(items) != 0 {
		t.Fatalf("issue-less messages published %d NATS envelopes, want 0: %#v", len(items), items)
	}
}

// A priority's write appends an event with no owner (api/priorities.go priorityEvent): the outbox
// finds no destination for it, sends nothing, and settles it published.
func TestRunSettlesAPriorityEventPublishedWithoutASend(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	alice := model.Actor{Kind: "user", ID: "alice"}
	created := appendEvent(t, database, broker, model.Event{
		Type: "priority.updated", Actor: alice,
		Payload: model.PriorityEventPayload{ID: "ship-the-daemon", Change: model.PriorityCreated},
	})
	deleted := appendEvent(t, database, broker, model.Event{
		Type: "priority.updated", Actor: alice,
		Payload: model.PriorityEventPayload{ID: "ship-the-daemon", Change: model.PriorityDeleted},
	})
	for _, event := range []model.Event{created, deleted} {
		if event.Notify || event.IssueKey != nil || event.ArtifactID != nil || event.ProjectKey != nil {
			t.Fatalf("priority event %d = notify %t owner %v/%v/%v, want no owner and no wake",
				event.ID, event.Notify, event.IssueKey, event.ArtifactID, event.ProjectKey)
		}
	}
	publisher := &recordingPublisher{}
	stop := run(t, database, publisher, broker)
	defer stop()

	waitFor(t, "ownerless priority event publication settlement", func() bool {
		return publishedAt(t, database, created.ID) != nil && publishedAt(t, database, deleted.ID) != nil
	})
	if items := publisher.all(); len(items) != 0 {
		t.Fatalf("priority events published %d NATS envelopes, want 0: %#v", len(items), items)
	}
}

func TestRunSettlesAReferencesPublishedEventWithoutASend(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	event := appendEvent(t, database, broker, model.Event{
		Type: "references.published", Actor: model.Actor{Kind: "system", ID: "block-index"},
		Payload: model.ReferencesPublishedEventPayload{
			ArtifactID: "00000000-0000-4000-8000-000000000001", Version: 1, VersionEventID: new(int64(1)),
		},
	})
	publisher := &recordingPublisher{}
	stop := run(t, database, publisher, broker)
	defer stop()
	waitFor(t, "ownerless reference publication settlement", func() bool {
		return publishedAt(t, database, event.ID) != nil
	})
	if items := publisher.all(); len(items) != 0 {
		t.Fatalf("references.published sent %d NATS envelopes, want none: %#v", len(items), items)
	}
}

// run runs an outbox on database, publishing through publisher, until the returned func stops it.
func run(t *testing.T, database *store.Store, publisher Publisher, broker *events.Broker) func() {
	t.Helper()
	return runOn(t, outboxOn(database, publisher, broker))
}

// outboxOn is the outbox run runs: on database, publishing through publisher, its LISTEN
// connection on database's pool and every role's holder held (withHeldRoles). The attempt test
// builds it here to set a hook (restReading) before Run starts; a test that needs other Deps, as
// the idle test does, builds its own with New. Either runs it with runOn.
func outboxOn(database *store.Store, publisher Publisher, broker *events.Broker) *Outbox {
	return New(withHeldRoles(Deps{Store: database, Publisher: publisher, Broker: broker, Listen: database.Pool.Listener}))
}

// runDeps runs New(deps) until the returned func stops it (runOn). A test that needs more of
// Deps than run's store, publisher and broker - a metrics counter among them - builds it itself
// and calls this.
func runDeps(t *testing.T, deps Deps) func() {
	t.Helper()
	return runOn(t, New(deps))
}

// runOn runs outbox until the returned func stops it, which waits for Run to return through
// the shared wait, with no span of its own. (runOutbox, beside the throughput test, runs one as
// cmd/dispatch wires it.)
func runOn(t *testing.T, outbox *Outbox) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { outbox.Run(ctx); close(done) }()
	return func() {
		cancel()
		testwait.Receive(t, "the outbox's Run to return once its context ended", done)
	}
}

// runResting installs the timer clock and rest reader before starting Run.
func runResting(t *testing.T, outbox *Outbox, timers *clocktest.Fake) (stop func(), atRest func(string)) {
	t.Helper()
	outbox.clock = timers
	atRest = restReading(t, outbox)
	return runOn(t, outbox), atRest
}

// notify coalesces hook calls while a wake is already buffered.
func notify(wake chan<- struct{}) func() {
	return func() {
		select {
		case wake <- struct{}{}:
		default:
		}
	}
}

// appendEvent appends event through broker in a transaction of its own, and returns it as appended.
func appendEvent(t *testing.T, database *store.Store, broker *events.Broker, event model.Event) model.Event {
	t.Helper()
	return appendEvents(t, database, broker, event)[0]
}

// appendEvents appends written through broker in one transaction, in order, so a batch that reads
// one of them reads them all, and returns them as appended.
func appendEvents(t *testing.T, database *store.Store, broker *events.Broker, written ...model.Event) []model.Event {
	t.Helper()
	tx, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin event transaction: %v", err)
	}
	defer tx.Rollback(context.Background())
	appended := make([]model.Event, len(written))
	if err := store.RunWrite(context.Background(), tx, func(batch *store.WriteBatch) error {
		for i, event := range written {
			if err := broker.QueueAppend(batch, event, func(event model.Event) { appended[i] = event }); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("append events: %v", err)
	}
	if err := tx.Commit(context.Background()); err != nil {
		t.Fatalf("commit event: %v", err)
	}
	return appended
}

func seedIssue(t *testing.T, database *store.Store, key string, route *string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `insert into projects (key, name, default_assignee) values ('TT', 'Test', 'alice')`); err != nil {
		t.Fatalf("create project: %v", err)
	}
	if _, err := database.Pool.Exec(context.Background(), `
		insert into issues (key, project_key, number, title, route, created_by, rank)
		values ($1, 'TT', 1, 'Test issue', $2, '{"kind":"user","id":"alice"}', 'U')
	`, key, route); err != nil {
		t.Fatalf("create issue: %v", err)
	}
}

// seedAsk inserts an ask the way every insert site does: the row plus its author as
// a follower when the author is a session.
func seedAsk(t *testing.T, database *store.Store, issueKey string, author model.Actor, question string) string {
	t.Helper()
	authorJSON, err := json.Marshal(author)
	if err != nil {
		t.Fatalf("encode ask author: %v", err)
	}
	var id string
	if err := database.Pool.QueryRow(context.Background(), `
		insert into asks (issue_key, author, question) values ($1, $2, $3) returning id
	`, issueKey, authorJSON, question).Scan(&id); err != nil {
		t.Fatalf("create ask: %v", err)
	}
	if author.Kind != "session" || author.ID == "" {
		return id
	}
	inFollowTransaction(t, database, func(tx pgx.Tx) error {
		_, err := asks.Follow(context.Background(), tx, id, author.ID, author, fixtureTime, graphstore.NoEvent)
		return err
	})
	return id
}

func seedFollower(t *testing.T, database *store.Store, askID, sessionID string) {
	t.Helper()
	inFollowTransaction(t, database, func(tx pgx.Tx) error {
		_, err := asks.Follow(context.Background(), tx, askID, sessionID,
			model.Actor{Kind: "session", ID: sessionID}, fixtureTime, graphstore.NoEvent)
		return err
	})
}

// inFollowTransaction runs follow in a transaction of its own and commits it: a follow writes
// its session's node beside the follower row, and the store writes only inside a transaction.
func inFollowTransaction(t *testing.T, database *store.Store, follow func(pgx.Tx) error) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the follow: %v", err)
	}
	defer tx.Rollback(ctx)
	if err := follow(tx); err != nil {
		t.Fatalf("follow ask: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the follow: %v", err)
	}
}

func seedComment(t *testing.T, database *store.Store, issueKey string, author model.Actor, body string, replyTo *string) string {
	t.Helper()
	authorJSON, err := json.Marshal(author)
	if err != nil {
		t.Fatalf("encode comment author: %v", err)
	}
	var id string
	if err := database.Pool.QueryRow(context.Background(), `
		insert into comments (issue_key, author, body, reply_to) values ($1, $2, $3, $4) returning id::text
	`, issueKey, authorJSON, body, replyTo).Scan(&id); err != nil {
		t.Fatalf("create comment: %v", err)
	}
	return id
}

func seedMessage(t *testing.T, database *store.Store, issueKey string, author model.Actor, body string, replyTo *string) string {
	t.Helper()
	authorJSON, err := json.Marshal(author)
	if err != nil {
		t.Fatalf("encode message author: %v", err)
	}
	var id string
	if err := database.Pool.QueryRow(context.Background(), `
		insert into messages (issue_key, author, body, in_reply_to) values ($1, $2, $3, $4) returning id::text
	`, issueKey, authorJSON, body, replyTo).Scan(&id); err != nil {
		t.Fatalf("create message: %v", err)
	}
	return id
}

func publishedAt(t *testing.T, database *store.Store, eventID int64) *time.Time {
	t.Helper()
	var value *time.Time
	if err := database.Pool.QueryRow(context.Background(), `select published_at from events where id = $1`, eventID).Scan(&value); err != nil {
		t.Fatalf("read publication timestamp: %v", err)
	}
	return value
}

// outboxTestParallelism is how many of this package's tests run at once when the command line
// names no -parallel. Each test has a database of its own (storetest.Open) and its own NATS server
// or account, and run alone it spends almost all its time waiting: on a 4-CPU pod the package's
// test process used 15-28 CPU-s over 377-504 s of wall (0.05 of a core), so go test's default of
// GOMAXPROCS (four on CI's runner) would leave the waits mostly serial.
//
// Tests run in parallel unless they change shared process state (for example the
// default logger), or their "Not parallel:" comment gives another reason.
//
// A test's wait for a fact is bounded by the test binary's deadline alone (waitFor,
// testwait.Until, testwait.Receive, testwait.Context). Publisher renewal, loss,
// takeover and retry rows read the work done at deadlines on a fake clock. In
// TestAStoppedOutboxHandsThePublisherToTheOtherAtOnce neither timer clock moves:
// the standby takes the hold on the release notification, not a timer.
//
// The remaining wall-clock dependencies are:
//   - The rows that put a mention back in flight set claimed_at to the database's now().
//     The product reads the claim as live for model.DeliveryClaimLapse (60 s), and these
//     rows scan or pass at once after writing it. The agedUnnamedAttempts rows instead read
//     from a frozen database clock.
//
// TestTheOutboxDoesNotScanWhileIdle keeps a named 12 s span to catch a periodic
// scan on the wall clock that the outbox's timer state cannot expose. Its back-off
// is due on the database's clock, and the test moves the retry timer itself.
//
// go test parses its flags inside m.Run, so a -parallel on the command line still wins.
const outboxTestParallelism = 8

func TestMain(m *testing.M) {
	api.PanicOnMisnamedAbsentForTest()
	if err := flag.Set("test.parallel", strconv.Itoa(outboxTestParallelism)); err != nil {
		panic("set this package's default -parallel: " + err.Error())
	}
	os.Exit(storetest.Main(m))
}

// waitFor waits until condition holds. Its one bound is the test binary's deadline less testwait's
// margin (testwait.Until). Use the product's clock or a causal witness for timing verdicts.
func waitFor(t *testing.T, what string, condition func() bool) {
	t.Helper()
	testwait.Until(t, what, func() (struct{}, bool) { return struct{}{}, condition() })
}

func TestRunRoutesChangedDocumentAskAnswerToFollower(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	var artifactID string
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (project_key, slug, name, kind, created_by)
		values ('TT', 'notes-md', 'notes.md', 'doc', '{"kind":"user","id":"alice"}')
		returning id::text
	`).Scan(&artifactID); err != nil {
		t.Fatalf("create document: %v", err)
	}
	var askID string
	if err := database.Pool.QueryRow(ctx, `
		insert into asks (artifact_id, author, question)
		values ($1, '{"kind":"session","id":"session-asker"}', 'Ship it?')
		returning id::text
	`, artifactID).Scan(&askID); err != nil {
		t.Fatalf("create document ask: %v", err)
	}
	seedFollower(t, database, askID, "session-asker")
	previous := model.AskAnswer{User: "alice", Selected: []string{"Hold"}, At: time.Unix(1, 0).UTC()}
	current := model.AskAnswer{User: "alice", Selected: []string{"Ship"}, At: time.Unix(2, 0).UTC()}
	ask := model.Ask{
		ID:         askID,
		ArtifactID: new(artifactID),
		Question:   "Ship it?",
		State:      "answered",
		Answer:     &current,
	}
	event := appendEvent(t, database, broker, model.Event{
		ArtifactID: new(artifactID),
		Type:       "ask.answered",
		Actor:      model.Actor{Kind: "user", ID: "alice"},
		Payload: model.AskAnsweredEventPayload{
			AskEventPayload: model.NewAskEventPayload(ask, model.ReferenceChanges{}, ""),
			PreviousAnswer:  &previous,
		},
	})
	publisher := &recordingPublisher{}
	stop := run(t, database, publisher, broker)
	defer stop()

	waitFor(t, "changed document answer publication", func() bool {
		return len(publisher.all()) == 2 && publishedAt(t, database, event.ID) != nil
	})
	follower := publisher.all()[1]
	if follower.Topic != "notifications.agent.session-asker" || follower.InReplyTo != askID {
		t.Fatalf("changed answer follower route = (%q, %q)", follower.Topic, follower.InReplyTo)
	}
	var forwarded struct {
		Payload struct {
			PreviousAnswer *model.AskAnswer `json:"previous_answer"`
		} `json:"payload"`
	}
	if err := json.Unmarshal([]byte(follower.Payload), &forwarded); err != nil {
		t.Fatalf("decode changed answer envelope: %v", err)
	}
	if forwarded.Payload.PreviousAnswer == nil || forwarded.Payload.PreviousAnswer.Selected[0] != "Hold" {
		t.Fatalf("changed answer payload = %#v", forwarded.Payload)
	}
}
