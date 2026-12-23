package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type heldPullRequests struct {
	mu     sync.Mutex
	events []string
	holds  map[string]*pullRequestHold
}

type pullRequestHold struct {
	entered chan struct{}
	enter   sync.Once
	held    chan struct{}
	release func()
}

func holdPullRequestOne(fake *fakeGitHub, also ...string) *heldPullRequests {
	held := newHeldPullRequests(append([]string{"1"}, also...))
	fake.handle("GET /repos/acme/widgets/pulls/{number}", func(w http.ResponseWriter, r *http.Request) {
		number := r.PathValue("number")
		held.record("start " + number)
		if hold := held.holds[number]; hold != nil && hold.first() {
			<-hold.held
		}
		held.record("end " + number)
		w.WriteHeader(http.StatusInternalServerError)
	})
	return held
}

func newHeldPullRequests(numbers []string) *heldPullRequests {
	held := &heldPullRequests{holds: make(map[string]*pullRequestHold, len(numbers))}
	for _, number := range numbers {
		hold := &pullRequestHold{entered: make(chan struct{}), held: make(chan struct{})}
		hold.release = sync.OnceFunc(func() { close(hold.held) })
		held.holds[number] = hold
	}
	return held
}

func (h *pullRequestHold) first() bool {
	first := false
	h.enter.Do(func() {
		first = true
		close(h.entered)
	})
	return first
}

func (h *heldPullRequests) record(event string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.events = append(h.events, event)
}

func (h *heldPullRequests) of(number string) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var events []string
	for _, event := range h.events {
		if event == "start "+number || event == "end "+number {
			events = append(events, event)
		}
	}
	return events
}

func (h *heldPullRequests) release() {
	for _, hold := range h.holds {
		hold.release()
	}
}

func (h *heldPullRequests) releaseNumber(number string) {
	hold, holding := h.holds[number]
	if !holding {
		numbers := make([]string, 0, len(h.holds))
		for held := range h.holds {
			numbers = append(numbers, held)
		}
		slices.Sort(numbers)
		panic(fmt.Sprintf("release pull request %s, which this fake does not hold: it holds %q", number, numbers))
	}
	hold.release()
}

func (h *heldPullRequests) awaitEntered(t *testing.T) {
	t.Helper()
	for number, hold := range h.holds {
		testwait.Receive(t, fmt.Sprintf("the intake to fetch pull request %s", number), hold.entered)
	}
}

func mergedPullRequest(number int) map[string]string {
	return map[string]string{
		"kind": "pr", "action": "closed", "merged": "true", "repo": "acme/widgets",
		"number": strconv.Itoa(number), "author": "octocat",
	}
}

func deliveryConsumerInfo(t *testing.T, natsClient *bus.Client) *natsgo.ConsumerInfo {
	t.Helper()
	info, err := natsClient.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
	if err != nil {
		t.Fatalf("read the delivery consumer: %v", err)
	}
	return info
}

func runIntake(t *testing.T, intake *Intake) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		intake.Run(ctx)
	}()
	stop = func() {
		cancel()
		if _, err := testwait.ReceiveInHelper("runIntake", "the intake's Run to return once its context ended", done); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(stop)
	return stop
}

// While GitHub holds the fetch of pull request 1, a message of pull request 2 is handled and
// acknowledged, and a second message of pull request 1 waits behind the first: it starts only
// once the first has ended.
func TestAPullRequestHeldOnGitHubHoldsBackOnlyItsOwnMessages(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	fake := newFakeGitHub(t)
	held := holdPullRequestOne(fake)
	github := fake.newHoldingClient()
	t.Cleanup(held.release)
	natsClient := intakeTestClient(t)
	ackWaitPastTheRun(t)
	startIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), github, events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor()))
	awaitBoundDurable(t, natsClient)
	before := deliveryConsumerInfo(t, natsClient).Delivered.Consumer

	publishPullRequestEnvelope(t, natsClient, "acme", "widgets", 1, mergedPullRequest(1))
	held.awaitEntered(t)
	publishPullRequestEnvelope(t, natsClient, "acme", "widgets", 1, mergedPullRequest(1))
	publishPullRequestEnvelope(t, natsClient, "acme", "widgets", 2, mergedPullRequest(2))

	var info *natsgo.ConsumerInfo
	waitFor(t, func() bool {
		info = deliveryConsumerInfo(t, natsClient)
		return slices.Equal(held.of("2"), []string{"start 2", "end 2"}) &&
			info.Delivered.Consumer-before == 3 && info.NumAckPending == 2
	}, func() string {
		return fmt.Sprintf("pull request 2 was not handled and acknowledged while pull request 1 was held: events %q, consumer %+v", held.of("2"), info)
	})
	if events := held.of("1"); !slices.Equal(events, []string{"start 1"}) {
		t.Fatalf("pull request 1's events while its first fetch is held = %q, want its first start alone", events)
	}

	held.release()
	awaitAcknowledged(t, natsClient)
	if events, want := held.of("1"), []string{"start 1", "end 1", "start 1", "end 1"}; !slices.Equal(events, want) {
		t.Fatalf("pull request 1's events = %q, want %q: its second message must start after its first ends", events, want)
	}
}

// With the merge window off, every subject but a pull request's own, the settlement of its checks,
// a workflow run's and a push of a branch's is acknowledged on its subject alone, with no decode:
// a comment, a mention and a review of a pull request, a merge group, an issue, a push of a tag and
// a job event. The pull request's own message is decoded, once, and so is the settlement of its
// checks, which marks the issues holding the pull request whatever the window. (A window
// repository's review and merge group are decoded:
// TestIntakeKeyWantsOnlyTheSubjectOfTheRepositoryThePayloadNames.)
//
//nolint:paralleltest // the row replaces the package variable decodeEnvelope, which every intake in the process decodes with, so another test's intake would count in decodes.
func TestSubjectsTheIntakeDoesNotWantAreAcknowledgedWithoutADecode(t *testing.T) {
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	var decodes atomic.Int64
	decode := decodeEnvelope
	decodeEnvelope = func(data []byte) (contracts.Envelope, error) {
		decodes.Add(1)
		return decode(data)
	}
	t.Cleanup(func() { decodeEnvelope = decode })
	natsClient := intakeTestClient(t)
	startIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), newFakeGitHub(t).newTestClient(), events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor()))
	awaitBoundDurable(t, natsClient)

	payload := `{"kind":"comment","action":"created","repo":"acme/widgets","number":"7","author":"octocat"}`
	for _, kind := range []string{"pr.7.comment", "pr.7.mention", "pr.7.review", "merge_group", "issue.3", "push.tag.v1_0_0", "job.500.completed"} {
		publishGitHubEnvelope(t, natsClient, contracts.GithubSubject("acme", "widgets", kind), payload)
	}
	awaitAcknowledged(t, natsClient)
	if got := decodes.Load(); got != 0 {
		t.Fatalf("decoded %d envelopes of subjects the intake does not want, want none", got)
	}

	publishPullRequestEnvelope(t, natsClient, "acme", "widgets", 7, map[string]string{
		"kind": "pr", "action": "opened", "repo": "acme/widgets", "number": "7", "author": "octocat",
	})
	awaitAcknowledged(t, natsClient)
	if got := decodes.Load(); got != 1 {
		t.Fatalf("decoded %d envelopes for one pull request message, want 1", got)
	}

	publishGitHubEnvelope(t, natsClient, contracts.GithubSubject("acme", "widgets", "pr.7.checks"),
		settlementPayload("acme/widgets", 7, "5555555555555555555555555555555555555555"))
	awaitAcknowledged(t, natsClient)
	if got := decodes.Load(); got != 2 {
		t.Fatalf("decoded %d envelopes for one pull request message and one settlement of its checks, want 2", got)
	}
}

// A message waiting behind its key when the intake stops is negatively acknowledged, so the next
// process to bind the durable is handed it at once rather than after the ack wait; the message in
// its handler then finishes and is acknowledged by the stopping intake.
func TestAMessageQueuedBehindItsKeyAtStopIsRedeliveredAtOnce(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	fake := newFakeGitHub(t)
	held := holdPullRequestOne(fake)
	github := fake.newHoldingClient()
	natsClient := intakeTestClient(t)
	ackWaitPastTheRun(t)
	first := newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), github, events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
	first.clock = fakeIntakeClock()
	stopFirst := runIntake(t, first)
	t.Cleanup(held.release)
	awaitBoundDurable(t, natsClient)
	before := deliveryConsumerInfo(t, natsClient).Delivered.Consumer

	firstSeq := publishPullRequestEnvelope(t, natsClient, "acme", "widgets", 1, mergedPullRequest(1))
	held.awaitEntered(t)
	publishPullRequestEnvelope(t, natsClient, "acme", "widgets", 1, mergedPullRequest(1))
	var info *natsgo.ConsumerInfo
	waitFor(t, func() bool {
		info = deliveryConsumerInfo(t, natsClient)
		return info.Delivered.Consumer-before == 2 && info.NumAckPending == 2
	}, func() string {
		return fmt.Sprintf("the second message of pull request 1 was not delivered behind the first: %+v", info)
	})

	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		stopFirst()
	}()
	waitFor(t, func() bool { return !deliveryConsumerInfo(t, natsClient).PushBound }, func() string {
		return "the stopping intake kept its subscription"
	})
	held.release()
	testwait.Receive(t, "the stopping intake to return once its handler ended", stopped)
	if events := held.of("1"); !slices.Equal(events, []string{"start 1", "end 1"}) {
		t.Fatalf("the stopping intake's fetches of pull request 1 = %q, want the held one alone", events)
	}

	awaitAckFloor(t, natsClient, firstSeq, "the stopping intake's acknowledgement of the first message")
	runIntake(t, newIntake(tuningFor(t), intakeTestClient(t), pool, deliveryTestLeases(t, pool), github, events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor()))
	awaitAcknowledged(t, natsClient)
	if events, want := held.of("1"), []string{"start 1", "end 1", "start 1", "end 1"}; !slices.Equal(events, want) {
		t.Fatalf("pull request 1's events = %q, want %q: the next process handles the message given back", events, want)
	}
}

func holdPullRequestOneUntilAbandoned(fake *fakeGitHub) *heldPullRequests {
	held := newHeldPullRequests([]string{"1"})
	fake.handle("GET /repos/acme/widgets/pulls/{number}", func(w http.ResponseWriter, r *http.Request) {
		number := r.PathValue("number")
		held.record("start " + number)
		if hold := held.holds[number]; hold != nil && hold.first() {
			select {
			case <-hold.held:
			case <-r.Context().Done():
			}
		}
		held.record("end " + number)
		w.WriteHeader(http.StatusInternalServerError)
	})
	return held
}

// A process standing by for the durable when the intake holding it stops does not start a pull
// request's next message while the stopping intake is still handling the one before it: the order
// of one key's messages holds across the hand-over, as it does inside one intake. The message the
// stopping intake gives back reaches the standby only once its handler of that key has ended or
// given up its GitHub call.
func TestAHandOverKeepsAPullRequestsMessagesInOrder(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	fake := newFakeGitHub(t)
	held := holdPullRequestOneUntilAbandoned(fake)
	github := fake.newHoldingClient()
	natsClient := intakeTestClient(t)
	ackWaitPastTheRun(t)
	first := newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), github, events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
	first.clock = fakeIntakeClock()
	stopFirst := runIntake(t, first)
	t.Cleanup(held.release)
	awaitBoundDurable(t, natsClient)
	before := deliveryConsumerInfo(t, natsClient).Delivered.Consumer

	firstSeq := publishPullRequestEnvelope(t, natsClient, "acme", "widgets", 1, mergedPullRequest(1))
	held.awaitEntered(t)
	publishPullRequestEnvelope(t, natsClient, "acme", "widgets", 1, mergedPullRequest(1))
	var info *natsgo.ConsumerInfo
	waitFor(t, func() bool {
		info = deliveryConsumerInfo(t, natsClient)
		return info.Delivered.Consumer-before == 2 && info.NumAckPending == 2
	}, func() string {
		return fmt.Sprintf("the second message of pull request 1 was not delivered behind the first: %+v", info)
	})

	const triesWhileHeld = 4
	standbyTuning := copyTuning(tuningFor(t))
	standby := newIntake(standbyTuning, intakeTestClient(t), pool, deliveryTestLeases(t, pool), github, events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
	tries := newHoldTries()
	tries.on(standby)
	runIntake(t, standby)
	tries.standBy(t, "the standby, while the first intake held the durable", 0)
	handBacks := watchHandBacks(t, testnats.URL(t))
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		stopFirst()
	}()
	waitFor(t, func() bool {
		first.mu.Lock()
		defer first.mu.Unlock()
		return first.delivering != nil && first.delivering.stopping.Load()
	}, func() string { return "the first intake never began stopping" })
	waitFor(t, func() bool { return !deliveryConsumerInfo(t, natsClient).PushBound }, func() string {
		return "the stopping intake kept its subscription"
	})

	overlapped := func(events []string) bool {
		open := false
		for _, event := range events {
			switch event {
			case "start 1":
				if open {
					return true
				}
				open = true
			case "end 1":
				open = false
			}
		}
		return false
	}
	for try := 1; try <= triesWhileHeld; try++ {
		tookOver := tries.next(t, fmt.Sprintf("the standby's try %d after the first intake began stopping", try))
		events := held.of("1")
		if overlapped(events) {
			held.release()
			t.Fatalf("pull request 1's events across the hand-over = %q: the standby started the pull request's next message "+
				"while the stopping intake's handler of the one before it was still waiting on GitHub", events)
		}
		if tookOver {
			held.release()
			t.Fatalf("the standby took the durable over at its try %d after the first intake began stopping, while that intake's handler of pull request 1 was still waiting on GitHub (events %q)", try, events)
		}
	}
	if !holdLive(t, pool, first.holder) {
		held.release()
		t.Fatal("the stopping intake let the durable's hold go while its handler of pull request 1 was still waiting on GitHub")
	}
	if outstanding := deliveryAckPending(natsClient); outstanding != 2 {
		held.release()
		t.Fatalf("the durable reports %d message(s) outstanding while the stopping intake's handler of pull request 1 waits on GitHub, want both of its messages",
			outstanding)
	}
	if err := natsClient.Connection().FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the stopping intake's connection: %v", err)
	}
	if n := handBacks(); n != 0 {
		t.Fatalf("the stopping intake handed back %d message(s) while its handler of pull request 1 waited on GitHub", n)
	}

	held.release()
	testwait.Receive(t, "the stopping intake to return once its handler ended", stopped)
	waitFor(t, func() bool { return !holdLive(t, pool, first.holder) }, func() string {
		return "the stopped intake still holds the durable's hold"
	})
	awaitAckFloor(t, natsClient, firstSeq, "the stopping intake's acknowledgement of the first message")
	tries.untilDelivering(t, "the standby to take the durable over at a try made once the stopped intake let the hold go")
	awaitAcknowledged(t, natsClient)
	if events, want := held.of("1"), []string{"start 1", "end 1", "start 1", "end 1"}; !slices.Equal(events, want) {
		t.Fatalf("pull request 1's events = %q, want %q", events, want)
	}
}

// A stopping intake does not wait out a GitHub call that does not answer. Dispatch's whole
// shutdown has cmd/dispatch's stopGrace, 30 seconds (the pod's terminationGracePeriodSeconds less
// its pre-stop wait), and the intake's stop starts at the signal, so it returns well inside that
// however long GitHub holds the handler's call: here GitHub never answers. The intake's clock is a
// fake the row moves: the stop arms its deadline the intake's stopBudget from the signal, and once
// the fake reaches it the stop returns, having given the handler up (its WARN line says so) rather
// than waited for the call, which nothing but the release at the row's end lets go.
func TestAStoppingIntakeDoesNotWaitOutAGitHubCallThatDoesNotAnswer(t *testing.T) {
	t.Parallel()
	logs := captureIntakeLogs(t)
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	fake := newFakeGitHub(t)
	held := holdPullRequestOne(fake)
	github := fake.newHoldingClient()
	natsClient := intakeTestClient(t)
	intake := newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), github, events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
	stopClock := fakeIntakeClock()
	intake.clock = stopClock
	stop := runIntake(t, intake)
	t.Cleanup(held.release)
	awaitBoundDurable(t, natsClient)

	publishPullRequestEnvelope(t, natsClient, "acme", "widgets", 1, mergedPullRequest(1))
	held.awaitEntered(t)
	signalled := stopClock.Now()
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		stop()
	}()
	budget := tuningFor(t).stopBudget
	if armed := stopClock.AwaitArmed(t, "the held handler's deadline and the stop's", 2); !armed[0].Equal(signalled.Add(budget)) {
		t.Fatalf("the stop armed its deadline for %v, want %v: the intake's stopBudget (%s) from the signal", armed[0], signalled.Add(budget), budget)
	}
	stopClock.Advance(budget)
	testwait.Receive(t, "the stopping intake to return once the fake clock reached its stop deadline", stopped)
	if events := held.of("1"); !slices.Equal(events, []string{"start 1"}) {
		t.Fatalf("pull request 1's events once the stop returned = %q, want its fetch still held by GitHub: the stop ended on the call, not on its budget", events)
	}
	if !loggedMessage(logs(), "dispatch delivery: the intake stopped before the event's handling finished; handing it back") {
		t.Fatalf("the stop returned without saying it gave the handler of pull request 1 up; the messages logged were %q", loggedMessages(logs()))
	}
}

const bindReturnsAfterSignal = 2 * time.Second

// A bind that subscribed before Run's ctx ended and returns after it -- a standby's bind poll under
// way at the signal, whose JetStream calls do not watch ctx -- is stopped under the one stop budget,
// which runs from ctx's end: the handler of the message the subscription was handed is given up
// the intake's stopBudget after the signal, however late the bind returned, and its message handed back,
// so the next process to bind the durable redoes it at once. With the budget begun at the bind's
// return, a late bind pushed the whole stop -- and cmd/dispatch's deregister and pool close behind
// it -- that much later. The intake's clock is a fake the row moves: the stop's deadline is armed
// at the signal, while the bind is still held, and the fake reaching it ends the stop, the bind
// having returned part way to it.
func TestABindThatReturnsAfterTheSignalStopsByTheBudgetFromTheSignal(t *testing.T) {
	t.Parallel()
	tuning := tuningFor(t)
	tuning.stopBudget = 3 * time.Second
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	fake := newFakeGitHub(t)
	held := holdPullRequestOneUntilAbandoned(fake)
	github := fake.newHoldingClient()
	natsClient := intakeTestClient(t)
	ackWaitPastTheRun(t)
	intake := newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), github, events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
	stopClock := fakeIntakeClock()
	intake.clock = stopClock
	subscribed, bindReturns := make(chan struct{}), make(chan struct{})
	intake.boundHook = func() {
		close(subscribed)
		<-bindReturns
	}
	stop := runIntake(t, intake)
	letBindReturn := sync.OnceFunc(func() { close(bindReturns) })
	t.Cleanup(letBindReturn)
	t.Cleanup(held.release)
	testwait.Receive(t, "the intake to subscribe to its durable", subscribed)
	publishPullRequestEnvelope(t, natsClient, "acme", "widgets", 1, mergedPullRequest(1))
	held.awaitEntered(t)

	signalled := stopClock.Now()
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		stop()
	}()
	if armed := stopClock.AwaitArmed(t, "the held handler's deadline and the stop's, armed as Run's ctx ended", 2); !armed[0].Equal(signalled.Add(tuning.stopBudget)) {
		t.Fatalf("the stop armed its deadline for %v, want %v: the intake's stopBudget (%s) from the signal, before the bind returned",
			armed[0], signalled.Add(tuning.stopBudget), tuning.stopBudget)
	}
	stopClock.Advance(bindReturnsAfterSignal)
	letBindReturn()
	stopClock.Advance(tuning.stopBudget - bindReturnsAfterSignal)
	testwait.Receive(t, "the stopping intake to return once the fake clock reached the deadline armed at the signal", stopped)
	waitFor(t, func() bool { return slices.Equal(held.of("1"), []string{"start 1", "end 1"}) }, func() string {
		return fmt.Sprintf("pull request 1's events once Run returned = %q, want the held fetch given up", held.of("1"))
	})

	runIntake(t, newIntake(tuningFor(t), intakeTestClient(t), pool, deliveryTestLeases(t, pool), github, events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor()))
	awaitAcknowledged(t, natsClient)
	if events, want := held.of("1"), []string{"start 1", "end 1", "start 1", "end 1"}; !slices.Equal(events, want) {
		t.Fatalf("pull request 1's events = %q, want %q: the next process redoes the message given up", events, want)
	}
}

// A message NATS has delivered into the client's buffer, but the subscription's callback has not
// yet routed when the intake stops, is negatively acknowledged rather than handled, and the next
// process to bind the durable handles it.
//
//nolint:paralleltest // the row replaces the package variable decodeEnvelope, which every intake in the process decodes with, so another test's intake would hold its first decode.
func TestAMessageInTheClientBufferAtStopIsGivenBack(t *testing.T) {
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	blocked, unblock := make(chan struct{}), make(chan struct{})
	var first sync.Once
	decode := decodeEnvelope
	decodeEnvelope = func(data []byte) (contracts.Envelope, error) {
		hold := false
		first.Do(func() { hold = true })
		if hold {
			close(blocked)
			<-unblock
		}
		return decode(data)
	}
	t.Cleanup(func() { decodeEnvelope = decode })
	fake := newFakeGitHub(t)
	held := holdPullRequestOne(fake)
	github := fake.newTestClient()
	natsClient := intakeTestClient(t)
	ackWaitPastTheRun(t)
	intake := newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), github, events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
	stopFirst := runIntake(t, intake)
	release := sync.OnceFunc(func() { close(unblock) })
	t.Cleanup(release)
	awaitBoundDurable(t, natsClient)

	publishWorkflowEnvelope(t, natsClient, "other-org", "other-repo", ".github/workflows/deploy.yml", 9001)
	testwait.Receive(t, "the intake's callback to decode the workflow run's envelope", blocked)
	publishPullRequestEnvelope(t, natsClient, "acme", "widgets", 9, mergedPullRequest(9))
	intake.mu.Lock()
	delivery := intake.delivering
	intake.mu.Unlock()
	waitFor(t, func() bool {
		buffered, _, err := delivery.sub.Pending()
		return err == nil && buffered >= 2
	}, func() string { return "the pull request's message never reached the client's buffer" })

	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		stopFirst()
	}()
	waitFor(t, delivery.stopping.Load, func() string { return "the intake never began stopping" })
	release()
	testwait.Receive(t, "the stopping intake to return once its callback was free", stopped)
	if events := held.of("9"); len(events) != 0 {
		t.Fatalf("the stopping intake fetched the buffered pull request: %q", events)
	}

	runIntake(t, newIntake(tuningFor(t), intakeTestClient(t), pool, deliveryTestLeases(t, pool), github, events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor()))
	awaitAcknowledged(t, natsClient)
	if events, want := held.of("9"), []string{"start 9", "end 9"}; !slices.Equal(events, want) {
		t.Fatalf("pull request 9's events = %q, want %q: the next process handles the message given back", events, want)
	}
}

// A handler that finishes inside the stop has its message acknowledged there and then, where the
// handler finished (intake.go's deliver), not when the stop releases what it holds. Held to the
// end of the stop, that message keeps one of the next holder's four in-flight slots
// (intakeMaxAckPending) for every second the stop waits for the slowest handler -- during a
// rolling deploy, a slot of the very process this stop is handing the durable to.
//
// Two pull requests are held inside their fetches before the stop begins, so both are
// outstanding when it does, and the second is released while the stop still waits for the
// first: the durable's outstanding count has to fall to one there, with the stop still running.
// A stop that holds every acknowledgement of a finished handler leaves it at two until the
// first fetch is released too.
func TestAHandlerThatFinishesInsideTheStopIsAcknowledgedAtOnce(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	fake := newFakeGitHub(t)
	held := holdPullRequestOne(fake, "2")
	natsClient := intakeTestClient(t)
	intake := newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), fake.newHoldingClient(), events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
	intake.clock = fakeIntakeClock()
	stop := runIntake(t, intake)
	t.Cleanup(held.release)
	awaitBoundDurable(t, natsClient)

	publishPullRequestEnvelope(t, natsClient, "acme", "widgets", 1, mergedPullRequest(1))
	publishPullRequestEnvelope(t, natsClient, "acme", "widgets", 2, mergedPullRequest(2))
	held.awaitEntered(t)
	waitFor(t, func() bool { return deliveryAckPending(natsClient) == 2 }, func() string {
		return fmt.Sprintf("the durable reports %d message(s) outstanding with both handlers inside their fetches, want 2 (-1 reads as a consumer this test could not read)",
			deliveryAckPending(natsClient))
	})

	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		stop()
	}()
	waitFor(t, func() bool { return !deliveryConsumerInfo(t, natsClient).PushBound }, func() string {
		return "the stopping intake kept its subscription"
	})
	held.releaseNumber("2")

	waitFor(t, func() bool { return deliveryAckPending(natsClient) == 1 }, func() string {
		return fmt.Sprintf("the durable still reports %d message(s) outstanding while the stop waits for the other handler, want 1: the finished handler's acknowledgement was held for the stop rather than made where the handler finished",
			deliveryAckPending(natsClient))
	})
	select {
	case <-stopped:
		t.Fatal("the stop ended before pull request 1's fetch was released, so the count above was read of a stop that was waiting for nothing")
	default:
	}

	held.release()
	testwait.Receive(t, "the stopping intake to return once both handlers were released", stopped)
}

// subscribe at a deliver subject it is given binds the durable created with that subject without
// looking it up, as a process taking the durable over after recreating it does; StopDelivering
// ends that subscription, and a second call returns at once.
func TestAnIntakeSubscribesAtTheDeliverSubjectItIsGiven(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	natsClient := intakeTestClient(t)
	wanted := deliveryConsumerConfig(tuningFor(t))
	wanted.DeliverPolicy = natsgo.DeliverNewPolicy
	if err := natsClient.JS().DeleteConsumer(bus.Stream, wanted.Durable); err != nil && !errors.Is(err, natsgo.ErrConsumerNotFound) {
		t.Fatalf("delete the delivery durable: %v", err)
	}
	if _, err := natsClient.JS().AddConsumer(bus.Stream, &wanted); err != nil {
		t.Fatalf("create the delivery durable: %v", err)
	}
	intake := newIntake(tuningFor(t), natsClient, pool, nil, newFakeGitHub(t).newTestClient(), events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
	if _, err := intake.subscribe(wanted.DeliverSubject); err != nil {
		t.Fatalf("subscribe at %s: %v", wanted.DeliverSubject, err)
	}
	t.Cleanup(func() { stopDeliveringJoined(t, context.Background(), intake) })

	publishPullRequestEnvelope(t, natsClient, "acme", "widgets", 7, map[string]string{
		"kind": "pr", "action": "opened", "repo": "acme/widgets", "number": "7", "author": "octocat",
	})
	awaitAcknowledged(t, natsClient)
	settings, err := GetSettings(ctx, pool)
	if err != nil || settings.LastEventAt == nil {
		t.Fatalf("settings after the handled message = %+v, %v: want last_event_at recorded", settings, err)
	}

	stopDeliveringJoined(t, t.Context(), intake)
	stopDeliveringJoined(t, t.Context(), intake)
	waitFor(t, func() bool { return !deliveryConsumerInfo(t, natsClient).PushBound }, func() string {
		return "the durable kept its subscriber after StopDelivering returned"
	})
}

// A stopped intake stays stopped across a reconnect of its client: the reconnect does not bind its
// stopped subscription to the durable again, where its callback would hand every message straight
// back. A subscribe afterwards on the same client, at the deliver subject of the durable created
// again, as a process that lost and regained the durable does, binds it and handles its messages.
// The server's own subscription list is read for the rebind, after a round trip on the client's
// connection, which the server answers only once it has processed every SUB the reconnect sent.
// A rebind that went before that read is caught too when it lasted until the server pushed to it:
// a message for the stopped durable waits on it, published before the reconnect while nothing was
// bound to it, and interest on the durable's deliver subject makes the server push that message to
// the subscription and count the delivery (nats-server's consumer.updateDeliveryInterest), so the
// durable must still read it pending and delivered to nobody once the list reads none. A rebind
// that went before that push handed nothing, and no read of the row sees it. The row reads the
// durable bound before it stops the intake, so the read of no subscriber after the stop, and the
// publish behind it, follow the consumer's applied subscribe and unsubscribe both.
func TestAStoppedIntakeStaysStoppedAcrossAReconnectAndSubscribesAgain(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	natsClient := intakeTestClient(t)
	hooked := make(chan struct{}, 8)
	natsClient.AddReconnectHook(func(context.Context, *natsgo.Conn) error {
		hooked <- struct{}{}
		return nil
	})
	recreate := func() natsgo.ConsumerConfig {
		t.Helper()
		wanted := deliveryConsumerConfig(tuningFor(t))
		wanted.DeliverPolicy = natsgo.DeliverNewPolicy
		if err := natsClient.JS().DeleteConsumer(bus.Stream, wanted.Durable); err != nil && !errors.Is(err, natsgo.ErrConsumerNotFound) {
			t.Fatalf("delete the delivery durable: %v", err)
		}
		if _, err := natsClient.JS().AddConsumer(bus.Stream, &wanted); err != nil {
			t.Fatalf("create the delivery durable: %v", err)
		}
		return wanted
	}
	intake := newIntake(tuningFor(t), natsClient, pool, nil, newFakeGitHub(t).newTestClient(), events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
	stoppedDurable := recreate()
	if _, err := intake.subscribe(stoppedDurable.DeliverSubject); err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	t.Cleanup(func() { stopDeliveringJoined(t, context.Background(), intake) })
	awaitBoundDurable(t, natsClient)
	stopDeliveringJoined(t, t.Context(), intake)
	waitFor(t, func() bool { return !deliveryConsumerInfo(t, natsClient).PushBound }, func() string {
		return "the durable kept its subscriber after StopDelivering returned"
	})
	publishPullRequestEnvelope(t, natsClient, "acme", "widgets", 7, map[string]string{
		"kind": "pr", "action": "opened", "repo": "acme/widgets", "number": "7", "author": "octocat",
	})
	waitFor(t, func() bool {
		info := deliveryConsumerInfo(t, natsClient)
		return info.NumPending == 1 && info.Delivered.Consumer == 0
	}, func() string {
		info := deliveryConsumerInfo(t, natsClient)
		return fmt.Sprintf("the stopped durable does not hold the message published for it undelivered: pending %d, delivered %d, push-bound %t",
			info.NumPending, info.Delivered.Consumer, info.PushBound)
	})

	if err := natsClient.Conn.ForceReconnect(); err != nil {
		t.Fatalf("reconnect in place: %v", err)
	}
	testwait.Receive(t, "the client's reconnect hooks to run", hooked)
	if err := natsClient.Conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("a round trip on the reconnected connection: %v", err)
	}
	if listed := testnats.Subscriptions(t, natsClient.Conn, stoppedDurable.DeliverSubject); len(listed) != 0 {
		t.Fatalf("the reconnect bound the stopped intake's subscription again: the server lists %v on the stopped durable's deliver subject", listed)
	}
	if info := deliveryConsumerInfo(t, natsClient); info.PushBound || info.Delivered.Consumer != 0 || info.NumPending != 1 {
		t.Fatalf("the reconnect bound the stopped intake's subscription to the durable again: push-bound %t, delivered %d, pending %d; want false, 0 and 1, the message published for the stopped durable handed to nobody",
			info.PushBound, info.Delivered.Consumer, info.NumPending)
	}

	if _, err := intake.subscribe(recreate().DeliverSubject); err != nil {
		t.Fatalf("subscribe again on the same client: %v", err)
	}
	publishPullRequestEnvelope(t, natsClient, "acme", "widgets", 8, map[string]string{
		"kind": "pr", "action": "opened", "repo": "acme/widgets", "number": "8", "author": "octocat",
	})
	awaitAcknowledged(t, natsClient)
	settings, err := GetSettings(ctx, pool)
	if err != nil || settings.LastEventAt == nil {
		t.Fatalf("settings after the message handled by the second subscription = %+v, %v: want last_event_at recorded", settings, err)
	}
}

// A stop after the client replaced its connection drains the subscription the client bound again
// on the new connection, which is the one delivering, rather than the handle subscribe returned,
// which the closed connection took with it. The intake stays the durable's holder throughout: its
// hold is Postgres's and a replaced NATS connection takes nothing from it, so nothing here rebinds
// and the live handle is the client's own. The durable loses its subscriber as the stop begins, so
// a message published while a handler still runs is not handed to the stopping process, which would
// hand it back and be handed it again; the stop logs no failed drain, and the next process to bind
// the durable handles the message.
func TestAStopAfterTheConnectionWasReplacedDrainsTheRestoredSubscription(t *testing.T) {
	t.Parallel()
	logs, logger := captureTestLogs(t)
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	fake := newFakeGitHub(t)
	held := holdPullRequestOne(fake)
	github := fake.newHoldingClient()
	natsClient := intakeTestClient(t, bus.WithLogger(logger))
	hooked := make(chan struct{}, 8)
	natsClient.AddReconnectHook(func(context.Context, *natsgo.Conn) error {
		hooked <- struct{}{}
		return nil
	})
	ackWaitPastTheRun(t)
	intake := newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), github, events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
	intake.clock = fakeIntakeClock()
	stop := runIntake(t, intake)
	t.Cleanup(held.release)
	awaitBoundDurable(t, natsClient)

	observer := testnats.Connect(t, testnats.URL(t))
	t.Cleanup(observer.Close)
	deliverSubject := deliveryConsumerInfo(t, natsClient).Config.DeliverSubject
	keepInterest, err := observer.SubscribeSync(deliverSubject)
	if err != nil {
		t.Fatalf("subscribe to keep interest on %q across the connection replacement: %v", deliverSubject, err)
	}
	if err := observer.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the subscription keeping interest across the connection replacement: %v", err)
	}

	natsClient.Conn.Close()
	testwait.Receive(t, "the client's reconnect hooks to run", hooked)
	if err := natsClient.Connection().FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the client's restored subscription: %v", err)
	}
	if err := keepInterest.Unsubscribe(); err != nil {
		t.Fatalf("unsubscribe after the client's restored subscription reached the server: %v", err)
	}
	if err := observer.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the unsubscribe after the connection replacement: %v", err)
	}
	waitFor(t, func() bool { return natsClient.SubOK() && deliveryConsumerInfo(t, natsClient).PushBound }, func() string {
		return "the client never bound the intake's subscription again on its new connection"
	})
	intake.mu.Lock()
	delivery := intake.delivering
	intake.mu.Unlock()
	if delivery.sub.IsValid() {
		t.Fatal("the handle subscribe returned is still valid on the replaced connection; the test proves nothing")
	}

	publishPullRequestEnvelope(t, natsClient, "acme", "widgets", 1, mergedPullRequest(1))
	held.awaitEntered(t)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		stop()
	}()
	waitFor(t, delivery.stopping.Load, func() string { return "the intake never began stopping" })
	waitFor(t, func() bool { return !deliveryConsumerInfo(t, natsClient).PushBound }, func() string {
		return "the stopping intake's subscription stayed bound to the durable while its handler ran: the stop did not drain " +
			"the subscription the client restored on its new connection"
	})
	before := deliveryConsumerInfo(t, natsClient).Delivered.Consumer
	publishPullRequestEnvelope(t, natsClient, "acme", "widgets", 2, mergedPullRequest(2))
	var info *natsgo.ConsumerInfo
	waitFor(t, func() bool {
		info = deliveryConsumerInfo(t, natsClient)
		return info.NumPending > 0 || info.Delivered.Consumer != before
	}, func() string {
		return fmt.Sprintf("the durable never counted pull request 2, published during the stop, pending or delivered: %+v", info)
	})
	if info.PushBound || info.Delivered.Consumer != before {
		t.Fatalf("with pull request 2 pending the durable reads push_bound=%t and %d message(s) delivered since the stop drained it, want unbound and none: the stopping intake was still subscribed",
			info.PushBound, info.Delivered.Consumer-before)
	}
	if events := held.of("1"); !slices.Equal(events, []string{"start 1"}) {
		t.Fatalf("pull request 1's events as pull request 2 was published during the stop = %q, want its held fetch alone: the stop drained with no handler running", events)
	}

	held.release()
	testwait.Receive(t, "the stopping intake to return once its handler ended", stopped)
	if delivered := deliveryConsumerInfo(t, natsClient).Delivered.Consumer; delivered != before {
		t.Fatalf("the durable delivered %d message(s) to the stopping intake after its stop began, want none", delivered-before)
	}
	for _, record := range logs() {
		if message, _ := record["msg"].(string); strings.Contains(message, "drain") {
			t.Errorf("the stop logged %q (%v)", message, record["error"])
		}
	}

	runIntake(t, newIntake(tuningFor(t), intakeTestClient(t, bus.WithLogger(logger)), pool, deliveryTestLeases(t, pool), github, events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor()))
	awaitAcknowledged(t, natsClient)
	if events, want := held.of("2"), []string{"start 2", "end 2"}; !slices.Equal(events, want) {
		t.Fatalf("pull request 2's events = %q, want %q: the next process handles the message published during the stop", events, want)
	}
}

func githubEnvelopeData(t *testing.T, topic, payload string) []byte {
	t.Helper()
	data, err := json.Marshal(contracts.Envelope{
		EventID: "event-1", Source: "github", SourceEventID: "1", Topic: topic,
		DedupeKey: "github.1", Payload: payload, TraceID: "test-trace", IssuedAt: time.Now().Unix(),
	})
	if err != nil {
		t.Fatalf("encode the envelope of %s: %v", topic, err)
	}
	return data
}

func intakeKeyWithoutWindow(msg *natsgo.Msg) (string, *contracts.Envelope, bool) {
	return intakeKey(msg, nil, nil)
}

// The repository a message's subject names decides whether the intake wants it: the one the
// payload names is the canonical one, and a subject naming another is the copy the listener
// publishes under a renamed repository's former name (internal/ghrename), which the original
// already carries to the same handler. A message that names no repository to compare -- an
// envelope or a payload that does not decode, or a payload with no repo -- is wanted, since it
// cannot be judged, and a pull request or a workflow run is keyed as it was keyed before the rule.
// A push of a branch is wanted under its subject's repository, whether or not its envelope
// decodes, and a push of a tag is not wanted at all. The settlement of a pull request's checks is
// keyed with the pull request in every repository, the window's or not, since it marks the issues
// holding the pull request; a review is keyed with the pull request, for a repository of the merge
// window's alone, and a merge group by its repository, for a repository of the merge window's or of
// a merge-group cancel entry's (TestMergeGroupCancelIntake holds the latter; no row here names a
// cancel entry): with the window off, or for another repository, those subjects are not wanted,
// and hold none of the intake's in-flight slots. A mention is not wanted.
func TestIntakeKeyWantsOnlyTheSubjectOfTheRepositoryThePayloadNames(t *testing.T) {
	t.Parallel()
	const (
		prPayload         = `{"kind":"pr","action":"closed","merged":"true","repo":"cybermonklabs/legion","number":"42","author":"octocat"}`
		workflowPayload   = `{"kind":"workflow","action":"completed","repo":"cybermonklabs/legion","run_id":"77"}`
		pushPayload       = `{"kind":"push","repo":"cybermonklabs/legion","ref":"refs/heads/main"}`
		tagPushPayload    = `{"kind":"push","repo":"cybermonklabs/legion","ref":"refs/tags/v1.0.0"}`
		mergeGroupPayload = `{"kind":"merge_group","action":"checks_requested","repo":"cybermonklabs/legion","head_sha":"group"}`
		checksPayload     = `{"kind":"checks","repo":"cybermonklabs/legion","number":"42","sha":"a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1",` +
			`"check_runs":[{"name":"go-checks","id":901,"conclusion":"success"}],"generation":1,` +
			`"passed":{"count":1,"checks":["go-checks"]},"failed":{"count":0,"checks":[]},"failing_checks":[]}`
	)
	for _, tc := range []struct {
		name      string
		subject   string
		payload   string
		data      []byte
		key       string
		wanted    bool
		envelope  bool
		windowOff bool
	}{
		{name: "a review with the window off", subject: "notifications.github.cybermonklabs.legion.pr.42.review", payload: prPayload, windowOff: true},
		{
			name:    "the checks of a pull request with the window off",
			subject: "notifications.github.cybermonklabs.legion.pr.42.checks", payload: checksPayload, windowOff: true,
			key: "pr cybermonklabs/legion#42", wanted: true, envelope: true,
		},
		{
			name:    "the checks of a repository outside the window",
			subject: "notifications.github.acme.widgets.pr.42.checks", payload: `{"kind":"checks","repo":"acme/widgets","number":"42"}`,
			key: "pr acme/widgets#42", wanted: true, envelope: true,
		},
		{name: "the checks under the repository's former name with the window off", subject: "notifications.github.sjawhar.legion.pr.42.checks", payload: checksPayload, windowOff: true},
		{name: "a subject past a settlement's", subject: "notifications.github.cybermonklabs.legion.pr.42.checks.more", payload: checksPayload, windowOff: true},
		{name: "a merge group with the window off", subject: "notifications.github.cybermonklabs.legion.merge_group", payload: mergeGroupPayload, windowOff: true},
		{
			name:    "a pull request with the window off",
			subject: "notifications.github.cybermonklabs.legion.pr.42", payload: prPayload, windowOff: true,
			key: "pr cybermonklabs/legion#42", wanted: true, envelope: true,
		},
		{
			name:    "a review of a repository outside the window",
			subject: "notifications.github.acme.widgets.pr.42.review", payload: `{"kind":"review","repo":"acme/widgets","number":"42"}`,
		},
		{
			name:    "a pull request under its payload's repository",
			subject: "notifications.github.cybermonklabs.legion.pr.42", payload: prPayload,
			key: "pr cybermonklabs/legion#42", wanted: true, envelope: true,
		},
		{
			name:    "the same pull request under the repository's former name",
			subject: "notifications.github.sjawhar.legion.pr.42", payload: prPayload,
		},
		{
			name:    "a workflow run under its payload's repository",
			subject: "notifications.github.cybermonklabs.legion.workflow.deploy_yml.completed", payload: workflowPayload,
			key: "workflow cybermonklabs/legion#77", wanted: true, envelope: true,
		},
		{
			name:    "the same workflow run under the repository's former name",
			subject: "notifications.github.sjawhar.legion.workflow.deploy_yml.completed", payload: workflowPayload,
		},
		{
			name:    "the default-branch copy of a workflow run",
			subject: "notifications.github.cybermonklabs.legion.default_branch.workflow.deploy_yml.completed.push", payload: workflowPayload,
		},
		{
			name:    "a repository name holding a dot, which the subject sanitizes",
			subject: "notifications.github.acme.site_io.pr.7", payload: `{"kind":"pr","repo":"acme/site.io","number":"7"}`,
			key: "pr acme/site_io#7", wanted: true, envelope: true,
		},
		{
			name:    "a capital in the payload's repository against a lowercase subject",
			subject: "notifications.github.cybermonklabs.legion.pr.42", payload: `{"kind":"pr","repo":"CyberMonkLabs/Legion","number":"42"}`,
			key: "pr cybermonklabs/legion#42", wanted: true, envelope: true,
		},
		{
			name:    "a pull request whose envelope does not decode",
			subject: "notifications.github.sjawhar.legion.pr.42", data: []byte("{not an envelope"),
			key: "pr sjawhar/legion#42", wanted: true,
		},
		{
			name:    "a workflow run whose envelope does not decode",
			subject: "notifications.github.sjawhar.legion.workflow.deploy_yml.completed", data: []byte("{not an envelope"),
			key: "workflow notifications.github.sjawhar.legion.workflow.deploy_yml.completed", wanted: true,
		},
		{
			name:    "a pull request whose payload does not decode",
			subject: "notifications.github.sjawhar.legion.pr.42", payload: "not a payload",
			key: "pr sjawhar/legion#42", wanted: true, envelope: true,
		},
		{
			name:    "a workflow run whose payload does not decode",
			subject: "notifications.github.sjawhar.legion.workflow.deploy_yml.completed", payload: `{"run_id":["77"]}`,
			key: "workflow notifications.github.sjawhar.legion.workflow.deploy_yml.completed", wanted: true, envelope: true,
		},
		{
			name:    "a pull request whose payload names no repository",
			subject: "notifications.github.sjawhar.legion.pr.42", payload: `{"kind":"pr","repo":"","number":"42"}`,
			key: "pr sjawhar/legion#42", wanted: true, envelope: true,
		},
		{
			name:    "a workflow run whose payload names no repository",
			subject: "notifications.github.sjawhar.legion.workflow.deploy_yml.completed", payload: `{"kind":"workflow","repo":"","run_id":"77"}`,
			key: "workflow #77", wanted: true, envelope: true,
		},
		{
			name:    "a review on a pull request",
			subject: "notifications.github.cybermonklabs.legion.pr.42.review", payload: prPayload,
			key: "pr cybermonklabs/legion#42", wanted: true, envelope: true,
		},
		{
			name:    "the checks of a pull request",
			subject: "notifications.github.cybermonklabs.legion.pr.42.checks", payload: checksPayload,
			key: "pr cybermonklabs/legion#42", wanted: true, envelope: true,
		},
		{name: "the review under the repository's former name", subject: "notifications.github.sjawhar.legion.pr.42.review", payload: prPayload},
		{name: "a mention on a pull request", subject: "notifications.github.cybermonklabs.legion.pr.42.mention", payload: prPayload},
		{
			name:    "a merge group",
			subject: "notifications.github.cybermonklabs.legion.merge_group", payload: mergeGroupPayload,
			key: "merge_group cybermonklabs/legion", wanted: true, envelope: true,
		},
		{name: "a merge group under the repository's former name", subject: "notifications.github.sjawhar.legion.merge_group", payload: mergeGroupPayload},
		{
			name:    "a push of a branch under its payload's repository",
			subject: "notifications.github.cybermonklabs.legion.push.branch.main", payload: pushPayload,
			key: "push cybermonklabs/legion", wanted: true, envelope: true,
		},
		{name: "a push of a tag", subject: "notifications.github.cybermonklabs.legion.push.tag.v1_0_0", payload: tagPushPayload},
		{
			name:    "a push of a branch whose payload names another repository",
			subject: "notifications.github.sjawhar.legion.push.branch.main", payload: pushPayload,
		},
		{
			name:    "a push of a branch whose envelope does not decode",
			subject: "notifications.github.sjawhar.legion.push.branch.main", data: []byte("{not an envelope"),
			key: "push sjawhar/legion", wanted: true,
		},
		{name: "a job", subject: "notifications.github.cybermonklabs.legion.job.500.completed", payload: prPayload},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := tc.data
			if data == nil {
				data = githubEnvelopeData(t, tc.subject, tc.payload)
			}
			repos := []string{"cybermonklabs/legion"}
			if tc.windowOff {
				repos = nil
			}
			key, envelope, wanted := intakeKey(&natsgo.Msg{Subject: tc.subject, Data: data}, repos, nil)
			if wanted != tc.wanted || key != tc.key {
				t.Fatalf("intakeKey(%s) = key %q, wanted %t; want key %q, wanted %t", tc.subject, key, wanted, tc.key, tc.wanted)
			}
			if (envelope != nil) != tc.envelope {
				t.Fatalf("intakeKey(%s) handed on envelope %v, want handed on = %t: a decode the handler would otherwise redo is handed on, and one that failed is not",
					tc.subject, envelope, tc.envelope)
			}
		})
	}
}

// The listener publishes a renamed repository's envelopes a second time under the repository's
// former name (internal/ghrename): the same event_id, the same dedupe_key and the same payload,
// differing only in the topic. Both copies reach this durable. Only the one whose subject is the
// repository its payload names is wanted, so one merged pull request keys once and is fetched
// from GitHub once; keyed by their own subjects the two copies would key apart, and keyedRunner
// would run two handlers at once on that one pull request's row.
func TestTheCopyUnderARepositorysFormerNameRunsNoSecondHandler(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	fake := newFakeGitHub(t)
	var fetches atomic.Int64
	fake.handle("GET /repos/cybermonklabs/legion/pulls/{number}", func(w http.ResponseWriter, r *http.Request) {
		fetches.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	})
	natsClient := intakeTestClient(t)
	startIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor()))
	awaitBoundDurable(t, natsClient)

	id := testID(t)
	published := contracts.Envelope{
		EventID: id, Source: "github", SourceEventID: id, DedupeKey: "github." + id,
		Topic:   "notifications.github.cybermonklabs.legion.pr.42",
		Payload: `{"kind":"pr","action":"closed","merged":"true","repo":"cybermonklabs/legion","number":"42","author":"octocat"}`,
		TraceID: id, IssuedAt: time.Now().Unix(),
	}
	renamed := published
	renamed.Topic = "notifications.github.sjawhar.legion.pr.42"
	copies := []contracts.Envelope{published, renamed}

	keys := map[string]int{}
	for _, item := range copies {
		data, err := json.Marshal(item)
		if err != nil {
			t.Fatalf("encode the envelope of %s: %v", item.Topic, err)
		}
		if key, _, wanted := intakeKey(&natsgo.Msg{Subject: item.Topic, Data: data}, nil, nil); wanted {
			keys[key]++
		}
	}
	if len(keys) != 1 || keys["pr cybermonklabs/legion#42"] != 1 {
		t.Fatalf("the two copies of one merged pull request key as %v, want only pr cybermonklabs/legion#42 once", keys)
	}

	for _, item := range copies {
		if err := natsClient.Publish(item); err != nil {
			t.Fatalf("publish %s: %v", item.Topic, err)
		}
	}
	awaitAcknowledged(t, natsClient)
	if got := fetches.Load(); got != 1 {
		t.Fatalf("fetched pull request 42 from GitHub %d times for one merged pull request published under its repository and under the repository's former name, want 1", got)
	}
}
