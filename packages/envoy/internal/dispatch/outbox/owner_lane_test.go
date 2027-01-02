package outbox

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
	"github.com/sjawhar/envoy/roleresolution"
)

func (r *roleRig) laterEvent(t *testing.T, key string, actor model.Actor) model.Event {
	t.Helper()
	return appendEvent(t, r.database, r.broker, model.Event{
		IssueKey: new(key), Type: "message.created", Actor: actor,
		Payload: model.MessageEventPayload{Message: model.Message{ID: uuid.NewString(), IssueKey: new(key), Body: "the later message"}},
	})
}

func keysOf(items []contracts.Envelope) []string {
	var keys []string
	for _, item := range items {
		keys = append(keys, item.DedupeKey)
	}
	return keys
}

func TestAnOwnerOfTheStalledHoldersBatchIsReleasedBeforeTheBatchEnds(t *testing.T) {
	t.Parallel()
	const (
		stalledRole, stalledHolder = "stalled-reviewer", "ses_never_acknowledged"
		liveRole, liveHolder       = "live-reviewer", "ses_acknowledged"
	)
	alice := model.Actor{Kind: "user", ID: "alice"}
	rig := newRoleRigWithAckClock(t, clocktest.New(time.Time{}))
	rig.claim(t, stalledRole, stalledHolder, roleresolution.SessionEntry{SelfSubscribed: true})
	rig.claim(t, liveRole, liveHolder, roleresolution.SessionEntry{SelfSubscribed: true})
	rig.narrowAgentCapture(t, liveHolder)
	stalled := rig.receiver(t, stalledHolder)
	live := rig.receiver(t, liveHolder)
	held := rig.routedEvent(t, "T-1", stalledRole, alice)
	first := rig.routedEvent(t, "T-2", liveRole, alice)

	deps := rig.guardedDeps(t, nil)
	deps.Listen = rig.database.Pool.Listener
	stop := runDeps(t, deps)
	defer stop()

	testwait.Receive(t, "the stalled holder's forward", stalled.arrived)
	testwait.Receive(t, "the live holder's first forward of its issue", live.arrived)

	waitFor(t, "the live owner's first event published while the stalled forward still waits", func() bool {
		return publishedAt(t, rig.database, first.ID) != nil
	})
	rig.laterEvent(t, "T-2", alice)
	testwait.Receive(t, "the live owner's later forward before the stalled holder's batch ends", live.arrived)
	if settled, state := settledState(t, rig.database, held.ID); settled {
		t.Fatalf("the stalled holder's event %d had been settled when the live holder's later "+
			"forward arrived (%s), so the later forward followed its batch rather than overtaking it: "+
			"the acknowledgement wait should still have been running", held.ID, state)
	}
}

func TestAnOwnersSecondEventDoesNotOvertakeItsFirstWhileItsForwardIsUnacknowledged(t *testing.T) {
	t.Parallel()
	const stalledRole, stalledHolder = "stalled-reviewer", "ses_never_acknowledged"
	alice := model.Actor{Kind: "user", ID: "alice"}
	ack := clocktest.New(time.Time{})
	rig := newRoleRigWithAckClock(t, ack)
	rig.claim(t, stalledRole, stalledHolder, roleresolution.SessionEntry{SelfSubscribed: true})
	rig.narrowAgentCapture(t)
	silent := rig.receiver(t, stalledHolder)
	topic := subscribe(t, rig.conn, "notifications.dispatch.issue.*.*.message.created")

	deps := rig.guardedDeps(t, nil)
	deps.Listen = rig.database.Pool.Listener
	stop := runDeps(t, deps)
	defer stop()

	first := rig.routedEvent(t, "T-1", stalledRole, alice)
	forward := testwait.Receive(t, "the stalled holder's forward", silent.arrived)
	if forward.SourceEventID != fmt.Sprint(first.ID) {
		t.Fatalf("the stalled holder received event %s first, want event %d", forward.SourceEventID, first.ID)
	}

	ack.AwaitArmedAt(t, "the stalled forward waiting for the stream's acknowledgement", ack.Now().Add(roleForwardAckTimeout))
	seedSecondIssue(t, rig.database, "T-2")
	message := func(key string) model.Event {
		return model.Event{IssueKey: new(key), Type: "message.created", Actor: alice,
			Payload: model.MessageEventPayload{Message: model.Message{ID: uuid.NewString(), IssueKey: new(key), Body: "the later message"}}}
	}
	committed := appendEvents(t, rig.database, rig.broker, message("T-1"), message("T-2"))
	for {
		msg := testwait.Receive(t, "the other owner's topic copy while the first forward is unacknowledged", topic)
		id := envelopeEventID(t, msg.Data)
		if id == first.ID {
			continue
		}
		if id != committed[1].ID {
			t.Fatalf("event %d reached its topic before the other owner's event %d while event %d's forward was unanswered",
				id, committed[1].ID, first.ID)
		}
		break
	}
	if got := silent.receivedNow(t, rig.client); len(got) != 1 {
		t.Fatalf("the stalled holder received events %v while event %d's forward was unanswered, want that forward alone",
			keysOf(got), first.ID)
	}
}

func backOffIn(t *testing.T, database *store.Store, id int64, attempts int, wait time.Duration) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		update event_delivery_state set attempt_count = $2, next_attempt_at = now() + ($3 * interval '1 millisecond') where id = $1
	`, id, attempts, wait.Milliseconds()); err != nil {
		t.Fatalf("back event %d off: %v", id, err)
	}
}

func TestAnEventCommittedWhileItsOwnerIsInFlightIsReadWhenThatOwnerIsBack(t *testing.T) {
	t.Parallel()
	const (
		stalledRole, stalledHolder = "stalled-reviewer", "ses_never_acknowledged"
		attempts                   = 6
		issueTopic                 = "notifications.dispatch.issue.TT.T-1.message.created"
	)
	alice := model.Actor{Kind: "user", ID: "alice"}
	ack, timers := clocktest.New(time.Time{}), clocktest.New(time.Time{})
	rig := newRoleRigWithAckClock(t, ack)
	rig.claim(t, stalledRole, stalledHolder, roleresolution.SessionEntry{SelfSubscribed: true})
	rig.narrowAgentCapture(t)
	silent := rig.receiver(t, stalledHolder)
	topic := subscribe(t, rig.conn, issueTopic)

	first := rig.routedEvent(t, "T-1", stalledRole, alice)
	other := rig.routedEvent(t, "T-2", stalledRole, alice)
	backOffIn(t, rig.database, first.ID, attempts, stagedAhead)
	backOffIn(t, rig.database, other.ID, attempts, 2*stagedAhead)

	deps := rig.guardedDeps(t, nil)
	deps.Listen = rig.database.Pool.Listener
	topicAck := make(chan topicAnswer, 1)
	deps.Publisher = reportTopicAck{Publisher: rig.client, result: topicAck}
	outbox := New(deps)
	stop, atRest := runResting(t, outbox, timers)
	defer stop()
	atRest("the holder resting with the first issue backed off")
	plantRetry(t, rig.database, timers, first.ID)

	testwait.Receive(t, "the stalled holder's forward of the first issue", silent.arrived)
	awaitTopicAck(t, topicAck, contracts.DispatchIssueSubject("TT", "T-1", first.Type))
	dueNow(t, rig.database, other.ID)
	firstForward := ack.Now().Add(roleForwardAckTimeout)
	second := rig.laterEvent(t, "T-1", alice)

	otherForward := testwait.Receive(t, "the stalled holder's forward of the second issue", silent.arrived)
	if otherForward.SourceEventID != fmt.Sprint(other.ID) {
		t.Fatalf("the scan read event %s while its owner was in flight; want only event %d", otherForward.SourceEventID, other.ID)
	}
	awaitTopicAck(t, topicAck, contracts.DispatchIssueSubject("TT", "T-2", other.Type))
	ack.AwaitArmedCountAt(t, "both forward acknowledgement deadlines", firstForward, 2)
	crossDeadline(ack, firstForward, func() {
		for _, event := range []model.Event{first, other} {
			if _, counted := publishedDestinations(t, rig.database, event.ID); counted != attempts {
				t.Fatalf("event %d counted another attempt before its forward acknowledgement deadline", event.ID)
			}
		}
	})
	for {
		message := testwait.Receive(t, "the second event's topic copy once its owner is back without firing the retry timer", topic)
		var item contracts.Envelope
		if err := json.Unmarshal(message.Data, &item); err != nil {
			t.Fatalf("decode %s: %v", issueTopic, err)
		}
		if item.SourceEventID == fmt.Sprint(second.ID) {
			break
		}
	}
}

// replacedConnection leaves each send without an answer until its connection is replaced, which
// closes replaced and fails the send.
type replacedConnection struct {
	publishOnly
	sending, replaced chan struct{}
}

func (p *replacedConnection) WindowUntil(deadline func() time.Time) envoybustest.Sender {
	return deadlineWindow{Sender: p, deadline: deadline}
}

func (p *replacedConnection) ConnectionChanged() <-chan struct{} { return p.replaced }

func (p *replacedConnection) PublishAsync(contracts.Envelope) <-chan error {
	answer := make(chan error, 1)
	go func() {
		<-p.replaced
		answer <- fmt.Errorf("bus: %w: the connection was replaced", envoybustest.ErrUnavailable)
	}()
	select {
	case p.sending <- struct{}{}:
	default:
	}
	return answer
}

// TestAStoppedScanGivesBackTheWakeOfABatchThatReadPastAHeldOwner spends a wake on a second batch
// while the first waits for its send. The connection is then replaced, so the first batch releases
// its event and stops the scan. No later wake is due for that event: the scan must give back the one
// it spent, or the event waits for an unrelated commit.
func TestAStoppedScanGivesBackTheWakeOfABatchThatReadPastAHeldOwner(t *testing.T) {
	t.Parallel()
	publisher := &replacedConnection{sending: make(chan struct{}, 1), replaced: make(chan struct{})}
	replace := sync.OnceFunc(func() { close(publisher.replaced) })
	defer replace()
	tracer := &storetest.StatementArgsRecorder{}
	outbox := holding(t, Deps{Store: tracedStore(t, messageToSend(t), tracer), Publisher: publisher})
	ctx := poolguard.WithTransactionTracking(testwait.Context(t))
	ended := make(chan scanEnd, 1)
	go func() { ended <- outbox.scan(ctx, unfenced{}) }()
	testwait.Receive(t, "the first batch to send", publisher.sending)

	outbox.wake <- struct{}{}
	testwait.Until(t, "the second batch to read beside the first", func() (int, bool) {
		reads := len(tracer.Matching(readBatchSQL))
		return reads, reads == 2
	})
	replace()

	if end := testwait.Receive(t, "the scan to return", ended); end != (scanEnd{}) {
		t.Fatalf("the scan ended %+v, want nothing lost or failed", end)
	}
	select {
	case <-outbox.wake:
	default:
		t.Fatal("the scan kept the wake that its second batch spent, so nothing reads the event its first batch released")
	}
}

// TestABatchThatEndsBlockedGivesBackTheWakeItSpent has the second batch read another owner's event
// past the first batch's, and then ends both blocked: each releases its event as the connection is
// replaced. The scan must give back the wake that the second batch spent, since no later one is due.
func TestABatchThatEndsBlockedGivesBackTheWakeItSpent(t *testing.T) {
	t.Parallel()
	publisher := &replacedConnection{sending: make(chan struct{}, 1), replaced: make(chan struct{})}
	replace := sync.OnceFunc(func() { close(publisher.replaced) })
	defer replace()
	database := messageToSend(t)
	outbox := holding(t, Deps{Store: database, Publisher: publisher})
	ctx := poolguard.WithTransactionTracking(testwait.Context(t))
	ended := make(chan scanEnd, 1)
	go func() { ended <- outbox.scan(ctx, unfenced{}) }()
	testwait.Receive(t, "the first batch to send", publisher.sending)

	seedSecondIssue(t, database, "T-2")
	appendMessage(t, database, "T-2")
	outbox.wake <- struct{}{}
	testwait.Receive(t, "the second batch to send beside the first", publisher.sending)
	replace()

	if end := testwait.Receive(t, "the scan to return", ended); end != (scanEnd{}) {
		t.Fatalf("the scan ended %+v, want nothing lost or failed", end)
	}
	if left := unpublishedCount(t, database); left != 2 {
		t.Fatalf("%d events are unpublished, want both released", left)
	}
	select {
	case <-outbox.wake:
	default:
		t.Fatal("the scan kept the wake that its second batch spent, so nothing reads the events that both batches released")
	}
}

type answeringTopics struct {
	publishOnly
	answers map[string]error
}

func (p *answeringTopics) Publish(item contracts.Envelope) error { return p.answers[item.Topic] }

func (p *answeringTopics) PublishAsync(item contracts.Envelope) <-chan error {
	return answered(p.Publish(item))
}

// PublishAutomaticEnvelope answers a gated automatic copy as Publish answers its subject.
func (p *answeringTopics) PublishAutomaticEnvelope(_ context.Context, _, subject string, _ contracts.Envelope, _ string, _ envoybustest.Keep) (envoybustest.StoredAck, error) {
	return envoybustest.StoredAck{}, p.answers[subject]
}

func (p *answeringTopics) WindowUntil(deadline func() time.Time) envoybustest.Sender {
	return deadlineWindow{Sender: p, deadline: deadline}
}

// answeredAfterCount is answeringTopics whose answer to the send to held comes only once counted
// reports true. The gate answers a routine copy to a session's subject from a goroutine of its own
// (publishAutomaticCopy), so that answer is not yet in when the synchronous answers beside it are,
// and the batch would read those first. counted reports that the batch has read a send that met
// NATS unreachable, so the batch reads the lost connection before it reads held's answer.
type answeredAfterCount struct {
	*answeringTopics
	held    string
	counted func() bool
}

func (p *answeredAfterCount) PublishAsync(item contracts.Envelope) <-chan error {
	if item.Topic != p.held {
		return p.answeringTopics.PublishAsync(item)
	}
	answer := make(chan error, 1)
	go func() {
		if err := testwait.InHelper("answeredAfterCount", "the batch counting the send that met NATS unreachable", p.counted); err != nil {
			answer <- err
			return
		}
		answer <- p.answers[item.Topic]
	}()
	return answer
}

func (p *answeredAfterCount) WindowUntil(deadline func() time.Time) envoybustest.Sender {
	return deadlineWindow{Sender: p, deadline: deadline}
}

func TestAnOwnerLeftForTheBatchsEndIsSettledOnce(t *testing.T) {
	var logged lockedBuffer
	logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))

	alice := model.Actor{Kind: "user", ID: "alice"}
	writer := model.Actor{Kind: "session", ID: "writer"}
	database := storetest.Open(t)
	broker := events.NewBroker()
	route := "session:router"
	seedIssue(t, database, "T-1", &route)
	if _, err := database.Pool.Exec(context.Background(), `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('T-2', 'TT', 2, 'The denied issue', '{"kind":"user","id":"alice"}', 'V')
	`); err != nil {
		t.Fatalf("create the second issue: %v", err)
	}
	unreachable := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "message.created", Actor: alice,
		Payload: model.MessageEventPayload{Message: model.Message{ID: "5a660655-04ad-4ce0-8a9b-93dd03c412b7", IssueKey: new("T-1"), Body: "Unreachable"}},
	})
	root := seedComment(t, database, "T-2", writer, "Draft", nil)
	denied := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-2"), Type: "comment.created", Actor: alice,
		Payload: model.CommentEventPayload{Comment: model.Comment{
			ID: "reply", IssueKey: new("T-2"), Body: "Reviewed", ReplyTo: &root,
		}},
	})
	next := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-2"), Type: "message.created", Actor: alice,
		Payload: model.MessageEventPayload{Message: model.Message{ID: "c6f1bd4b-6d0e-4a53-9a2e-0c3d4fbb1b4a", IssueKey: new("T-2"), Body: "Next"}},
	})

	publisher := &answeringTopics{answers: map[string]error{
		contracts.LegacyAgentSubject("router"): fmt.Errorf("bus: %w", envoybustest.ErrUnavailable),
		contracts.LegacyAgentSubject("writer"): fmt.Errorf("bus: %w", envoybustest.ErrPublishDenied),
	}}
	deps, _ := countingRefusals(withHeldRoles(Deps{Store: database, Publisher: publisher, ControllerDeliveryGate: true}))
	// The route's copy goes through the delivery gate, whose answer comes from a goroutine. The
	// denied event's issue copy is answered only once the batch has counted the route's lost
	// connection, so the batch stops before it makes the next event's issue copy.
	failures := deps.PublishFailures
	deps.Publisher = &answeredAfterCount{answeringTopics: publisher, held: contracts.DispatchIssueSubject("TT", "T-2", denied.Type), counted: func() bool {
		for _, sample := range failures.Samples() {
			if slices.Equal(sample.Labels, [][2]string{{"reason", "failed"}}) && sample.Value > 0 {
				return true
			}
		}
		return false
	}}
	holder := holding(t, deps).instance
	statesBefore, eventRowsBefore := deliveryUpdates(t, database)
	if _, err := scanBatch(context.Background(), deps, unfenced{}, holder); err != nil {
		t.Fatalf("scan the batch: %v", err)
	}

	states, eventRows := deliveryUpdates(t, database)
	if recorded, rewritten := states-statesBefore, eventRows-eventRowsBefore; recorded != 3 || rewritten != 0 {
		t.Fatalf("the batch updated event_delivery_state %d times and events %d times for its 3 events, want one record each and no write of an event; the outbox logged:\n%s",
			recorded, rewritten, logged.String())
	}
	reached := []string{contracts.DispatchIssueSubject("TT", "T-2", denied.Type)}
	attempts, failure, destinations := eventState(t, database, denied.ID)
	if attempts != 1 || failure == nil || !strings.Contains(*failure, envoybustest.ErrPublishDenied.Error()) || !slices.Equal(destinations, reached) {
		t.Fatalf("event %d has attempt_count %d, publish_error %s and published_destinations %v, want the one attempt its denial counts, naming the denial, with %v reached",
			denied.ID, attempts, publishFailure(failure), destinations, reached)
	}
	if row := readEventRow(t, database, denied.ID); row.publishedAt != nil || row.nextAttempt == nil {
		t.Fatalf("event %d has published_at %v and next_attempt_at %v, want it backed off", denied.ID, row.publishedAt, row.nextAttempt)
	}
	reached = []string{contracts.DispatchIssueSubject("TT", "T-1", unreachable.Type)}
	attempts, failure, destinations = eventState(t, database, unreachable.ID)
	if row := readEventRow(t, database, unreachable.ID); attempts != 0 || failure != nil || !slices.Equal(destinations, reached) || row.publishedAt != nil || row.nextAttempt != nil {
		t.Fatalf("event %d has attempt_count %d, publish_error %s, published_destinations %v, published_at %v and next_attempt_at %v, want it released with no attempt counted and %v reached",
			unreachable.ID, attempts, publishFailure(failure), destinations, row.publishedAt, row.nextAttempt, reached)
	}
	attempts, failure, destinations = eventState(t, database, next.ID)
	if row := readEventRow(t, database, next.ID); attempts != 0 || failure != nil || len(destinations) != 0 || row.publishedAt != nil || row.nextAttempt != nil {
		t.Fatalf("event %d has attempt_count %d, publish_error %s, published_destinations %v, published_at %v and next_attempt_at %v, want it released unsent with no attempt counted: 0, none, none, none and none",
			next.ID, attempts, publishFailure(failure), destinations, row.publishedAt, row.nextAttempt)
	}
}

// A batch whose copy decision waits for a lock in its read of the comment's attempts holds the
// scan's statement gate, so a second batch waits at the gate rather than being refused a second
// connection (poolguard.ErrNestedAcquire), and both publish once the lock is given back. The lock is
// on comment_mentions, which that read joins and no earlier read of the batch does: the read of the
// events' intents reads the attempts' creation too.
func TestACopyDecisionWaitingOnTheAttemptsDoesNotFailTheBatchBesideIt(t *testing.T) {
	t.Parallel()
	ctx := poolguard.WithTransactionTracking(context.Background())
	database := storetest.Open(t)
	deps := Deps{Store: database, Publisher: &recordingPublisher{}, Broker: events.NewBroker()}
	route := "session:s1"
	seedIssue(t, database, "T-1", &route)
	seedSecondIssue(t, database, "T-2")
	alice := model.Actor{Kind: "user", ID: "alice"}
	const body = "@s1 are you there?"
	commentID := seedComment(t, database, "T-1", alice, body, nil)
	mentioning := appendEvent(t, database, deps.Broker, model.Event{
		IssueKey: new("T-1"), Type: "comment.created", Actor: alice,
		Payload: model.CommentEventPayload{Comment: model.Comment{
			ID: commentID, IssueKey: new("T-1"), Body: body, Mentions: mentionOf("s1"),
		}},
	})
	seedMentionDelivery(t, database, commentID, "s1", "sent")
	seedIntents(t, database, mentioning, commentID)

	lock, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin the transaction holding the mentions: %v", err)
	}
	defer lock.Rollback(context.Background())
	if _, err := lock.Exec(context.Background(), `lock table comment_mentions in access exclusive mode`); err != nil {
		t.Fatalf("lock the mentions: %v", err)
	}

	decision := backendMatching("from comment_deliveries d")
	deps.Store = tracedStore(t, database, backendPIDTrace{decision})
	outbox := holding(t, deps)
	waitingAtGate := make(chan struct{}, 1)
	setBeforeGateWait(t, outbox, notify(waitingAtGate))
	scanCtx, cancelScan := context.WithCancel(ctx)
	defer cancelScan()
	ended := make(chan scanEnd, 1)
	go func() { ended <- outbox.scan(scanCtx, unfenced{}) }()
	decisionPID := testwait.Until(t, "the backend reading the comment's attempts", func() (uint32, bool) {
		pid := decision.pid.Load()
		return pid, pid != 0
	})
	storetest.WaitForQueuedBehind[scanEnd](t, lock, decisionPID, nil)

	other := appendEvent(t, database, deps.Broker, model.Event{
		IssueKey: new("T-2"), Type: "message.created", Actor: alice,
		Payload: model.MessageEventPayload{Message: model.Message{ID: uuid.NewString(), IssueKey: new("T-2"), Body: "a message of another owner"}},
	})
	outbox.signal()
	waitFor(t, "the second batch waiting at the scan's statement gate", func() bool {
		select {
		case <-waitingAtGate:
			return true
		case end := <-ended:
			t.Fatalf("the scan ended %+v before the second batch waited at the statement gate", end)
			return false
		default:
			return false
		}
	})
	if err := lock.Commit(context.Background()); err != nil {
		t.Fatalf("release the mentions: %v", err)
	}

	end := testwait.Receive(t, "the scan returning", ended)
	if end.failed || end.fenced || end.natsLost {
		t.Fatalf("the scan ended %+v, want it to end with nothing failed", end)
	}
	for _, event := range []model.Event{other, mentioning} {
		attempts, failure, _ := eventState(t, database, event.ID)
		if publishedAt(t, database, event.ID) == nil || attempts != 0 || failure != nil {
			t.Fatalf("event %d has published_at %v, attempt_count %d and publish_error %s, want it published with neither",
				event.ID, publishedAt(t, database, event.ID), attempts, publishFailure(failure))
		}
	}
}

type backendPID struct {
	matches func(string) bool
	pid     atomic.Uint32
}

func backendMatching(fragment string) *backendPID {
	return &backendPID{matches: func(sql string) bool { return strings.Contains(sql, fragment) }}
}

type backendPIDTrace []*backendPID

func (tr backendPIDTrace) record(conn *pgx.Conn, sql string) {
	for _, target := range tr {
		if target.matches(sql) {
			target.pid.Store(conn.PgConn().PID())
			return
		}
	}
}

func (tr backendPIDTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	tr.record(conn, data.SQL)
	return ctx
}

func (backendPIDTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (tr backendPIDTrace) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, query := range data.Batch.QueuedQueries {
		tr.record(conn, query.SQL)
	}
	return ctx
}

func (backendPIDTrace) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (backendPIDTrace) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func TestAnOwnerSettledEarlyOnAReleasedOutcomeBlocksItsBatch(t *testing.T) {
	const maxBatches = 3
	ctx := context.Background()
	var logged lockedBuffer
	logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))

	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	earlier := appendIssueMessage(t, database, broker)
	later := appendIssueMessage(t, database, broker)
	backOffIn(t, database, earlier.ID, 3, time.Hour)

	wakes := 0
	deps := Deps{Store: database, Publisher: &recordingPublisher{}}
	deps.lanes = newLanes(func() { wakes++ })
	holder := holding(t, deps).instance
	stage := func() []pendingEvent {
		t.Helper()
		pending, stopped, _, err := readBatch(ctx, deps, holder)
		if err != nil {
			t.Fatalf("read the batch: %v", err)
		}
		if stopped {
			t.Fatal("the read stopped on a row it could not scan, which reports the batch blocked whatever its settles came to")
		}
		if len(pending) != 2 || pending[0].event.ID != earlier.ID || pending[1].event.ID != later.ID {
			t.Fatalf("the batch read %d events, want the blocker %d and the event %d held behind it",
				len(pending), earlier.ID, later.ID)
		}
		if pending[0].due || pending[0].nextAttempt == nil || !pending[1].due {
			t.Fatalf("event %d was read due = %v at %v and event %d due = %v, want a blocker that is not due and a due event behind it",
				earlier.ID, pending[0].due, pending[0].nextAttempt, later.ID, pending[1].due)
		}
		pending[0].nextAttempt = nil
		return pending
	}

	batches, blockedAt, woke := 0, 0, 0
	for range maxBatches {
		before := wakes
		result, err := publishBatch(ctx, deps, unfenced{}, holder, stage(), false)
		if err != nil {
			t.Fatalf("publish the batch: %v", err)
		}
		batches++
		if result.blocked && blockedAt == 0 {
			blockedAt, woke = batches, wakes-before
		}
		if result.blocked && wakes == before {
			break
		}
	}

	if row := readEventRow(t, database, later.ID); row.publishedAt != nil || row.attempts != 0 || row.nextAttempt != nil || len(row.destinations) != 0 {
		t.Fatalf("event %d has published_at %v, attempt_count %d, next_attempt_at %v and published_destinations %v, want it released: none, 0, none and none",
			later.ID, row.publishedAt, row.attempts, row.nextAttempt, row.destinations)
	}
	released := strings.Count(logged.String(), "NATS is unreachable")
	if blockedAt != 1 || woke != 0 {
		t.Fatalf("the batch settled owner T-1 early on a released outcome, blocked at batch %d and woke the scan %d times doing it; the scan it drives ran %d batches, logging %d released lines, want one batch, blocked, waking nothing. An owner settled early must carry its release into the batch's result and give its lane back as the batch's final settle does, so the scan backs off instead of reading the released events again at once",
			blockedAt, woke, batches, released)
	}
	if released != 1 {
		t.Fatalf("the one batch logged %d released lines, want one: a settle that released reports it once", released)
	}
}
