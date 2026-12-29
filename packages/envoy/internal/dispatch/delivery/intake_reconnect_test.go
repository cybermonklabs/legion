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

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

func TestAHolderBackFromAReconnectInPlaceLeavesTheDurableToTheProcessThatTookIt(t *testing.T) {
	t.Parallel()
	holderBackFromALostHold(t, func(*connectionEventProcesses) {})
}

func TestAHolderWhoseConnectionWasReplacedLeavesTheDurableToTheProcessThatTookIt(t *testing.T) {
	t.Parallel()
	holderBackFromALostHold(t, func(processes *connectionEventProcesses) {
		processes.holderClient.Connection().Close()
	})
}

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
	handlerFinishedTitle  = deployedIssue + ": a widget"
)

func writingGitHub(t *testing.T, hold bool) (fetches, historyPages *atomic.Int64, release func(), github *githubapp.Client) {
	t.Helper()
	fetches, historyPages = &atomic.Int64{}, &atomic.Int64{}
	held := make(chan struct{})
	release = sync.OnceFunc(func() { close(held) })
	var first sync.Once
	fake := newFakeGitHub(t)
	head := attributedHeadRow(handlerFinishedNumber, nil, sourceNone).HeadSHA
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
			"number": number, "title": handlerFinishedTitle,
			"id": testPullRequestID("acme/widgets", number), "state": "closed", "merged": true, "updated_at": handlerFinishedMerged,
			"html_url": fmt.Sprintf("https://github.com/acme/widgets/pull/%d", number),
			"user":     map[string]any{"login": "octocat"}, "labels": []any{map[string]any{"name": "non-task"}},
			"created_at": "2024-01-01T00:00:00Z", "merged_at": handlerFinishedMerged,
			"merge_commit_sha": fmt.Sprintf("%040x", number), "additions": 10, "deletions": 2, "body": "",
			"head": map[string]any{"ref": "legion/work", "sha": head, "repo": headRepositoryJSON("acme/widgets")},
			"base": map[string]any{"ref": "main", "repo": map[string]any{"id": testRepositoryID("acme/widgets"), "full_name": "acme/widgets"}},
		})
	})
	fake.handle("GET /repos/acme/widgets/pulls/{number}/commits", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("per_page") != "1" {
			historyPages.Add(1)
		}
		mustEncode(t, w, []any{map[string]any{"sha": head, "commit": map[string]any{
			"message": "feat: a widget", "author": map[string]any{"date": "2024-01-01T00:00:00Z"},
		}}})
	})
	fake.handle("GET /repos/acme/widgets/compare/{basehead}", func(w http.ResponseWriter, r *http.Request) {
		historyPages.Add(1)
		http.NotFound(w, r)
	})
	return fetches, historyPages, release, fake.newHoldingClient()
}

func TestAHandlerThatFinishedDuringTheOutageIsRedoneByTheKeeperAndShowsOnce(t *testing.T) {
	t.Parallel()
	handlerFinishedDuringTheOutage(t, false)
}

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
	head := attributedHeadRow(handlerFinishedNumber, &deployed, sourceTitleBody)
	head.Title = handlerFinishedTitle
	if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
		t.Fatalf("store acme/widgets#%d as opened: %v", handlerFinishedNumber, err)
	}

	_, uri := testnats.Start(t)
	envoybustest.ProvisionStream(t, []string{uri}, testnatsstream.Settings{})
	proxy := testnats.StartProxy(t, uri)
	holderClient := reconnectTestClient(t, proxy.URL(), envoybustest.WithPromptReconnect())
	keeperClient := reconnectTestClient(t, uri)

	holderFetches, _, releaseHolder, holderGitHub := writingGitHub(t, true)
	keeperFetches, keeperHistoryPages, _, keeperGitHub := writingGitHub(t, false)
	holderLeases := &cuttableLeases{pool: deliveryTestLeases(t, pool)}
	holder := newIntake(tuningFor(t), holderClient, pool, holderLeases, holderGitHub, events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
	holderClock := fakeIntakeClock()
	holder.holdClock = holderClock
	holderTried := firstTryEnded(holder)
	keeper := newIntake(tuningFor(t), keeperClient, pool, deliveryTestLeases(t, pool), keeperGitHub, events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
	var mergeSeq atomic.Uint64
	var keeperRedos atomic.Int32
	handle := keeper.handle
	keeper.handle = func(delivery *intakeDelivery, message intakeMessage) {
		handle(delivery, message)
		if meta, err := message.msg.Metadata(); err == nil && meta.Sequence.Stream == mergeSeq.Load() {
			keeperRedos.Add(1)
		}
	}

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

	mergeSeq.Store(publishPullRequestEnvelope(t, keeperClient, "acme", "widgets", handlerFinishedNumber, map[string]string{
		"kind": "pr", "action": "closed", "merged": "true", "repo": "acme/widgets",
		"number": strconv.Itoa(head.Number), "author": "octocat", "title": head.Title, "url": head.URL, "body": "",
		"pull_repository_id": strconv.FormatInt(head.PullRepositoryID, 10), "pull_request_id": strconv.FormatInt(head.PullRequestID, 10),
		"head_sha": head.HeadSHA, "head_ref": head.HeadRef, "head_repo": head.Repo, "base_ref": head.BaseRef,
		"merge_commit_sha": fmt.Sprintf("%040x", handlerFinishedNumber), "state": "closed", "merged_at": handlerFinishedMerged, "updated_at": handlerFinishedMerged,
	}))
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
	requireDeployedEvent(t, ctx, pool, deployedIssue, head.Repo, head.Number, 9777, merged.Add(70*time.Minute).Format(time.RFC3339))
	if moved := attributionEvents(t, ctx, pool, deployedIssue); len(moved) != 0 {
		t.Fatalf("the first handling changed the attribution of the pull request already credited to %s: %+v", deployedIssue, moved)
	}
	wantFinalized := PullRequestFinalizedEventPayload{
		Repository: head.Repo, Number: head.Number, Head: head.HeadSHA, Merge: fmt.Sprintf("%040x", head.Number),
		State: "merged", Base: head.BaseRef, Protected: false,
	}
	if finalized := finalizedPayloads(t, ctx, pool, deployedIssue); len(finalized) != 1 || finalized[0] != wantFinalized {
		t.Fatalf("the first handling finalized the pull request with %+v, want one %+v", finalized, wantFinalized)
	}
	var eventTypes []string
	if err := pool.QueryRow(ctx, `select array_agg(type order by type) from events where issue_key = $1`, deployedIssue).Scan(&eventTypes); err != nil {
		t.Fatalf("read all event types of %s: %v", deployedIssue, err)
	}
	if want := []string{DeployedEventType, FinalizedEventType}; !slices.Equal(eventTypes, want) {
		t.Fatalf("the first handling wrote event types %v on %s, want exactly %v", eventTypes, deployedIssue, want)
	}
	firstMarker := deployedEventAt(t, ctx, pool, head.Repo, head.Number)
	if firstMarker == nil {
		t.Fatalf("acme/widgets#%d has no deployed_event_at after the first handling", handlerFinishedNumber)
	}
	snapshot := func() (timeline, pullRequest string) {
		t.Helper()
		if err := pool.QueryRow(ctx, `
			select coalesce((select jsonb_agg(to_jsonb(e) order by e.id) from events e), '[]')::text,
				(select to_jsonb(pr)::text from delivery_pull_requests pr where repo = $1 and number = $2)
		`, head.Repo, head.Number).Scan(&timeline, &pullRequest); err != nil {
			t.Fatalf("read the timeline and stored row of acme/widgets#%d: %v", handlerFinishedNumber, err)
		}
		return timeline, pullRequest
	}
	firstEvents, firstRow := snapshot()

	lapseCutOffHold(t, pool, holderClient, holderClock, holder, false)
	awaitDurableTakenOver(t, holder, keeper, keeperClient, keeperTries)
	if replaceConnection {
		holderClient.Connection().Close()
	}
	holderLeases.cut.Store(false)
	proxy.Restore()

	waitFor(t, func() bool {
		return keeperRedos.Load() >= 1 && deliveryAckPending(keeperClient) == 0
	}, func() string {
		return fmt.Sprintf("the process that keeps the durable handled the redelivered merge %d time(s) and the durable has %d message(s) outstanding, want the keeper's own handling of it and nothing left outstanding (the holder fetched the pull request %d time(s), the keeper %d)",
			keeperRedos.Load(), deliveryAckPending(keeperClient), holderFetches.Load(), keeperFetches.Load())
	})
	awaitAcknowledged(t, keeperClient)
	requireHolderHandlesNothingMore(t, pool, holder, keeper, keeperClient)

	if holderHandled := holderFetches.Load(); holderHandled != 1 {
		t.Errorf("the process cut off fetched the pull request %d time(s), want the one handling it finished during the outage", holderHandled)
	}
	if redos := keeperRedos.Load(); redos != 1 {
		t.Errorf("the process that keeps the durable handled the redelivered merge %d time(s), want the one redo the take-over hands it: the holder's acknowledgement was refused over the dead link, so the message is the next holder's",
			redos)
	}
	if keeperFetched := keeperFetches.Load(); keeperFetched != 1 {
		t.Errorf("the process that keeps the durable fetched the pull request %d time(s) in its redo, want 1: a redelivered merge reads the pull request again to classify it, since a pull request labelled task since loses its row",
			keeperFetched)
	}
	if pages := keeperHistoryPages.Load(); pages != 0 {
		t.Errorf("the process that keeps the durable read %d page(s) of the pull request's history in its redo, want none: the handling that finished during the outage stored the merge's effects, so the redo reads no history",
			pages)
	}
	if rows := storedPullRequests(t, ctx, pool, handlerFinishedNumber); rows != 1 {
		t.Errorf("acme/widgets#%d has %d rows after both processes handled it, want 1: every write of this handler is an upsert", handlerFinishedNumber, rows)
	}
	if deployed := deployedEvents(t, ctx, pool, deployedIssue); len(deployed) != 1 {
		t.Errorf("%s carries %d issue.deployed events after the handling was redone, want 1: a person reads the deploy once however many processes handled its message",
			deployedIssue, len(deployed))
	}
	redoneEvents, redoneRow := snapshot()
	if redoneEvents != firstEvents {
		t.Errorf("the keeper's redo changed timeline events:\nbefore: %s\nafter: %s", firstEvents, redoneEvents)
	}
	if redoneRow != firstRow {
		t.Errorf("the keeper's redo changed the stored pull request:\nbefore: %s\nafter: %s", firstRow, redoneRow)
	}
	if marker := deployedEventAt(t, ctx, pool, "acme/widgets", handlerFinishedNumber); marker == nil || !marker.Equal(*firstMarker) {
		t.Errorf("acme/widgets#%d changed deployed_event_at from %v to %v during the redo", handlerFinishedNumber, firstMarker, marker)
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
			consumernames.DispatchDeliveryDurable, info.Delivered.Consumer, info.AckFloor.Consumer, info.NumAckPending)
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
	holderClient  *envoybustest.Client
	keeperClient  *envoybustest.Client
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
	envoybustest.ProvisionStream(t, []string{uri}, testnatsstream.Settings{})
	proxy := testnats.StartProxy(t, uri)
	holderClient := reconnectTestClient(t, proxy.URL(), envoybustest.WithPromptReconnect())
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

func lapseCutOffHold(t *testing.T, pool *store.Pool, holderClient *envoybustest.Client, holdClock *clocktest.Fake, holder *Intake, pastMargin bool) {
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

func awaitDurableTakenOver(t *testing.T, holder, keeper *Intake, keeperClient *envoybustest.Client, tries *holdTries) {
	t.Helper()
	tries.untilDelivering(t, "the keeper to finish taking the durable over")
	waitFor(t, func() bool {
		subject := intakeSubscriptionSubject(keeper)
		if subject == "" {
			return false
		}
		info, err := keeperClient.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
		return err == nil && info.PushBound && info.Config.DeliverSubject == subject
	}, func() string {
		return fmt.Sprintf("the standby process never took the delivery durable over while the holder was cut off: the holder's subscription is live = %t, the standby's subscription subject = %q; the standby's clock stands at %s, with %v armed; %s",
			intakeHoldsSubscription(holder), intakeSubscriptionSubject(keeper), tries.clock.Now(), tries.clock.Armed(), consumerState(keeperClient))
	})
}

func awaitHolderConnectedAgain(t *testing.T, holderClient *envoybustest.Client, hooked <-chan struct{}) {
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

func requireHolderHandlesNothingMore(t *testing.T, pool *store.Pool, holder, keeper *Intake, keeperClient *envoybustest.Client) {
	t.Helper()
	testwait.Until(t, "the process that lost the durable to hold no subscription, with the keeper holding the durable's hold and its subscription", func() (string, bool) {
		var named string
		if err := pool.QueryRow(t.Context(), "select coalesce((select holder::text from duty_holds where name = $1), '')",
			intakeHoldName(consumernames.DispatchDeliveryDurable)).Scan(&named); err != nil {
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

func deliveryDurableBound(natsClient *envoybustest.Client) bool {
	info, err := natsClient.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
	return err == nil && info.PushBound
}

func deliveryAckPending(natsClient *envoybustest.Client) int {
	info, err := natsClient.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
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
		w.WriteHeader(http.StatusNotFound)
	})
	return fetches, fake.newTestClient()
}

func reconnectTestClient(t *testing.T, uri string, options ...envoybustest.ConnectOption) *envoybustest.Client {
	t.Helper()
	natsClient, err := envoybustest.Connect([]string{uri}, options...)
	if err != nil {
		t.Fatalf("connect NATS at %s: %v", uri, err)
	}
	t.Cleanup(func() { envoybustest.Close(t, natsClient) })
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
