package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
)

type countingPublisher struct {
	publishOnly
	mu         sync.Mutex
	fail       error
	failTopics map[string]error
	topics     []string
	published  func(topic string)
}

func (p *countingPublisher) Publish(item contracts.Envelope) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.topics = append(p.topics, item.Topic)
	if p.published != nil {
		p.published(item.Topic)
	}
	if err, ok := p.failTopics[item.Topic]; ok {
		return err
	}
	return p.fail
}

func (p *countingPublisher) WindowUntil(deadline func() time.Time) envoybustest.Sender {
	return deadlineWindow{Sender: p, deadline: deadline}
}

func (p *countingPublisher) PublishAsync(item contracts.Envelope) <-chan error {
	return answered(p.Publish(item))
}

func (p *countingPublisher) Request(_ string, item contracts.Envelope, _ envoybustest.RequestOptions) <-chan error {
	return answered(p.Publish(item))
}

func (p *countingPublisher) PublishAutomaticEnvelope(_ context.Context, _, _ string, item contracts.Envelope, _ string, _ envoybustest.Keep) (envoybustest.StoredAck, error) {
	return envoybustest.StoredAck{}, p.Publish(item)
}

func (p *countingPublisher) attempted() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.topics...)
}

func seedRoutedCommentReply(t *testing.T, database *store.Store, broker *events.Broker) model.Event {
	t.Helper()
	route := "role:reviewer"
	seedIssue(t, database, "T-1", &route)
	root := seedComment(t, database, "T-1", model.Actor{Kind: "session", ID: "writer"}, "Draft", nil)
	return appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "comment.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.CommentEventPayload{Comment: model.Comment{
			ID: "reply", IssueKey: new("T-1"), Body: "Reviewed", ReplyTo: &root,
		}},
	})
}

func TestAnUnreachableNATSReleasesTheBatchAndSendsNothingAfterIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		send string
		fail error
	}{
		{"refused before its write", fmt.Errorf("%w: bus: %w: context deadline exceeded", envoybustest.ErrUnsent, envoybustest.ErrUnavailable)},
		{"lost in its write", fmt.Errorf("bus: %w: write tcp: i/o timeout", envoybustest.ErrUnavailable)},
	} {
		t.Run(row.send, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			broker := events.NewBroker()
			event := seedRoutedCommentReply(t, database, broker)
			next := appendEvent(t, database, broker, model.Event{
				IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
				Payload: model.MessageEventPayload{Message: model.Message{ID: "5a660655-04ad-4ce0-8a9b-93dd03c412b7", IssueKey: new("T-1"), Body: "Next"}},
			})
			publisher := &countingPublisher{fail: row.fail}
			outbox := guardedOutboxOn(database, publisher, broker)
			epoch := time.Time{}
			timers := clocktest.New(epoch)
			stop, atRest := runResting(t, outbox, timers)
			defer stop()

			waitFor(t, "the first event's three chain heads tried", func() bool { return len(publisher.attempted()) >= 3 })
			atRest("the outbox resting after the hold's first scan and the LISTEN connection's catch-up")
			retryAt := epoch.Add(retry.BaseDelay)
			if armed := timers.Armed(); len(armed) != 1 || !armed[0].Equal(retryAt) {
				t.Fatalf("the holder rests with timers armed for %v on a connection that answers its probe, want one for %s", armed, retryAt)
			}
			topics := publisher.attempted()
			firstHeads := []string{"notifications.dispatch.issue.TT.T-1.comment.created", "notifications.agent.writer"}
			plain := slices.DeleteFunc(slices.Clone(topics), func(topic string) bool { return topic == roleTopic })
			for index, topic := range plain {
				if topic != firstHeads[index%len(firstHeads)] {
					t.Fatalf("sent %v while NATS was unreachable, want only the first event's three chain heads at each scan", topics)
				}
			}
			if countOf(topics, roleTopic) != countOf(topics, firstHeads[0]) {
				t.Fatalf("sent %v while NATS was unreachable, want the role route's forward once at each scan", topics)
			}
			for _, id := range []int64{event.ID, next.ID} {
				destinations, attempts := publishedDestinations(t, database, id)
				if len(destinations) != 0 || attempts != 0 || publishedAt(t, database, id) != nil {
					t.Fatalf("event %d: published_destinations %v, attempt_count %d, published %v, want it released untouched",
						id, destinations, attempts, publishedAt(t, database, id) != nil)
				}
			}
		})
	}
}

// lostAutomaticCopies is countingPublisher whose gated automatic copies answer lost while lost is
// set: the answer of a write under a delivery permit whose connection was lost under it.
type lostAutomaticCopies struct {
	*countingPublisher
	lost   error // guarded by countingPublisher.mu
	copies int   // guarded by countingPublisher.mu
}

func (p *lostAutomaticCopies) PublishAutomaticEnvelope(_ context.Context, _, _ string, item contracts.Envelope, _ string, _ envoybustest.Keep) (envoybustest.StoredAck, error) {
	if err := p.Publish(item); err != nil {
		return envoybustest.StoredAck{}, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.copies++
	return envoybustest.StoredAck{}, p.lost
}

// A routine copy goes through the controller delivery gate's admission (publishAutomaticCopy): a
// stored write under a delivery permit, not the window's send. A connection lost under that write
// answers with the loss of its request, joined with bus.ErrUnacknowledged where the permit's resolve
// was lost too, and not with bus.ErrUnavailable, the window's answer. It is the same fault: the
// event is released for the resend on the next connection, with no attempt counted, and the resend
// publishes it. The answer below has the form Dispatch logged for the event-lines rig's released
// route.
func TestARoutineCopyLostWithItsConnectionReleasesItsEvent(t *testing.T) {
	database := storetest.Open(t)
	broker := events.NewBroker()
	event := seedRoutedCommentReply(t, database, broker)
	request := fmt.Errorf("bus: request to %q: %w", contracts.LegacyAgentSubject(roleHolder), envoybustest.ErrRequestLostWithConnection)
	publisher := &lostAutomaticCopies{countingPublisher: &countingPublisher{}, lost: errors.Join(envoybustest.ErrUnacknowledged,
		fmt.Errorf("%w: %w", envoybustest.ErrUnacknowledged, request), envoybustest.ErrRequestLostWithConnection)}
	logs := &storetest.LockedLog{}
	logtest.SetDefault(t, slog.NewTextHandler(logs, nil))
	outbox := guardedOutboxOn(database, publisher, broker)
	holdRow(t, database, outbox.instance)

	outbox.scan(context.Background(), unfenced{})
	publisher.mu.Lock()
	copies := publisher.copies
	publisher.lost = nil
	publisher.mu.Unlock()
	if copies == 0 {
		t.Fatalf("the scan sent no copy through the gate's admission (topics %v), so it proves nothing", publisher.attempted())
	}
	logged := logs.Lines(fmt.Sprintf("event_id=%d ", event.ID))
	if !strings.Contains(logged, `msg="dispatch outbox: event released"`) {
		t.Fatalf("the event whose routine copy lost its connection logged %q, want it released for the resend on the next connection", logged)
	}
	if _, attempts := publishedDestinations(t, database, event.ID); attempts != 0 || publishedAt(t, database, event.ID) != nil {
		t.Fatalf("the event whose routine copy lost its connection: attempt_count %d, published %v, want no attempt and not published",
			attempts, publishedAt(t, database, event.ID) != nil)
	}

	outbox.scan(context.Background(), unfenced{})
	if _, attempts := publishedDestinations(t, database, event.ID); attempts != 0 || publishedAt(t, database, event.ID) == nil {
		t.Fatalf("after the resend: attempt_count %d, published %v, want it published with no attempt",
			attempts, publishedAt(t, database, event.ID) != nil)
	}
}

func TestABatchWhoseRecordWriteFailsIsLeftAsItWasRead(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	route := "role:reviewer"
	seedIssue(t, database, "T-1", &route)
	claimIssue(t, database, "T-1", model.Actor{Kind: "session", ID: "TT.victim"})
	root := seedComment(t, database, "T-1", model.Actor{Kind: "session", ID: "writer"}, "Draft", nil)
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "comment.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.CommentEventPayload{Comment: model.Comment{
			ID: "reply", IssueKey: new("T-1"), Body: "Reviewed", ReplyTo: &root,
		}},
	})
	if _, err := database.Pool.Exec(context.Background(), `
		create function refuse_destination() returns trigger language plpgsql as $$
		begin raise exception 'recording destinations is failing'; end $$;
		create trigger refuse_destination before update of published_destinations on event_delivery_state
		for each row execute function refuse_destination();
	`); err != nil {
		t.Fatalf("make the record write fail: %v", err)
	}
	publisher := &countingPublisher{}
	var logs lockedBuffer
	registry, published := publishedCounter()
	outbox := New(withHeldRoles(Deps{Store: database, Publisher: publisher, Broker: broker, EventsPublished: published, ControllerDeliveryGate: true,
		Listen: database.Pool.Listener, Logger: slog.New(slog.NewTextHandler(&logs, nil))}))
	stop, atRest := runResting(t, outbox, clocktest.New(time.Time{}))
	defer stop()

	waitFor(t, "the event's three destinations sent", func() bool { return len(publisher.attempted()) >= 3 })
	atRest("the holder to rest after the failing record write")
	const warning = `msg="dispatch outbox: invalid direct session destination"`
	if strings.Contains(logs.String(), warning) {
		t.Error("logged a direct session refusal before the failed record was stored")
	}
	if count := publishedTotal(t, registry); count != 0 {
		t.Fatalf("the failed record counted %v events published, want 0", count)
	}
	var rejected map[string]string
	if err := database.Pool.QueryRow(t.Context(), `select refused_destinations from event_delivery where id = $1`, event.ID).Scan(&rejected); err != nil {
		t.Fatal(err)
	}
	if len(rejected) != 0 {
		t.Fatalf("the failed write left recorded refusals: %v", rejected)
	}
	destinations, attempts := publishedDestinations(t, database, event.ID)
	if len(destinations) != 0 || attempts != 0 || publishedAt(t, database, event.ID) != nil {
		t.Fatalf("published_destinations = %v, attempt_count = %d, published = %v, though the record write failed",
			destinations, attempts, publishedAt(t, database, event.ID) != nil)
	}
	var nextAttempt *time.Time
	if err := database.Pool.QueryRow(context.Background(),
		`select next_attempt_at from event_delivery where id = $1`, event.ID).Scan(&nextAttempt); err != nil {
		t.Fatalf("read the event's next attempt: %v", err)
	}
	if nextAttempt != nil {
		t.Fatalf("next_attempt_at = %v, though the record write failed", *nextAttempt)
	}

	if _, err := database.Pool.Exec(context.Background(), `drop trigger refuse_destination on event_delivery_state`); err != nil {
		t.Fatalf("let the record write succeed: %v", err)
	}
	broker.Publish(model.Event{})
	waitFor(t, "the event published once the store records again", func() bool {
		return publishedAt(t, database, event.ID) != nil
	})
	if destinations, attempts := publishedDestinations(t, database, event.ID); len(destinations) != 3 || attempts != 0 {
		t.Fatalf("published_destinations = %v and attempt_count %d, want the three destinations and no attempt", destinations, attempts)
	}
	stop()
	if err := database.Pool.QueryRow(t.Context(), `select refused_destinations from event_delivery where id = $1`, event.ID).Scan(&rejected); err != nil {
		t.Fatal(err)
	}
	if rejected["notifications.agent.TT.victim"] == "" || strings.Count(logs.String(), warning) != 1 {
		t.Fatalf("after retry: refusals = %v, warnings = %d; want a recorded refusal and one warning",
			rejected, strings.Count(logs.String(), warning))
	}
	if count := publishedTotal(t, registry); count != 1 {
		t.Fatalf("the successful retry counted %v events published, want 1 beside its one recorded warning", count)
	}
}

func TestAStaleBatchDoesNotLogAnAlreadyRecordedSessionRefusal(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	event := seedRoutedCommentReply(t, database, broker)
	var logs lockedBuffer
	deps := Deps{Store: database, Logger: slog.New(slog.NewTextHandler(&logs, nil))}
	former := holding(t, deps).instance
	current := holding(t, deps).instance
	const subject = "notifications.agent.TT.victim"
	first := deps.settleEvent(&batchEvent{
		pendingEvent:   pendingEvent{event: event},
		directRefusals: map[string]struct{}{subject: {}},
		resolveErr:     errors.New("another destination needs to retry"),
	}, false)
	stale := first
	if held, _, err := recordBatch(t.Context(), deps, []outcome{first}, current, graphWrite{}); err != nil || !held {
		t.Fatalf("record under the current holder: held=%t, err=%v", held, err)
	}
	if held, _, err := recordBatch(t.Context(), deps, []outcome{stale}, former, graphWrite{}); err != nil || held {
		t.Fatalf("record under the former holder: held=%t, err=%v", held, err)
	}
	var refused map[string]string
	var attempts int
	var pending bool
	if err := database.Pool.QueryRow(t.Context(), `
		select refused_destinations, attempt_count, published_at is null from event_delivery where id = $1
	`, event.ID).Scan(&refused, &attempts, &pending); err != nil {
		t.Fatal(err)
	}
	if refused[subject] != invalidDirectSubject || attempts != 1 || !pending {
		t.Fatalf("refusals = %v, attempts = %d, pending = %t; want the refusal and one backed-off attempt", refused, attempts, pending)
	}
	const warning = `msg="dispatch outbox: invalid direct session destination"`
	if count := strings.Count(logs.String(), warning); count != 1 {
		t.Fatalf("current and former holders logged %d warnings for the refusal, want one", count)
	}
}

func TestAFormerPublisherCannotSettleAReturnedArchitectFact(t *testing.T) {
	t.Parallel()
	for _, mode := range deliveryWriteModes() {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			formerPublisherCannotSettleAReturnedArchitectFact(t, mode)
		})
	}
}

// formerPublisherCannotSettleAReturnedArchitectFact writes the event's published copies through the
// relation its delivery mode writes, so the return reopens the event's state and moves the version
// that fences the former publisher's record.
func formerPublisherCannotSettleAReturnedArchitectFact(t *testing.T, mode string) {
	t.Helper()
	ctx := t.Context()
	database := storetest.Open(t)
	deliveryWriteActivate(t, database, mode)
	event := seedRoutedCommentReply(t, database, events.NewBroker())
	deps := Deps{Store: database, ControllerDeliveryGate: true}
	const returned = "notifications.agent.old_architect"
	const retained = "notifications.dispatch.issue.T-1"

	if _, err := database.Pool.Exec(ctx, `update `+deliveryWriteRelation(mode)+` set published_destinations = $2 where id = $1`,
		event.ID, []string{retained, returned}); err != nil {
		t.Fatalf("record the event's published copies: %v", err)
	}
	version := deliveryVersion(t, database, event.ID)
	former := holding(t, deps).instance
	current := holding(t, deps)
	if _, err := database.Pool.Exec(ctx, `
		insert into outbox_architect_returns (stream_id, stream_sequence, event_id, subject)
		values ('stream', 6, $1, $2)
	`, event.ID, returned); err != nil {
		t.Fatal(err)
	}
	if count, held, err := current.reopenArchitectReturns(ctx, unfenced{}); count != 1 || !held || err != nil {
		t.Fatalf("reopen the returned event under the next hold: count %d, held %t, error %v", count, held, err)
	}
	if reopened := deliveryVersion(t, database, event.ID); reopened == version {
		t.Fatalf("the return left the event's delivery version at %s, so no record can be fenced on it", version)
	}
	stale := outcome{id: event.ID, rowVersion: version, state: published, reached: []string{returned}}
	if held, _, err := recordBatch(ctx, deps, []outcome{stale}, former, graphWrite{}); held || err != nil {
		t.Fatalf("write the old publisher's stored results: held %t, error %v", held, err)
	}
	if row := readDelivery(t, database, event.ID); row.publishedAt != nil || !slices.Equal(row.destinations, []string{retained}) {
		t.Fatalf("after the late record: destinations %v, published at %v", row.destinations, row.publishedAt)
	}
}

// A former holder's late record adds no recipient row to an event another holder has published
// (recordBatch): the current holder publishes the event with one lookup-path row, then the former
// holder records outcomes of the same event that carry others - one that reached every
// destination, as a send the former holder made before it lost the hold, and one held back - and
// only the publishing batch's row is written. A row written after the catch-up pass passed the
// event would be listed by the session's full read and never by its after read.
func TestAFormerHoldersLateRecordAddsNoRowToAPublishedEvent(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	event := seedRoutedCommentReply(t, database, broker)
	var logs lockedBuffer
	deps := Deps{Store: database, Logger: slog.New(slog.NewTextHandler(&logs, nil))}
	former := holding(t, deps).instance
	current := holding(t, deps).instance
	row := func(session string) []eventRecipient {
		return []eventRecipient{{Kind: model.RecipientKindSession, Addressee: session, Reason: model.RecipientReasonRoute, Place: 1}}
	}
	if held, _, err := recordBatch(t.Context(), deps, []outcome{{id: event.ID, state: published, recipients: row("publishing-session")}}, current, graphWrite{}); err != nil || !held {
		t.Fatalf("publish under the current holder: held=%t, err=%v", held, err)
	}
	for _, state := range []outcomeState{published, blocked} {
		if held, _, err := recordBatch(t.Context(), deps, []outcome{{id: event.ID, state: state, recipients: row("late-" + string(state))}}, former, graphWrite{}); err != nil || held {
			t.Fatalf("record a late %s outcome under the former holder: held=%t, err=%v", state, held, err)
		}
	}
	var addressees []string
	if err := database.Pool.QueryRow(t.Context(), `
		select coalesce(array_agg(addressee order by addressee), '{}') from event_recipients
		where event_id = $1 and (addressee = 'publishing-session' or addressee like 'late-%')
	`, event.ID).Scan(&addressees); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(addressees, []string{"publishing-session"}) {
		t.Fatalf("the two batches' rows name %v, want the publishing batch's row alone", addressees)
	}
}

func publishOnce(t *testing.T, database *store.Store, publisher Publisher, event model.Event) error {
	t.Helper()
	raw, err := json.Marshal(event.Payload)
	if err != nil {
		t.Fatalf("encode payload: %v", err)
	}
	if event.Payload, err = model.DecodeEventPayload(event.Type, raw); err != nil {
		t.Fatalf("decode payload: %v", err)
	}
	route := "role:reviewer"
	return publish(context.Background(), withHeldRoles(Deps{Store: database, Publisher: publisher, ControllerDeliveryGate: true}), event, "", routing{route: &route}, map[string]struct{}{})
}

func denial(subject string) error {
	return fmt.Errorf("bus: %w to %q", envoybustest.ErrPublishDenied, subject)
}

func TestAnAttemptEndedAfterADenialReturnsBoth(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	event := seedRoutedCommentReply(t, database, broker)
	unreachable := errors.New("bus: waiting for NATS to reconnect: context deadline exceeded")
	publisher := &countingPublisher{failTopics: map[string]error{
		roleTopic:                    denial(roleTopic),
		"notifications.agent.writer": unreachable,
	}}

	err := publishOnce(t, database, publisher, event)
	if !errors.Is(err, envoybustest.ErrPublishDenied) || !errors.Is(err, unreachable) {
		t.Fatalf("publish returned %v, want the role route's denial and the author route's connection failure", err)
	}
}

func TestEveryDenialNamesItsDestination(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	reply := seedRoutedCommentReply(t, database, broker)
	askID := seedAsk(t, database, "T-1", model.Actor{Kind: "session", ID: "asker"}, "Ship it?")
	seedFollower(t, database, askID, "follower")
	askReply := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "comment.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.CommentEventPayload{Comment: model.Comment{
			ID: "answer", IssueKey: new("T-1"), Body: "Yes", AskID: &askID,
		}},
	})
	claim := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "issue.claimed", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.IssueClaimEventPayload{
			Key:      "T-1",
			Previous: &model.IssueClaim{Actor: model.Actor{Kind: "session", ID: "claimant"}},
		},
	})
	failTopics := map[string]error{roleTopic: denial(roleTopic)}
	for _, session := range []string{"writer", "asker", "follower", "claimant"} {
		failTopics[contracts.LegacyAgentSubject(session)] = denial(contracts.LegacyAgentSubject(session))
	}
	publisher := &countingPublisher{failTopics: failTopics}

	for _, tc := range []struct {
		name   string
		event  model.Event
		labels []string
	}{
		{"reply to a session's comment", reply, []string{`publish route "role:reviewer"`, `publish author route to "writer"`}},
		{"reply in an ask's thread", askReply, []string{`publish route "role:reviewer"`, `publish follower route to "asker"`, `publish follower route to "follower"`}},
		{"claim", claim, []string{`publish route "role:reviewer"`, `publish claim change to "claimant"`}},
	} {
		err := publishOnce(t, database, publisher, tc.event)
		if !errors.Is(err, envoybustest.ErrPublishDenied) {
			t.Fatalf("%s: publish returned %v, want a bus.ErrPublishDenied", tc.name, err)
		}
		for _, label := range tc.labels {
			if !strings.Contains(err.Error(), label+": bus: NATS denied the publish") {
				t.Fatalf("%s: publish returned %q, which does not name the denied destination as %s", tc.name, err, label)
			}
		}
	}
}

// A row follows its destination. What a fast batch's answer alone covered counts only while the
// batch's take holds the hold; what a send of its own reached counts whoever holds it.
func TestARowOfABatchsAnswerNeedsTheHold(t *testing.T) {
	t.Parallel()
	const session = "session-reached"
	subject := contracts.LegacyAgentSubject(session)
	for _, tc := range []struct {
		name                string
		batched, lost, kept bool
	}{
		{"a batch's answer under the hold", true, false, true},
		{"a batch's answer after the hold was lost", true, true, false},
		{"a send of its own after the hold was lost", false, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			event := seedRoutedCommentReply(t, database, events.NewBroker())
			unmark(t, database, event.ID)
			deps := Deps{Store: database}
			holder := holding(t, deps).instance
			if tc.lost {
				holding(t, deps)
			}
			sent := &batchEvent{
				pendingEvent:   pendingEvent{event: event},
				destinationsOf: []destination{{subject: subject, reason: model.RecipientReasonRoute}},
				outcome:        outcome{id: event.ID, state: published, reached: []string{subject}},
			}
			if tc.batched {
				sent.outcome.whileHeld = sent.outcome.reached
			}
			sent.outcome.recipients = deps.lookupPathRecipients(sent)
			var before string
			if err := database.Pool.QueryRow(t.Context(), `select xmin::text from event_delivery_state where id = $1`, event.ID).Scan(&before); err != nil {
				t.Fatal(err)
			}
			if held, _, err := recordBatch(t.Context(), deps, []outcome{sent.outcome}, holder, graphWrite{}); err != nil || held == tc.lost {
				t.Fatalf("record the batch: held=%t, err=%v, want held=%t", held, err, !tc.lost)
			}
			var want []storetest.RecipientRow
			var destinations []string
			if tc.kept {
				want = []storetest.RecipientRow{{Kind: model.RecipientKindSession, Addressee: session, Reason: model.RecipientReasonRoute, Place: 1, PersonWords: event.Actor.Kind == "user"}}
				destinations = []string{subject}
			}
			row := readEventRow(t, database, event.ID)
			if rows := storetest.ReadRecipientRows(t, database, []int64{event.ID})[event.ID]; !slices.Equal(rows, want) ||
				!slices.Equal(row.destinations, destinations) || (row.publishedAt != nil) != tc.kept {
				t.Errorf("the event has the rows %+v, the destinations %v and published_at %v, want %+v, %v and published %t",
					rows, row.destinations, row.publishedAt, want, destinations, tc.kept)
			}
			if tc.lost && tc.batched {
				var after string
				if err := database.Pool.QueryRow(t.Context(), `select xmin::text from event_delivery_state where id = $1`, event.ID).Scan(&after); err != nil {
					t.Fatal(err)
				}
				if after != before {
					t.Errorf("the batch-only record after take loss rewrote event %d from xmin %s to %s", event.ID, before, after)
				}
			}
		})
	}
}

func TestASingleRoleAcknowledgementAdmitsNoBatchedSessionRecipient(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	event := seedRoutedCommentReply(t, database, events.NewBroker())
	unmark(t, database, event.ID)
	event.Payload = model.CommentEventPayload{Comment: model.Comment{ID: "reply"}}
	deps := Deps{Store: database}
	holder := holding(t, deps).instance
	holding(t, deps)
	const session = "session-batch-only"
	subject := contracts.LegacyAgentSubject(session)
	sent := &batchEvent{
		pendingEvent: pendingEvent{event: event},
		destinationsOf: []destination{
			{subject: roleTopic, role: "reviewer", reason: model.RecipientReasonRoute},
			{subject: subject, reason: model.RecipientReasonFollower},
		},
		outcome: outcome{id: event.ID, state: published, reached: []string{roleTopic, subject}, whileHeld: []string{subject}},
	}
	sent.outcome.recipients = deps.lookupPathRecipients(sent)
	reached := deliveredGraph([]*batchEvent{sent}, &graphReads{}, time.Now())
	if holds, _, err := recordBatch(t.Context(), deps, []outcome{sent.outcome}, holder, reached); err != nil || holds {
		t.Fatalf("record the mixed evidence after the take was lost: holds=%t, err=%v", holds, err)
	}
	row := readEventRow(t, database, event.ID)
	if row.publishedAt != nil || !slices.Equal(row.destinations, []string{roleTopic}) {
		t.Errorf("mixed evidence records %+v, want the role destination alone and the event open", row)
	}
	rows := storetest.ReadRecipientRows(t, database, []int64{event.ID})[event.ID]
	want := []storetest.RecipientRow{{
		Kind: model.RecipientKindRole, Addressee: "reviewer", Reason: model.RecipientReasonRoute, Place: 1, PersonWords: true,
	}}
	if !slices.Equal(rows, want) {
		t.Errorf("mixed evidence has recipient rows %+v, want only the acknowledged role %+v", rows, want)
	}
	deliveries := history(t, database, graphstore.KindComment, "reply", graphstore.TupleDeliveredTo)
	if len(deliveries) != 1 || deliveries[0].ToKind != graphstore.KindRole || deliveries[0].ToID != "reviewer" {
		t.Errorf("mixed evidence has deliveries %+v, want the role alone and no session delivery", deliveries)
	}
}
