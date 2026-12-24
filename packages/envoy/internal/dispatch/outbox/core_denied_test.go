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

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

const roleTopic = "notifications.role.reviewer"

// grantedNATS starts a NATS server whose one nkey user may publish only to allow, and returns the
// deployed Dispatch server's bus client connected as that user, a plain connection of the same
// user that tests subscribe through, as the listener's lanes would, and the server's grant. The
// user provisions the server first under a grant of everything (testnats.ProvisionedConn), as the
// provisioning step's operator does, and its grant is then narrowed to allow. Both read the user's
// seed through a lookup of their own (testnats.SeedOnly) rather than the process's environment, so
// a test that calls this runs beside tests that connect as other users.
func grantedNATS(t *testing.T, allow ...string) (*bus.Client, *natsgo.Conn, *testnats.NkeyGrant) {
	t.Helper()
	seed, public := testnats.User(t)
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	grant := testnats.StartNkeyGranted(t, public, allow...)
	urls := []string{grant.URL}
	environment := testnats.SeedOnly(seed)
	bustest.ProvisionStream(t, urls, testnatsstream.Settings{Environment: environment})
	client, err := bus.Connect(urls, bus.WithEnvironment(environment))
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	grant := testnats.StartNkeyGranted(t, public, allow...)
	client, err := bus.ConnectOwningStream([]string{grant.URL}, bus.WithEnvironment(testnats.SeedOnly(seed)))
=======
	grant := testnats.StartNkeyGranted(t, public, ">")
	provisioning := testnats.Connect(t, grant.URL, testnats.SeedOption(t, seed))
	testnats.ProvisionedConn(t, provisioning, testnats.WithMaxBytesCap(testnats.FixtureMaxBytesCap))
	provisioning.Close()
	grant.Grant(t, allow...)
	client, err := bus.Connect([]string{grant.URL}, bus.WithEnvironment(testnats.SeedOnly(seed)))
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
	if err != nil {
		t.Fatalf("connect as the granted user: %v", err)
	}
	t.Cleanup(func() { bustest.Close(t, client) })

	subscriber, err := bus.Dial("test-subscriber", urls, environment)
	if err != nil {
		t.Fatalf("connect the subscriber: %v", err)
	}
	t.Cleanup(subscriber.Close)
	return client, subscriber, grant
}

// subscribe delivers every message on subject to the returned channel, once the server has the
// subscription.
func subscribe(t *testing.T, conn *natsgo.Conn, subject string) <-chan *natsgo.Msg {
	t.Helper()
	received := make(chan *natsgo.Msg, 8)
	if _, err := conn.ChanSubscribe(subject, received); err != nil {
		t.Fatalf("subscribe to %s: %v", subject, err)
	}
	flushSubscriber(t, conn)
	return received
}

// A channel subscription takes the messages the server queued ahead of this PONG
// before the reader processes the PONG. Flush before reading for absence.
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

// holderSubject is the agent subject of roleHolder, every role's holder in a test that runs the
// outbox with heldRoles.
var holderSubject = contracts.LegacyAgentSubject(roleHolder)

// A role route whose forward to its holder NATS denies (a per-client grant without the holder's
// agent subject) is not published: the outbox does not record the destination, does not mark the
// event published, and backs it off for a retry, logging the route, the holder's subject and the
// violation. The grant covers the role's topic, and nothing crosses it.
//
// Not parallel: it swaps the default logger (logtest.SetDefault).
func TestRunRetriesARoleForwardNATSDenies(t *testing.T) {
	var logged lockedBuffer
	logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))

	client, subscriber, _ := grantedNATS(t, "notifications.dispatch.>", "notifications.role.>", "_INBOX.>", "$JS.API.>")
	received := subscribe(t, subscriber, roleTopic)
	forwarded := subscribe(t, subscriber, holderSubject)
	database := storetest.Open(t)
	broker := events.NewBroker()
	route := "role:reviewer"
	seedIssue(t, database, "T-1", &route)
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.Message{ID: "5a660655-04ad-4ce0-8a9b-93dd03c412b7", IssueKey: new("T-1"), Body: "Route to the reviewer"},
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
	if slices.Contains(destinations, roleTopic) {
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
	for subject, arrived := range map[string]<-chan *natsgo.Msg{roleTopic: received, holderSubject: forwarded} {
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

// runRetriesHeld leaves the first back-off not due on the database and keeps the
// retry timer on a fake. A later LISTEN wake cannot retry the event either.
func runRetriesHeld(t *testing.T, outbox *Outbox) func() {
	t.Helper()
	outbox.deps.Store, _ = frozenDatabaseClock(t, outbox.deps.Store)
	outbox.clock = clocktest.New(time.Time{})
	return runOn(t, outbox)
}

// A denied role forward holds back none of the event's other destinations: the granted author route
// of the same event is delivered and recorded on the first attempt, and only the role route is left
// for the retry. The grant covers the role's topic, which reaches no holder.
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
	if slices.Contains(destinations, roleTopic) || publishedAt(t, database, event.ID) != nil || attempts != 1 {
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

// Once the grant covers the holder's subject, the event's retry delivers the role forward it was
// denied - and only that: the author route the first attempt delivered is not sent again, and the
// event is published with every destination recorded, the role route as its role topic.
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
	// Everything the two attempts published was answered before the event was marked published,
	// so the server has queued it to the subscriber ahead of the PONG this flush waits for.
	flushSubscriber(t, subscriber)
	if sent := len(authorReceived); sent != 1 {
		t.Fatalf("the author route was sent %d times across the two attempts, want once", sent)
	}
	if extra := len(forwarded); extra != 0 {
		t.Fatalf("the role forward was sent %d more times after the grant, want once", extra)
	}
}

// With the holder's subject granted, the role route is forwarded once, as a listener's role forward
// carries it - the role's topic, the forward's dedupe key - recorded as its role topic, and the
// event marked published on the stream's acknowledgement of the stored copy. Nothing crosses the
// role's topic.
func TestRunForwardsAGrantedRoleRoute(t *testing.T) {
	t.Parallel()
	client, subscriber, _ := grantedNATS(t, "notifications.dispatch.>", holderSubject, "_INBOX.>", "$JS.API.>")
	received := subscribe(t, subscriber, roleTopic)
	forwarded := subscribe(t, subscriber, holderSubject)
	database := storetest.Open(t)
	broker := events.NewBroker()
	route := "role:reviewer"
	seedIssue(t, database, "T-1", &route)
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.Message{ID: "5a660655-04ad-4ce0-8a9b-93dd03c412b7", IssueKey: new("T-1"), Body: "Route to the reviewer"},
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

// A JetStream publish NATS denies is named a denial, counted and backed off, not reported as an
// outage. An issue topic is always a JetStream subject (bus's streamSubjects holds
// notifications.dispatch.>), and the server acknowledges a denied JetStream publish with nothing,
// so the denial is read from the violation the connection recorded under its own subject
// (bus.ErrPublishDenied) rather than left to the publish window to report as an unreachable NATS:
// the outbox records no destination, does not mark the event published, counts the attempt and
// the denied destination, and logs the subject and the violation.
func TestRunRetriesAnIssueTopicNATSDenies(t *testing.T) {
	var logged lockedBuffer
	logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))

	// The grant withholds the Dispatch notification subjects and keeps what the run needs:
	// $JS.API.> so the stream is still created and the publish is a JetStream publish the server
	// genuinely denies.
	client, subscriber, _ := grantedNATS(t, "notifications.role.>", "_INBOX.>", "$JS.API.>")
	issueTopic := "notifications.dispatch.issue.T-1.message.created"
	received := subscribe(t, subscriber, issueTopic)
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.Message{ID: "5a660655-04ad-4ce0-8a9b-93dd03c412b7", IssueKey: new("T-1"), Body: "Only the issue topic"},
	})
	registry := metrics.New()
	stop := runRetriesHeld(t, New(Deps{
		Store: database, Publisher: client, Broker: broker, Listen: database.Pool.Listener,
		PublishFailures: registry.NewCounter("envoy_dispatch_outbox_publish_failures_total",
			"Destinations of an outbox publish attempt that did not reach NATS"),
	}))
	defer stop()

	// A denial the outbox counts settles the wait through attempt_count; one it reads as an
	// outage instead releases the event with no attempt counted and nothing recorded, and only
	// the log says so, so the outage line settles the wait too and the assertions below name it.
	waitFor(t, "the outbox's first attempt at the event settled", func() bool {
		_, attempts := publishedDestinations(t, database, event.ID)
		return attempts > 0 || publishedAt(t, database, event.ID) != nil ||
			strings.Contains(logged.String(), bus.ErrUnavailable.Error())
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
	// The deployment's alert on a denied publish (dispatch://INFRA-749) matches this line and
	// nothing else, so each part of it is asserted as the literal text that alert greps for: the
	// level, the message, the event the line names, the subject that was refused, and
	// bus.ErrPublishDenied's own words. A reword or a lowered level is a change INFRA-749 depends
	// on, and fails here rather than silently stopping the alert.
	lines := 0
	for _, line := range strings.Split(logged.String(), "\n") {
		if strings.Contains(line, bus.ErrUnavailable.Error()) {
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
	// The publisher is still running, so a count read here is the count at the moment of the read.
	// The denial log goes in the message because the counter alone cannot say which send raised
	// it: a count above the one asserted is one more send, and only the log names it.
	if body := response.Body.String(); !strings.Contains(body, `envoy_dispatch_outbox_publish_failures_total{reason="denied"} 1`) {
		t.Fatalf("/metrics body = %q, want the denied publish counted once; the publisher logged:\n%s", body, logged.String())
	}
}

// A notifying event can send to its legacy issue subject and a session route side by side.
// A grant that withholds both denies both sends. The project-keyed subject shares the owner
// chain with the legacy subject, so a denied legacy send stops the chain before it sends there.
//
// What makes this its own test is that nats.go keeps one last error per connection, so the
// violations of the destinations one publish window sent together overwrite one another there.
// While window.acknowledged read that last error, it could match only the subject the connection
// kept, and every other denied destination waited out the window's acknowledgement timeout, which
// settle reads as bus.ErrNotAcknowledged - a send NATS gave no answer for, not a refusal of the
// event: the counter recorded `failed` where the denial belongs, no line named the subject or the
// violation, and the batch probed its connection for an outage that was not there. The
// per-subject record (deniedPublish) answers each send its own denial, and this test holds that
// for the shape a notifying event has in production.
//
// The hold the batch runs under is the test's own, and its deadline passes the moment the
// batch's second send is on the wire: both denials, answered at publishAcknowledgementTimeout
// (5 s, bus/async.go), then come back to a hold whose margin ran out during the very wait it
// opened, which is what a renewal landing late leaves behind in production (publisherHoldOptions,
// 6 s less a 2 s margin). The batch records what those sends came to all the same - the hold
// covers the window it opened, and the record's guard on the database's clock is what keeps two
// holders apart (recordBatch) - so the event is backed off once and each destination is counted
// once. Left unrecorded, the batch would be read and sent again by the next scan and each
// destination counted twice. The scan takes no further batch under a hold past its deadline, as
// it never has, so it ends there.
func TestRunCountsEveryDeniedJetStreamDestinationOfOneEvent(t *testing.T) {
	var logged lockedBuffer
	logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))

	// Both chain heads are withheld: the legacy issue subject and the session route.
	// The grant still lets the client create the stream through $JS.API.>.
	client, _, _ := grantedNATS(t, "notifications.role.>", "_INBOX.>", "$JS.API.>")
	database := storetest.Open(t)
	broker := events.NewBroker()
	route := "session:33333333-3333-4333-8333-333333333333"
	seedIssue(t, database, "T-1", &route)
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "issue.updated", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: map[string]any{"title": "A person renamed the issue"},
	})
	if !event.Notify {
		t.Fatalf("the appended event does not notify, so it has no session route and proves nothing: %#v", event)
	}
	registry := metrics.New()
	// holding pins the hold's row for the next hour, as the process the hold names holds it, so
	// the record's guard on the database's clock passes and the in-process deadline below is the
	// only one the batch meets: the test fires it, rather than waiting on a renewal to land late.
	hold := &holdPassingDuringAcknowledgement{Client: client, sends: 2}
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
		if strings.Contains(line, bus.ErrUnavailable.Error()) {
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
	// The counter is read once the batch is recorded, and it counts one denial per answered
	// send: a count above this one is a send the test never asked for - the resend of a batch
	// left unrecorded is what took it to 4 in CI - and only the log names which send it was.
	if !strings.Contains(body, `envoy_dispatch_outbox_publish_failures_total{reason="denied"} 2`) {
		t.Fatalf("/metrics body = %q, want both denied destinations counted as denials; the publisher logged:\n%s",
			body, logged.String())
	}
	if strings.Contains(body, `reason="failed"`) {
		t.Fatalf("/metrics body = %q counts a denied destination as a failure; the publisher logged:\n%s",
			body, logged.String())
	}
}

// holdPassingDuringAcknowledgement is a publisher hold whose deadline passes during the
// acknowledgement wait the hold itself opened, and the publisher of the batch that runs under it:
// its window writes the batch's sends while the deadline is still open (openDeadline) and passes
// the deadline as the last of them goes out, so no send is refused for the deadline
// (bus.ErrWindowDeadline) and every answer comes back past it. That is what the live hold leaves
// behind when a renewal lands late while a denied send waits out publishAcknowledgementTimeout.
type holdPassingDuringAcknowledgement struct {
	*bus.Client
	// sends is how many sends the batch writes: the deadline passes with the last of them.
	sends int64
	// written counts the sends the batch wrote, and passed reports the deadline fired.
	written atomic.Int64
	passed  atomic.Bool
}

func (h *holdPassingDuringAcknowledgement) Deadline() time.Time {
	if h.passed.Load() {
		return passedDeadline
	}
	return openDeadline
}

func (h *holdPassingDuringAcknowledgement) WindowUntil(deadline func() time.Time) bus.Sender {
	return passingWindow{Sender: h.Client.WindowUntil(deadline), hold: h}
}

// passingWindow is the hold's window: each send goes out through the client's own window, and the
// hold's deadline passes once the batch has written every send it was told to expect.
type passingWindow struct {
	bus.Sender
	hold *holdPassingDuringAcknowledgement
}

func (w passingWindow) PublishAsync(item contracts.Envelope) <-chan error {
	answer := w.Sender.PublishAsync(item)
	if w.hold.written.Add(1) >= w.hold.sends {
		w.hold.passed.Store(true)
	}
	return answer
}

// Two events a batch sends through one publish window under a grant that denies their subjects
// are each answered their own denial, counted and backed off, exactly as the one send above is:
// the server refuses each message and reports a violation of each, so each send must read the
// violation of its own message.
//
// What makes this its own test is that a record holding one violation per connection, or one per
// subject, answers one of the window's sends and leaves the rest to the acknowledgement timeout,
// which settle reads as bus.ErrNotAcknowledged: those events are backed off naming a timeout
// rather than the refusal, the counter records `failed` where the denial belongs, no line names
// the subject, and the batch probes a connection nothing is wrong with. The contract the bus owes
// is one violation per refused message.
//
// The two events are of two issues, which is what puts two messages in one window here: the
// sends of one owner to one destination key are one chain, in id order, so a second comment on
// the same issue waits for the first to reach its topic instead of riding the same window
// (planChains, sendChains). That a window answers each of two sends of one subject its own
// denial is held where that shape is reachable, on the bus itself:
// internal/bus's TestAWindowAnswersEachDeniedSendOfOneSubjectItsOwnDenial.
func TestRunCountsADeniedSubjectOncePerRefusedMessage(t *testing.T) {
	var logged lockedBuffer
	logtest.SetDefault(t, slog.NewTextHandler(&logged, nil))

	client, _, _ := grantedNATS(t, "notifications.role.>", "_INBOX.>", "$JS.API.>")
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	// The second issue goes in beside the first, in the project seedIssue created with it.
	if _, err := database.Pool.Exec(context.Background(), `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('T-2', 'TT', 2, 'Another issue', '{"kind":"user","id":"alice"}', 'V')
	`); err != nil {
		t.Fatalf("create issue T-2: %v", err)
	}
	// One comment on each issue, appended before the scan, so one batch sends both through one
	// window. Neither comment notifies, so both sends are to legacy issue subjects. The denied
	// owner chain heads stop either event from sending on its project-keyed subject.
	agent := model.Actor{Kind: "session", ID: "5a660655-04ad-4ce0-8a9b-93dd03c412b7"}
	first := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "comment.created", Actor: agent,
		Payload: map[string]any{"id": "comment-1", "body": "The first of two comments."},
	})
	second := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-2"), Type: "comment.created", Actor: agent,
		Payload: map[string]any{"id": "comment-2", "body": "The second, a moment later."},
	})
	registry := metrics.New()
	stop := runRetriesHeld(t, New(Deps{
		Store: database, Publisher: client, Broker: broker, Listen: database.Pool.Listener,
		PublishFailures: registry.NewCounter("envoy_dispatch_outbox_publish_failures_total",
			"Destinations of an outbox publish attempt that did not reach NATS"),
	}))
	defer stop()

	// An outage line settles the wait as a counted attempt does, so the assertions below name it
	// rather than this timing out.
	waitFor(t, "the outbox's first attempt at both events settled", func() bool {
		_, firstAttempts := publishedDestinations(t, database, first.ID)
		_, secondAttempts := publishedDestinations(t, database, second.ID)
		return (firstAttempts > 0 && secondAttempts > 0) ||
			strings.Contains(logged.String(), bus.ErrUnavailable.Error())
	})
	for _, line := range strings.Split(logged.String(), "\n") {
		if strings.Contains(line, bus.ErrUnavailable.Error()) {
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

// A destination NATS is unreachable for is counted, once: it is the outage the metric exists
// for. Its send stops the batch, so the event's other destinations are not attempted and count
// nothing, and the event is released for the next batch rather than backed off.
func TestAPublishFailureThatEndsTheAttemptIsCountedOnce(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.Message{ID: "5a660655-04ad-4ce0-8a9b-93dd03c412b7", IssueKey: new("T-1"), Body: "NATS is unreachable"},
	})
	registry := metrics.New()
	publisher := &countingPublisher{fail: fmt.Errorf("bus: %w", bus.ErrUnavailable)}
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
