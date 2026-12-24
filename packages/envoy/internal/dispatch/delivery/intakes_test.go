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

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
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
	var clients []*bus.Client
	stop, err := startIntakes(runCtx, tuning, func(name string) (*bus.Client, error) {
		names = append(names, name)
		client, err := bus.Connect([]string{natsURL}, bus.WithName(name))
		if err == nil {
			clients = append(clients, client)
		}
		return client, err
	}, pool, deliveryTestIntakeLeases(t, pool), fake.newTestClient(), events.NewBroker(), nil, nil, NewAttributor(), nil, nil, nil)
	if err != nil {
		cancel()
		t.Fatalf("start the intakes: %v", err)
	}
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
		info, err := publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchJobDurable)
		return err == nil && info.NumPending == 0 && info.NumAckPending == 0 && info.Delivered.Consumer > 0
	}, func() string {
		return fmt.Sprintf("%s holds messages its intake never acknowledged: %s", bus.DispatchJobDurable, consumers())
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
	stop, err := StartIntakes(runCtx, func(name string) (*bus.Client, error) {
		return bus.Connect([]string{natsURL}, bus.WithName(name))
	}, pool, deliveryTestIntakeLeases(t, pool), newFakeGitHub(t).newTestClient(), events.NewBroker(), nil, nil, NewAttributor(), nil, nil, nil)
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

func TestAMessageInItsHandlerAtShutdownIsAcknowledged(t *testing.T) {
	t.Parallel()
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
		w.WriteHeader(http.StatusNotFound)
	})
	github := fake.newHoldingClient()
	release := sync.OnceFunc(func() { close(held) })
	t.Cleanup(release)

	runCtx, cancel := context.WithCancel(ctx)
	stop, err := startIntakes(runCtx, tuningFor(t), func(string) (*bus.Client, error) {
		return bus.Connect([]string{natsURL}, bus.WithLogger(logger))
	}, pool, deliveryTestIntakeLeases(t, pool), github, events.NewBroker(), nil, nil, NewAttributor(), nil, nil, nil)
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
	waitFor(t, func() bool {
		info, err := publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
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
	stop, err := startIntakes(runCtx, tuning, func(string) (*bus.Client, error) {
		return bus.Connect([]string{natsURL})
	}, pool, deliveryTestIntakeLeases(t, pool), github, events.NewBroker(), nil, nil, NewAttributor(), nil, nil, nil)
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

func TestIntakesWithoutTheAppConnectNothing(t *testing.T) {
	t.Parallel()
	r := newRecordWatchRig(t, testnats.URL(t))
	pool, ctx := r.pool, r.ctx
	refuse := func(string) (*bus.Client, error) {
		t.Error("connected a client for intakes that have no GitHub App and no pool")
		return nil, errors.New("no connection here")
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
	for _, start := range []struct {
		what    string
		connect func(string) (*bus.Client, error)
		pool    *store.Pool
	}{
		{"intakes with no GitHub App and no connect", nil, pool},
		{"intakes with no GitHub App and no pool", refuse, nil},
	} {
		stop, err := StartIntakes(ctx, start.connect, start.pool, leases, nil, events.NewBroker(), nil, nil, NewAttributor(), nil, nil, nil)
		if err != nil {
			t.Fatalf("start %s: %v", start.what, err)
		}
		if holds := held(); holds != "" {
			t.Errorf("the holds %q are held once StartIntakes of %s returned, want none", holds, start.what)
		}
		testwait.Returns(t, "the stop of "+start.what+" to return", stop)
	}

	r.openBucket()
	var names []string
	var clients []*bus.Client
	runCtx, cancel := context.WithCancel(ctx)
	stop, err := startIntakes(runCtx, tuningFor(t), func(name string) (*bus.Client, error) {
		names = append(names, name)
		client, err := bus.Connect([]string{r.url}, bus.WithName(name))
		if err == nil {
			clients = append(clients, client)
		}
		return client, err
	}, pool, leases, nil, events.NewBroker(), nil, nil, NewAttributor(), nil, nil, nil)
	if err != nil {
		cancel()
		t.Fatalf("start the intakes with no GitHub App: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		testwait.Returns(t, "the CI record watch's stop to return", stop)
	})
	if want := []string{ciRecordWatchConnectionName}; !slices.Equal(names, want) {
		t.Fatalf("the app-less process connected as %q, want only %q", names, want)
	}
	r.awaitAttaches(1)
	if holds := held(); holds != ciRecordWatchHoldName {
		t.Fatalf("the app-less process holds %q, want only the CI record watch's hold", holds)
	}
	r.row("a CI record write with no GitHub App", true, func() {
		r.record(watchedPull, watchH1, "job-a", 901, "completed", "success")
	})
	for _, durable := range []string{bus.DispatchDeliveryDurable, bus.DispatchJobDurable} {
		if _, err := publisher.JS().ConsumerInfo(bus.Stream, durable); !errors.Is(err, natsgo.ErrConsumerNotFound) {
			t.Errorf("%s with no GitHub App: %v, want no such durable", durable, err)
		}
	}
	cancel()
	testwait.Returns(t, "the CI record watch's stop to return after cancellation", stop)
	if !clients[0].Conn.IsClosed() {
		t.Error("the CI record watch's client is open after stop")
	}
	var remains bool
	if err := pool.QueryRow(ctx, `select exists (select 1 from duty_holds where name = $1)`, ciRecordWatchHoldName).Scan(&remains); err != nil {
		t.Fatalf("read the CI record watch's hold after stop: %v", err)
	}
	if remains {
		t.Error("the CI record watch's hold row remains after stop")
	}
}

func TestIntakesWhoseSecondConnectFailsStartNeither(t *testing.T) {
	t.Parallel()
	pool, _ := deliveryTestPool(t)
	publisher := intakeTestClient(t)
	natsURL := testnats.URL(t)
	var first *bus.Client
	refused := errors.New("refused")
	_, err := StartIntakes(t.Context(), func(string) (*bus.Client, error) {
		if first != nil {
			return nil, refused
		}
		var err error
		first, err = bus.Connect([]string{natsURL})
		return first, err
	}, pool, deliveryTestIntakeLeases(t, pool), newFakeGitHub(t).newTestClient(), events.NewBroker(), nil, nil, NewAttributor(), nil, nil, nil)
	if !errors.Is(err, refused) {
		t.Fatalf("start the intakes = %v, want the job intake's connect error", err)
	}
	if first == nil || !first.Conn.IsClosed() {
		t.Fatal("the intake's client was left open when the job intake's connect failed")
	}
	for _, durable := range []string{bus.DispatchDeliveryDurable, bus.DispatchJobDurable} {
		if _, err := publisher.JS().ConsumerInfo(bus.Stream, durable); !errors.Is(err, natsgo.ErrConsumerNotFound) {
			t.Errorf("%s after a failed start: %v, want no such durable", durable, err)
		}
	}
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
	holdClock.Set(start.Add(takeOverFinishWithin))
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
