package delivery

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
)

// If this test fails because it is brittle, delete it.
func TestBothIntakesKeepTheirSubscriptions(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	seedRunningDeployRun(t, ctx, pool)
	natsURL := testnats.URL(t)
	publisher := intakeTestClient(t)
	fake := newJobsFake(t)

	intakesClock := fakeIntakeClock()
	tuning := tuningFor(t)
	tuning.clock = intakesClock
	runCtx, cancel := context.WithCancel(ctx)
	var names []string
	var clients []*envoybustest.Client
	stop, err := startIntakes(runCtx, tuning, IntakeDeps{
		Connect: func(name string) (*envoybustest.Client, error) {
			names = append(names, name)
			client, err := envoybustest.Connect([]string{natsURL}, envoybustest.WithName(name))
			if err == nil {
				clients = append(clients, client)
			}
			return client, err
		},
		Pool:       pool,
		Leases:     deliveryTestIntakeLeases(t, pool),
		GitHub:     fake.newTestClient(),
		Broker:     events.NewBroker(),
		Attributor: NewAttributor(),
	})
	if err != nil {
		cancel()
		t.Fatalf("start the intakes: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		testwait.Returns(t, "the intakes' stop to return once ctx ended", stop)
	})

	durables := []string{consumernames.DispatchDeliveryDurable, consumernames.DispatchJobDurable}
	consumers := func() string {
		var states []string
		for _, durable := range durables {
			info, err := publisher.JS().ConsumerInfo(testnatsstream.NotificationsStream, durable)
			if err != nil {
				states = append(states, fmt.Sprintf("%s: %v", durable, err))
				continue
			}
			states = append(states, fmt.Sprintf("%s: push_bound=%t pending=%d ack_pending=%d delivered=%d",
				durable, info.PushBound, info.NumPending, info.NumAckPending, info.Delivered.Consumer))
		}
		return strings.Join(states, "; ")
	}
	pushBound := func(durable string) bool {
		info, err := publisher.JS().ConsumerInfo(testnatsstream.NotificationsStream, durable)
		return err == nil && info.PushBound
	}
	waitFor(t, func() bool {
		return pushBound(consumernames.DispatchDeliveryDurable) && pushBound(consumernames.DispatchJobDurable)
	}, func() string {
		return "the intakes' durables are not both push-bound: " + consumers()
	})

	requireSubscriptions := func(when string) {
		t.Helper()
		for i, client := range clients {
			if err := client.Connection().FlushWithContext(testnats.Context(t)); err != nil {
				t.Fatalf("flush the %s client: %v", names[i], err)
			}
		}
		for _, durable := range durables {
			info, err := publisher.JS().ConsumerInfo(testnatsstream.NotificationsStream, durable)
			if err != nil {
				t.Fatalf("read %s %s: %v", durable, when, err)
			}
			subject := info.Config.DeliverSubject
			if subs := testnats.Subscriptions(t, publisher.Conn, subject); len(subs) != 1 {
				t.Fatalf("%s has %d subscribers on %q %s, want 1: %v", durable, len(subs), subject, when, subs)
			}
		}
	}
	requireSubscriptions("once both intakes had bound")

	publishPullRequestEnvelope(t, publisher, "acme", "widgets", 7, map[string]string{
		"kind": "pr", "action": "opened", "repo": "acme/widgets", "number": "7", "author": "octocat",
	})
	publishGitHubEnvelope(t, publisher, "notifications.github.acme.widgets.job.500.completed", jobPayload("acme/widgets", 500))
	waitFor(t, func() bool {
		settings, err := GetSettings(ctx, pool)
		return err == nil && settings.LastEventAt != nil
	}, func() string {
		return "the intake never handled the pull request published to it: " + consumers()
	})
	quiet := intakesClock.Now().Add(jobQuiet)
	intakesClock.AwaitArmedAt(t, "the job intake's read of run 500, armed once its burst goes quiet", quiet)
	if calls := fake.calls.Load(); calls != 0 {
		t.Fatalf("the job intake read the run's jobs %d times before its burst went quiet", calls)
	}
	intakesClock.Set(quiet)
	waitFor(t, func() bool { return fake.calls.Load() == 1 }, func() string {
		return fmt.Sprintf("the job intake read the run's jobs %d times, want 1: %s", fake.calls.Load(), consumers())
	})
	awaitAcknowledged(t, publisher)
	waitFor(t, func() bool {
		info, err := publisher.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchJobDurable)
		return err == nil && info.NumPending == 0 && info.NumAckPending == 0 && info.Delivered.Consumer > 0
	}, func() string {
		return fmt.Sprintf("%s holds messages its intake never acknowledged: %s", consumernames.DispatchJobDurable, consumers())
	})
	requireSubscriptions("after both durables' messages were handled")

	cancel()
	testwait.Returns(t, "the intakes' stop to return once ctx ended", stop)
	for i, client := range clients {
		if !client.Conn.IsClosed() {
			t.Errorf("the %s client is open after stop", names[i])
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestStartIntakesCreatesTheDeliveryDurableByProductionsTuning(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	natsURL := testnats.URL(t)
	publisher := intakeTestClient(t)
	runCtx, cancel := context.WithCancel(ctx)
	stop, err := StartIntakes(runCtx, IntakeDeps{
		Connect: func(name string) (*envoybustest.Client, error) {
			return envoybustest.Connect([]string{natsURL}, envoybustest.WithName(name))
		},
		Pool:       pool,
		Leases:     deliveryTestIntakeLeases(t, pool),
		GitHub:     newFakeGitHub(t).newTestClient(),
		Broker:     events.NewBroker(),
		Attributor: NewAttributor(),
	})
	if err != nil {
		cancel()
		t.Fatalf("start the intakes: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		testwait.Returns(t, "the intakes' stop to return once ctx ended", stop)
	})

	var delivery *natsgo.ConsumerInfo
	var state string
	waitFor(t, func() bool {
		info, err := publisher.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
		if err != nil {
			state = err.Error()
			return false
		}
		delivery, state = info, fmt.Sprintf("push_bound=%t", info.PushBound)
		return info.PushBound
	}, func() string {
		return "the delivery durable StartIntakes' intake creates is not push-bound: " + state
	})
	if got, want := delivery.Config.AckWait, time.Duration(intakeMaxAckPending)*intakeMessageTimeout+intakeAckLanding; got != want {
		t.Errorf("the delivery durable StartIntakes created waits %s for an acknowledgement, want %s: production's tuning", got, want)
	}
	if got := delivery.Config.MaxAckPending; got != intakeMaxAckPending {
		t.Errorf("the delivery durable StartIntakes created has max_ack_pending %d, want %d: production's tuning", got, intakeMaxAckPending)
	}

	cancel()
	testwait.Returns(t, "the intakes' stop to return once ctx ended", stop)
}

func TestAMessageInItsHandlerAtShutdownIsAcknowledged(t *testing.T) {
	t.Parallel()
	logs, logger := captureTestLogs(t)
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	natsURL := testnats.URL(t)
	publisher := intakeTestClient(t, envoybustest.WithLogger(logger))
	fake := newFakeGitHub(t)
	entered, held := make(chan struct{}), make(chan struct{})
	var enter sync.Once
	fake.handle("GET /repos/{owner}/{repo}/pulls/{number}", func(w http.ResponseWriter, _ *http.Request) {
		enter.Do(func() { close(entered) })
		<-held
		w.WriteHeader(http.StatusNotFound)
	})
	github := fake.newHoldingClient()
	release := sync.OnceFunc(func() { close(held) })
	t.Cleanup(release)

	runCtx, cancel := context.WithCancel(ctx)
	stop, err := startIntakes(runCtx, tuningFor(t), IntakeDeps{
		Connect: func(string) (*envoybustest.Client, error) {
			return envoybustest.Connect([]string{natsURL}, envoybustest.WithLogger(logger))
		},
		Pool:       pool,
		Leases:     deliveryTestIntakeLeases(t, pool),
		GitHub:     github,
		Broker:     events.NewBroker(),
		Attributor: NewAttributor(),
	})
	if err != nil {
		cancel()
		t.Fatalf("start the intakes: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		stop()
	})
	awaitBoundDurable(t, publisher)
	consumer := func() string {
		info, err := publisher.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
		if err != nil {
			return err.Error()
		}
		return fmt.Sprintf("push_bound=%t delivered=%d ack_floor=%d ack_pending=%d redelivered=%d",
			info.PushBound, info.Delivered.Consumer, info.AckFloor.Consumer, info.NumAckPending, info.NumRedelivered)
	}

	publishPullRequestEnvelope(t, publisher, "acme", "widgets", 7, map[string]string{
		"kind": "pr", "action": "closed", "merged": "true", "repo": "acme/widgets", "number": "7", "author": "octocat",
	})
	testwait.Receive(t, "the intake to fetch the merged pull request", entered)
	cancel()
	waitFor(t, func() bool {
		info, err := publisher.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
		return err == nil && !info.PushBound
	}, func() string {
		return "the intake's durable kept its subscriber after ctx was cancelled: " + consumer()
	})
	release()
	failedAcks := func() []map[string]any {
		var failed []map[string]any
		for _, record := range logs() {
			if message, _ := record["msg"].(string); strings.Contains(message, "acknowledge") {
				failed = append(failed, record)
			}
		}
		return failed
	}
	waitFor(t, func() bool {
		info, err := publisher.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
		return err == nil && info.Delivered.Consumer == 1 && info.AckFloor.Consumer == 1 && info.NumAckPending == 0
	}, func() string {
		return fmt.Sprintf("the message in its handler at shutdown was never acknowledged: %s; failed acknowledgements: %v",
			consumer(), failedAcks())
	})
	stop()
	if failed := failedAcks(); len(failed) > 0 {
		t.Fatalf("an acknowledgement failed at shutdown: %v", failed)
	}
}

// If this test fails because it is brittle, delete it.
func TestAHandlerTheStopGivesUpIsRedeliveredAtOnce(t *testing.T) {
	t.Parallel()
	logs := captureIntakeLogs(t)
	tuning := tuningFor(t)
	tuning.stopBudget = time.Second
	ackWaitPastTheRun(t)
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	natsURL := testnats.URL(t)
	publisher := intakeTestClient(t)
	fake := newFakeGitHub(t)
	held := holdPullRequestOneUntilAbandoned(fake)
	github := fake.newHoldingClient()

	stopClock := fakeIntakeClock()
	tuning.clock = stopClock
	runCtx, cancel := context.WithCancel(ctx)
	stop, err := startIntakes(runCtx, tuning, IntakeDeps{
		Connect: func(string) (*envoybustest.Client, error) {
			return envoybustest.Connect([]string{natsURL})
		},
		Pool:       pool,
		Leases:     deliveryTestIntakeLeases(t, pool),
		GitHub:     github,
		Broker:     events.NewBroker(),
		Attributor: NewAttributor(),
	})
	if err != nil {
		cancel()
		t.Fatalf("start the intakes: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		testwait.Returns(t, "the intakes' stop to return once ctx ended", stop)
	})
	t.Cleanup(held.release)
	awaitBoundDurable(t, publisher)
	publishPullRequestEnvelope(t, publisher, "acme", "widgets", 1, mergedPullRequest(1))
	held.awaitEntered(t)

	signalled := stopClock.Now()
	cancel()
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		stop()
	}()
	stopDeadline := signalled.Add(tuning.stopBudget)
	armed := stopClock.AwaitArmedCountAt(t, "the two intakes' stop deadlines, armed as ctx ended", stopDeadline, 2)
	if at := len(slices.DeleteFunc(slices.Clone(armed), func(deadline time.Time) bool { return !deadline.Equal(stopDeadline) })); at != 2 {
		t.Fatalf("%d timers armed at the stop deadline %v, want 2, one for each intake: %v", at, stopDeadline, armed)
	}
	stopClock.Advance(tuning.stopBudget)
	testwait.Receive(t, "the intakes' stop to return once the fake clock reached their stop deadlines", stopped)
	if !loggedMessage(logs(), "dispatch delivery: the intake stopped before the event's handling finished; handing it back") {
		t.Fatalf("the stop returned without saying it gave the held handler up; the messages logged were %q", loggedMessages(logs()))
	}
	waitFor(t, func() bool { return slices.Equal(held.of("1"), []string{"start 1", "end 1"}) }, func() string {
		return fmt.Sprintf("pull request 1's events once stop returned = %q, want the held fetch given up", held.of("1"))
	})

	runIntake(t, newIntake(tuningFor(t), intakeTestClient(t), pool, deliveryTestLeases(t, pool), github, events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor()))
	awaitAcknowledged(t, publisher)
	if events, want := held.of("1"), []string{"start 1", "end 1", "start 1", "end 1"}; !slices.Equal(events, want) {
		t.Fatalf("pull request 1's events = %q, want %q: the next process redoes the message given up", events, want)
	}
}

func requireIntakesRefused(t *testing.T, stop func(), err error, connected []string, want string) {
	t.Helper()
	if !errors.Is(err, ErrIntakeDependencyMissing) || !strings.HasSuffix(err.Error(), ": "+want) || stop != nil {
		t.Errorf("start = %v (stop set %t), want ErrIntakeDependencyMissing naming %q", err, stop != nil, want)
	}
	if len(connected) != 0 {
		t.Errorf("connections %v before the refusal, want none", connected)
	}
}

func TestIntakesWithoutTheAppStartOnlyTheCIRecordWatch(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	var connected []string
	connect := func(name string) (*envoybustest.Client, error) {
		connected = append(connected, name)
		if name != ciRecordWatchConnectionName {
			return nil, fmt.Errorf("unexpected intake connection %q", name)
		}
		return envoybustest.Connect([]string{testnats.URL(t)}, envoybustest.WithName(name))
	}
	publisher := intakeTestClient(t)
	leases := deliveryTestIntakeLeases(t, pool)
	held := func() string {
		t.Helper()
		rows, err := pool.Query(ctx, `select name from duty_holds where expires_at > now() order by name`)
		if err != nil {
			t.Fatalf("read the holds: %v", err)
		}
		names, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read the holds: %v", err)
		}
		return strings.Join(names, ",")
	}
	stop, err := StartIntakes(ctx, IntakeDeps{Connect: connect, Leases: leases, Broker: events.NewBroker(), Attributor: NewAttributor()})
	if err != nil {
		t.Fatal(err)
	}
	testwait.Returns(t, "the stop with no app or pool", stop)
	if len(connected) != 0 || held() != "" {
		t.Fatalf("without a pool: connections %v, holds %q; want neither", connected, held())
	}

	t.Run("a dependency the CI record watch needs is refused before it connects", func(t *testing.T) {
		var refusedConnects []string
		stop, err := StartIntakes(ctx, IntakeDeps{
			Connect: func(name string) (*envoybustest.Client, error) {
				refusedConnects = append(refusedConnects, name)
				return nil, errors.New("connected")
			},
			Pool: pool,
		})
		requireIntakesRefused(t, stop, err, refusedConnects, "the CI record watch needs Leases (the delivery durable's)")
	})

	watchCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop, err = StartIntakes(watchCtx, IntakeDeps{Connect: connect, Pool: pool, Leases: leases, Broker: events.NewBroker(), Attributor: NewAttributor()})
	if err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "only the CI record watch to take its hold", func() (string, bool) {
		holds := held()
		return holds, holds == ciRecordWatchHoldName
	})
	if !slices.Equal(connected, []string{ciRecordWatchConnectionName}) {
		t.Errorf("without the app: connections %v; want only %q", connected, ciRecordWatchConnectionName)
	}
	cancel()
	testwait.Returns(t, "the stop of the CI record watch", stop)
	if holds := held(); holds != "" {
		t.Errorf("holds after stopping the watch = %q, want none", holds)
	}
	for _, durable := range []string{consumernames.DispatchDeliveryDurable, consumernames.DispatchJobDurable} {
		if _, err := publisher.JS().ConsumerInfo(testnatsstream.NotificationsStream, durable); !errors.Is(err, natsgo.ErrConsumerNotFound) {
			t.Errorf("%s with no GitHub App: %v, want no such durable", durable, err)
		}
	}
}

func TestIntakesWhoseSecondConnectFailsStartNeither(t *testing.T) {
	t.Parallel()
	pool, _ := deliveryTestPool(t)
	publisher := intakeTestClient(t)
	natsURL := testnats.URL(t)
	var first *envoybustest.Client
	refused := errors.New("refused")
	_, err := StartIntakes(t.Context(), IntakeDeps{
		Connect: func(string) (*envoybustest.Client, error) {
			if first != nil {
				return nil, refused
			}
			var err error
			first, err = envoybustest.Connect([]string{natsURL})
			return first, err
		},
		Pool:       pool,
		Leases:     deliveryTestIntakeLeases(t, pool),
		GitHub:     newFakeGitHub(t).newTestClient(),
		Broker:     events.NewBroker(),
		Attributor: NewAttributor(),
	})
	if !errors.Is(err, refused) {
		t.Fatalf("start the intakes = %v, want the job intake's connect error", err)
	}
	if first == nil || !first.Conn.IsClosed() {
		t.Fatal("the intake's client was left open when the job intake's connect failed")
	}
	for _, durable := range []string{consumernames.DispatchDeliveryDurable, consumernames.DispatchJobDurable} {
		if _, err := publisher.JS().ConsumerInfo(testnatsstream.NotificationsStream, durable); !errors.Is(err, natsgo.ErrConsumerNotFound) {
			t.Errorf("%s after a failed start: %v, want no such durable", durable, err)
		}
	}

	t.Run("a dependency the intakes need is refused before either connects", func(t *testing.T) {
		var connected []string
		stop, err := StartIntakes(t.Context(), IntakeDeps{
			Connect: func(name string) (*envoybustest.Client, error) {
				connected = append(connected, name)
				return nil, errors.New("connected")
			},
			GitHub: newFakeGitHub(t).newTestClient(),
		})
		requireIntakesRefused(t, stop, err, connected, "the intakes need Pool, Leases (the delivery durable's), Leases (the job durable's), Broker, Attributor")
	})
}

// If this test fails because it is brittle, delete it.
func TestTwoIntakesOnOneClientRefuseTheSecondBind(t *testing.T) {
	t.Parallel()
	logs := captureIntakeLogs(t)
	pool, ctx := deliveryTestPool(t)
	shared := intakeTestClient(t)
	github := newFakeGitHub(t).newTestClient()
	leases := deliveryTestLeases(t, pool)
	pushBound := func(durable string) bool {
		info, err := shared.JS().ConsumerInfo(testnatsstream.NotificationsStream, durable)
		return err == nil && info.PushBound
	}

	jobsCtx, stopJobs := context.WithCancel(ctx)
	jobsDone := make(chan struct{})
	jobs := newJobIntake(tuningFor(t), shared, pool, leases, github, clock.Real(), loadedSettingsCache(t, ctx, pool))
	go func() {
		defer close(jobsDone)
		jobs.Run(jobsCtx)
	}()
	t.Cleanup(func() {
		stopJobs()
		testwait.Receive(t, "the job intake's Run to return once its context ended", jobsDone)
	})
	waitFor(t, func() bool { return pushBound(consumernames.DispatchJobDurable) }, func() string {
		return "the job intake never bound its durable"
	})

	seedDeliverySettings(t, ctx, pool)
	holdClock, stopClock := fakeIntakeClock(), fakeIntakeClock()
	start := holdClock.Now()
	intake := newIntake(tuningFor(t), shared, pool, dayLongHoldRows{leases}, github, events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
	intake.clock, intake.holdClock = stopClock, holdClock
	stop := runIntake(t, intake)
	t.Cleanup(func() {
		stopped := make(chan struct{})
		go func() {
			defer close(stopped)
			stop()
		}()
		stopClock.AwaitArmedAt(t, "the delivery intake's stop deadline, armed as its Run's context ended", stopClock.Now().Add(tuningFor(t).stopBudget))
		holdClock.Advance(takeOverFinishWithin)
		testwait.Receive(t, "the delivery intake's Run to return once its take-over gave up", stopped)
	})
	holdClock.AwaitArmedAt(t, "the delivery intake's take-over bound, takeOverFinishWithin past its start", start.Add(takeOverFinishWithin))
	for wait := takeOverBackoff.Next(0); ; wait = takeOverBackoff.Next(wait) {
		next := holdClock.Now().Add(wait)
		holdClock.AwaitArmedAt(t, "the delivery intake's next try of the refused bind", next)
		if next.After(start.Add(takeOverFinishWithin)) {
			break
		}
		holdClock.Set(next)
	}
	holdClock.Set(start.Add(takeOverFinishWithin))
	holdClock.AwaitArmedAt(t, "the delivery intake's next take-over bound, takeOverFinishWithin past the first one's", start.Add(2*takeOverFinishWithin))
	var refusal map[string]any
	waitFor(t, func() bool {
		for _, record := range logs() {
			message, _ := record["error"].(string)
			if record["msg"] == "dispatch delivery: bind NATS consumer" && record["name"] == consumernames.DispatchDeliveryDurable &&
				strings.Contains(message, envoybustest.ErrSubscriptionHeld.Error()) {
				refusal = record
				return true
			}
		}
		return false
	}, func() string {
		return fmt.Sprintf("the delivery intake's bind on the job intake's client was not refused with %q; %s=%t %s=%t",
			envoybustest.ErrSubscriptionHeld, consumernames.DispatchJobDurable, pushBound(consumernames.DispatchJobDurable), consumernames.DispatchDeliveryDurable, pushBound(consumernames.DispatchDeliveryDurable))
	})
	if refusal["level"] != "ERROR" {
		t.Fatalf("the refused bind was logged at %v, want ERROR: %v", refusal["level"], refusal)
	}
	conn := shared.Connection()
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the shared client after the refused bind: %v", err)
	}
	job, err := shared.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchJobDurable)
	if err != nil {
		t.Fatalf("read the job intake's durable after the refused bind: %v", err)
	}
	if subs := testnats.Subscriptions(t, conn, job.Config.DeliverSubject); len(subs) != 1 {
		t.Fatalf("the job intake's durable has %d subscribers after the refused bind, want 1: %v", len(subs), subs)
	}
	delivery, err := shared.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
	switch {
	case errors.Is(err, natsgo.ErrConsumerNotFound):
	case err != nil:
		t.Fatalf("read the delivery intake's durable after the refused bind: %v", err)
	default:
		if subject := delivery.Config.DeliverSubject; subject != "" {
			if subs := testnats.Subscriptions(t, conn, subject); len(subs) != 0 {
				t.Fatalf("the delivery intake's durable is bound on a client that holds the job intake's: %v", subs)
			}
		}
	}
}
