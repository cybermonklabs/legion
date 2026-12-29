//go:build testhooks

package delivery

import (
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
)

const firstConnectNumber = 7

var givingUpLines = []string{intakeHoldLost, durableDeliversElsewhere}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // bus.HoldFirstConnectForTest holds every background client's first connect in the process. The row orders the intake's bind against its client's own "envoy nats connected" line, so both take the test's logger.
func TestAHolderKeepsTheDurableThroughAFirstConnectCallbackThatLandsInsideItsBind(t *testing.T) {
	logs, logger := captureTestLogs(t)
	_, uri := testnats.Start(t)
	envoybustest.ProvisionStream(t, []string{uri}, testnatsstream.Settings{})
	observer := reconnectTestClient(t, uri)

	gate := make(chan struct{})
	t.Cleanup(envoybustest.HoldFirstConnectForTest(gate))
	client, err := envoybustest.Connect([]string{uri}, envoybustest.WithConnectInBackground(), envoybustest.WithLogger(logger))
	if err != nil {
		t.Fatalf("connect the intake's client in the background: %v", err)
	}
	t.Cleanup(func() { envoybustest.Close(t, client) })
	openGate := sync.OnceFunc(func() { close(gate) })
	t.Cleanup(openGate)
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
	intake := newIntake(tuning, client, pool, dayLongHoldRows{deliveryTestLeases(t, pool)}, github, events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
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
	t.Cleanup(letBindReturn)

	firstSubject := testwait.Receive(t, "the intake to bind its durable", bound)
	waitFor(t, func() bool { return !client.AwaitingConnectionForTest() }, func() string {
		return fmt.Sprintf("the first-connect callback has not run since the gate opened inside the bind; the messages logged were %q", loggedMessages(logs()))
	})
	letBindReturn()
	boundAt, boundLogged := loggedAt(logs(), "dispatch delivery: NATS consumer bound")
	connectedAt := testwait.Until(t, `the client's "envoy nats connected" line`, func() (time.Time, bool) {
		return loggedAt(logs(), "envoy nats connected")
	})
	if !boundLogged || connectedAt.Before(boundAt) {
		t.Fatalf("bound logged at %s (%t), the client's connection at %s; want the connection logged after the bind",
			boundAt.Format(time.RFC3339Nano), boundLogged, connectedAt.Format(time.RFC3339Nano))
	}
	t.Logf("bound at %s, the client's first-connect callback logged at %s, %s later",
		boundAt.Format(time.RFC3339Nano), connectedAt.Format(time.RFC3339Nano), connectedAt.Sub(boundAt))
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

	var renewing time.Time
	if err := pool.QueryRow(ctx, "select clock_timestamp()").Scan(&renewing); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	for tick := 1; tick <= 2; tick++ {
		ticks.Advance(durableBindInterval)
		next := start.Add(time.Duration(tick+1) * durableBindInterval)
		ticks.AwaitArmedAt(t, fmt.Sprintf("the run loop's bind tick after its tick %d after the callback", tick), next)
	}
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
			intakeHoldName(consumernames.DispatchDeliveryDurable), holdRowDay.Seconds(), renewing).Scan(&read.holder, &read.token, &read.renewed); err != nil {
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
