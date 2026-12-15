package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/cancel"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

// TestBothIntakesKeepTheirSubscriptions starts the two intakes as StartIntakes does (startIntakes,
// beside a client of its own that owns the stream and publishes) and holds that each connects under
// its own name, keeps its durable push-bound and handles what is published to it. A bus.Client
// keeps one JetStream subscription, so two intakes binding through one client leave whichever bound
// first with its durable unbound: its messages stay pending and its handler never runs.
//
// The intakes run by the row's tuning, which holds production's values (tuningFor, newIntakeTuning),
// and on a fake clock the row sets on it and moves (intakeTuning.clock, which startIntakes gives
// both intakes): the job intake reads a run's jobs once its burst goes quiet, jobQuiet on that clock
// after the event, and the row moves the clock there once the read is armed. So this row does not
// hold the tuning StartIntakes passes: TestStartIntakesCreatesTheDeliveryDurableByProductionsTuning
// runs StartIntakes itself and holds that the durable it creates carries production's ack wait and
// max_ack_pending, and TestProductionsIntakeTuningIsTheShippedTimersAndNoHook pins production's
// tuning (newIntakeTuning), its real clock among it.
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
	var clients []*bus.Client
	stop, err := startIntakes(runCtx, tuning, func(name string) (*bus.Client, error) {
		names = append(names, name)
		client, err := bus.Connect([]string{natsURL}, bus.WithName(name))
		if err == nil {
			clients = append(clients, client)
		}
		return client, err
	}, pool, deliveryTestIntakeLeases(t, pool), fake.newTestClient(), events.NewBroker(), nil, nil, NewAttributor(), nil, nil)
	if err != nil {
		cancel()
		t.Fatalf("start the intakes: %v", err)
	}
	// The test ends only once both intakes have stopped, so nothing they started outlives the
	// test's own cleanups (startIntake's reason).
	t.Cleanup(func() {
		cancel()
		testwait.Returns(t, "the intakes' stop to return once ctx ended", stop)
	})
	if want := []string{"dispatch-intake", "dispatch-job-intake"}; !slices.Equal(names, want) {
		t.Fatalf("startIntakes connected as %q, want %q", names, want)
	}

	durables := []string{bus.DispatchDeliveryDurable, bus.DispatchJobDurable}
	consumers := func() string {
		var states []string
		for _, durable := range durables {
			info, err := publisher.JS().ConsumerInfo(bus.Stream, durable)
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
		info, err := publisher.JS().ConsumerInfo(bus.Stream, durable)
		return err == nil && info.PushBound
	}
	waitFor(t, func() bool {
		return pushBound(bus.DispatchDeliveryDurable) && pushBound(bus.DispatchJobDurable)
	}, func() string {
		return "the intakes' durables are not both push-bound: " + consumers()
	})
	// The row's tuning holds production's values, which the delivery durable the intake created
	// carries: an ack wait of maxAckPending message timeouts plus a minute, and that maxAckPending.
	delivery, err := publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
	if err != nil {
		t.Fatalf("read the delivery durable: %v", err)
	}
	if got, want := delivery.Config.AckWait, time.Duration(intakeMaxAckPending)*intakeMessageTimeout+time.Minute; got != want {
		t.Errorf("the delivery durable the intakes created waits %s for an acknowledgement, want %s: production's tuning", got, want)
	}
	if got := delivery.Config.MaxAckPending; got != intakeMaxAckPending {
		t.Errorf("the delivery durable the intakes created has max_ack_pending %d, want %d: production's tuning", got, intakeMaxAckPending)
	}
	// A flush orders each client's SUB and UNSUB on the server, but PushBound can still lag
	// those changes. Read the server's subscription list directly after both flushes.
	requireSubscriptions := func(when string) {
		t.Helper()
		for i, client := range clients {
			if err := client.Connection().FlushWithContext(testnats.Context(t)); err != nil {
				t.Fatalf("flush the %s client: %v", names[i], err)
			}
		}
		for _, durable := range durables {
			info, err := publisher.JS().ConsumerInfo(bus.Stream, durable)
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

	// A pull request the intake handles records the event's time (deliver), and a job of a tracked
	// deploy run has the job intake read the run's jobs from GitHub once the burst goes quiet: the
	// read is armed jobQuiet past the event on the intakes' clock, which the row moves there.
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
	// The delivery durable also sees the job envelope. Wait through the last publish, which
	// its consumer's counts can miss until the server applies that publish's signal.
	awaitAcknowledged(t, publisher)
	waitFor(t, func() bool {
		info, err := publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchJobDurable)
		return err == nil && info.NumPending == 0 && info.NumAckPending == 0 && info.Delivered.Consumer > 0
	}, func() string {
		return fmt.Sprintf("%s holds messages its intake never acknowledged: %s", bus.DispatchJobDurable, consumers())
	})
	requireSubscriptions("after both durables' messages were handled")

	// stop waits for both intakes, which stop once ctx is cancelled, and closes both clients.
	cancel()
	testwait.Returns(t, "the intakes' stop to return once ctx ended", stop)
	for i, client := range clients {
		if !client.Conn.IsClosed() {
			t.Errorf("the %s client is open after stop", names[i])
		}
	}
}

// TestStartIntakesCreatesTheDeliveryDurableByProductionsTuning: StartIntakes runs both intakes by
// production's tuning (newIntakeTuning), so the delivery durable its intake creates carries
// production's ack wait, intakeMaxAckPending message timeouts (intakeMessageTimeout) plus
// intakeAckLanding, and production's max_ack_pending, intakeMaxAckPending. The other rows run the
// intakes through startIntakes, by a tuning of their own, so a StartIntakes that handed its intakes
// another tuning would pass them, and fails here. StartIntakes' intakes run on the real clock, and
// the row waits for no timer of theirs: it waits for the durable to be push-bound, reads it, then
// ends ctx and waits for the intakes' stop to return.
func TestStartIntakesCreatesTheDeliveryDurableByProductionsTuning(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	natsURL := testnats.URL(t)
	publisher := intakeTestClient(t)
	runCtx, cancel := context.WithCancel(ctx)
	stop, err := StartIntakes(runCtx, func(name string) (*bus.Client, error) {
		return bus.Connect([]string{natsURL}, bus.WithName(name))
	}, pool, deliveryTestIntakeLeases(t, pool), newFakeGitHub(t).newTestClient(), events.NewBroker(), nil, nil, NewAttributor(), nil, nil)
	if err != nil {
		cancel()
		t.Fatalf("start the intakes: %v", err)
	}
	// The test ends only once both intakes have stopped, so nothing they started outlives the
	// test's own cleanups.
	t.Cleanup(func() {
		cancel()
		testwait.Returns(t, "the intakes' stop to return once ctx ended", stop)
	})

	var delivery *natsgo.ConsumerInfo
	var state string
	waitFor(t, func() bool {
		info, err := publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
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

// TestAMessageInItsHandlerAtShutdownIsAcknowledged: a merged pull request whose GitHub fetch is
// still running when ctx is cancelled is acknowledged once the fetch returns, because the intake
// stops delivering by draining its subscription and waits for the message in its handler before
// Run returns and stop closes the client. A client closed as Run returned took the acknowledgement
// down with it, and the message stayed outstanding until the ack wait handed it to the next
// process. The held fetch does not watch the request's context, so the client holds its calls to
// the test's give-up (newHoldingClient): at its own bound the client would give the held fetch up
// while the row waits for the durable to lose its subscriber, and the row would read a handler
// ended by that bound, not by its release.
func TestAMessageInItsHandlerAtShutdownIsAcknowledged(t *testing.T) {
	t.Parallel()
	// The row requires that no component logged a line about an acknowledgement: both intakes, the
	// duty leases and holds they take, and every NATS client take the test's logger. The store and
	// GitHub's client write to the default logger, which this parallel row does not read, and no line
	// of theirs names an acknowledgement (a read of their slog calls finds none).
	logs, logger := captureTestLogs(t)
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	natsURL := testnats.URL(t)
	publisher := intakeTestClient(t, bus.WithLogger(logger))
	fake := newFakeGitHub(t)
	entered, held := make(chan struct{}), make(chan struct{})
	var enter sync.Once
	fake.handle("GET /repos/{owner}/{repo}/pulls/{number}", func(w http.ResponseWriter, _ *http.Request) {
		enter.Do(func() { close(entered) })
		<-held
		w.WriteHeader(http.StatusInternalServerError)
	})
	github := fake.newHoldingClient()
	release := sync.OnceFunc(func() { close(held) })
	// Registered after the fake's server, so it runs first: the server's Close waits for the
	// handler it holds.
	t.Cleanup(release)

	runCtx, cancel := context.WithCancel(ctx)
	// startIntakes rather than StartIntakes, whose intakes log to the default: the test's tuning
	// holds production's values and clock and the test's logger.
	stop, err := startIntakes(runCtx, tuningFor(t), func(string) (*bus.Client, error) {
		return bus.Connect([]string{natsURL}, bus.WithLogger(logger))
	}, pool, deliveryTestIntakeLeases(t, pool), github, events.NewBroker(), nil, nil, NewAttributor(), nil, nil)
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
		info, err := publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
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
	// The intake stops delivering as ctx ends: the durable loses its subscriber at once, while the
	// message in its handler is still running.
	waitFor(t, func() bool {
		info, err := publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
		return err == nil && !info.PushBound
	}, func() string {
		return "the intake's durable kept its subscriber after ctx was cancelled: " + consumer()
	})
	release()
	// deliver logs an acknowledgement that failed, and the negative acknowledgement after it.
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
		info, err := publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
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

// TestAHandlerTheStopGivesUpIsRedeliveredAtOnce: the intakes' stop budget, counted from ctx's end,
// bounds how long the intakes' stop waits on a handler GitHub holds, and the message of the handler
// it gives up is handed back rather than acknowledged, so the next process to bind the durable
// redoes it within seconds instead of after the ack wait. The intakes run on a fake clock the row
// sets on their tuning and moves (intakeTuning.clock, which startIntakes gives both): each arms its
// stop deadline its tuning's stopBudget from ctx's end, and once the fake reaches them the stop
// gives the held handler up (its WARN line says so) and returns. The GitHub client holds its calls
// to the test's give-up (newHoldingClient), so only the stop gives the held fetch up.
func TestAHandlerTheStopGivesUpIsRedeliveredAtOnce(t *testing.T) {
	t.Parallel()
	logs := captureIntakeLogs(t)
	tuning := tuningFor(t)
	// A budget other than production's intakeStopBudget, so the deadlines read below are the
	// tuning's.
	tuning.stopBudget = time.Second
	// The message given back is what the next process must redo at once, so the server's own
	// redelivery at the ack wait never comes inside the run (ackWaitPastTheRun).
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
	stop, err := startIntakes(runCtx, tuning, func(string) (*bus.Client, error) {
		return bus.Connect([]string{natsURL})
	}, pool, deliveryTestIntakeLeases(t, pool), github, events.NewBroker(), nil, nil, NewAttributor(), nil, nil)
	if err != nil {
		cancel()
		t.Fatalf("start the intakes: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		testwait.Returns(t, "the intakes' stop to return once ctx ended", stop)
	})
	// After the fake's server and the stop above, so it runs before both: a row that fails while
	// the handler is held has its stop find the fetch let go, rather than wait for it on stopClock,
	// which nothing moves once the row has ended.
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
	// One stop deadline per intake, each armed as ctx ended, the tuning's budget from then, and no
	// third: the reading the wait ends on holds exactly two there. The same clock also holds the
	// held handler's own deadline (Intake.deliver), six hours out (ackWaitPastTheRun).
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
	// The fake records the end once it sees the request cancelled, a moment after the client did.
	waitFor(t, func() bool { return slices.Equal(held.of("1"), []string{"start 1", "end 1"}) }, func() string {
		return fmt.Sprintf("pull request 1's events once stop returned = %q, want the held fetch given up", held.of("1"))
	})

	runIntake(t, newIntake(tuningFor(t), intakeTestClient(t), pool, deliveryTestLeases(t, pool), github, events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor()))
	awaitAcknowledged(t, publisher)
	if events, want := held.of("1"), []string{"start 1", "end 1", "start 1", "end 1"}; !slices.Equal(events, want) {
		t.Fatalf("pull request 1's events = %q, want %q: the next process redoes the message given up", events, want)
	}
}

// TestIntakesWithoutTheAppConnectNothing: with no GitHub App neither intake reads anything, so
// StartIntakes opens no connection and its stop returns at once.
func TestIntakesWithoutTheAppConnectNothing(t *testing.T) {
	t.Parallel()
	stop, err := StartIntakes(t.Context(), func(string) (*bus.Client, error) {
		t.Error("connected a client for intakes that have no GitHub App")
		return nil, errors.New("no connection here")
	}, nil, IntakeLeases{}, nil, nil, nil, nil, NewAttributor(), nil, nil)
	if err != nil {
		t.Fatalf("start the intakes: %v", err)
	}
	testwait.Returns(t, "the stop of intakes with no GitHub App to return", stop)
}

// TestIntakesWhoseSecondConnectFailsStartNeither: the second intake's connect failing, the job
// intake's or, with the CI lane on (WithCIEvents), the CI intake's in its place, returns its error
// with neither intake started and the intake's client closed, so no durable is bound. With the CI
// lane on, no job intake is connected at all.
func TestIntakesWhoseSecondConnectFailsStartNeither(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		options []IntakeOption
		names   []string
	}{
		{name: "the job intake's", names: []string{"dispatch-intake", "dispatch-job-intake"}},
		{name: "the CI intake's, with the CI lane on", options: []IntakeOption{WithCIEvents()}, names: []string{"dispatch-intake", "dispatch-ci-intake"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			// A real pool rather than none: the intakes' settings cache reads delivery_settings
			// through it, and their reservations of its lease pool are what they take their holds on.
			pool, _ := deliveryTestPool(t)
			publisher := intakeTestClient(t)
			natsURL := testnats.URL(t)
			var first *bus.Client
			var names []string
			refused := errors.New("refused")
			_, err := StartIntakes(t.Context(), func(name string) (*bus.Client, error) {
				names = append(names, name)
				if first != nil {
					return nil, refused
				}
				var err error
				first, err = bus.Connect([]string{natsURL})
				return first, err
			}, pool, deliveryTestIntakeLeases(t, pool), newFakeGitHub(t).newTestClient(), events.NewBroker(), nil, nil, NewAttributor(), nil, nil, row.options...)
			if !errors.Is(err, refused) {
				t.Fatalf("start the intakes = %v, want the second connect's error", err)
			}
			if !slices.Equal(names, row.names) {
				t.Errorf("StartIntakes connected as %q, want %q", names, row.names)
			}
			if first == nil || !first.Conn.IsClosed() {
				t.Fatal("the intake's client was left open when the second connect failed")
			}
			for _, durable := range []string{bus.DispatchDeliveryDurable, bus.DispatchJobDurable} {
				if _, err := publisher.JS().ConsumerInfo(bus.Stream, durable); !errors.Is(err, natsgo.ErrConsumerNotFound) {
					t.Errorf("%s after a failed start: %v, want no such durable", durable, err)
				}
			}
		})
	}
}

func TestCIIntakeRefusesSharedReplies(t *testing.T) {
	t.Parallel()
	pool, _ := deliveryTestPool(t)
	url := testnats.URL(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	stop, err := startIntakes(ctx, tuningFor(t), func(name string) (*bus.Client, error) {
		return bus.Connect([]string{url}, bus.WithName(name))
	}, pool, deliveryTestIntakeLeases(t, pool), newFakeGitHub(t).newTestClient(), events.NewBroker(), nil, nil, NewAttributor(), nil, nil, WithCIEvents())
	if err == nil {
		cancel()
		stop()
		t.Fatal("the CI intake accepted a client that receives whole webhook bodies on the shared inbox")
	}
	if !strings.Contains(err.Error(), natsgrant.DispatchCIInbox) {
		t.Fatalf("expected the missing private reply prefix, got %v", err)
	}
}

// TestTwoIntakesOnOneClientRefuseTheSecondBind: the intakes on one client, as cmd/dispatch wired
// them before StartIntakes, no longer lose a durable silently. The job intake binds first; the
// delivery intake's bind on the same client is refused with bus.ErrSubscriptionHeld and logged at
// ERROR, and the job intake's durable keeps its subscriber.
//
// The delivery intake's take-over tries the bind again until its bound, takeOverFinishWithin, and
// logs the refusal at ERROR as it gives up (retryHeld, failedStep). That bound and its waits between
// tries run on the intake's hold clock (heldDurable.holdClock), a fake the row moves to the bound
// once the take-over has armed it. Its stop's deadline is on its own clock (heldDurable.clock), a
// fake the row never moves, so the row reads its Run's context ended once that deadline is armed,
// and then moves the hold clock past the bound of the take-over the loop began again meanwhile,
// which the stop waits for.
func TestTwoIntakesOnOneClientRefuseTheSecondBind(t *testing.T) {
	t.Parallel()
	logs := captureIntakeLogs(t)
	pool, ctx := deliveryTestPool(t)
	shared := intakeTestClient(t)
	github := newFakeGitHub(t).newTestClient()
	leases := deliveryTestLeases(t, pool)
	pushBound := func(durable string) bool {
		info, err := shared.JS().ConsumerInfo(bus.Stream, durable)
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
	waitFor(t, func() bool { return pushBound(bus.DispatchJobDurable) }, func() string {
		return "the job intake never bound its durable"
	})

	seedDeliverySettings(t, ctx, pool)
	holdClock, stopClock := fakeIntakeClock(), fakeIntakeClock()
	start := holdClock.Now()
	intake := newIntake(tuningFor(t), shared, pool, leases, github, events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
	intake.clock, intake.holdClock = stopClock, holdClock
	stop := runIntake(t, intake)
	// Registered after runIntake's, so it runs first: the take-over the loop began again after the
	// one the row gave up holds Run until it gives up too.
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
	holdClock.Set(start.Add(takeOverFinishWithin))
	// The move ends the take-over at its bound, and the loop begins it again at once (its tick came
	// due during the move), with a bound takeOverFinishWithin past then. The cleanup's move ends that
	// one, so it waits here for the bound to be armed: a move made before the take-over armed it would
	// push the bound past anything the cleanup reaches.
	holdClock.AwaitArmedAt(t, "the delivery intake's next take-over bound, takeOverFinishWithin past the first one's", start.Add(2*takeOverFinishWithin))
	var refusal map[string]any
	waitFor(t, func() bool {
		for _, record := range logs() {
			message, _ := record["error"].(string)
			if record["msg"] == "dispatch delivery: bind NATS consumer" && record["name"] == bus.DispatchDeliveryDurable &&
				strings.Contains(message, bus.ErrSubscriptionHeld.Error()) {
				refusal = record
				return true
			}
		}
		return false
	}, func() string {
		return fmt.Sprintf("the delivery intake's bind on the job intake's client was not refused with %q; %s=%t %s=%t",
			bus.ErrSubscriptionHeld, bus.DispatchJobDurable, pushBound(bus.DispatchJobDurable), bus.DispatchDeliveryDurable, pushBound(bus.DispatchDeliveryDurable))
	})
	if refusal["level"] != "ERROR" {
		t.Fatalf("the refused bind was logged at %v, want ERROR: %v", refusal["level"], refusal)
	}
	conn := shared.Connection()
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the shared client after the refused bind: %v", err)
	}
	job, err := shared.JS().ConsumerInfo(bus.Stream, bus.DispatchJobDurable)
	if err != nil {
		t.Fatalf("read the job intake's durable after the refused bind: %v", err)
	}
	if subs := testnats.Subscriptions(t, conn, job.Config.DeliverSubject); len(subs) != 1 {
		t.Fatalf("the job intake's durable has %d subscribers after the refused bind, want 1: %v", len(subs), subs)
	}
	// The refusal can leave the delivery durable absent, in which case it has no subscriber.
	delivery, err := shared.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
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

// startLaneIntakes starts the intakes as StartIntakes does (startIntakes, by the test's tuning) on
// lane's database and NATS account, asking github and recording cancels' merge groups, with options,
// and answers the names they connected under, every client they opened, and a stop that ends their
// context and waits for their stop to return, which the test's cleanup calls too.
func startLaneIntakes(t *testing.T, lane *ciLane, github *githubapp.Client, cancels []cancel.Entry, options ...IntakeOption) (names []string, clients []*bus.Client, stop func()) {
	t.Helper()
	natsURL := testnats.URL(t)
	runCtx, cancelRun := context.WithCancel(lane.ctx)
	stopIntakes, err := startIntakes(runCtx, tuningFor(t), func(name string) (*bus.Client, error) {
		names = append(names, name)
		opts := []bus.ConnectOption{bus.WithName(name)}
		if name == CIIntakeConnectionName {
			opts = append(opts, bus.WithInboxPrefix(natsgrant.DispatchCIInbox))
		}
		client, err := bus.Connect([]string{natsURL}, opts...)
		if err == nil {
			clients = append(clients, client)
		}
		return client, err
	}, lane.pool, deliveryTestIntakeLeases(t, lane.pool), github, events.NewBroker(), nil, nil, NewAttributor(), nil, cancels, options...)
	if err != nil {
		cancelRun()
		t.Fatalf("start the intakes: %v", err)
	}
	stop = func() {
		cancelRun()
		testwait.Returns(t, "the intakes' stop to return once ctx ended", stopIntakes)
	}
	t.Cleanup(stop)
	return names, clients, stop
}

// publishListenerEnvelope publishes on GitHub's lane what the webhook listener publishes of GitHub's
// delivery guid of event carrying body (contracts.GithubEnvelopes), body read as GitHub's JSON
// decodes; the test fails where the listener makes other than one envelope of it.
func publishListenerEnvelope(t *testing.T, natsClient *bus.Client, event, guid string, body map[string]any) {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode the %s body of %s: %v", event, guid, err)
	}
	var sent map[string]any
	if err := json.Unmarshal(raw, &sent); err != nil {
		t.Fatalf("decode the %s body of %s: %v", event, guid, err)
	}
	envelopes := contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{
		Event: event, Delivery: guid, EventID: "event-" + guid, TraceID: "trace-" + guid, Body: sent,
	}, "@legion")
	if len(envelopes) != 1 {
		t.Fatalf("the listener made %d envelopes of %s delivery %s, want one: %+v", len(envelopes), event, guid, envelopes)
	}
	if err := natsClient.Publish(envelopes[0]); err != nil {
		t.Fatalf("publish %s: %v", envelopes[0].Topic, err)
	}
}

// ciJobCheckRun is the body of the check_run delivery GitHub sends as job, a finished job of a run
// on acme/widgets's default branch that names no pull request, ends: GitHub Actions' check run of
// the job, whose details name the run and the job, which the listener publishes as a job envelope.
func ciJobCheckRun(job map[string]any) map[string]any {
	details := fmt.Sprintf("https://github.com/acme/widgets/actions/runs/%v/job/%v", job["run_id"], job["id"])
	repository := ciRepository()
	repository["default_branch"] = "main"
	return map[string]any{"action": "completed", "repository": repository, "check_run": map[string]any{
		"id": job["id"], "name": job["name"], "status": job["status"], "conclusion": job["conclusion"],
		"started_at": job["started_at"], "completed_at": job["completed_at"], "head_sha": job["head_sha"],
		"html_url": details, "details_url": details, "app": map[string]any{"slug": "github-actions"},
		"check_suite": map[string]any{"head_branch": "main", "head_sha": job["head_sha"]}, "pull_requests": []any{},
	}}
}

// TestTheCILaneTakesOverTheReadsOfWhatItCarries: a deploy run's in_progress workflow_run delivery
// and the thirty finished workflow_job deliveries of its jobs reach Dispatch twice, as the webhook
// listener publishes them: raw on the CI lane, and as its normalized envelopes on GitHub's lane, the
// run's workflow envelope of the same delivery and each job's check_run job envelope. With the CI
// lane on (WithCIEvents), the CI intake stores the run, every job and the production job's deploy
// from the lane alone, the GitHub intake acknowledges the run's envelope without reading the run, and
// no job intake connects or makes its durable, so GitHub is asked nothing. Off, the control, with
// the same deliveries: nothing reads the lane, the GitHub intake reads the run once, and the job
// intake lists its jobs. Each row waits for the durables' acknowledgements, which the GitHub intake
// and the CI intake make once a message's handling is done, and for the job intake's listing, which
// it makes once its burst goes quiet.
func TestTheCILaneTakesOverTheReadsOfWhatItCarries(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		options  []IntakeOption
		names    []string
		runReads int64
	}{
		{name: "the CI lane on", options: []IntakeOption{WithCIEvents()}, names: []string{"dispatch-intake", "dispatch-ci-intake"}},
		{name: "the CI lane off, the control", names: []string{"dispatch-intake", "dispatch-job-intake"}, runReads: 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			laneOn := len(row.options) != 0
			lane := newCILane(t)
			seedApplyStep(t, lane.ctx, lane.pool)
			github := newCIGitHub(t)
			run := ciRun(500, 1, "in_progress", nil)
			jobs := make([]map[string]any, 0, 30)
			for i := range 29 {
				jobs = append(jobs, ciJob(500, 1, fmt.Sprintf("build (%d)", i), "success", nil))
			}
			jobs = append(jobs, ciJob(500, 1, ciProductionJob, "success", ciApplied("success")))
			github.answerRun(500, run)
			github.answerJobs(500, jobs)

			names, clients, stop := startLaneIntakes(t, lane, github.newTestClient(), nil, row.options...)
			if !slices.Equal(names, row.names) {
				t.Errorf("startIntakes connected as %q, want %q", names, row.names)
			}
			awaitBoundDurable(t, lane.client)
			if !laneOn {
				// The job durable starts at the stream's next message, so the control publishes
				// once it is bound.
				waitFor(t, func() bool {
					info, err := lane.client.JS().ConsumerInfo(bus.Stream, bus.DispatchJobDurable)
					return err == nil && info.PushBound
				}, func() string { return "the job intake never bound its durable" })
			}
			handled := func() {
				t.Helper()
				if laneOn {
					lane.drained()
				}
				awaitAcknowledged(t, lane.client)
			}

			guid := testID(t)
			delivery := ciRunDelivery("in_progress", run)
			lane.deliver(guid, ciWorkflowRun, delivery)
			publishListenerEnvelope(t, lane.client, ciWorkflowRun, guid, delivery)
			handled()
			if reads := github.runReads.Load(); reads != row.runReads {
				t.Fatalf("the intakes read run 500 %d times for its delivery, want %d: GitHub was asked %s", reads, row.runReads, github.calls())
			}
			for _, job := range jobs {
				lane.deliver(testID(t), ciWorkflowJob, ciJobDelivery(job))
				publishListenerEnvelope(t, lane.client, "check_run", testID(t), ciJobCheckRun(job))
			}
			handled()

			if laneOn {
				if github.listings.Load() != 0 || github.runReads.Load() != 0 || github.tokenMints.Load() != 0 {
					t.Fatalf("GitHub was asked %s with the CI lane on, want nothing: the lane carries the run and every job", github.calls())
				}
				if stored, err := ListRunJobs(lane.ctx, lane.pool, "acme/widgets", 500); err != nil || len(stored) != 30 {
					t.Fatalf("the jobs of run 500 = %d jobs, %v; want the 30 the lane delivered", len(stored), err)
				}
				if attempt := lane.deployedAttempt(500); attempt == nil || *attempt != 1 {
					t.Fatalf("the deploy of run 500 names attempt %v, want attempt 1", attempt)
				}
				if _, err := lane.client.JS().ConsumerInfo(bus.Stream, bus.DispatchJobDurable); !errors.Is(err, natsgo.ErrConsumerNotFound) {
					t.Errorf("%s with the CI lane on: %v, want no such durable: no job intake runs", bus.DispatchJobDurable, err)
				}
			} else {
				waitFor(t, func() bool { return github.listings.Load() >= 1 }, func() string {
					return "the job intake never listed run 500's jobs with the CI lane off: GitHub was asked " + github.calls()
				})
				info, err := lane.client.JS().ConsumerInfo(ciEventsStream, ciEventsDurable)
				if err != nil || info.Delivered.Consumer != 0 || info.NumPending != 31 {
					t.Errorf("the CI lane's durable with the lane off = %+v, %v; want its 31 deliveries pending and none delivered", info, err)
				}
			}

			stop()
			for i, client := range clients {
				if !client.Conn.IsClosed() {
					t.Errorf("the %s client is open after stop", names[i])
				}
			}
		})
	}
}

// TestTheRepairReadsAReRunOnlyWhereTheCILaneLostItsRunDelivery: run 900, created months before any
// window of the reconcile's listings, ended at attempt 1 and stands with that attempt's final
// listing. It is re-run, and attempt 2's completed workflow_run reaches GitHub's lane as the webhook
// listener publishes it. With the CI lane on, the GitHub intake reads nothing for it: it owes the
// run's read to the delivery reconcile's repair, due ciLaneReadGrace later, and a repair before then
// reads nothing. Where the CI lane withholds the same delivery, the repair once that time has passed
// reads the run once and lists its jobs once, and stores attempt 2 ended with its final listing. So
// it does for an envelope that names no attempt, as an older listener's does: the stored row, ended
// and proved at attempt 1, cannot say which attempt that envelope reported. Where the lane carries
// the delivery, the control, the CI intake stores attempt 2 and makes its one listing, and the
// repair settles the owe from the stored run and asks GitHub nothing.
// Negative control: a GitHub intake that acknowledges the envelope with nothing owed leaves the
// withheld re-run unread by the repair, at attempt 1.
func TestTheRepairReadsAReRunOnlyWhereTheCILaneLostItsRunDelivery(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// carried is whether the CI lane carries the re-run's workflow_run, and unnamed whether
		// GitHub's lane's envelope of it names no attempt.
		carried, unnamed bool
		// runReads and listings are what the repair asks GitHub once ciLaneReadGrace has passed.
		runReads, listings int64
	}{
		{name: "the CI lane withholds the re-run's workflow_run", runReads: 1, listings: 1},
		{name: "an envelope that names no attempt, withheld from the CI lane", unnamed: true, runReads: 1, listings: 1},
		{name: "the CI lane carries it, the control", carried: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			lane := newCILane(t)
			settings := seedDeliverySettings(t, lane.ctx, lane.pool)
			github := newCIGitHub(t)
			github.answerJobs(900, []map[string]any{ciJob(900, 1, "build", "success", nil), ciJob(900, 1, ciProductionJob, "success", nil)})
			startLaneIntakes(t, lane, github.newTestClient(), nil, WithCIEvents())
			awaitBoundDurable(t, lane.client)
			lane.deliver(testID(t), ciWorkflowRun, ciRunDelivery("completed", ciRun(900, 1, "completed", "success")))
			lane.drained()
			if attempt := lane.finalAttempt(900); attempt == nil || *attempt != 1 {
				t.Fatalf("control: run 900's first attempt stands with a final listing of attempt %v, want attempt 1", attempt)
			}

			rerun := ciRun(900, 2, "completed", "success")
			github.answerRun(900, rerun)
			github.answerJobs(900, []map[string]any{ciJob(900, 2, "build", "success", nil), ciJob(900, 2, ciProductionJob, "success", nil)})
			asked := func() (listings, runReads int64) { return github.listings.Load(), github.runReads.Load() }
			listings, runReads := asked()
			guid := testID(t)
			if row.carried {
				lane.deliver(guid, ciWorkflowRun, ciRunDelivery("completed", rerun))
			}
			published := rerun
			if row.unnamed {
				published = maps.Clone(rerun)
				delete(published, "run_attempt")
			}
			publishListenerEnvelope(t, lane.client, ciWorkflowRun, guid, ciRunDelivery("completed", published))
			awaitAcknowledged(t, lane.client)
			lane.drained()
			laneListings := int64(0)
			if row.carried {
				laneListings = 1
			}
			if got, reads := github.listings.Load()-listings, github.runReads.Load()-runReads; got != laneListings || reads != 0 {
				t.Fatalf("the re-run's delivery made %d listings and %d run reads before any repair, want %d and none (%s)", got, reads, laneListings, github.calls())
			}

			repair := NewReconcile(lane.pool, github.newTestClient(), events.NewBroker(), NewAttributor())
			listings, runReads = asked()
			repair.repairOwedReads(lane.ctx, settings, time.Now())
			if got, reads := github.listings.Load()-listings, github.runReads.Load()-runReads; got != 0 || reads != 0 {
				t.Fatalf("a repair before ciLaneReadGrace passed made %d listings and %d run reads, want none (%s)", got, reads, github.calls())
			}
			repair.repairOwedReads(lane.ctx, settings, time.Now().Add(ciLaneReadGrace))
			if got, reads := github.listings.Load()-listings, github.runReads.Load()-runReads; got != row.listings || reads != row.runReads {
				t.Fatalf("the repair once ciLaneReadGrace passed made %d listings and %d run reads, want %d and %d (%s)",
					got, reads, row.listings, row.runReads, github.calls())
			}
			if run := lane.run(900); run.RunAttempt == nil || *run.RunAttempt != 2 || run.CompletedAt == nil {
				t.Fatalf("run 900 = %+v, want its re-run's attempt 2 ended", run)
			}
			if attempt := lane.finalAttempt(900); attempt == nil || *attempt != 2 {
				t.Fatalf("the final listing of run 900 is of attempt %v, want attempt 2", attempt)
			}
			if owes := count(t, lane.ctx, lane.pool, `select count(*) from delivery_reads_owed where repo = 'acme/widgets' and number = 900`); owes != 0 {
				t.Fatalf("run 900's read is owed %d times after the repair, want none", owes)
			}
		})
	}
}

// TestTheRepairListsTheJobsOfAnEndedRunBesideALaneOweOfItsStart: with the CI lane on, run 910's
// attempt 1 is stored running from the lane. A job of attempt 2 comes before that attempt's
// workflow_run, and the read of the run that brings attempt 2 finds it already ended, while GitHub
// fails the listing of its jobs: attempt 2 is stored ended with no final listing, and its read stays
// owed for the start alone. GitHub's lane then brings attempt 2's in_progress envelope, whose `lane`
// owe of that start the row takes. The repair, once GitHub lists the jobs, reads the run and lists
// them, records the final listing of attempt 2 and ends the owe.
// Negative control: a repair that settles an owe of a run's start with no final listing, whatever the
// stored run holds, deletes the row unread, and attempt 2's jobs are never listed.
func TestTheRepairListsTheJobsOfAnEndedRunBesideALaneOweOfItsStart(t *testing.T) {
	t.Parallel()
	lane := newCILane(t)
	settings := seedDeliverySettings(t, lane.ctx, lane.pool)
	github := newCIGitHub(t)
	github.answerRun(910, ciRun(910, 2, "completed", "success"))
	github.answerJobs(910, []map[string]any{ciJob(910, 2, "build", "success", nil), ciJob(910, 2, ciProductionJob, "success", nil)})
	github.listingsFail.Store(true)
	startLaneIntakes(t, lane, github.newTestClient(), nil, WithCIEvents())
	awaitBoundDurable(t, lane.client)
	lane.deliver(testID(t), ciWorkflowRun, ciRunDelivery("in_progress", ciRun(910, 1, "in_progress", nil)))
	lane.deliver(testID(t), ciWorkflowJob, ciJobDelivery(ciJob(910, 2, "build", "success", nil)))
	lane.drained()
	repair := NewReconcile(lane.pool, github.newTestClient(), events.NewBroker(), NewAttributor())
	repair.repairOwedReads(lane.ctx, settings, time.Now().Add(ciLaneReadGrace))
	publishListenerEnvelope(t, lane.client, ciWorkflowRun, testID(t), ciRunDelivery("in_progress", ciRun(910, 2, "in_progress", nil)))
	awaitAcknowledged(t, lane.client)
	const owedStart = `select count(*) from delivery_reads_owed where repo = 'acme/widgets' and subject = 'run' and number = 910
		and run_attempt = 2 and not completed and reason = 'lane'`
	if run, final, owes := lane.run(910), lane.finalAttempt(910), count(t, lane.ctx, lane.pool, owedStart); run.RunAttempt == nil || *run.RunAttempt != 2 ||
		run.CompletedAt == nil || final != nil || owes != 1 {
		t.Fatalf("control: run 910 = %+v with a final listing of attempt %v and %d `lane` owes of attempt 2's start, want it ended at attempt 2 with no final listing beside one owe",
			run, final, owes)
	}

	github.listingsFail.Store(false)
	listings := github.listings.Load()
	repair.repairOwedReads(lane.ctx, settings, time.Now().Add(owedReadBackoffLimit))
	if got := github.listings.Load() - listings; got != 1 {
		t.Errorf("the repair listed run 910's jobs %d times, want once: the owe of a start was settled beside an ended run with no final listing (%s)", got, github.calls())
	}
	if attempt := lane.finalAttempt(910); attempt == nil || *attempt != 2 {
		t.Errorf("the final listing of run 910 is of attempt %v, want attempt 2", attempt)
	}
	if job := lane.job(910, ciProductionJob); job.Conclusion == nil || *job.Conclusion != DeliveryJobConclusionSuccess {
		t.Errorf("run 910's production job = %+v, want attempt 2's success", job)
	}
	if owes := count(t, lane.ctx, lane.pool, `select count(*) from delivery_reads_owed where repo = 'acme/widgets' and number = 910`); owes != 0 {
		t.Errorf("run 910's read is owed %d times after the repair listed its jobs, want none", owes)
	}
}

// TestWithTheCILaneOnTheGitHubIntakeStillReadsCIResultsAndHintsMergeGroupRuns: the CI lane takes
// from the GitHub intake the deploy repository's deploy and PR-checks runs alone. With it on, the
// GitHub intake still hands a completed CI-results run of the deploy repository to its reader,
// which records the run's results, and records a merge group's run of the cancel's workflow as a
// hint of its asking run (recordMergeGroupRunHint), each before it acknowledges the envelope.
func TestWithTheCILaneOnTheGitHubIntakeStillReadsCIResultsAndHintsMergeGroupRuns(t *testing.T) {
	t.Parallel()
	lane := newCILane(t)
	seedDeliverySettings(t, lane.ctx, lane.pool)
	seedProjectRepository(t, lane.ctx, lane.pool, ciResultsProject, "CI results", deliveryRepo)
	github := newCIResultsGitHub(t)
	startLaneIntakes(t, lane, github.client, cancelTestEntries, WithCIEvents())
	awaitBoundDurable(t, lane.client)

	publishGitHubEnvelope(t, lane.client, ciResultsSubject(contracts.CIResultsPushPath, "completed"),
		ciResultsEnvelope(t, deliveryRepo, contracts.CIResultsPushPath, "completed", "1"))
	branch := strings.TrimPrefix(cancel.QueueRefPrefix, "refs/heads/") + "main/pr-7-h1"
	publishListenerEnvelope(t, lane.client, ciWorkflowRun, testID(t), map[string]any{
		"action": "requested", "repository": ciRepository(), "workflow_run": map[string]any{
			"id": 4101, "name": "CI", "path": ".github/workflows/ci.yaml", "event": "merge_group", "head_branch": branch,
			"head_sha": "h1", "status": "queued", "run_attempt": 1, "pull_requests": []any{},
		},
	})
	awaitAcknowledged(t, lane.client)

	if stored, found := storedReadOf(t, lane.pool, deliveryRepo); !found || stored.Outcome != specresults.ReadRecorded || stored.Results != 2 {
		t.Errorf("the read of CI-results run %d = %+v, %t; want recorded with its 2 results", ciResultsRunID, stored, found)
	}
	var hinted []int64
	if err := lane.pool.QueryRow(lane.ctx, `select coalesce(array_agg(run_id order by run_id), '{}') from merge_group_cancel_run_hints`).Scan(&hinted); err != nil {
		t.Fatalf("read the merge-group cancel's run hints: %v", err)
	}
	if !slices.Equal(hinted, []int64{4101}) {
		t.Errorf("the merge-group cancel's run hints = %v, want run 4101", hinted)
	}
}
