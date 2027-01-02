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

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/writequeue"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames/subjectnamestest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/testwait"
)

func answered(err error) <-chan error {
	answer := make(chan error, 1)
	answer <- err
	return answer
}

type publishOnly struct{ envoybustest.NoBatches }

func (publishOnly) Request(subject string, _ contracts.Envelope, _ envoybustest.RequestOptions) <-chan error {
	return answered(fmt.Errorf("test publisher serves no Request (to %q)", subject))
}

func (publishOnly) PublishStoredAsync(subject string, _ contracts.Envelope, _ string, _ *envoybustest.KeptCopyIdentity) <-chan error {
	return answered(fmt.Errorf("test publisher serves no stored publish (to %q)", subject))
}

func (publishOnly) AcknowledgedAt(<-chan error) time.Time { return time.Time{} }

func (publishOnly) Probe(time.Duration) error { return nil }

func (publishOnly) Connected() bool { return true }

func (publishOnly) ConnectionChanged() <-chan struct{} { return nil }

type deadlineWindow struct {
	envoybustest.Sender
	deadline func() time.Time
}

func (w deadlineWindow) PublishBatchAsync(ctx context.Context, items []envoybustest.BatchItem) envoybustest.BatchSends {
	if w.passed() {
		answer := make(chan envoybustest.BatchOutcome, 1)
		answer <- envoybustest.BatchOutcome{Err: fmt.Errorf("test window: %w", envoybustest.ErrWindowDeadline)}
		return envoybustest.FanOutBatch(len(items), answer)
	}
	return w.Sender.PublishBatchAsync(ctx, items)
}

func (w deadlineWindow) passed() bool {
	return w.deadline != nil && !defaultHoldClock().Now().Before(w.deadline())
}

func defaultHoldClock() clock.Clock { return (&Outbox{}).holdTime() }

func (w deadlineWindow) PublishAsync(item contracts.Envelope) <-chan error {
	if w.passed() {
		return answered(fmt.Errorf("test window: %w", envoybustest.ErrWindowDeadline))
	}
	return w.Sender.PublishAsync(item)
}

func (w deadlineWindow) Request(subject string, item contracts.Envelope, opts envoybustest.RequestOptions) <-chan error {
	if w.passed() {
		return answered(fmt.Errorf("test window: %w", envoybustest.ErrWindowDeadline))
	}
	return w.Sender.Request(subject, item, opts)
}

func (w deadlineWindow) PublishStoredAsync(subject string, item contracts.Envelope, msgID string, identity *envoybustest.KeptCopyIdentity) <-chan error {
	if w.passed() {
		return answered(fmt.Errorf("test window: %w", envoybustest.ErrWindowDeadline))
	}
	return w.Sender.PublishStoredAsync(subject, item, msgID, identity)
}

func storedEnvelopes(items []envoybustest.BatchItem) []contracts.Envelope {
	stored := make([]contracts.Envelope, len(items))
	for i, item := range items {
		stored[i] = item.Item
		stored[i].Topic = item.Subject
	}
	return stored
}

func relayBatch(sends envoybustest.BatchSends, act func(envoybustest.BatchOutcome)) envoybustest.BatchSends {
	outcome := make(chan envoybustest.BatchOutcome, 1)
	go func() {
		answered := <-sends.Outcome
		act(answered)
		outcome <- answered
	}()
	return envoybustest.BatchSends{Answers: sends.Answers, Outcome: outcome}
}

var fixtureTime = time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)

var (
	passedDeadline = time.Unix(0, 0).UTC()
	openDeadline   = time.Date(9999, time.December, 31, 0, 0, 0, 0, time.UTC)
)

type unfenced struct{}

func (unfenced) Deadline() time.Time { return openDeadline }

type resumedPastTheDeadline struct{ unfenced }

func (resumedPastTheDeadline) Deadline() time.Time { return passedDeadline }

var errMentionPending = errors.New("a mention's delivery is still undecided")

// publish sends one event's copies as a batch of it alone would, deciding each copy of a comment
// with delivery intents by its mentions (decideIntentCopy), and leaves the intents' own sends, the
// relay's to make, out.
func publish(ctx context.Context, deps Deps, event model.Event, slug string, routing routing, delivered recordedSet) error {
	if event.IssueKey == nil && event.ArtifactID == nil && event.Project == "" {
		return nil
	}
	item, err := envelope(event, slug, nil)
	if err != nil {
		return err
	}
	single := &batchEvent{
		pendingEvent: pendingEvent{event: event, slug: slug, routing: routing},
		item:         item,
		delivered:    delivered,
	}
	want := newWanted()
	_, _ = eventDestinations(single, want)
	found, err := loadLookups(ctx, deps.Store.Pool, deps.relaying, want)
	if err != nil {
		return err
	}
	to, resolveErr := eventDestinations(single, found)
	single.destinationsOf = to.list
	resolveRoleHolders(ctx, deps, []*batchEvent{single})
	sender := deps.Publisher.WindowUntil(nil)
	var failures []error
	waits := false
	for _, dest := range single.destinationsOf {
		if delivered.has(dest.subject) || dest.intent != nil {
			continue
		}
		send := &chainSend{event: single, dest: dest}
		if dest.postIntentComment != "" {
			decided, err := decideIntentCopy(ctx, deps, send)
			if err != nil {
				return err
			}
			waits = waits || decided == waiting
			if decided != unsent {
				continue
			}
		}
		routed := item
		routed.Topic = dest.subject
		if send.intentKey != "" {
			routed.DedupeKey = send.intentKey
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
			answer = dest.forward.send(ctx, deps, sender, classifyOutboxRoleCopy(routed, single.event, dest.role), newKeptHandovers())
		}
		answerErr, err := testwait.ReceiveInHelper("publish", "the answer to "+dest.subject, answer)
		if err != nil {
			return err
		}
		if err := answerErr; err != nil && !errors.Is(err, envoybustest.ErrRefused) {
			failures = append(failures, fmt.Errorf("%s %q: %w", dest.label, dest.id, err))
		}
	}
	if err := errors.Join(append(failures, resolveErr)...); err != nil {
		return err
	}
	if waits {
		return errMentionPending
	}
	return nil
}

func routeTopics(t *testing.T, database *store.Store, event model.Event, add func(model.Event, routing, lookup, *destinations) error) []string {
	t.Helper()
	want := newWanted()
	_ = add(event, routing{}, want, &destinations{seen: map[string]struct{}{}})
	found, err := loadLookups(context.Background(), database.Pool, nil, want)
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

func (p *recordingPublisher) WindowUntil(deadline func() time.Time) envoybustest.Sender {
	return deadlineWindow{Sender: p, deadline: deadline}
}

func (p *recordingPublisher) PublishAsync(item contracts.Envelope) <-chan error {
	if !envoybustest.StreamCaptures(item.Topic) {
		return answered(fmt.Errorf("%w: %q", envoybustest.ErrNotCaptured, item.Topic))
	}
	return answered(p.Publish(item))
}

func (p *recordingPublisher) Request(subject string, item contracts.Envelope, _ envoybustest.RequestOptions) <-chan error {
	keyed := strings.HasPrefix(item.DedupeKey, contracts.RoleForwardDedupePrefix) ||
		strings.HasPrefix(item.DedupeKey, contracts.AgentSendDedupeKey(roleHolder, ""))
	if subject != contracts.LegacyAgentSubject(roleHolder) || !keyed {
		return answered(fmt.Errorf("a Request to %q with dedupe key %q is no role forward to %s", subject, item.DedupeKey, roleHolder))
	}
	return answered(p.Publish(item))
}

func (p *recordingPublisher) PublishAutomaticEnvelope(ctx context.Context, holder, subject string, item contracts.Envelope, msgID string, keep envoybustest.Keep) (envoybustest.StoredAck, error) {
	return p.PublishAutomaticEnvelopeUntil(ctx, holder, subject, item, msgID, keep, nil)
}

func (p *recordingPublisher) PublishAutomaticEnvelopeUntil(_ context.Context, _, _ string, item contracts.Envelope, _ string, _ envoybustest.Keep, _ func() time.Time) (envoybustest.StoredAck, error) {
	return envoybustest.StoredAck{}, p.Publish(item)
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

func (p *blockingFailPublisher) WindowUntil(deadline func() time.Time) envoybustest.Sender {
	return deadlineWindow{Sender: p, deadline: deadline}
}

func (p *blockingFailPublisher) PublishAsync(item contracts.Envelope) <-chan error {
	return answered(p.Publish(item))
}

func (p *blockingFailPublisher) Request(_ string, item contracts.Envelope, _ envoybustest.RequestOptions) <-chan error {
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
		Payload: answeredPayload(model.Ask{
			ID:       askID,
			IssueKey: new("T-1"),
			Question: "Should the dispatcher publish this answer?",
			Urgency:  "blocking",
			State:    "answered",
			Answer:   &model.AskAnswer{User: "alice", Selected: []string{"Keep the limits"}, Text: new("No, agents are stuffing too much text into asks.")},
		}),
	})
	publisher := &recordingPublisher{}
	stop := run(t, database, publisher, broker)
	defer stop()

	waitFor(t, "ask answer publication", func() bool {
		return len(publisher.all()) == 2 && publishedAt(t, database, event.ID) != nil
	})
	if asker := publisher.all()[1]; asker.Topic != "notifications.agent.session-asker" || asker.InReplyTo != askID {
		t.Fatalf("asker route = (%q, %q)", asker.Topic, asker.InReplyTo)
	}
	item := publisher.all()[0]
	if item.EventID != fmt.Sprintf("dispatch-%d", event.ID) || item.SourceEventID != fmt.Sprint(event.ID) {
		t.Fatalf("event identity = (%q, %q)", item.EventID, item.SourceEventID)
	}
	if item.Source != "dispatch" || item.Topic != "notifications.dispatch.issue.TT.T-1.ask.answered" {
		t.Fatalf("source/topic = (%q, %q)", item.Source, item.Topic)
	}
	if item.InReplyTo != askID || item.Urgency != "blocking" {
		t.Fatalf("answer metadata = (%q, %q)", item.InReplyTo, item.Urgency)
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
		Payload: model.IssueDeployedEventPayload{
			Repo: "acme/widgets", Number: 501, RunID: 900, CompletedAt: time.Date(2024, 1, 1, 2, 10, 0, 0, time.UTC),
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
	if len(items) != 1 {
		t.Fatalf("published %d envelopes, want the issue subject alone: %#v", len(items), items)
	}
	item := items[0]
	if item.Source != "dispatch" || item.Topic != "notifications.dispatch.issue.TT.T-1.issue.deployed" {
		t.Fatalf("source/topic = (%q, %q), want dispatch on notifications.dispatch.issue.TT.T-1.issue.deployed", item.Source, item.Topic)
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
				return answeredPayload(model.Ask{ID: askID, IssueKey: new("T-1"), Question: "Ship it?", State: "answered"})
			},
			wantTopics: []string{
				"notifications.dispatch.issue.TT.T-1.ask.answered",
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
				"notifications.dispatch.issue.TT.T-1.comment.created",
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
				"notifications.dispatch.issue.TT.T-1.ask.edited",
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
			stop := runGuarded(t, database, publisher, broker)
			defer stop()

			waitFor(t, "follower publication", func() bool {
				return len(publisher.all()) == len(tc.wantTopics) && publishedAt(t, database, event.ID) != nil
			})
			if got := topicsOf(publisher.all()); !slices.Equal(slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(tc.wantTopics))) {
				t.Fatalf("publications = %q, want one to each of %q", got, tc.wantTopics)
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
	changeFollower(t, database, askID, func(ctx context.Context, unsent *asks.Unsent, lock store.OwnerLock) (asks.Following, error) {
		return asks.Unfollow(ctx, unsent, lock, askID, "session-asker", model.Actor{Kind: "session", ID: "session-asker"}, time.Now())
	})
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"),
		Type:     "comment.created",
		Actor:    model.Actor{Kind: "user", ID: "alice"},
		Payload: model.CommentEventPayload{Comment: model.Comment{
			ID: "8f14e45f-ceea-467a-9c1e-1b4d9a3f1c2b", IssueKey: new("T-1"), Body: "Hold.", AskID: &askID,
		}},
	})
	publisher := &recordingPublisher{}
	stop := runGuarded(t, database, publisher, broker)
	defer stop()

	waitFor(t, "reply publication", func() bool {
		return publishedAt(t, database, event.ID) != nil
	})
	if got, want := topicsOf(publisher.all()), []string{
		"notifications.dispatch.issue.TT.T-1.comment.created",
		"notifications.agent.session-replier",
	}; !slices.Equal(slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(want))) {
		t.Fatalf("publications after the asker unfollowed = %v, want one to each of %v", got, want)
	}
}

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
				Payload: model.AskFollowerEventPayload{AskID: "5a660655-04ad-4ce0-8a9b-93dd03c412b7", SessionID: "session-asker"},
			}
			if got := routeTopics(t, database, event, addAuthorRoutes); !reflect.DeepEqual(got, []string{"notifications.agent.session-asker"}) {
				t.Fatalf("%s routes = %#v, want the named session's own topic only", eventType, got)
			}
		})
	}
}

func TestACheckInChangeReachesTheNamedAndThePreviousSessionAlone(t *testing.T) {
	t.Parallel()
	alice := model.Actor{Kind: "user", ID: "alice"}
	named := model.Actor{Kind: "session", ID: "s-new"}
	change := func(actor model.Actor, kind, previous string) model.Event {
		return model.Event{IssueKey: new("T-1"), Type: model.CheckInChanged, Actor: actor, Payload: model.CheckInChangedPayload{
			CheckInID: "6b1f0c7e-2a4d-4c55-9a1e-0f3b8d2c7a10", ThreadID: "2d7c4f1a-8b3e-4e6d-a0c9-5f1e7b3d9c22",
			SessionID: named.ID, PreviousSessionID: previous, State: "active", Change: kind,
		}}
	}
	moved := func(previous string) model.Event {
		event := change(alice, model.CheckInChangeMoved, previous)
		payload := event.Payload.(model.CheckInChangedPayload)
		payload.PreviousThreadID = "9e4a1b2c-3d5f-4a6b-8c7d-0e1f2a3b4c5d"
		event.Payload = payload
		return event
	}
	for _, tc := range []struct {
		name    string
		route   *string
		arrange func(t *testing.T, database *store.Store, broker *events.Broker) []recipientCheck
	}{
		{
			name: "a person's move reaches the named session, and the former session too where the move changed it",
			arrange: func(t *testing.T, database *store.Store, broker *events.Broker) []recipientCheck {
				same := appendEvent(t, database, broker, moved(""))
				other := appendEvent(t, database, broker, moved("s-old"))
				return []recipientCheck{{event: same, want: []string{"s-new"}}, {event: other, want: []string{"s-new", "s-old"}}}
			},
		},
		{
			name: "a claim takeover that the new session wrote reaches it and the session that lost the check-in",
			arrange: func(t *testing.T, database *store.Store, broker *events.Broker) []recipientCheck {
				takeover := appendEvent(t, database, broker, change(named, "claim_takeover", "s-old"))
				return []recipientCheck{{event: takeover, want: []string{"s-new", "s-old"}}}
			},
		},
		{
			name:  "a person's change on a routed issue reaches the named session and not the issue's route",
			route: new("session:s-route"),
			arrange: func(t *testing.T, database *store.Store, broker *events.Broker) []recipientCheck {
				paused := appendEvent(t, database, broker, change(alice, "paused", ""))
				control := appendEvent(t, database, broker, model.Event{IssueKey: new("T-1"), Type: "thread.follower_added", Actor: alice,
					Payload: model.ThreadFollowerEventPayload{CommentID: "2d7c4f1a-8b3e-4e6d-a0c9-5f1e7b3d9c22", SessionID: named.ID, By: alice}})
				return []recipientCheck{{event: paused, want: []string{"s-new"}}, {event: control, want: []string{"s-route", "s-new"}}}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			broker := events.NewBroker()
			seedIssue(t, database, "T-1", tc.route)
			checks := tc.arrange(t, database, broker)
			checkSessionRecipients(t, database, checks)
			for _, check := range checks {
				topics := readEventRow(t, database, check.event.ID).destinations
				others := slices.DeleteFunc(slices.Clone(topics), func(topic string) bool { return strings.HasPrefix(topic, contracts.AgentTopicPrefix) })
				switch {
				case check.event.Type == model.CheckInChanged && len(others) != 0:
					t.Fatalf("the check-in change was published to %v beside its sessions' topics, want its sessions' topics alone", others)
				case check.event.Type != model.CheckInChanged && len(others) == 0:
					t.Fatalf("the %s event was published to %v, want its issue's topics too", check.event.Type, topics)
				}
			}
		})
	}
}

func TestACheckInReminderReachesNoSessionOrPerson(t *testing.T) {
	t.Parallel()
	person := model.Actor{Kind: "user", ID: "p@example.com"}
	follower := model.Actor{Kind: "session", ID: "s-b"}
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	root := seedThreadComment(t, database, "T-1", "", person, nil)
	chooseThread(t, database, root, follower.ID, true)
	reminder := appendEvent(t, database, broker, model.Event{Type: model.CheckInReminded,
		Actor: model.Actor{Kind: "session", ID: "s-a"}, Payload: model.CheckInRemindedPayload{
			Issue: "T-1", CheckInID: "6b1f0c7e-2a4d-4c55-9a1e-0f3b8d2c7a10", ThreadID: root, SessionID: "s-a",
			DueAt: fixtureTime, RecordedAt: fixtureTime.Add(time.Minute), Text: "Ask s-b and p@example.com what merged.",
		}})
	reply := seedThreadComment(t, database, "T-1", "", person, &root)
	control := appendCommentEvent(t, database, broker, "comment.created", person, model.Comment{ID: reply, ReplyTo: &root})
	checkSessionRecipients(t, database, []recipientCheck{{event: reminder}, {event: control, want: []string{follower.ID}}})
	if topics := readEventRow(t, database, reminder.ID).destinations; len(topics) != 0 {
		t.Fatalf("the reminder was published to %v, want no topic at all", topics)
	}
}

func TestPublishPreviousClaimantTellsTheSessionThatLostTheClaim(t *testing.T) {
	t.Parallel()
	previous := &model.IssueClaim{
		Actor: model.Actor{Kind: "session", ID: "session-one"},
		At:    time.Date(2026, 9, 24, 5, 0, 0, 0, time.UTC),
	}
	for _, tc := range []struct {
		name      string
		eventType string
		actor     model.Actor
		payload   model.IssueClaimEventPayload
		want      []string
	}{
		{
			name:      "takeover",
			eventType: "issue.claimed",
			actor:     model.Actor{Kind: "session", ID: "session-two"},
			payload:   model.IssueClaimEventPayload{Reason: "takeover", Previous: previous},
			want:      []string{"notifications.agent.session-one"},
		},
		{
			name:      "human release",
			eventType: "issue.released",
			actor:     model.Actor{Kind: "user", ID: "alice"},
			payload:   model.IssueClaimEventPayload{Reason: "released", Previous: previous},
			want:      []string{"notifications.agent.session-one"},
		},
		{
			name:      "holder releases its own claim",
			eventType: "issue.released",
			actor:     model.Actor{Kind: "session", ID: "session-one"},
			payload:   model.IssueClaimEventPayload{Reason: "released", Previous: previous},
			want:      []string{},
		},
		{
			name:      "first claim on an unclaimed issue",
			eventType: "issue.claimed",
			actor:     model.Actor{Kind: "session", ID: "session-one"},
			payload:   model.IssueClaimEventPayload{Reason: "claimed"},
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

func itemOn(t *testing.T, items []contracts.Envelope, topic string) contracts.Envelope {
	t.Helper()
	var found []contracts.Envelope
	for _, item := range items {
		if item.Topic == topic {
			found = append(found, item)
		}
	}
	if len(found) != 1 {
		t.Fatalf("%d publications to %s among %q, want one", len(found), topic, topicsOf(items))
	}
	return found[0]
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

	waitFor(t, "comment publication", func() bool { return len(publisher.all()) == 1 })
	if summary := publisher.all()[0].PayloadSummary; summary != "T-1 comment created: Tighten this paragraph" {
		t.Fatalf("payload summary = %q", summary)
	}
}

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
		return len(publisher.all()) == len(written) && publishedAt(t, database, written[len(written)-1].ID) != nil
	})
	want := map[string]string{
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
	stop := runGuarded(t, database, publisher, broker)
	defer stop()

	waitFor(t, "the create's and the delete's publication", func() bool {
		return publishedAt(t, database, created.ID) != nil && publishedAt(t, database, deleted.ID) != nil
	})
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
		if strings.HasPrefix(destination, "notifications.dispatch.issue.TT.T-1.") {
			destination = "notifications.dispatch.issue.TT.T-1"
		}
		reached[event.ID] = append(reached[event.ID], destination)
		order[destination] = append(order[destination], event.ID)
	}
	destinations := []string{contracts.LegacyAgentSubject(strings.TrimPrefix(route, "session:")), "notifications.dispatch.issue.TT.T-1"}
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
		return len(publisher.all()) == 1 && publishedAt(t, database, event.ID) != nil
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
	stop := runGuarded(t, database, publisher, broker)
	defer stop()

	waitFor(t, "ask author route publication", func() bool {
		return len(publisher.all()) == 3 && publishedAt(t, database, event.ID) != nil
	})
	items := publisher.all()
	if items[0].Topic != "notifications.dispatch.issue.TT.T-1.comment.created" {
		t.Fatalf("issue topic = %q", items[0].Topic)
	}
	itemOn(t, items, subjectnamestest.RoleTopic("legion-controller-x"))
	if asker := itemOn(t, items, "notifications.agent.session-asker"); asker.InReplyTo != askID {
		t.Fatalf("ask author route in_reply_to = %q, want %q", asker.InReplyTo, askID)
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

	waitFor(t, "comment author route publication", func() bool {
		return len(publisher.all()) == 2 && publishedAt(t, database, event.ID) != nil
	})
	items := publisher.all()
	if items[0].Topic != "notifications.dispatch.issue.TT.T-1.comment.created" {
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

	waitFor(t, "message author route publication", func() bool {
		return len(publisher.all()) == 2 && publishedAt(t, database, event.ID) != nil
	})
	items := publisher.all()
	if items[0].InReplyTo != rootID {
		t.Fatalf("message reply in_reply_to = %q, want %q", items[0].InReplyTo, rootID)
	}
	if items[1].Topic != "notifications.agent.session-writer" {
		t.Fatalf("message author route topic = %q, want %q", items[1].Topic, "notifications.agent.session-writer")
	}
}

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
	stop := runGuarded(t, database, publisher, broker)
	defer stop()

	waitFor(t, "answered reply publication", func() bool {
		return len(publisher.all()) == 3 && publishedAt(t, database, event.ID) != nil
	})
	items := publisher.all()
	wantTopics := []string{
		"notifications.dispatch.issue.TT.T-1.message.answered",
		subjectnamestest.RoleTopic("legion-controller-x"),
		"notifications.agent.session-writer",
	}
	for _, want := range wantTopics {
		item := itemOn(t, items, want)
		if item.InReplyTo != rootID {
			t.Fatalf("publication to %s in_reply_to = %q, want %q", want, item.InReplyTo, rootID)
		}
		if !strings.Contains(item.PayloadSummary, "Looks great, ship it.") {
			t.Fatalf("publication to %s payload_summary = %q, want the reply body", want, item.PayloadSummary)
		}
	}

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
	waitFor(t, "targeted answer publication", func() bool {
		return len(publisher.all()) == 4 && publishedAt(t, database, quiet.ID) != nil
	})
	if got, want := topicsOf(publisher.all()[3:]), []string{"notifications.dispatch.issue.TT.T-1.message.answered"}; !slices.Equal(got, want) {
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
	stop := runGuarded(t, database, publisher, broker)
	defer stop()

	waitFor(t, "nested reply author route publication", func() bool {
		return len(publisher.all()) == 3 && publishedAt(t, database, event.ID) != nil
	})
	items := publisher.all()
	itemOn(t, items, "notifications.agent.session-writer")
	itemOn(t, items, "notifications.agent.session-editor")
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
	stop := runGuarded(t, database, publisher, broker)
	defer stop()

	waitFor(t, "comment resolution author route publication", func() bool {
		return len(publisher.all()) == 2 && publishedAt(t, database, event.ID) != nil
	})
	itemOn(t, publisher.all(), "notifications.agent.session-writer")
}

func TestAddAuthorRoutesSkipsAgentReplyingToItself(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	rootID := seedComment(t, database, "T-1", model.Actor{Kind: "session", ID: "session-writer"}, "Draft done.", nil)
	event := model.Event{
		Type:    "comment.created",
		Actor:   model.Actor{Kind: "session", ID: "session-writer"},
		Payload: model.CommentEventPayload{Comment: model.Comment{ReplyTo: new(rootID)}},
	}
	if got := routeTopics(t, database, event, addAuthorRoutes); len(got) != 0 {
		t.Fatalf("added %d author route(s) for an agent replying to itself, want 0: %#v", len(got), got)
	}
}

func TestAddAuthorRoutesSkipsSubscriptionRemovedWithoutASessionID(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedIssue(t, database, "T-1", nil)
	event := model.Event{
		Type:    "subscription.removed",
		Actor:   model.Actor{Kind: "user", ID: "alice"},
		Payload: model.SubscriptionRemovedEventPayload{By: model.Actor{Kind: "user", ID: "alice"}, Topics: []string{}},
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
		Payload: model.SubscriptionRemovedEventPayload{
			SessionID: "planner",
			By:        model.Actor{Kind: "user", ID: "alice"},
			Topics:    []string{"notifications.dispatch.issue.T-1.>"},
		},
	})
	publisher := &recordingPublisher{}
	stop := runGuarded(t, database, publisher, broker)
	defer stop()

	waitFor(t, "subscription.removed publication", func() bool {
		return len(publisher.all()) == 2 && publishedAt(t, database, event.ID) != nil
	})
	items := publisher.all()
	if items[0].Topic != "notifications.dispatch.issue.TT.T-1.subscription.removed" {
		t.Fatalf("issue topic = %q", items[0].Topic)
	}
	itemOn(t, items, "notifications.agent.planner")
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
		Payload: model.SubscriptionRemovedEventPayload{
			SessionID: "planner",
			By:        model.Actor{Kind: "user", ID: "alice"},
			Topics:    []string{"notifications.dispatch.issue.T-1.>"},
		},
	})
	publisher := &recordingPublisher{failTopic: "notifications.agent.planner"}
	stop, retryNow := startRetryTest(t, guardedOutboxOn(database, publisher, broker))
	defer stop()

	waitFor(t, "issue-topic publication despite the failing author route", func() bool {
		return len(publisher.all()) == 1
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
	if len(items) != 2 {
		t.Fatalf("published items after retry = %#v, want the issue subject and the author route once each", items)
	}
	if items[0].Topic != "notifications.dispatch.issue.TT.T-1.subscription.removed" {
		t.Fatalf("issue topic = %q, want notifications.dispatch.issue.TT.T-1.subscription.removed", items[0].Topic)
	}
	if items[1].Topic != "notifications.agent.planner" {
		t.Fatalf("retried author route topic = %q, want notifications.agent.planner", items[1].Topic)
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
	stop := runGuarded(t, database, publisher, broker)
	defer stop()

	waitFor(t, "cyclic reply_to publication", func() bool {
		return len(publisher.all()) == 2 && publishedAt(t, database, event.ID) != nil
	})
	itemOn(t, publisher.all(), "notifications.agent.session-writer")
}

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
			wantTopics:      []string{"notifications.dispatch.issue.TT.T-1.ask.resolved", subjectnamestest.RoleTopic("legion-controller-x"), "notifications.agent.session-asker"},
			wantRouteNotify: true,
		},
		{
			name:            "session resolution",
			actor:           model.Actor{Kind: "session", ID: "session-closer"},
			wantTopics:      []string{"notifications.dispatch.issue.TT.T-1.ask.resolved", "notifications.agent.session-asker"},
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
				Payload:  model.AskEventPayload{Ask: model.Ask{ID: askID, IssueKey: new("T-1"), Question: "Ship it?", State: "resolved"}},
			})
			publisher := &recordingPublisher{}
			stop := runGuarded(t, database, publisher, broker)
			defer stop()

			waitFor(t, "ask resolution publication", func() bool {
				return len(publisher.all()) == len(tc.wantTopics) && publishedAt(t, database, event.ID) != nil
			})
			items := publisher.all()
			if got := topicsOf(items); !slices.Equal(slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(tc.wantTopics))) {
				t.Fatalf("publications = %q, want one to each of %q", got, tc.wantTopics)
			}
			if issue := itemOn(t, items, tc.wantTopics[0]); issue.InReplyTo != askID {
				t.Fatalf("issue event in_reply_to = %q, want %q", issue.InReplyTo, askID)
			}
			if asker := itemOn(t, items, "notifications.agent.session-asker"); tc.wantRouteNotify && asker.InReplyTo != askID {
				t.Fatalf("author route in_reply_to = %q, want %q", asker.InReplyTo, askID)
			}
		})
	}
}

func TestAQuietAskResolutionReachesOnlyItsIssuesTopic(t *testing.T) {
	t.Parallel()
	const (
		issueTopic    = "notifications.dispatch.issue.TT.T-1.ask.resolved"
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
			event := model.Event{ID: 100, IssueKey: new("T-1"), Project: "TT", Type: "ask.resolved", Actor: alice, CreatedAt: fixtureTime, Payload: payload}
			event.Notify = events.NewBroker().Notify(event)
			raw, err := json.Marshal(event.Payload)
			if err != nil {
				t.Fatalf("encode payload: %v", err)
			}
			if event.Payload, err = model.DecodeEventPayload(event.Type, raw); err != nil {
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
		Payload: model.AskEventPayload{Ask: model.Ask{
			ID: askID, IssueKey: new("T-1"), Question: "Ship it?", State: "resolved",
			Resolution: &model.AskResolution{
				Kind:          "declined",
				Reason:        note,
				DispatchWords: model.DeclineDispatchWords,
				Actor:         person,
				At:            time.Unix(1, 0).UTC(),
			},
		}},
	})
	wantTopics := []string{
		"notifications.dispatch.issue.TT.T-1.ask.resolved",
		subjectnamestest.RoleTopic("legion-controller-x"),
		"notifications.agent.session-asker",
		"notifications.agent.session-replier",
	}
	publisher := &recordingPublisher{}
	stop := runGuarded(t, database, publisher, broker)
	defer stop()

	waitFor(t, "decline publication", func() bool {
		return len(publisher.all()) == len(wantTopics) && publishedAt(t, database, event.ID) != nil
	})
	items := publisher.all()
	if topics := topicsOf(items); !slices.Equal(slices.Sorted(slices.Values(topics)), slices.Sorted(slices.Values(wantTopics))) {
		t.Fatalf("published to %#v, want one to each of %#v", topics, wantTopics)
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
		{"role", "role:legion-controller-x", subjectnamestest.RoleTopic("legion-controller-x")},
		{"session", "session:5a660655-04ad-4ce0-8a9b-93dd03c412b7", "notifications.agent.5a660655-04ad-4ce0-8a9b-93dd03c412b7"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			broker := events.NewBroker()
			seedIssue(t, database, "T-1", &tc.route)
			event := appendEvent(t, database, broker, model.Event{
				IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
				Payload: model.MessageEventPayload{Message: model.Message{ID: "5a660655-04ad-4ce0-8a9b-93dd03c412b7", IssueKey: new("T-1"), Body: "Route this update"}},
			})
			publisher := &recordingPublisher{}
			stop := runGuarded(t, database, publisher, broker)
			defer stop()

			waitFor(t, "route publication", func() bool {
				return len(publisher.all()) == 2 && publishedAt(t, database, event.ID) != nil
			})
			items := publisher.all()
			if items[0].Topic != "notifications.dispatch.issue.TT.T-1.message.created" {
				t.Fatalf("issue topic = %q", items[0].Topic)
			}
			itemOn(t, items, tc.wantTopic)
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
		Payload: model.MessageEventPayload{Message: model.Message{
			ID: "5a660655-04ad-4ce0-8a9b-93dd03c412b7", IssueKey: new("T-1"), Body: "Target this update", Target: &target,
		}},
	})
	publisher := &recordingPublisher{}
	stop := run(t, database, publisher, broker)
	defer stop()

	waitFor(t, "targeted issue publication", func() bool {
		return len(publisher.all()) == 1 && publishedAt(t, database, event.ID) != nil
	})
	if got, want := topicsOf(publisher.all()), []string{"notifications.dispatch.issue.TT.T-1.message.created"}; !slices.Equal(got, want) {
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
			Payload: model.CommentEventPayload{Comment: model.Comment{ID: "comment-1", Body: "Now orphaned"}},
		}),
		appendEvent(t, database, broker, model.Event{
			IssueKey: new("T-1"), Type: "ask.anchor_refreshed", Actor: model.Actor{Kind: "user", ID: "alice"},
			Payload: model.AskEventPayload{Ask: model.Ask{ID: "ask-1", Question: "Now orphaned"}},
		}),
	}
	publisher := &recordingPublisher{}
	stop := run(t, database, publisher, broker)
	defer stop()

	waitFor(t, "anchor refresh issue publications", func() bool {
		return len(publisher.all()) == len(eventsToPublish) && publishedAt(t, database, eventsToPublish[1].ID) != nil
	})
	items := publisher.all()
	for index, event := range eventsToPublish {
		item, topic := items[index], contracts.DispatchIssueSubject("TT", "T-1", event.Type)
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

func TestRunPublishesEveryEventButRoutesOnlyNotifyingEvents(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	route := "role:legion-controller-x"
	seedIssue(t, database, "T-1", &route)
	silent := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "message.created",
		Actor:   model.Actor{Kind: "session", ID: "5a660655-04ad-4ce0-8a9b-93dd03c412b7"},
		Payload: model.MessageEventPayload{Message: model.Message{ID: "d7657c0d-71b9-43d5-8783-a5d98f7812e0", IssueKey: new("T-1"), Body: "Agent-only update"}},
	})
	notifying := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.MessageEventPayload{Message: model.Message{ID: "5a660655-04ad-4ce0-8a9b-93dd03c412b7", IssueKey: new("T-1"), Body: "Notify listeners"}},
	})
	publisher := &recordingPublisher{}
	stop := runGuarded(t, database, publisher, broker)
	defer stop()

	waitFor(t, "all event publication", func() bool {
		return len(publisher.all()) == 3 && publishedAt(t, database, silent.ID) != nil && publishedAt(t, database, notifying.ID) != nil
	})
	var issueTopic, roleRoute []contracts.Envelope
	for _, item := range publisher.all() {
		switch item.Topic {
		case "notifications.dispatch.issue.TT.T-1.message.created":
			issueTopic = append(issueTopic, item)
		case subjectnamestest.RoleTopic("legion-controller-x"):
			roleRoute = append(roleRoute, item)
		}
	}
	if len(issueTopic) != 2 || issueTopic[0].SourceEventID != fmt.Sprint(silent.ID) || issueTopic[1].SourceEventID != fmt.Sprint(notifying.ID) {
		t.Fatalf("issue subject copies = %+v, want the silent event and then the notifying one", issueTopic)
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
				ID: 1, IssueKey: new("T-1"), Project: "TT", Type: "comment.created", Actor: agent,
				Payload: model.CommentEventPayload{Comment: model.Comment{ID: "comment-9", Body: "Slice 3 is pushed."}},
			},
			quiet: false,
		},
		{
			name: "the delivery receipt of that comment",
			event: model.Event{
				ID: 2, IssueKey: new("T-1"), Project: "TT", Type: "comment.delivery", Actor: agent,
				Payload: model.CommentDeliveryEventPayload{CommentID: "comment-9", State: model.DeliveryStateSent},
			},
			quiet: true,
		},
		{
			name: "a person's write to T-1 moving the resolved priority of T-2, as the outbox scanned it",
			event: model.Event{
				ID: 3, IssueKey: new("T-2"), Project: "TT", Type: "issue.updated", Actor: person,
				Payload: readBack(t, "issue.updated",
					`{"key":"T-2","priority":null,"resolved_priority":0,"priority_from":"T-1","changed":["resolved_priority","priority_from"]}`),
			},
			quiet: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			item, err := envelope(tc.event, "", nil)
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
		if len(items) != 1 {
			t.Fatalf("published %#v, want the issue subject alone", topicsOf(items))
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
		Payload: model.MessageEventPayload{Message: model.Message{ID: "5a660655-04ad-4ce0-8a9b-93dd03c412b7", IssueKey: new("T-1"), Body: "Retry role delivery"}},
	})
	publisher := &recordingPublisher{failTopic: subjectnamestest.RoleTopic("legion-controller-x")}
	stop, retryNow := startRetryTest(t, guardedOutboxOn(database, publisher, broker))
	defer stop()

	waitFor(t, "issue topic publication despite a failing role route", func() bool {
		return len(publisher.all()) == 1 && publishedAt(t, database, event.ID) == nil
	})
	publisher.setFailTopic("")
	retryNow(event.ID)
	waitFor(t, "retried publication once the role route succeeds", func() bool {
		return publishedAt(t, database, event.ID) != nil
	})
	items := publisher.all()
	if len(items) != 2 {
		t.Fatalf("published items after retry = %#v, want the issue subject and the role route once each", items)
	}
	if items[0].Topic != "notifications.dispatch.issue.TT.T-1.message.created" {
		t.Fatalf("issue topic = %q, want notifications.dispatch.issue.TT.T-1.message.created", items[0].Topic)
	}
	if items[1].Topic != subjectnamestest.RoleTopic("legion-controller-x") {
		t.Fatalf("retried route topic = %q, want %s", items[1].Topic, subjectnamestest.RoleTopic("legion-controller-x"))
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
		return len(publisher.all()) == 1 && publishedAt(t, database, event.ID) == nil
	})
	publisher.setFailTopic("")
	retryNow(event.ID)
	waitFor(t, "retried publication once the author route succeeds", func() bool {
		return publishedAt(t, database, event.ID) != nil
	})
	items := publisher.all()
	if len(items) != 2 {
		t.Fatalf("published items after retry = %#v, want the issue subject and the author route once each", items)
	}
	if items[0].Topic != "notifications.dispatch.issue.TT.T-1.comment.created" {
		t.Fatalf("issue topic = %q, want notifications.dispatch.issue.TT.T-1.comment.created", items[0].Topic)
	}
	if items[1].Topic != "notifications.agent.writer" {
		t.Fatalf("retried author route = %q, want notifications.agent.writer", items[1].Topic)
	}
}

func TestRunRetriesFailedIssuePublication(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.MessageEventPayload{Message: model.Message{ID: "5a660655-04ad-4ce0-8a9b-93dd03c412b7", IssueKey: new("T-1"), Body: "Retry me"}},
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
		return len(publisher.all()) == 1 && publishedAt(t, database, event.ID) != nil
	})
	if publishedAt(t, database, event.ID) == nil {
		t.Fatal("event remained unpublished after successful retry")
	}
}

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
			Payload:  model.MessageEventPayload{Message: model.Message{ID: "message", IssueKey: new("T-1"), Body: "poison"}},
		}))
	}
	valid := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-2"),
		Type:     "message.created",
		Actor:    model.Actor{Kind: "session", ID: "worker"},
		Payload:  model.MessageEventPayload{Message: model.Message{ID: "valid", IssueKey: new("T-2"), Body: "deliver"}},
	})
	publisher := &recordingPublisher{failSummary: "T-1 message created: poison"}

	ctx := testwait.Context(t)
	frozenStore, frozen := frozenDatabaseClock(t, database)
	holding(t, Deps{Store: frozenStore, Publisher: publisher, Broker: broker}).scan(ctx, unfenced{})
	if ctx.Err() != nil {
		t.Fatal("scan did not return before the test binary's deadline: the failed rows keep refilling every batch")
	}

	if publishedAt(t, database, valid.ID) == nil {
		t.Fatal("the other issue's event was not published")
	}
	if items := publisher.all(); len(items) != 1 || items[0].SourceEventID != fmt.Sprint(valid.ID) {
		t.Fatalf("published items = %#v, want only the other issue's event %d", items, valid.ID)
	}
	var first time.Time
	var attempts int
	if err := database.Pool.QueryRow(context.Background(),
		`select next_attempt_at, attempt_count from event_delivery where id = $1`, poison[0].ID).Scan(&first, &attempts); err != nil {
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
		from event_delivery where id = any($1)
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

func TestScanPublishesTheEventBehindAnUnreadableRow(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	unreadable := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"),
		Type:     "message.created",
		Actor:    model.Actor{Kind: "session", ID: "worker"},
		Payload:  model.MessageEventPayload{Message: model.Message{ID: "unreadable", IssueKey: new("T-1"), Body: "unreadable"}},
	})
	behind := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"),
		Type:     "message.created",
		Actor:    model.Actor{Kind: "session", ID: "worker"},
		Payload:  model.MessageEventPayload{Message: model.Message{ID: "behind", IssueKey: new("T-1"), Body: "deliver"}},
	})
	if _, err := database.Pool.Exec(context.Background(), `
		update event_delivery_state set published_destinations = array[null]::text[] where id = $1
	`, unreadable.ID); err != nil {
		t.Fatalf("make the row unreadable: %v", err)
	}

	publisher := &recordingPublisher{}
	holding(t, Deps{Store: database, Publisher: publisher, Broker: broker}).scan(context.Background(), unfenced{})
	if items := publisher.all(); len(items) != 1 || items[0].SourceEventID != fmt.Sprint(behind.ID) {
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
		`select next_attempt_at, attempt_count, publish_error from event_delivery where id = $1`, unreadable.ID).Scan(&nextAttempt, &attempts, &failure); err != nil {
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
		Payload:  model.MessageEventPayload{Message: model.Message{ID: "message-1", IssueKey: new("T-1"), Body: "Retry me"}},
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

func run(t *testing.T, database *store.Store, publisher Publisher, broker *events.Broker) func() {
	t.Helper()
	return runOn(t, outboxOn(database, publisher, broker))
}

func runGuarded(t *testing.T, database *store.Store, publisher Publisher, broker *events.Broker) func() {
	t.Helper()
	return runOn(t, guardedOutboxOn(database, publisher, broker))
}

func scanOn(t *testing.T, database *store.Store, outbox *Outbox) func() {
	t.Helper()
	holdRow(t, database, outbox.instance)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { outbox.scan(ctx, unfenced{}); close(done) }()
	return func() {
		cancel()
		testwait.Receive(t, "the outbox's scan to return once its context ended", done)
	}
}

type takenOverPublisher struct {
	Publisher
	takeOver func()
}

func (p takenOverPublisher) WindowUntil(deadline func() time.Time) envoybustest.Sender {
	p.takeOver()
	return p.Publisher.WindowUntil(deadline)
}

// PublishAutomaticEnvelope and PublishAutomaticEnvelopeUntil pass a routine copy on to the
// publisher p wraps, as publishAutomaticCopy asks of the outbox's publisher: the Publisher
// interface that p embeds carries neither, so without them every routine copy would be refused
// as one the publisher cannot reserve.
func (p takenOverPublisher) PublishAutomaticEnvelope(ctx context.Context, holder, subject string, item contracts.Envelope, msgID string, keep envoybustest.Keep) (envoybustest.StoredAck, error) {
	automatic, ok := p.Publisher.(interface {
		PublishAutomaticEnvelope(context.Context, string, string, contracts.Envelope, string, envoybustest.Keep) (envoybustest.StoredAck, error)
	})
	if !ok {
		return envoybustest.StoredAck{}, fmt.Errorf("the wrapped publisher %T cannot reserve delivery for %s", p.Publisher, holder)
	}
	return automatic.PublishAutomaticEnvelope(ctx, holder, subject, item, msgID, keep)
}

func (p takenOverPublisher) PublishAutomaticEnvelopeUntil(ctx context.Context, holder, subject string, item contracts.Envelope, msgID string, keep envoybustest.Keep, deadline func() time.Time) (envoybustest.StoredAck, error) {
	fenced, ok := p.Publisher.(interface {
		PublishAutomaticEnvelopeUntil(context.Context, string, string, contracts.Envelope, string, envoybustest.Keep, func() time.Time) (envoybustest.StoredAck, error)
	})
	if !ok {
		return p.PublishAutomaticEnvelope(ctx, holder, subject, item, msgID, keep)
	}
	return fenced.PublishAutomaticEnvelopeUntil(ctx, holder, subject, item, msgID, keep, deadline)
}

func outboxOn(database *store.Store, publisher Publisher, broker *events.Broker) *Outbox {
	return New(withHeldRoles(Deps{Store: database, Publisher: publisher, Broker: broker, Listen: database.Pool.Listener}))
}

func guardedOutboxOn(database *store.Store, publisher Publisher, broker *events.Broker) *Outbox {
	outbox := outboxOn(database, publisher, broker)
	outbox.deps.ControllerDeliveryGate = true
	return outbox
}

func runDeps(t *testing.T, deps Deps) func() {
	t.Helper()
	return runOn(t, New(deps))
}

func runOn(t testing.TB, outbox *Outbox) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { outbox.Run(ctx); close(done) }()
	return func() {
		cancel()
		testwait.Receive(t, "the outbox's Run to return once its context ended", done)
	}
}

func runResting(t *testing.T, outbox *Outbox, timers *clocktest.Fake) (stop func(), atRest func(string)) {
	t.Helper()
	outbox.clock = timers
	atRest = restReading(t, outbox)
	return runOn(t, outbox), atRest
}

func notify(wake chan<- struct{}) func() {
	return func() {
		select {
		case wake <- struct{}{}:
		default:
		}
	}
}

func answeredPayload(ask model.Ask, named ...string) model.AskAnsweredEventPayload {
	return model.AskAnsweredEventPayload{
		AskEventPayload: model.NewAskEventPayload(ask, model.ReferenceChanges{}, ""), NamedTargets: named,
	}
}

func appendEvent(t *testing.T, database *store.Store, broker *events.Broker, event model.Event) model.Event {
	t.Helper()
	return appendEvents(t, database, broker, event)[0]
}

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
	for _, event := range appended {
		broker.Publish(event)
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
	if author.Kind == "session" && author.ID != "" {
		seedFollower(t, database, id, author.ID)
	}
	return id
}

func seedFollower(t *testing.T, database *store.Store, askID, sessionID string) {
	t.Helper()
	changeFollower(t, database, askID, func(ctx context.Context, unsent *asks.Unsent, lock store.OwnerLock) (asks.Following, error) {
		return asks.Follow(ctx, unsent, lock, askID, sessionID, model.Actor{Kind: "session", ID: sessionID}, fixtureTime)
	})
}

func changeFollower(t *testing.T, database *store.Store, askID string, change func(context.Context, *asks.Unsent, store.OwnerLock) (asks.Following, error)) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the follower's change: %v", err)
	}
	defer tx.Rollback(ctx)
	var issueKey, artifactID *string
	if err := tx.QueryRow(ctx, `select issue_key, artifact_id::text from asks where id = $1`, askID).Scan(&issueKey, &artifactID); err != nil {
		t.Fatalf("read the ask's owner: %v", err)
	}
	lock, err := store.HoldOwner(ctx, tx, *store.OwnerOf(issueKey, artifactID))
	if err != nil {
		t.Fatalf("lock the ask's owner: %v", err)
	}
	writes := writequeue.New(tx, writequeue.Hooks{})
	following, err := change(ctx, asks.NewUnsent(writes, text.Origins{}), lock)
	if err != nil || !following.Changed {
		t.Fatalf("change the ask's follower: changed=%t err=%v", following.Changed, err)
	}
	if err := writes.Queue(func(b *store.WriteBatch) error {
		following.QueueCaused(b, graphstore.NoEvent)
		return nil
	}); err != nil {
		t.Fatalf("queue the follower's cause: %v", err)
	}
	if err := writes.Commit(ctx); err != nil {
		t.Fatalf("commit the follower's change: %v", err)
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
	if err := database.Pool.QueryRow(context.Background(), `select published_at from event_delivery where id = $1`, eventID).Scan(&value); err != nil {
		t.Fatalf("read publication timestamp: %v", err)
	}
	return value
}

const outboxTestParallelism = 8

func TestMain(m *testing.M) {
	if err := flag.Set("test.parallel", strconv.Itoa(outboxTestParallelism)); err != nil {
		panic("set this package's default -parallel: " + err.Error())
	}
	os.Exit(storetest.Run(func() int { return cmdtest.Main(m) }))
}

func waitFor(t testing.TB, what string, condition func() bool) {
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
