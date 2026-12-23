package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

// A process whose NATS connection drops and reconnects in place comes back to a durable the
// process standing by took over while it was away, and leaves it there: the one pull request
// envelope published afterwards is handled once, by the process that took the durable over, the
// server reports one subscriber on the durable's deliver subject, the returned process says its
// hold was lost, and it holds no delivery subscription of its own.
//
// The drop is a cut link, restored while the holder's client is still dialling the same URL
// through it, so nats.go reconnects that client in place and re-sends its SUB inside its own
// reconnect, under no lease and with nothing asking whether the durable is still this process's
// to deliver (the bus leaves a subscription a reconnect in place kept valid alone,
// restoreSubscriptions). That is the first of the defect's two paths.
//
// The assertions are what they are because ConsumerInfo.PushBound is one bool for one subscriber
// and for two: it says somebody is bound, never how many deliver. So the row reads the fan-out
// instead -- one envelope, counted per process on a fake GitHub of that process's own -- and the
// server's own count of the subscribers on the deliver subject, and reads PushBound only to keep
// a run where nobody is bound from passing.
func TestAHolderBackFromAReconnectInPlaceLeavesTheDurableToTheProcessThatTookIt(t *testing.T) {
	t.Parallel()
	holderBackFromALostHold(t, func(*connectionEventProcesses) {})
}

// A process whose connection was replaced comes back to a durable another process took over, and
// leaves it there, exactly as the row above holds for a reconnect in place.
//
// This row drives the defect's second path: the holder is cut off, the process standing by takes
// the durable over once the hold lapses, and only then is the holder's connection closed, so its
// client dials a replacement and binds its own registration again (internal/bus/recovery.go's
// restoreSubscriptions) rather than having nats.go re-send it. That redial is the bus's own: a dial
// that meets the cut link waits internal/bus's connectRetryWait (1 s, no option sets it) before it
// dials again, so how long the holder's client takes to be connected again once the link is back
// is the bus's and the machine's to decide, and the row waits for it to the test binary's deadline.
//
// The assertions are the row above's, and for the row above's reason: PushBound is one bool
// however many subscribers deliver, so what says the two processes did not both deliver is the
// fan-out of one envelope counted per process, with the server's own subscriber count on the
// deliver subject beside it.
func TestAHolderWhoseConnectionWasReplacedLeavesTheDurableToTheProcessThatTookIt(t *testing.T) {
	t.Parallel()
	holderBackFromALostHold(t, func(processes *connectionEventProcesses) {
		processes.holderClient.Connection().Close()
	})
}

// A message the process holding the delivery durable had in flight, inside its handler, when the
// durable was taken away from it is handled by the process that keeps the durable, and soon
// (INFRA-1551, R2). The hold lapses under the cut-off holder, which stops delivering and gives
// its handler intakeHoldMargin to finish before it abandons it (heldDurable.run,
// stopDeliveringWithin); the message is left unacknowledged, since a hand-back is a publish and
// the link is down; and the take-over recreates the durable at its ack floor (takeOverConfig),
// which hands the keeper that message at once.
//
// What A2 is read as here: JetStream is at-least-once, and every write this package makes is an
// upsert the reconcile makes too, so a redelivery is a no-op rather than a duplicate (intake.go's
// package comment). What this row decides is therefore one handling by the keeper, carried by the
// take-over, and it says nothing about how many times NATS delivered the message.
//
// The ack wait is what makes the row a proof rather than a restatement of what NATS does anyway. A
// message the take-over did not carry over is redelivered when tuningFor(t).ackWait() expires --
// at production's tuning intakeMaxAckPending (4) times intakeMessageTimeout (1 min) plus a minute,
// five minutes, longer than the five-minute reconcile this intake exists to beat, with one of the
// keeper's four in-flight slots held for every second of it. The row's intakes take a message
// timeout past the run (ackWaitPastTheRun), so that redelivery never comes inside it, and a
// handling the row sees is the take-over's.
//
// R2 is this durable's alone: the job intake acknowledges each message as it receives it (jobs.go's
// deliver), so no handler of its own ever holds a message its stop must hand back.
func TestAMessageInFlightWhenTheDurableIsGivenUpReachesTheProcessThatKeepsIt(t *testing.T) {
	t.Parallel()
	ackWaitPastTheRun(t)
	processes := startConnectionEventProcesses(t, holderHoldsItsFirstFetch)
	t.Cleanup(processes.holderHeld.release)

	publishPullRequestEnvelope(t, processes.keeperClient, "acme", "widgets", 1, mergedPullRequest(1))
	processes.holderHeld.awaitEntered(t)

	processes.cutHolderOff()
	processes.lapseHolderHold(t)
	processes.awaitKeeper(t)
	processes.restoreHolder()
	awaitHolderConnectedAgain(t, processes.holderClient, processes.hooked)

	waitFor(t, func() bool {
		return processes.keeperFetches.Load() >= 1
	}, func() string {
		return fmt.Sprintf("the process that keeps the durable never handled the message the other had in flight: it fetched the pull request %d time(s), the process that lost the durable %d time(s), and the server reports the durable bound = %t",
			processes.keeperFetches.Load(), processes.holderFetches.Load(), deliveryDurableBound(processes.keeperClient))
	})
	awaitAcknowledged(t, processes.keeperClient)
	requireHolderHandlesNothingMore(t, processes.pool, processes.holder, processes.keeper, processes.keeperClient)
	if keeperHandled := processes.keeperFetches.Load(); keeperHandled != 1 {
		t.Errorf("the process that keeps the durable fetched the pull request %d time(s), want 1: the message the other had in flight is handled once there",
			keeperHandled)
	}
	if holderHandled := processes.holderFetches.Load(); holderHandled != 1 {
		t.Errorf("the process that lost the durable fetched the pull request %d time(s), want the one attempt the lost hold abandoned",
			holderHandled)
	}
}

const (
	handlerFinishedNumber = 777
	handlerFinishedMerged = "2024-01-01T02:00:00Z"
)

func writingGitHub(t *testing.T, hold bool) (fetches *atomic.Int64, release func(), github *githubapp.Client) {
	t.Helper()
	fetches = &atomic.Int64{}
	held := make(chan struct{})
	release = sync.OnceFunc(func() { close(held) })
	var first sync.Once
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/pulls/{number}", func(w http.ResponseWriter, r *http.Request) {
		number, err := strconv.Atoi(r.PathValue("number"))
		if err != nil {
			t.Errorf("parse pull request number %q: %v", r.PathValue("number"), err)
		}
		fetches.Add(1)
		holding := false
		if hold {
			first.Do(func() { holding = true })
		}
		if holding {
			select {
			case <-held:
			case <-r.Context().Done():
			}
		}
		mustEncode(t, w, map[string]any{
			"number": number, "title": deployedIssue + ": a widget",
			"html_url": fmt.Sprintf("https://github.com/acme/widgets/pull/%d", number),
			"user":     map[string]any{"login": "octocat"}, "labels": []any{map[string]any{"name": "non-task"}},
			"created_at": "2024-01-01T00:00:00Z", "merged_at": handlerFinishedMerged,
			"merge_commit_sha": fmt.Sprintf("abc%d", number), "additions": 10, "deletions": 2, "body": "",
			"head": map[string]any{"ref": "topic", "repo": map[string]any{"full_name": "acme/widgets"}},
		})
	})
	fake.handle("GET /repos/acme/widgets/pulls/{number}/commits", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{map[string]any{"commit": map[string]any{
			"message": "feat: a widget", "author": map[string]any{"date": "2024-01-01T00:00:00Z"},
		}}})
	})
	return fetches, release, fake.newHoldingClient()
}

// A handler that finishes while its process is cut off from NATS has its work redone by the
// process that took the durable over, and a person sees that work once (INFRA-1551, R2). The
// handler's own acknowledgement is a publish and the bus buffers none while the client reconnects
// (opts.ReconnectBufSize = -1, internal/bus/connect.go), so a handling that finishes inside the
// outage is never acknowledged; the hold lapses, the standby takes the durable over, and its
// take-over recreates the durable at its ack floor (takeOverConfig), which hands that message to
// the keeper. The keeper fetches the pull request again and writes it again.
//
// That redo is what the hold gives instead of an acknowledgement held for the link's return, and
// it is sound because every write the handler makes is an upsert the five-minute reconcile makes
// too (intake.go's package comment) and the one write a person reads is written at most once: the
// issue.deployed event is guarded by `deployed_event_at is null` inside its own transaction
// (deployed.go's recordDeployedEvent), and this intake makes no GitHub write at all. So the row
// measures both halves: the keeper redoes the work, and the pull request's row, its
// issue.deployed event and the issue's events are each exactly one. A second event of any kind
// here is a person reading the same deploy twice, and fails the row.
//
// It also reads the durable's own outstanding count, 0: the redo was acknowledged, so nothing
// waits out the five-minute ack wait in the next holder's four-slot window.
func TestAHandlerThatFinishedDuringTheOutageIsRedoneByTheKeeperAndShowsOnce(t *testing.T) {
	t.Parallel()
	handlerFinishedDuringTheOutage(t, false)
}

// A handler that finishes once its client has closed the connection its message arrived on and
// dialled a replacement is the row above's measurement on the second of the two paths a
// connection comes back by. Neither path acknowledges that handling -- the message's own
// subscription is gone with the hold -- so both end in the keeper's redo, and in one row, one
// event and one thing a person reads.
func TestAHandlerThatFinishedWhenTheConnectionWasReplacedIsRedoneByTheKeeperAndShowsOnce(t *testing.T) {
	t.Parallel()
	handlerFinishedDuringTheOutage(t, true)
}

func handlerFinishedDuringTheOutage(t *testing.T, replaceConnection bool) {
	t.Helper()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	ackWaitPastTheRun(t)
	seedDeployedIssues(t, ctx, pool)
	merged, err := time.Parse(time.RFC3339, handlerFinishedMerged)
	if err != nil {
		t.Fatalf("parse the merge time: %v", err)
	}
	seedDeployRun(t, ctx, pool, 9777, merged.Add(time.Hour), merged.Add(70*time.Minute), DeliveryJobConclusionSuccess)
	if _, err := RecordProductionDeploys(ctx, pool, events.NewBroker(), settings); err != nil {
		t.Fatalf("record the deploy of run 9777: %v", err)
	}
	if _, err := pool.Exec(ctx, `insert into pull_request_deploys (repo, number, merge_sha, deploy_id)
		select 'acme/widgets', $1, $2, id from deploys where run_id = 9777`, handlerFinishedNumber, fmt.Sprintf("%040x", handlerFinishedNumber)); err != nil {
		t.Fatalf("attribute acme/widgets#%d: %v", handlerFinishedNumber, err)
	}
	deployed := deployedIssue
	if err := UpsertPullRequestHead(ctx, pool, nil, attributedHeadRow(handlerFinishedNumber, &deployed, sourceTitleBody)); err != nil {
		t.Fatalf("store acme/widgets#%d as opened: %v", handlerFinishedNumber, err)
	}

	_, uri := testnats.Start(t)
	bustest.ProvisionStream(t, []string{uri}, testnatsstream.Settings{})
	proxy := testnats.StartProxy(t, uri)
	holderClient := reconnectTestClient(t, proxy.URL(), bus.WithPromptReconnect())
	keeperClient := reconnectTestClient(t, uri)

	holderFetches, releaseHolder, holderGitHub := writingGitHub(t, true)
	keeperFetches, _, keeperGitHub := writingGitHub(t, false)
	holderLeases := &cuttableLeases{pool: deliveryTestLeases(t, pool)}
	holder := newIntake(tuningFor(t), holderClient, pool, holderLeases, holderGitHub, events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
	holderClock := fakeIntakeClock()
	holder.holdClock = holderClock
	holderTried := firstTryEnded(holder)
	keeper := newIntake(tuningFor(t), keeperClient, pool, deliveryTestLeases(t, pool), keeperGitHub, events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())

	runIntake(t, holder)
	waitFor(t, func() bool {
		return intakeHoldsSubscription(holder) && deliveryDurableBound(keeperClient)
	}, func() string {
		return fmt.Sprintf("the first process never took the delivery durable: its own subscription is live = %t, and the server reports the durable bound = %t",
			intakeHoldsSubscription(holder), deliveryDurableBound(keeperClient))
	})
	testwait.Receive(t, "the holder's first try for the hold to end", holderTried)
	keepHoldRowLive(t, pool, holder.holder)
	keeperTries := newHoldTries()
	keeperTries.on(keeper)
	runIntake(t, keeper)
	keeperTries.standBy(t, "the keeper, while the holder held the durable", 0)
	t.Cleanup(releaseHolder)

	publishPullRequestEnvelope(t, keeperClient, "acme", "widgets", handlerFinishedNumber, map[string]string{
		"kind": "pr", "action": "closed", "merged": "true", "repo": "acme/widgets",
		"number": strconv.Itoa(handlerFinishedNumber), "author": "octocat",
	})
	waitFor(t, func() bool { return holderFetches.Load() >= 1 }, func() string {
		return "the holder's handler never reached its fetch of the pull request"
	})

	proxy.Cut()
	holderLeases.cut.Store(true)
	releaseHolder()
	waitFor(t, func() bool {
		return keyedRunnerIdle(holder) && storedPullRequests(t, ctx, pool, handlerFinishedNumber) == 1
	}, func() string {
		return fmt.Sprintf("the holder's handler never ended during the outage: acme/widgets#%d has %d row(s), want 1, and every handling of the holder's has ended, its acknowledgement or the hand-back a refused one makes answered = %t, want true",
			handlerFinishedNumber, storedPullRequests(t, ctx, pool, handlerFinishedNumber), keyedRunnerIdle(holder))
	})

	lapseCutOffHold(t, pool, holderClient, holderClock, holder, false)
	awaitDurableTakenOver(t, holder, keeper, keeperClient, keeperTries)
	if replaceConnection {
		holderClient.Connection().Close()
	}
	holderLeases.cut.Store(false)
	proxy.Restore()

	waitFor(t, func() bool {
		return keeperFetches.Load() >= 1 && deliveryAckPending(keeperClient) == 0
	}, func() string {
		return fmt.Sprintf("the process that keeps the durable fetched the pull request %d time(s) and the durable has %d message(s) outstanding, want the keeper's redo and nothing left outstanding (the holder fetched it %d time(s))",
			keeperFetches.Load(), deliveryAckPending(keeperClient), holderFetches.Load())
	})
	awaitAcknowledged(t, keeperClient)
	requireHolderHandlesNothingMore(t, pool, holder, keeper, keeperClient)

	if holderHandled := holderFetches.Load(); holderHandled != 1 {
		t.Errorf("the process cut off fetched the pull request %d time(s), want the one handling it finished during the outage", holderHandled)
	}
	if keeperHandled := keeperFetches.Load(); keeperHandled != 1 {
		t.Errorf("the process that keeps the durable fetched the pull request %d time(s), want the one redo the take-over hands it: its acknowledgement was refused over the dead link, so the message is the next holder's",
			keeperHandled)
	}
	if rows := storedPullRequests(t, ctx, pool, handlerFinishedNumber); rows != 1 {
		t.Errorf("acme/widgets#%d has %d rows after both processes handled it, want 1: every write of this handler is an upsert", handlerFinishedNumber, rows)
	}
	if deployed := deployedEvents(t, ctx, pool, deployedIssue); len(deployed) != 1 {
		t.Errorf("%s carries %d issue.deployed events after the handling was redone, want 1: a person reads the deploy once however many processes handled its message",
			deployedIssue, len(deployed))
	}
	var allEvents int
	if err := pool.QueryRow(ctx, `select count(*) from events where issue_key = $1`, deployedIssue).Scan(&allEvents); err != nil {
		t.Fatalf("count the events of %s: %v", deployedIssue, err)
	}
	if allEvents != 1 {
		t.Errorf("%s carries %d events after the handling was redone, want the one issue.deployed: nothing else reaches a person twice either", deployedIssue, allEvents)
	}
	if marker := deployedEventAt(t, ctx, pool, "acme/widgets", handlerFinishedNumber); marker == nil {
		t.Errorf("acme/widgets#%d has no deployed_event_at, so the guard that writes the event once was never set", handlerFinishedNumber)
	}
}

func storedPullRequests(t *testing.T, ctx context.Context, pool *store.Pool, number int) int {
	t.Helper()
	var rows int
	if err := pool.QueryRow(ctx, `select count(*) from delivery_pull_requests where repo = 'acme/widgets' and number = $1`, number).Scan(&rows); err != nil {
		t.Fatalf("count the rows of acme/widgets#%d: %v", number, err)
	}
	return rows
}

func holderBackFromALostHold(t *testing.T, afterTakeOver func(*connectionEventProcesses)) {
	t.Helper()
	processes := startConnectionEventProcesses(t, holderCountsItsFetches)
	server, logs := processes.server, processes.logs
	holder, keeper := processes.holder, processes.keeper
	holderClient, keeperClient := processes.holderClient, processes.keeperClient
	holderFetches, keeperFetches := processes.holderFetches, processes.keeperFetches

	processes.cutHolderOff()
	processes.lapseHolderHold(t)
	processes.awaitKeeper(t)
	afterTakeOver(processes)

	processes.restoreHolder()
	awaitHolderConnectedAgain(t, holderClient, processes.hooked)
	if err := holderClient.Connection().FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("the returned process's connection did not answer a flush: %v", err)
	}

	publishPullRequestEnvelope(t, keeperClient, "acme", "widgets", 11, mergedPullRequest(11))
	waitFor(t, func() bool {
		return holderFetches.Load()+keeperFetches.Load() >= 1
	}, func() string {
		return fmt.Sprintf("neither process handled the pull request envelope: the returned process fetched it %d time(s), the process that took the durable over %d time(s), and the server reports the durable bound = %t",
			holderFetches.Load(), keeperFetches.Load(), deliveryDurableBound(keeperClient))
	})
	awaitAcknowledged(t, keeperClient)
	deliverSubject := deliveryConsumerInfo(t, keeperClient).Config.DeliverSubject
	subscribers := deliverSubjectSubscribers(t, server, deliverSubject)

	holderHandled, keeperHandled := holderFetches.Load(), keeperFetches.Load()
	switch {
	case holderHandled == 1 && keeperHandled == 1:
		t.Errorf("both processes handled the one pull request envelope: the process whose connection came back fetched it %d time(s) and the process that took the durable over %d time(s), want 0 and 1",
			holderHandled, keeperHandled)
	case holderHandled != 0 || keeperHandled != 1:
		t.Errorf("the one pull request envelope was fetched %d time(s) by the process whose connection came back and %d time(s) by the process that took the durable over, want 0 and 1",
			holderHandled, keeperHandled)
	}

	if subscribers != 1 {
		t.Errorf("the server reports %d subscriber(s) on the durable's deliver subject %q, want 1", subscribers, deliverSubject)
	}

	if info := deliveryConsumerInfo(t, keeperClient); !info.PushBound {
		t.Errorf("the server reports the durable %s bound to no subscriber: delivered %d, ack floor %d, waiting %d",
			bus.DispatchDeliveryDurable, info.Delivered.Consumer, info.AckFloor.Consumer, info.NumAckPending)
	}

	if !loggedMessage(logs(), intakeHoldLost) {
		t.Errorf("no process logged %q, so none gave the delivery durable up when its hold lapsed; the messages logged were %q",
			intakeHoldLost, loggedMessages(logs()))
	}

	holderDelivering, keeperDelivering := intakeHoldsSubscription(holder), intakeHoldsSubscription(keeper)
	if holderDelivering || !keeperDelivering {
		t.Errorf("after the connection came back the process that had been away holds a live delivery subscription = %t and the process that took the durable over holds one = %t, want false and true",
			holderDelivering, keeperDelivering)
	}
}

type connectionEventProcesses struct {
	server        *testnats.Server
	proxy         *testnats.Proxy
	pool          *store.Pool
	holderLeases  *cuttableLeases
	holderClient  *bus.Client
	keeperClient  *bus.Client
	holder        *Intake
	keeper        *Intake
	holderClock   *clocktest.Fake
	keeperTries   *holdTries
	holderFetches fetchCount
	keeperFetches fetchCount
	holderHeld    *heldPullRequests
	hooked        <-chan struct{}
	logs          func() []map[string]any
}

type holderGitHubFake int

const (
	holderCountsItsFetches holderGitHubFake = iota
	holderHoldsItsFirstFetch
)

func startConnectionEventProcesses(t *testing.T, holderFake holderGitHubFake) *connectionEventProcesses {
	t.Helper()
	logs := captureIntakeLogs(t)
	server, uri := testnats.Start(t)
	bustest.ProvisionStream(t, []string{uri}, testnatsstream.Settings{})
	proxy := testnats.StartProxy(t, uri)
	holderClient := reconnectTestClient(t, proxy.URL(), bus.WithPromptReconnect())
	keeperClient := reconnectTestClient(t, uri)

	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	holderFetches, holderHeld, holderGitHub := holderFakeGitHub(t, holderFake)
	keeperFetches, keeperGitHub := countingGitHub(t)
	holderLeases := &cuttableLeases{pool: deliveryTestLeases(t, pool)}
	holder := newIntake(tuningFor(t), holderClient, pool, holderLeases, holderGitHub, events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
	holderClock := fakeIntakeClock()
	holder.holdClock = holderClock
	holderTried := firstTryEnded(holder)
	keeper := newIntake(tuningFor(t), keeperClient, pool, deliveryTestLeases(t, pool), keeperGitHub, events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())

	runIntake(t, holder)
	waitFor(t, func() bool {
		return intakeHoldsSubscription(holder) && deliveryDurableBound(keeperClient)
	}, func() string {
		return fmt.Sprintf("the first process never took the delivery durable: its own subscription is live = %t, and the server reports the durable bound = %t",
			intakeHoldsSubscription(holder), deliveryDurableBound(keeperClient))
	})
	testwait.Receive(t, "the holder's first try for the hold to end", holderTried)
	keepHoldRowLive(t, pool, holder.holder)
	keeperTries := newHoldTries()
	keeperTries.on(keeper)
	runIntake(t, keeper)
	keeperTries.standBy(t, "the keeper, while the holder held the durable", 0)
	if !loggedMessage(logs(), heldElsewhere) {
		t.Fatalf("the second process never stood by for the durable the first holds (%q); the messages logged were %q",
			heldElsewhere, loggedMessages(logs()))
	}

	hooked := make(chan struct{}, 8)
	holderClient.AddReconnectHook(func(context.Context, *natsgo.Conn) error {
		hooked <- struct{}{}
		return nil
	})

	return &connectionEventProcesses{
		server: server, proxy: proxy, pool: pool, holderLeases: holderLeases,
		holderClient: holderClient, keeperClient: keeperClient,
		holder: holder, keeper: keeper,
		holderClock: holderClock, keeperTries: keeperTries,
		holderFetches: holderFetches, keeperFetches: keeperFetches.Load,
		holderHeld: holderHeld, hooked: hooked, logs: logs,
	}
}

func (p *connectionEventProcesses) cutHolderOff() {
	p.proxy.Cut()
	p.holderLeases.cut.Store(true)
}

func (p *connectionEventProcesses) lapseHolderHold(t *testing.T) {
	t.Helper()
	lapseCutOffHold(t, p.pool, p.holderClient, p.holderClock, p.holder, p.holderHeld != nil)
}

func lapseCutOffHold(t *testing.T, pool *store.Pool, holderClient *bus.Client, holdClock *clocktest.Fake, holder *Intake, pastMargin bool) {
	t.Helper()
	waitFor(t, func() bool { return !holderClient.Connected() }, func() string {
		return "the holder's client still reads connected after its link was cut"
	})
	deadline := loseHold(t, holdClock, holder)
	if pastMargin {
		passLossMargin(t, holdClock, holder, deadline)
	}
	lapseHoldRow(t, pool, holder.holder)
}

func (p *connectionEventProcesses) restoreHolder() {
	p.holderLeases.cut.Store(false)
	p.proxy.Restore()
}

func (p *connectionEventProcesses) awaitKeeper(t *testing.T) {
	t.Helper()
	awaitDurableTakenOver(t, p.holder, p.keeper, p.keeperClient, p.keeperTries)
}

type fetchCount func() int64

func (count fetchCount) Load() int64 { return count() }

func holderFakeGitHub(t *testing.T, which holderGitHubFake) (fetchCount, *heldPullRequests, *githubapp.Client) {
	t.Helper()
	if which == holderCountsItsFetches {
		fetches, github := countingGitHub(t)
		return fetches.Load, nil, github
	}
	fake := newFakeGitHub(t)
	held := holdPullRequestOneUntilAbandoned(fake)
	return func() int64 { return heldFetches(held, "1") }, held, fake.newHoldingClient()
}

func heldFetches(held *heldPullRequests, number string) int64 {
	fetches := int64(0)
	for _, event := range held.of(number) {
		if event == "start "+number {
			fetches++
		}
	}
	return fetches
}

func awaitDurableTakenOver(t *testing.T, holder, keeper *Intake, keeperClient *bus.Client, tries *holdTries) {
	t.Helper()
	tries.untilDelivering(t, "the keeper to finish taking the durable over")
	waitFor(t, func() bool {
		subject := intakeSubscriptionSubject(keeper)
		if subject == "" {
			return false
		}
		info, err := keeperClient.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
		return err == nil && info.PushBound && info.Config.DeliverSubject == subject
	}, func() string {
		return fmt.Sprintf("the standby process never took the delivery durable over while the holder was cut off: the holder's subscription is live = %t, the standby's subscription subject = %q; the standby's clock stands at %s, with %v armed; %s",
			intakeHoldsSubscription(holder), intakeSubscriptionSubject(keeper), tries.clock.Now(), tries.clock.Armed(), consumerState(keeperClient))
	})
}

func awaitHolderConnectedAgain(t *testing.T, holderClient *bus.Client, hooked <-chan struct{}) {
	t.Helper()
	testwait.Receive(t, "the client cut off from NATS to run its reconnect hooks once the link was restored", hooked)
	waitFor(t, holderClient.Connected, func() string {
		return "the client cut off from NATS ran its reconnect hooks and still reports no live connection"
	})
}

func intakeHoldsSubscription(intake *Intake) bool {
	return intakeSubscriptionSubject(intake) != ""
}

func intakeSubscriptionSubject(intake *Intake) string {
	intake.mu.Lock()
	defer intake.mu.Unlock()
	if intake.delivering == nil || !intake.delivering.sub.IsValid() {
		return ""
	}
	return intake.delivering.sub.Subject
}

func requireHolderHandlesNothingMore(t *testing.T, pool *store.Pool, holder, keeper *Intake, keeperClient *bus.Client) {
	t.Helper()
	testwait.Until(t, "the process that lost the durable to hold no subscription, with the keeper holding the durable's hold and its subscription", func() (string, bool) {
		var named string
		if err := pool.QueryRow(t.Context(), "select coalesce((select holder::text from duty_holds where name = $1), '')",
			intakeHoldName(bus.DispatchDeliveryDurable)).Scan(&named); err != nil {
			t.Fatalf("read the delivery durable's hold: %v", err)
		}
		holderSubscribed, keeperSubscribed := intakeHoldsSubscription(holder), intakeHoldsSubscription(keeper)
		return fmt.Sprintf("the holder's subscription is live = %t, the keeper's = %t, and the hold's row names %q, the keeper being %s", holderSubscribed, keeperSubscribed, named, keeper.holder),
			!holderSubscribed && keeperSubscribed && named == keeper.holder.String()
	})
	if got, want := deliveryConsumerInfo(t, keeperClient).Config.AckWait, tuningFor(t).ackWait(); got != want {
		t.Fatalf("the delivery durable waits %s for an acknowledgement, want the row's %s, past the run: a redelivery inside the run could hand the message on again", got, want)
	}
}

func deliveryDurableBound(natsClient *bus.Client) bool {
	info, err := natsClient.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
	return err == nil && info.PushBound
}

func deliveryAckPending(natsClient *bus.Client) int {
	info, err := natsClient.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
	if err != nil {
		return -1
	}
	return info.NumAckPending
}

func deliverSubjectSubscribers(t *testing.T, server *testnats.Server, subject string) int {
	t.Helper()
	endpoint := server.MonitorURL() + "/subsz?subs=1"
	response, err := http.Get(endpoint)
	if err != nil {
		t.Fatalf("GET %s: %v", endpoint, err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("GET %s: %s, want 200 OK", endpoint, response.Status)
	}
	var reported struct {
		Subscriptions []struct {
			Subject string `json:"subject"`
		} `json:"subscriptions_list"`
	}
	if err := json.NewDecoder(response.Body).Decode(&reported); err != nil {
		t.Fatalf("decode %s: %v", endpoint, err)
	}
	subscribers := 0
	for _, subscription := range reported.Subscriptions {
		if subscription.Subject == subject {
			subscribers++
		}
	}
	return subscribers
}

func countingGitHub(t *testing.T) (*atomic.Int64, *githubapp.Client) {
	t.Helper()
	fetches := &atomic.Int64{}
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/pulls/{number}", func(w http.ResponseWriter, _ *http.Request) {
		fetches.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	})
	return fetches, fake.newTestClient()
}

func reconnectTestClient(t *testing.T, uri string, options ...bus.ConnectOption) *bus.Client {
	t.Helper()
	natsClient, err := bus.Connect([]string{uri}, options...)
	if err != nil {
		t.Fatalf("connect NATS at %s: %v", uri, err)
	}
	t.Cleanup(func() { bustest.Close(t, natsClient) })
	return natsClient
}

func loggedMessage(records []map[string]any, message string) bool {
	for _, record := range records {
		if logged, _ := record["msg"].(string); logged == message {
			return true
		}
	}
	return false
}

func loggedMessages(records []map[string]any) []string {
	var messages []string
	for _, record := range records {
		logged, _ := record["msg"].(string)
		if logged != "" && !slices.Contains(messages, logged) {
			messages = append(messages, logged)
		}
	}
	return messages
}
