package outbox

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames/subjectnamestest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

var roleTopic = subjectnamestest.RoleTopic("reviewer")

func grantedNATS(t *testing.T, allow ...string) (*envoybustest.Client, *natsgo.Conn, *testnats.NkeyGrant) {
	t.Helper()
	seed, public := testnats.User(t)
	grant := testnats.StartNkeyGranted(t, public, allow...)
	urls := []string{grant.URL}
	environment := testnats.SeedOnly(seed)
	envoybustest.ProvisionStream(t, urls, testnatsstream.Settings{Environment: environment})
	client, err := envoybustest.Connect(urls, envoybustest.WithEnvironment(environment))
	if err != nil {
		t.Fatalf("connect as the granted user: %v", err)
	}
	t.Cleanup(func() { envoybustest.Close(t, client) })

	subscriber, err := envoybustest.Dial("test-subscriber", urls, environment)
	if err != nil {
		t.Fatalf("connect the subscriber: %v", err)
	}
	t.Cleanup(subscriber.Close)
	return client, subscriber, grant
}

func subscribe(t *testing.T, conn *natsgo.Conn, subject string) <-chan *natsgo.Msg {
	t.Helper()
	received := make(chan *natsgo.Msg, 8)
	if _, err := conn.ChanSubscribe(subject, received); err != nil {
		t.Fatalf("subscribe to %s: %v", subject, err)
	}
	flushSubscriber(t, conn)
	return received
}

func flushSubscriber(t *testing.T, conn *natsgo.Conn) {
	t.Helper()
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the subscriber: %v", err)
	}
}

func publishedDestinations(t *testing.T, database *store.Store, eventID int64) (destinations []string, attempts int) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(),
		`select published_destinations, attempt_count from events where id = $1`, eventID,
	).Scan(&destinations, &attempts); err != nil {
		t.Fatalf("read published destinations: %v", err)
	}
	return destinations, attempts
}

var holderSubject = contracts.LegacyAgentSubject(roleHolder)

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault).
func TestRunRetriesARoleForwardNATSDenies(t *testing.T) {
	var logged lockedBuffer
	logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))

	client, subscriber, _ := grantedNATS(t, "notifications.dispatch.>", "notifications.role.>", "_INBOX.>", "$JS.API.>")
	received := subscribe(t, subscriber, contracts.RoleTopicPrefix+">")
	forwarded := subscribe(t, subscriber, holderSubject)
	database := storetest.Open(t)
	broker := events.NewBroker()
	route := "role:reviewer"
	seedIssue(t, database, "T-1", &route)
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.MessageEventPayload{Message: model.Message{ID: "5a660655-04ad-4ce0-8a9b-93dd03c412b7", IssueKey: new("T-1"), Body: "Route to the reviewer"}},
	})
	stop := runRetriesHeld(t, outboxOn(database, client, broker))
	defer stop()

	waitFor(t, "the outbox's first attempt at the event settled", func() bool {
		_, attempts := publishedDestinations(t, database, event.ID)
		return attempts > 0 || publishedAt(t, database, event.ID) != nil
	})
	destinations, attempts := publishedDestinations(t, database, event.ID)
	if at := publishedAt(t, database, event.ID); at != nil {
		t.Fatalf("event marked published at %s with destinations %v, though NATS denied its role forward", at, destinations)
	}
	if strings.Contains(strings.Join(destinations, ","), contracts.RoleTopicPrefix) {
		t.Fatalf("published_destinations = %v records the denied role route", destinations)
	}
	issueTopic := "notifications.dispatch.issue.T-1.message.created"
	if !slices.Contains(destinations, issueTopic) {
		t.Fatalf("published_destinations = %v, want the granted issue topic %s", destinations, issueTopic)
	}
	if attempts != 1 {
		t.Fatalf("attempt_count = %d, want the one backed-off attempt", attempts)
	}
	flushSubscriber(t, subscriber)
	for subject, arrived := range map[string]<-chan *natsgo.Msg{contracts.RoleTopicPrefix + ">": received, holderSubject: forwarded} {
		select {
		case message := <-arrived:
			t.Fatalf("%s received %q through a denied forward", subject, message.Data)
		default:
		}
	}
	lines := 0
	for _, line := range strings.Split(logged.String(), "\n") {
		if strings.Contains(line, "dispatch outbox: publish event") {
			lines++
			if !strings.Contains(line, `publish route \"role:reviewer\"`) || !strings.Contains(line, holderSubject) ||
				!strings.Contains(line, "Permissions Violation for Publish") {
				t.Fatalf("retry line %q does not name the route, the holder's subject and the violation", line)
			}
		}
	}
	if lines != 1 {
		t.Fatalf("logged %d retry lines, want one:\n%s", lines, logged.String())
	}
}

func runRetriesHeld(t *testing.T, outbox *Outbox) func() {
	t.Helper()
	outbox.deps.Store, _ = frozenDatabaseClock(t, outbox.deps.Store)
	outbox.clock = clocktest.New(time.Time{})
	return runOn(t, outbox)
}

func TestRunDeliversTheGrantedRoutesOfAnEventWhoseRoleForwardNATSDenies(t *testing.T) {
	t.Parallel()
	client, subscriber, _ := grantedNATS(t, "notifications.dispatch.>", "notifications.role.>", "notifications.agent.writer", "_INBOX.>", "$JS.API.>")
	authorTopic := "notifications.agent.writer"
	authorReceived := subscribe(t, subscriber, authorTopic)
	forwarded := subscribe(t, subscriber, holderSubject)
	database := storetest.Open(t)
	broker := events.NewBroker()
	event := seedRoutedCommentReply(t, database, broker)
	stop := runRetriesHeld(t, outboxOn(database, client, broker))
	defer stop()

	waitFor(t, "the outbox's first attempt at the event settled", func() bool {
		_, attempts := publishedDestinations(t, database, event.ID)
		return attempts > 0 || publishedAt(t, database, event.ID) != nil
	})
	destinations, attempts := publishedDestinations(t, database, event.ID)
	if !slices.Contains(destinations, authorTopic) {
		t.Fatalf("published_destinations = %v after the first attempt, want the granted author route %s", destinations, authorTopic)
	}
	if strings.Contains(strings.Join(destinations, ","), contracts.RoleTopicPrefix) || publishedAt(t, database, event.ID) != nil || attempts != 1 {
		t.Fatalf("published_destinations = %v, attempts %d, published %v: want the denied role route left for a retry",
			destinations, attempts, publishedAt(t, database, event.ID))
	}
	testwait.Receive(t, "the author's copy, its route granted", authorReceived)
	flushSubscriber(t, subscriber)
	select {
	case message := <-forwarded:
		t.Fatalf("the role's holder received %q through a denied forward", message.Data)
	default:
	}
}

func TestTheRetryAfterAGrantDeliversOnlyTheDeniedRoute(t *testing.T) {
	t.Parallel()
	allow := []string{"notifications.dispatch.>", "notifications.agent.writer", "_INBOX.>", "$JS.API.>"}
	client, subscriber, grant := grantedNATS(t, allow...)
	authorTopic := "notifications.agent.writer"
	authorReceived := subscribe(t, subscriber, authorTopic)
	forwarded := subscribe(t, subscriber, holderSubject)
	database := storetest.Open(t)
	broker := events.NewBroker()
	event := seedRoutedCommentReply(t, database, broker)
	stop, retryNow := startRetryTest(t, outboxOn(database, client, broker))
	defer stop()

	waitFor(t, "the first attempt backed off", func() bool {
		_, attempts := publishedDestinations(t, database, event.ID)
		return attempts > 0
	})
	grant.Grant(t, append(allow, holderSubject)...)
	retryNow(event.ID)
	waitFor(t, "the retry after the grant", func() bool {
		return publishedAt(t, database, event.ID) != nil
	})

	destinations, _ := publishedDestinations(t, database, event.ID)
	issueTopic := "notifications.dispatch.issue.T-1.comment.created"
	want := []string{issueTopic, contracts.DispatchIssueSubject("TT", "T-1", event.Type), authorTopic, roleTopic}
	if !slices.Equal(destinations, want) {
		t.Fatalf("published_destinations = %v, want %v", destinations, want)
	}
	testwait.Receive(t, "the role holder's forward after the grant", forwarded)
	flushSubscriber(t, subscriber)
	if sent := len(authorReceived); sent != 1 {
		t.Fatalf("the author route was sent %d times across the two attempts, want once", sent)
	}
	if extra := len(forwarded); extra != 0 {
		t.Fatalf("the role forward was sent %d more times after the grant, want once", extra)
	}
}

func TestRunForwardsAGrantedRoleRoute(t *testing.T) {
	t.Parallel()
	client, subscriber, _ := grantedNATS(t, "notifications.dispatch.>", holderSubject, "_INBOX.>", "$JS.API.>")
	received := subscribe(t, subscriber, contracts.RoleTopicPrefix+">")
	forwarded := subscribe(t, subscriber, holderSubject)
	database := storetest.Open(t)
	broker := events.NewBroker()
	route := "role:reviewer"
	seedIssue(t, database, "T-1", &route)
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.MessageEventPayload{Message: model.Message{ID: "5a660655-04ad-4ce0-8a9b-93dd03c412b7", IssueKey: new("T-1"), Body: "Route to the reviewer"}},
	})
	stop := run(t, database, client, broker)
	defer stop()

	waitFor(t, "the event marked published", func() bool {
		return publishedAt(t, database, event.ID) != nil
	})
	destinations, attempts := publishedDestinations(t, database, event.ID)
	if !slices.Contains(destinations, roleTopic) || attempts != 0 {
		t.Fatalf("published_destinations = %v after %d retries, want the role topic on the first attempt", destinations, attempts)
	}
	message := testwait.Receive(t, "the role holder's forward through a granted route", forwarded)
	var item contracts.Envelope
	if err := json.Unmarshal(message.Data, &item); err != nil {
		t.Fatalf("decode the forward: %v", err)
	}
	if item.Topic != roleTopic || item.SourceEventID == "" || !strings.HasPrefix(item.DedupeKey, contracts.RoleForwardDedupePrefix) {
		t.Fatalf("the role's holder received %+v, want the event's role forward on %s", item, roleTopic)
	}
	flushSubscriber(t, subscriber)
	select {
	case message := <-received:
		t.Fatalf("the role's topic carried %q, want nothing", message.Data)
	default:
	}
}

func TestRunRetriesAnIssueTopicNATSDenies(t *testing.T) {
	var logged lockedBuffer
	logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))

	client, subscriber, _ := grantedNATS(t, "notifications.role.>", "_INBOX.>", "$JS.API.>")
	issueTopic := "notifications.dispatch.issue.T-1.message.created"
	received := subscribe(t, subscriber, issueTopic)
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.MessageEventPayload{Message: model.Message{ID: "5a660655-04ad-4ce0-8a9b-93dd03c412b7", IssueKey: new("T-1"), Body: "Only the issue topic"}},
	})
	registry := metrics.New()
	stop := runRetriesHeld(t, New(Deps{
		Store: database, Publisher: client, Broker: broker, Listen: database.Pool.Listener,
		PublishFailures: registry.NewCounter("envoy_dispatch_outbox_publish_failures_total",
			"Destinations of an outbox publish attempt that did not reach NATS"),
	}))
	defer stop()

	waitFor(t, "the outbox's first attempt at the event settled", func() bool {
		_, attempts := publishedDestinations(t, database, event.ID)
		return attempts > 0 || publishedAt(t, database, event.ID) != nil ||
			strings.Contains(logged.String(), envoybustest.ErrUnavailable.Error())
	})
	destinations, attempts := publishedDestinations(t, database, event.ID)
	if at := publishedAt(t, database, event.ID); at != nil {
		t.Fatalf("event marked published at %s with destinations %v, though NATS denied its issue topic", at, destinations)
	}
	if slices.Contains(destinations, issueTopic) {
		t.Fatalf("published_destinations = %v records the denied issue topic", destinations)
	}
	if attempts != 1 {
		t.Fatalf("attempt_count = %d, want the one backed-off attempt", attempts)
	}
	flushSubscriber(t, subscriber)
	select {
	case message := <-received:
		t.Fatalf("the issue subscriber received %q through a denied publish", message.Data)
	default:
	}
	lines := 0
	for _, line := range strings.Split(logged.String(), "\n") {
		if strings.Contains(line, envoybustest.ErrUnavailable.Error()) {
			t.Fatalf("line %q reports the denied publish as an outage", line)
		}
		if !strings.Contains(line, `msg="dispatch outbox: publish event"`) {
			continue
		}
		lines++
		for _, want := range []string{
			"level=ERROR",
			fmt.Sprintf("event_id=%d", event.ID),
			issueTopic,
			"NATS denied the publish",
			"Permissions Violation for Publish",
		} {
			if !strings.Contains(line, want) {
				t.Fatalf("the denial line %q does not carry %q, which the deployment's alert matches on", line, want)
			}
		}
	}
	if lines != 1 {
		t.Fatalf("logged %d denial lines, want one:\n%s", lines, logged.String())
	}
	response := httptest.NewRecorder()
	registry.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if body := response.Body.String(); !strings.Contains(body, `envoy_dispatch_outbox_publish_failures_total{reason="denied"} 1`) {
		t.Fatalf("/metrics body = %q, want the denied publish counted once; the publisher logged:\n%s", body, logged.String())
	}
}

func TestRunCountsEveryDeniedJetStreamDestinationOfOneEvent(t *testing.T) {
	var logged lockedBuffer
	logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))

	client, _, _ := grantedNATS(t, "notifications.role.>", "_INBOX.>", "$JS.API.>")
	database := storetest.Open(t)
	broker := events.NewBroker()
	route := "session:33333333-3333-4333-8333-333333333333"
	seedIssue(t, database, "T-1", &route)
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "issue.updated", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.IssueEventPayload{Issue: model.Issue{Title: "A person renamed the issue"}},
	})
	if !event.Notify {
		t.Fatalf("the appended event does not notify, so it has no session route and proves nothing: %#v", event)
	}
	registry := metrics.New()
	hold := &holdPassingDuringAcknowledgement{Client: client, sends: 2, allIn: make(chan struct{}), gaveUp: testwait.Context(t).Done()}
	deps := Deps{Store: database, Publisher: hold, Broker: broker,
		PublishFailures: registry.NewCounter("envoy_dispatch_outbox_publish_failures_total",
			"Destinations of an outbox publish attempt that did not reach NATS")}
	holding(t, deps).scan(context.Background(), hold)

	if written := hold.written.Load(); written != 2 || !hold.passed.Load() {
		t.Fatalf("the batch wrote %d sends and the hold's deadline passed: %t, want both chain heads written and the deadline passed during their answers; the publisher logged:\n%s",
			written, hold.passed.Load(), logged.String())
	}
	if strings.Contains(logged.String(), "left unrecorded") {
		t.Fatalf("the batch was left unrecorded, so the next scan sends it again and counts each destination twice: its sends all went out under the hold, so their answers are the hold's to record; the publisher logged:\n%s",
			logged.String())
	}
	for _, line := range strings.Split(logged.String(), "\n") {
		if strings.Contains(line, envoybustest.ErrUnavailable.Error()) {
			t.Fatalf("line %q reports a denied publish as an outage of the bus", line)
		}
	}
	destinations, attempts := publishedDestinations(t, database, event.ID)
	if at := publishedAt(t, database, event.ID); at != nil {
		t.Fatalf("event marked published at %s with destinations %v, though NATS denied both", at, destinations)
	}
	if len(destinations) != 0 {
		t.Fatalf("published_destinations = %v records a denied destination", destinations)
	}
	if attempts != 1 {
		t.Fatalf("attempt_count = %d, want the one backed-off attempt; the publisher logged:\n%s", attempts, logged.String())
	}
	response := httptest.NewRecorder()
	registry.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body := response.Body.String()
	if !strings.Contains(body, `envoy_dispatch_outbox_publish_failures_total{reason="denied"} 2`) {
		t.Fatalf("/metrics body = %q, want both denied destinations counted as denials; the publisher logged:\n%s",
			body, logged.String())
	}
	if strings.Contains(body, `reason="failed"`) {
		t.Fatalf("/metrics body = %q counts a denied destination as a failure; the publisher logged:\n%s",
			body, logged.String())
	}
}

// holdPassingDuringAcknowledgement passes its deadline once the bus has answered each of sends
// sends and before the outbox reads any of those answers. The bus knows a refusal as the send's own
// only from a second send, which the window sends only inside its deadline, so the deadline passes
// after the bus's answers, while the outbox is still to read them.
type holdPassingDuringAcknowledgement struct {
	unfenced
	*envoybustest.Client
	sends    int64
	written  atomic.Int64
	answered atomic.Int64
	allIn    chan struct{}
	gaveUp   <-chan struct{}
	passed   atomic.Bool
}

func (h *holdPassingDuringAcknowledgement) Deadline() time.Time {
	if h.passed.Load() {
		return passedDeadline
	}
	return openDeadline
}

func (h *holdPassingDuringAcknowledgement) WindowUntil(deadline func() time.Time) envoybustest.Sender {
	return passingWindow{Sender: h.Client.WindowUntil(deadline), hold: h}
}

type passingWindow struct {
	envoybustest.Sender
	hold *holdPassingDuringAcknowledgement
}

func (w passingWindow) PublishAsync(item contracts.Envelope) <-chan error {
	answer := w.Sender.PublishAsync(item)
	w.hold.written.Add(1)
	relayed := make(chan error, 1)
	go func() {
		err := <-answer
		if w.hold.answered.Add(1) == w.hold.sends {
			w.hold.passed.Store(true)
			close(w.hold.allIn)
		}
		select {
		case <-w.hold.allIn:
		case <-w.hold.gaveUp:
		}
		relayed <- err
	}()
	return relayed
}

func (w passingWindow) PublishBatchAsync(ctx context.Context, items []envoybustest.BatchItem) envoybustest.BatchSends {
	return relayBatch(w.Sender.PublishBatchAsync(ctx, items), func(envoybustest.BatchOutcome) {
		if w.hold.written.Add(int64(len(items))) >= w.hold.sends {
			w.hold.passed.Store(true)
		}
	})
}

func TestRunCountsADeniedSubjectOncePerRefusedMessage(t *testing.T) {
	var logged lockedBuffer
	logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))

	client, _, _ := grantedNATS(t, "notifications.role.>", "_INBOX.>", "$JS.API.>")
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	if _, err := database.Pool.Exec(context.Background(), `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('T-2', 'TT', 2, 'Another issue', '{"kind":"user","id":"alice"}', 'V')
	`); err != nil {
		t.Fatalf("create issue T-2: %v", err)
	}
	agent := model.Actor{Kind: "session", ID: "5a660655-04ad-4ce0-8a9b-93dd03c412b7"}
	first := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "comment.created", Actor: agent,
		Payload: model.CommentEventPayload{Comment: model.Comment{ID: "comment-1", Body: "The first of two comments."}},
	})
	second := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-2"), Type: "comment.created", Actor: agent,
		Payload: model.CommentEventPayload{Comment: model.Comment{ID: "comment-2", Body: "The second, a moment later."}},
	})
	registry := metrics.New()
	stop := runRetriesHeld(t, New(Deps{
		Store: database, Publisher: client, Broker: broker, Listen: database.Pool.Listener,
		PublishFailures: registry.NewCounter("envoy_dispatch_outbox_publish_failures_total",
			"Destinations of an outbox publish attempt that did not reach NATS"),
	}))
	defer stop()

	waitFor(t, "the outbox's first attempt at both events settled", func() bool {
		_, firstAttempts := publishedDestinations(t, database, first.ID)
		_, secondAttempts := publishedDestinations(t, database, second.ID)
		return (firstAttempts > 0 && secondAttempts > 0) ||
			strings.Contains(logged.String(), envoybustest.ErrUnavailable.Error())
	})
	for _, line := range strings.Split(logged.String(), "\n") {
		if strings.Contains(line, envoybustest.ErrUnavailable.Error()) {
			t.Fatalf("line %q reports a denied publish as an outage of the bus", line)
		}
	}
	for _, event := range []model.Event{first, second} {
		destinations, attempts := publishedDestinations(t, database, event.ID)
		if at := publishedAt(t, database, event.ID); at != nil {
			t.Fatalf("event %d marked published at %s with destinations %v, though NATS denied its topic",
				event.ID, at, destinations)
		}
		if len(destinations) != 0 {
			t.Fatalf("event %d: published_destinations = %v records the denied topic", event.ID, destinations)
		}
		if attempts != 1 {
			t.Fatalf("event %d: attempt_count = %d, want the one backed-off attempt", event.ID, attempts)
		}
	}
	response := httptest.NewRecorder()
	registry.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body := response.Body.String()
	if !strings.Contains(body, `envoy_dispatch_outbox_publish_failures_total{reason="denied"} 2`) {
		t.Fatalf("/metrics body = %q, want each refused message counted as a denial; the publisher logged:\n%s",
			body, logged.String())
	}
	if strings.Contains(body, `reason="failed"`) {
		t.Fatalf("/metrics body = %q counts a denied publish as a failure; the publisher logged:\n%s",
			body, logged.String())
	}
}

func TestADenialDuringALaneBatchBacksOffOnlyTheDeniedEvent(t *testing.T) {
	t.Parallel()
	client, subscriber, _ := grantedNATS(t,
		contracts.LegacyDispatchIssueSubject("T-1", "message.created"),
		contracts.DispatchIssueSubject("TT", "T-1", "message.created"),
		"_INBOX.>", "$JS.API.>")
	envoybustest.SetStreamAllowsBatches(t, subscriber, true)
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	alice := model.Actor{Kind: "user", ID: "alice"}
	var lane []model.Event
	for index := range 3 {
		lane = append(lane, model.Event{
			IssueKey: new("T-1"), Type: "message.created", Actor: alice,
			Payload: model.MessageEventPayload{Message: model.Message{ID: fmt.Sprintf("granted-message-%d", index), IssueKey: new("T-1"), Body: "Granted"}},
		})
	}
	lane = append(lane, model.Event{
		IssueKey: new("T-1"), Type: "comment.created", Actor: alice,
		Payload: model.CommentEventPayload{Comment: model.Comment{ID: "denied-comment", Body: "Denied"}},
	})
	written := appendEvents(t, database, broker, lane...)
	registry := metrics.New()
	publisher := &laneRecordingPublisher{Publisher: client}
	holding(t, withHeldRoles(Deps{
		Store: database, Publisher: publisher, Broker: broker, LaneWindow: 200,
		PublishFailures: registry.NewCounter("envoy_dispatch_outbox_publish_failures_total",
			"Destinations of an outbox publish attempt that did not reach NATS"),
	})).scan(t.Context(), unfenced{})

	if calls, _ := publisher.snapshot(); len(calls) != 1 || len(calls[0].items) != 8 || !calls[0].answered || calls[0].outcome.Sent == 0 {
		t.Fatalf("batches %+v, want the lane's 8 topic sends handed to one fast batch that sent to NATS", calls)
	}
	for _, event := range written[:3] {
		if row := readRefusedRow(t, database, event.ID); row.publishedAt == nil || row.attempts != 0 {
			t.Fatalf("granted event %d has published_at %v and attempt_count %d, want it published with no attempt",
				event.ID, row.publishedAt, row.attempts)
		}
	}
	if row := readRefusedRow(t, database, written[3].ID); row.publishedAt != nil || row.attempts != 1 || row.nextAttempt == nil {
		t.Fatalf("denied event %d has published_at %v, attempt_count %d and next_attempt_at %v, want it backed off once",
			written[3].ID, row.publishedAt, row.attempts, row.nextAttempt)
	}
	response := httptest.NewRecorder()
	registry.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if body := response.Body.String(); !strings.Contains(body, `envoy_dispatch_outbox_publish_failures_total{reason="denied"} 1`) || strings.Contains(body, `reason="failed"`) {
		t.Fatalf("/metrics body = %q, want the denied send counted once as a denial and nothing as a failure", body)
	}
}

func TestAPublishFailureThatEndsTheAttemptIsCountedOnce(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.MessageEventPayload{Message: model.Message{ID: "5a660655-04ad-4ce0-8a9b-93dd03c412b7", IssueKey: new("T-1"), Body: "NATS is unreachable"}},
	})
	registry := metrics.New()
	publisher := &countingPublisher{fail: fmt.Errorf("bus: %w", envoybustest.ErrUnavailable)}
	deps := Deps{Store: database, Publisher: publisher,
		PublishFailures: registry.NewCounter("envoy_dispatch_outbox_publish_failures_total",
			"Destinations of an outbox publish attempt that did not reach NATS")}

	if _, err := scanBatch(context.Background(), deps, unfenced{}, holding(t, deps).instance); err != nil {
		t.Fatalf("scan batch: %v", err)
	}
	if topics := publisher.attempted(); len(topics) != 1 {
		t.Fatalf("published %#v, want the batch stopped at the unreachable destination", topics)
	}
	if row := readEventRow(t, database, event.ID); row.publishedAt != nil || row.attempts != 0 || row.nextAttempt != nil {
		t.Fatalf("event %d has published_at %v, attempt_count %d and next_attempt_at %v, want it released: unpublished, no attempt counted, no back-off", event.ID, row.publishedAt, row.attempts, row.nextAttempt)
	}
	response := httptest.NewRecorder()
	registry.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if body := response.Body.String(); !strings.Contains(body, `envoy_dispatch_outbox_publish_failures_total{reason="failed"} 1`) {
		t.Fatalf("/metrics body = %q, want the unreachable destination counted once", body)
	}
}

func TestASendWhoseRefusalAnotherSendCouldHaveDrawnIsCountedFailedAndBacksItsEventOff(t *testing.T) {
	t.Parallel()
	subject := laneStateTopic("T-1")
	denied := fmt.Errorf("bus: %w to %q: nats: permissions violation: Permissions Violation for Publish to %q", bus.ErrPublishDenied, subject, subject)
	uncertain := fmt.Errorf("bus: %w to %q: %w: nats: permissions violation: Permissions Violation for Publish to %q",
		bus.ErrPublishUncertain, subject, bus.ErrPublishUnconfirmed, subject)
	for _, row := range []struct {
		name       string
		answer     error
		reason     string
		connection bool
	}{
		{"a denial", denied, "denied", false},
		{"a confirmed publish whose refusal another send could have drawn", uncertain, "failed", false},
		{"a window send whose refusal another send could have drawn", fmt.Errorf("bus: request to %q: %w: %w", subject, bus.ErrNotAcknowledged, uncertain), "failed", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			deps, registry := countingRefusals(Deps{})
			sender := newHeldSender()
			chains := []*chain{laneStateSingle("T-1")}
			done := runChains(deps, sender, chains)
			testwait.Receive(t, "the send to be made", sender.sent)
			sender.answer(t, subject, row.answer)
			testwait.Receive(t, "the chain to finish", done)
			send := chains[0].sends[0]
			if send.state != failed || send.connection != row.connection {
				t.Fatalf("the send settled in state %d with the connection fact %t, want failed (%d) with %t", send.state, send.connection, failed, row.connection)
			}
			if settled := (Deps{}).settleEvent(send.event, false); settled.state != backedOff || settled.attempts != 1 || len(settled.refused) != 0 {
				t.Fatalf("the send's event settled %+v, want it backed off once with no destination refused", settled)
			}
			reasons := failureReasons(t, registry)
			if want := `envoy_dispatch_outbox_publish_failures_total{reason="` + row.reason + `"} 1`; !strings.Contains(reasons, want) ||
				strings.Count(reasons, "envoy_dispatch_outbox_publish_failures_total{") != 1 {
				t.Fatalf("/metrics body = %q, want %s alone", reasons, want)
			}
		})
	}
}

func TestAnExpiredCopyWhoseRefusalAnotherSendCouldHaveDrawnIsCountedFailedAndTriedAgain(t *testing.T) {
	t.Parallel()
	subject := "notifications.role.reviewer"
	uncertain := fmt.Errorf("bus: %w to %q: %w: nats: permissions violation: Permissions Violation for Publish to %q",
		bus.ErrPublishUncertain, subject, bus.ErrPublishUnconfirmed, subject)
	for _, row := range []struct {
		name   string
		err    error
		reason string
	}{
		{"a denial", fmt.Errorf("bus: %w to %q: nats: permissions violation: Permissions Violation for Publish to %q", bus.ErrPublishDenied, subject, subject), "denied"},
		{"a window send whose refusal another send could have drawn", fmt.Errorf("bus: request to %q: %w: %w", subject, bus.ErrNotAcknowledged, uncertain), "failed"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			deps, registry := countingRefusals(Deps{})
			if verdict := judgeSend(context.Background(), deps, row.err, "expired copy"); verdict != (sendVerdict{outcome: sendFailed}) {
				t.Fatalf("the send is judged %+v, want it failed and tried again", verdict)
			}
			reasons := failureReasons(t, registry)
			if want := `envoy_dispatch_outbox_publish_failures_total{reason="` + row.reason + `"} 1`; !strings.Contains(reasons, want) ||
				strings.Count(reasons, "envoy_dispatch_outbox_publish_failures_total{") != 1 {
				t.Fatalf("/metrics body = %q, want %s alone", reasons, want)
			}
		})
	}
}
