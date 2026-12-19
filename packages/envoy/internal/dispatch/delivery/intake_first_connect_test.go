package delivery

import (
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

// firstConnectNumber is the pull request the row below publishes once the first-connect callback
// has landed. The number is this file's own, so the row's fetch count is its own message's.
const firstConnectNumber = 7

// givingUpLines are the lines heldDurable writes when it stops delivering from a durable it
// bound: a lost hold (run) and a durable that no longer delivers to it (check).
var givingUpLines = []string{intakeHoldLost, durableDeliversElsewhere}

// An intake whose client connects in the background keeps the durable it bound when the client's
// first-connect callback lands inside that bind. nats.go reports the connection CONNECTED as soon
// as its handshake ends, and runs ConnectedCB later, on its own callback goroutine; the bus's
// callback (connectInBackground, onConnect) then reports a connection event (ConnectionChanged).
// So an intake can see a live connection, bind its durable on it, and only then hear that the
// connection it bound on has connected. That event is the connection the binding was made on, not
// a new one, and the holder goes on delivering.
//
// The row makes that order happen on every run. The bus holds the first-connect callback
// (bus.HoldFirstConnectForTest); the intake starts while its client is CONNECTED and still waiting
// for the callback; the take-over's boundHook, which runs after the bind subscribed and created the
// durable, opens the gate and holds the take-over until the row has seen the callback run. The
// intake's run loop ticks on its hold clock (heldDurable.holdClock), a fake the row moves: through
// two bind ticks and then the loop's first check of the durable (intakeHoldRenew into its run),
// with the hold's first renewal beside it. After them the durable still delivers to the subject
// this intake bound, the hold is still this intake's and was renewed by the move, no line says it
// stopped delivering, and a message published after the callback is handled by it.
func TestAHolderKeepsTheDurableThroughAFirstConnectCallbackThatLandsInsideItsBind(t *testing.T) {
	// Not parallel: bus.HoldFirstConnectForTest holds every background client's first connect in
	// the process. The row orders the intake's bind against its client's own "envoy nats connected"
	// line, so both take the test's logger.
	logs, logger := captureTestLogs(t)
	_, uri := testnats.Start(t)
	// Provision before the intake's first-connect callback is held. The observer reads the
	// durable and publishes for the row.
	bustest.ProvisionStream(t, []string{uri}, testnatsstream.Settings{})
	observer := reconnectTestClient(t, uri)

	gate := make(chan struct{})
	t.Cleanup(bus.HoldFirstConnectForTest(gate))
	// The intake's client connects in the background, as every NATS client of envoy-dispatch does
	// (cmd/dispatch serverBus).
	client, err := bus.Connect([]string{uri}, bus.WithConnectInBackground(), bus.WithLogger(logger))
	if err != nil {
		t.Fatalf("connect the intake's client in the background: %v", err)
	}
	t.Cleanup(func() { bustest.Close(t, client) })
	openGate := sync.OnceFunc(func() { close(gate) })
	// After the client's Close in registration, so it runs first: a row that fails before the
	// bind does not leave the callback held.
	t.Cleanup(openGate)
	// The client's connected flag is moved only by the connection's own callbacks
	// (bus.Client.Connected, noteConnection), and nats.go runs ConnectedCB asynchronously after
	// Connect returns, so the connection reads connected only once that callback has run; the held
	// gate sits after it, so the flag rises while onConnect is held.
	testwait.Until(t, "the intake's client to read connected while its first-connect callback is held", func() (string, bool) {
		return fmt.Sprintf("connected = %t, awaiting its first-connect callback = %t", client.Connected(), client.AwaitingConnectionForTest()), client.Connected()
	})
	if !client.AwaitingConnectionForTest() {
		t.Fatalf("the intake's client reports connected and awaiting its first-connect callback = false before the intake starts, want true: the row needs a connection nats.go reports CONNECTED whose callback has not run")
	}

	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	fetches, github := countingGitHub(t)
	tuning := tuningFor(t)
	// The hold's row lasts a day on the database's clock (dayLongHoldRows), so its first renewal finds
	// it live however much wall time a loaded machine puts between the take and the move to it.
	intake := newIntake(tuning, client, pool, dayLongHoldRows{deliveryTestLeases(t, pool)}, github, events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
	// The run loop's tries, its checks of the durable and the hold's renewals and loss run on the
	// hold's clock, a fake the row moves; it stands where the run began until then, so every one of
	// them is armed relative to that moment.
	ticks := fakeIntakeClock()
	start := ticks.Now()
	intake.holdClock = ticks
	checked := make(chan struct{}, 1)
	check := func() {
		select {
		case checked <- struct{}{}:
		default:
		}
	}
	tuning.checked.Store(&check)
	// The first bind's subject, sent from the run loop: boundHook runs there after the take-over
	// set the subject, so it reads it there. Only the first bind is the row's, and only it waits
	// for the row to have seen the callback run.
	bound := make(chan string, 1)
	landed := make(chan struct{})
	letBindReturn := sync.OnceFunc(func() { close(landed) })
	var firstBind sync.Once
	intake.boundHook = func() {
		firstBind.Do(func() {
			openGate()
			bound <- intake.subject
			<-landed
		})
	}
	runIntake(t, intake)
	// After runIntake in registration, so it runs before the intake's stop: a row that fails
	// before the callback lands does not leave the take-over held.
	t.Cleanup(letBindReturn)

	firstSubject := testwait.Receive(t, "the intake to bind its durable", bound)
	waitFor(t, func() bool { return !client.AwaitingConnectionForTest() }, func() string {
		return fmt.Sprintf("the first-connect callback has not run since the gate opened inside the bind; the messages logged were %q", loggedMessages(logs()))
	})
	letBindReturn()
	boundAt, boundLogged := loggedAt(logs(), "dispatch delivery: NATS consumer bound")
	// The client hands its "envoy nats connected" line to its connection's writer, which writes it
	// on a goroutine of its own once the first-connect callback has handed it over.
	connectedAt := testwait.Until(t, `the client's "envoy nats connected" line`, func() (time.Time, bool) {
		return loggedAt(logs(), "envoy nats connected")
	})
	if !boundLogged || connectedAt.Before(boundAt) {
		t.Fatalf("bound logged at %s (%t), the client's connection at %s; want the connection logged after the bind",
			boundAt.Format(time.RFC3339Nano), boundLogged, connectedAt.Format(time.RFC3339Nano))
	}
	t.Logf("bound at %s, the client's first-connect callback logged at %s, %s later",
		boundAt.Format(time.RFC3339Nano), connectedAt.Format(time.RFC3339Nano), connectedAt.Sub(boundAt))
	// keptTheDurable fails the row on any line saying the intake stopped delivering, naming how
	// long after the bind it was logged.
	keptTheDurable := func(when string) {
		t.Helper()
		for _, record := range logs() {
			message, _ := record["msg"].(string)
			if !slices.Contains(givingUpLines, message) {
				continue
			}
			stamp, _ := record["time"].(string)
			at, _ := time.Parse(time.RFC3339Nano, stamp)
			t.Fatalf("%s the intake had logged %q at %s, %s after it logged the bind at %s; want it to keep the durable through a first-connect callback that landed inside its bind",
				when, message, stamp, at.Sub(boundAt), boundAt.Format(time.RFC3339Nano))
		}
	}

	// A moment of the database's clock before the moves, which the hold's renewal the last of them
	// brings must stamp the expiry holdRowDay past (dayLongHoldRows), as the take stamped it before.
	var renewing time.Time
	if err := pool.QueryRow(ctx, "select clock_timestamp()").Scan(&renewing); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	// Two bind ticks. The loop arms each tick only once it has handled the one before (clock.Ticker),
	// so the tick after each move is armed once the loop has handled the tick the move fired: an
	// intake that delivers tries nothing at a bind tick (heldDurable.run).
	for tick := 1; tick <= 2; tick++ {
		ticks.Advance(durableBindInterval)
		next := start.Add(time.Duration(tick+1) * durableBindInterval)
		ticks.AwaitArmedAt(t, fmt.Sprintf("the run loop's bind tick after its tick %d after the callback", tick), next)
	}
	// The loop's first check of the durable and the hold's first renewal, both intakeHoldRenew into
	// the run, once both are armed.
	ticks.AwaitArmedCountAt(t, "the run loop's first check of the durable and the hold's first renewal", start.Add(intakeHoldRenew), 2)
	ticks.Advance(intakeHoldRenew - 2*durableBindInterval)
	testwait.Receive(t, "the run loop's first check of the durable after the callback", checked)
	keptTheDurable("once the run loop had made two bind ticks and checked the durable after the callback")

	info := deliveryConsumerInfo(t, observer)
	if !info.PushBound || info.Config.DeliverSubject != firstSubject {
		t.Fatalf("once the run loop had checked it after the callback the durable is push-bound = %t on %q, want bound on %q, the subject this intake bound; the messages logged were %q",
			info.PushBound, info.Config.DeliverSubject, firstSubject, loggedMessages(logs()))
	}
	type holdRead struct {
		holder, token string
		renewed       bool
	}
	hold := testwait.Until(t, "the durable's hold to be renewed by the move, after "+renewing.Format(time.RFC3339Nano), func() (holdRead, bool) {
		var read holdRead
		if err := pool.QueryRow(ctx, "select holder::text, token, expires_at - make_interval(secs => $2) >= $3 from duty_holds where name = $1",
			intakeHoldName(bus.DispatchDeliveryDurable), holdRowDay.Seconds(), renewing).Scan(&read.holder, &read.token, &read.renewed); err != nil {
			t.Fatalf("read the durable's hold: %v", err)
		}
		return read, read.renewed
	})
	if hold.holder != intake.holder.String() || parseIntakeHoldToken(hold.token).subject != firstSubject {
		t.Fatalf("the durable's hold names holder %s, renewed by the move, token %q; want this intake's %s, recording %q",
			hold.holder, hold.token, intake.holder, firstSubject)
	}

	publishPullRequestEnvelope(t, observer, "acme", "widgets", firstConnectNumber, mergedPullRequest(firstConnectNumber))
	waitFor(t, func() bool { return fetches.Load() >= 1 }, func() string {
		return fmt.Sprintf("the intake never handled pull request %d published after the callback; the messages logged were %q", firstConnectNumber, loggedMessages(logs()))
	})
	if !intakeHoldsSubscription(intake) {
		t.Fatal("the intake handled the message and holds no live delivery subscription")
	}
	keptTheDurable("once the message published after the callback was handled")
}

// loggedAt is the time of the first captured record whose msg is message, and whether there is one.
func loggedAt(records []map[string]any, message string) (time.Time, bool) {
	for _, record := range records {
		if logged, _ := record["msg"].(string); logged != message {
			continue
		}
		stamp, _ := record["time"].(string)
		at, err := time.Parse(time.RFC3339Nano, stamp)
		return at, err == nil
	}
	return time.Time{}, false
}
