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

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

func TestSignedLaunchRecoveryContinuesPastAnUnreadablePull(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	if _, err := pool.Exec(ctx, `insert into pull_request_heads
		(repo, number, state, head_sha, head_ref, base_ref, event_at, pull_repository_id, pull_request_id)
		select 'acme/widgets', n, 'open', repeat('a', 40), 'work', 'main', now(), 42, 4200 + n
		from generate_series(1, 4) n`); err != nil {
		t.Fatal(err)
	}
	in := Intake{pool: pool, heldDurable: heldDurable{tuning: tuningFor(t)}}
	cursor := signedLaunchCursor{recent: time.Now().Add(-time.Hour)}
	pass, loseHold := context.WithCancel(ctx)
	defer loseHold()
	var visited []int
	err := in.recoverSignedLaunchHeads(pass, &cursor, func(row context.Context, head PullRequestHead) error {
		visited = append(visited, head.Number)
		if deadline, ok := row.Deadline(); !ok || time.Until(deadline) > signedLaunchRecoveryRead {
			t.Errorf("pull #%d's recovery has deadline %s, want at most %s", head.Number, deadline, signedLaunchRecoveryRead)
		}
		switch head.Number {
		case 2:
			return context.DeadlineExceeded
		case 3:
			loseHold()
			return row.Err()
		default:
			return nil
		}
	})
	if !errors.Is(err, context.Canceled) || !slices.Equal(visited, []int{1, 2, 3}) {
		t.Fatalf("the first hold visited %v and returned %v, want [1 2 3] and cancellation", visited, err)
	}
	visited = nil
	err = in.recoverSignedLaunchHeads(ctx, &cursor, func(_ context.Context, head PullRequestHead) error {
		visited = append(visited, head.Number)
		return nil
	})
	if err != nil || !slices.Equal(visited, []int{3, 4}) {
		t.Fatalf("the next hold visited %v and returned %v, want [3 4] and success", visited, err)
	}
}

// If this test fails because it is brittle, delete it.
func TestTheStartedIntakeKeepsItsSubscription(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	natsURL := testnats.URL(t)
	publisher := intakeTestClient(t)

	runCtx, cancel := context.WithCancel(ctx)
	var client *envoybustest.Client
	stop, err := startIntakes(runCtx, tuningFor(t), IntakeDeps{
		Connect: func(name string) (*envoybustest.Client, error) {
			if client != nil {
				return nil, fmt.Errorf("the intakes opened a second connection, %s", name)
			}
			var err error
			client, err = envoybustest.Connect([]string{natsURL}, envoybustest.WithName(name))
			return client, err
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
	awaitBoundDurable(t, publisher)

	requireSubscription := func(when string) {
		t.Helper()
		if err := client.Connection().FlushWithContext(testnats.Context(t)); err != nil {
			t.Fatalf("flush the intake's client: %v", err)
		}
		info, err := publisher.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
		if err != nil {
			t.Fatalf("read the delivery durable %s: %v", when, err)
		}
		subject := info.Config.DeliverSubject
		if subs := testnats.Subscriptions(t, publisher.Conn, subject); len(subs) != 1 {
			t.Fatalf("the delivery durable has %d subscribers on %q %s, want 1: %v", len(subs), subject, when, subs)
		}
	}
	requireSubscription("once the intake had bound")

	publishPullRequestEnvelope(t, publisher, "acme", "widgets", 7, map[string]string{
		"kind": "pr", "action": "opened", "repo": "acme/widgets", "number": "7", "author": "octocat",
	})
	waitFor(t, func() bool {
		settings, err := GetSettings(ctx, pool)
		return err == nil && settings.LastEventAt != nil
	}, func() string { return "the intake never handled the pull request published to it" })
	awaitAcknowledged(t, publisher)
	requireSubscription("after its message was handled")

	cancel()
	testwait.Returns(t, "the intakes' stop to return once ctx ended", stop)
	if !client.Conn.IsClosed() {
		t.Error("the intake's client is open after stop")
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
	stopClock.AwaitArmedAt(t, "the intake's stop deadline, armed as ctx ended", stopDeadline)
	stopClock.Advance(tuning.stopBudget)
	testwait.Receive(t, "the intakes' stop to return once the fake clock reached its stop deadline", stopped)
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

func TestIntakesWithoutAReaderStartPullRequestsAndTheCIRecordWatch(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	var connected []string
	connect := func(name string) (*envoybustest.Client, error) {
		connected = append(connected, name)
		if name != ciRecordWatchConnectionName && name != pullIntakeConnectionName {
			return nil, fmt.Errorf("unexpected intake connection %q", name)
		}
		return envoybustest.Connect([]string{testnats.URL(t)}, envoybustest.WithName(name))
	}
	publisher := intakeTestClient(t)
	leases := deliveryTestIntakeLeases(t, pool)
	held := func() string {
		t.Helper()
		rows, err := pool.Query(ctx, `select name from duty_holds where expires_at > now() order by name collate "C"`)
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

	t.Run("a missing lease is refused before connecting", func(t *testing.T) {
		var refusedConnects []string
		stop, err := StartIntakes(ctx, IntakeDeps{
			Connect: func(name string) (*envoybustest.Client, error) {
				refusedConnects = append(refusedConnects, name)
				return nil, errors.New("connected")
			},
			Pool: pool, Broker: events.NewBroker(), Attributor: NewAttributor(),
		})
		requireIntakesRefused(t, stop, err, refusedConnects, "the CI record watch and pull request intake need Leases (the delivery durable's)")
	})

	js := publisher.JS()
	stream := testnatsstream.NotificationsStream
	shared := deliveryConsumerConfig(tuningFor(t))
	if _, err := js.AddConsumer(stream, &shared); err != nil {
		t.Fatal(err)
	}
	if _, err := js.Publish("notifications.github.acme.widgets.workflow.build.completed", []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the workflow event to reach the shared durable's backlog", func() (string, bool) {
		info, err := js.ConsumerInfo(stream, shared.Durable)
		return fmt.Sprintf("consumer = %+v, error = %v", info, err), err == nil && info.NumPending == 1
	})

	watchCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	logs := captureIntakeLogs(t)
	capHeadWriteDeliveriesAt(t, 1)
	stop, err = startIntakes(watchCtx, tuningFor(t), IntakeDeps{Connect: connect, Pool: pool, Leases: leases, Broker: events.NewBroker(), Attributor: NewAttributor()})
	if err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the CI record watch and pull request durable to take their holds", func() (string, bool) {
		holds := held()
		return holds, holds == intakeHoldName(bus.DispatchPullRequestDurable)+","+ciRecordWatchHoldName
	})
	if !slices.Equal(connected, []string{ciRecordWatchConnectionName, pullIntakeConnectionName}) {
		t.Errorf("without a GitHub reader: connections %v, want the CI record watch and pull request intake", connected)
	}

	if _, err := pool.Exec(ctx, `alter table pull_request_heads add constraint reject_pull_write check (number <> 91) not valid`); err != nil {
		t.Fatal(err)
	}
	seq := publishPullRequestEnvelope(t, publisher, "acme", "tools", 91, mergeEnvelope(91, watchH1))
	testwait.Until(t, "the pull intake to acknowledge the exhausted write", func() (string, bool) {
		info, err := js.ConsumerInfo(stream, bus.DispatchPullRequestDurable)
		return fmt.Sprintf("consumer = %+v, error = %v", info, err), err == nil && info.AckFloor.Stream >= seq
	})
	var owed int
	if err := pool.QueryRow(ctx, `select count(*) from delivery_owed_envelopes`).Scan(&owed); err != nil || owed != 1 {
		t.Fatalf("an exhausted pull intake write left %d owed deliveries, want one, err = %v", owed, err)
	}
	if !slices.ContainsFunc(logs(), func(line map[string]any) bool {
		return line["level"] == "INFO" && line["msg"] == eventSavedLine &&
			strings.Contains(fmt.Sprint(line["error"]), "reject_pull_write")
	}) {
		t.Error("the exhausted pull intake write did not log the saved envelope")
	}
	if _, err := pool.Exec(ctx, `alter table pull_request_heads drop constraint reject_pull_write`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		insert into applied_deliveries (delivery_id, effect, applied_at)
		values ('old-pull-event', $1, now() - interval '8 days'),
		       ('old-reader-head', $2, now() - interval '8 days')
	`, effectPullRequestEvent, effectPullRequestHead); err != nil {
		t.Fatal(err)
	}
	NewReconcile(pool, nil, events.NewBroker(), NewAttributor()).ReplayPullRequestsWithoutReader(true).runOnce(ctx)
	if heads := count(t, ctx, pool, `select count(*) from pull_request_heads where number = 91 and state = 'merged'`); heads != 1 {
		t.Fatalf("the pass without a reader recovered %d merged pull request heads, want one", heads)
	}
	if err := pool.QueryRow(ctx, `select count(*) from delivery_owed_envelopes`).Scan(&owed); err != nil || owed != 1 {
		t.Fatalf("the recovered head left %d owed deliveries, want one for the reader, err = %v", owed, err)
	}
	if got := count(t, ctx, pool, `select count(*) from applied_deliveries where delivery_id = 'old-pull-event'`); got != 0 {
		t.Errorf("the pass without a reader left %d expired pull event effects, want none", got)
	}
	if got := count(t, ctx, pool, `select count(*) from applied_deliveries where delivery_id = 'old-reader-head'`); got != 1 {
		t.Errorf("the pass without a reader left %d reader head effects, want one", got)
	}
	cancel()
	testwait.Returns(t, "the stop of the CI record watch and pull request intake", stop)
	if holds := held(); holds != "" {
		t.Errorf("holds after stopping the watch = %q, want none", holds)
	}
	info, err := js.ConsumerInfo(stream, shared.Durable)
	if err != nil || info.PushBound || info.NumPending != 2 || info.Delivered.Consumer != 0 {
		t.Errorf("without a GitHub reader the shared durable = %+v, %v; want an unbound durable with both events pending", info, err)
	}
	if _, err := js.ConsumerInfo(stream, consumernames.DispatchJobDurable); !errors.Is(err, natsgo.ErrConsumerNotFound) {
		t.Errorf("job durable without a GitHub reader: %v, want no such durable", err)
	}
}

func TestAnIntakeWhoseConnectFailsStartsNothing(t *testing.T) {
	t.Parallel()
	pool, _ := deliveryTestPool(t)
	publisher := intakeTestClient(t)
	refused := errors.New("refused")
	_, err := StartIntakes(t.Context(), IntakeDeps{
		Connect:    func(string) (*envoybustest.Client, error) { return nil, refused },
		Pool:       pool,
		Leases:     deliveryTestIntakeLeases(t, pool),
		GitHub:     newFakeGitHub(t).newTestClient(),
		Broker:     events.NewBroker(),
		Attributor: NewAttributor(),
	})
	if !errors.Is(err, refused) {
		t.Fatalf("start the intakes = %v, want the connect error", err)
	}
	if _, err := publisher.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable); !errors.Is(err, natsgo.ErrConsumerNotFound) {
		t.Errorf("the delivery durable after a failed start: %v, want no such durable", err)
	}

	t.Run("a dependency the intakes need is refused before they connect", func(t *testing.T) {
		var connected []string
		stop, err := StartIntakes(t.Context(), IntakeDeps{
			Connect: func(name string) (*envoybustest.Client, error) {
				connected = append(connected, name)
				return nil, errors.New("connected")
			},
			GitHub: newFakeGitHub(t).newTestClient(),
		})
		requireIntakesRefused(t, stop, err, connected, "the intakes need Pool, Leases (the delivery durable's), Broker, Attributor")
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

	const otherDurable = "another-intake"
	other := newHeldDurable(tuningFor(t), shared, leases, func(*intakeTuning) natsgo.ConsumerConfig {
		return natsgo.ConsumerConfig{
			Durable: otherDurable, DeliverSubject: natsgo.NewInbox(), FilterSubject: "notifications.legion.>",
			DeliverPolicy: natsgo.DeliverNewPolicy, AckPolicy: natsgo.AckExplicitPolicy, Metadata: consumerGenerationMetadata(),
		}
	}, func(*natsgo.Msg) (string, *contracts.Envelope, bool) { return "", nil, true },
		func(d *intakeDelivery, m intakeMessage) { d.acknowledge(m.msg, eventline.AckAck) })
	otherCtx, stopOther := context.WithCancel(ctx)
	otherDone := make(chan struct{})
	go func() {
		defer close(otherDone)
		other.run(otherCtx)
	}()
	t.Cleanup(func() {
		stopOther()
		testwait.Receive(t, "the other intake's run to return once its context ended", otherDone)
	})
	waitFor(t, func() bool { return pushBound(otherDurable) }, func() string {
		return "the other intake never bound its durable"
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
		return fmt.Sprintf("the delivery intake's bind on the other intake's client was not refused with %q; %s=%t %s=%t",
			envoybustest.ErrSubscriptionHeld, otherDurable, pushBound(otherDurable), consumernames.DispatchDeliveryDurable, pushBound(consumernames.DispatchDeliveryDurable))
	})
	if refusal["level"] != "ERROR" {
		t.Fatalf("the refused bind was logged at %v, want ERROR: %v", refusal["level"], refusal)
	}
	conn := shared.Connection()
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the shared client after the refused bind: %v", err)
	}
	held, err := shared.JS().ConsumerInfo(testnatsstream.NotificationsStream, otherDurable)
	if err != nil {
		t.Fatalf("read the other intake's durable after the refused bind: %v", err)
	}
	if subs := testnats.Subscriptions(t, conn, held.Config.DeliverSubject); len(subs) != 1 {
		t.Fatalf("the other intake's durable has %d subscribers after the refused bind, want 1: %v", len(subs), subs)
	}
	delivery, err := shared.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
	switch {
	case errors.Is(err, natsgo.ErrConsumerNotFound):
	case err != nil:
		t.Fatalf("read the delivery intake's durable after the refused bind: %v", err)
	default:
		if subject := delivery.Config.DeliverSubject; subject != "" {
			if subs := testnats.Subscriptions(t, conn, subject); len(subs) != 0 {
				t.Fatalf("the delivery intake's durable is bound on a client that holds the other intake's: %v", subs)
			}
		}
	}
}
