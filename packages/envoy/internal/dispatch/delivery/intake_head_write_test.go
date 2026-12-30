package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

func TestAnEnvelopeWhoseHeadRowCouldNotBeStoredIsHandedBack(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	seedDeliveryProject(t, ctx, pool)
	withoutBranchCommitReads(t, ctx, pool)

	natsClient := intakeTestClient(t)
	ackWaitPastTheRun(t)
	redeliverHeadWritesSoon(t)
	startIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool),
		newFakeGitHub(t).newTestClient(), events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor()))
	awaitBoundDurable(t, natsClient)
	before := deliveryConsumerInfo(t, natsClient).Delivered.Consumer

	publishPullRequestEnvelope(t, natsClient, "acme", "widgets", 9101, map[string]string{
		"kind": "pr", "action": "closed", "merged": "true", "repo": "acme/widgets",
		"number": "9101", "author": "octocat", "base_ref": "integration/x",
		"head_sha":         "1111111111111111111111111111111111111111",
		"merge_commit_sha": "2222222222222222222222222222222222222222",
	})

	var info *natsgo.ConsumerInfo
	waitFor(t, func() bool {
		info = deliveryConsumerInfo(t, natsClient)
		return info.Delivered.Consumer-before >= 2
	}, func() string {
		return fmt.Sprintf("the envelope was delivered %d time(s) and never handed back, though no head row was stored: %+v",
			info.Delivered.Consumer-before, info)
	})

	var stored int
	if err := pool.QueryRow(ctx, "select count(*) from pull_request_heads where number = 9101").Scan(&stored); err != nil {
		t.Fatalf("read the head rows: %v", err)
	}
	if stored != 0 {
		t.Fatalf("head rows stored while branch_commit_reads is away = %d, want none", stored)
	}
}

func TestAMergeWhoseResultsCensusFailsIsHandedBack(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const number = 9102
	issue := seedHeadIssue(t, ctx, pool, number)
	conn, err := pgxpool.NewWithConfig(ctx, pool.Config())
	if err != nil {
		t.Fatalf("open the intake's database pool: %v", err)
	}
	intakePool := store.NewPool(conn, func(conn store.Conn) store.Conn {
		return &failLandingCensusOnce{Conn: conn}
	})
	t.Cleanup(intakePool.Close)

	logs := captureIntakeLogs(t)
	ackWaitPastTheRun(t)
	tuning := tuningFor(t)
	tuning.headWriteRedeliverAfter = time.Second
	settler := &recordingSettler{}
	WithResultsSettler(settler)(tuning)
	client := intakeTestClient(t)
	startIntake(t, newIntake(tuning, client, intakePool, deliveryTestLeases(t, pool),
		noGitHubRequests(t), events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor()))
	awaitBoundDurable(t, client)
	answers := durableAnswers(t, client)
	fields := openedForKey(number, issue, factSHA(0xd42))
	fields["action"], fields["merged"], fields["merge_commit_sha"] = "closed", "true", factSHA(0xd43)
	publishPullRequestEnvelope(t, client, "acme", "widgets", number, fields)

	first := testwait.Until(t, "the delivery durable's answer to the merge", func() (string, bool) {
		if got := answers(); len(got) != 0 {
			return got[0], true
		}
		return "", false
	})
	if head := readHead(t, ctx, pool, deliveryRepo, number); head.State != "merged" || head.IssueKey == nil || *head.IssueKey != issue {
		t.Fatalf("the merge's head after the first delivery = %+v, want merged and credited to %s", head, issue)
	}
	if !slices.ContainsFunc(logs(), func(record map[string]any) bool {
		err, _ := record["error"].(string)
		return strings.Contains(err, "read the issues behind a landing") &&
			strings.Contains(err, `relation "pull_request_heads" does not exist (SQLSTATE 42P01)`)
	}) {
		t.Fatal("the merge did not encounter the injected relation error during the results census")
	}
	if !strings.HasPrefix(first, "-NAK") {
		t.Fatalf("the merge whose results census failed received %q, want a handback (-NAK)", first)
	}

	awaitAcknowledged(t, client)
	if got := settler.issues(); !slices.Equal(got, []string{issue}) {
		t.Fatalf("the merge's redelivery settled %v, want exactly [%s]", got, issue)
	}
}

func TestAParkedMergeRemembersTheResultsCensusThatFailed(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	const number = 9105
	issue := seedHeadIssue(t, ctx, pool, number)
	conn, err := pgxpool.NewWithConfig(ctx, pool.Config())
	if err != nil {
		t.Fatal(err)
	}
	intakePool := store.NewPool(conn, func(conn store.Conn) store.Conn {
		return &failLandingCensusOnce{Conn: conn}
	})
	t.Cleanup(intakePool.Close)

	fake := newFakeGitHub(t)
	answerGitHub(t, fake, nil)
	var labeled atomic.Bool
	var reads atomic.Int32
	answerUnlabeledMergedPull(t, fake, number, &labeled, &reads)
	ackWaitPastTheRun(t)
	logs := captureIntakeLogs(t)
	tuning := tuningFor(t)
	tuning.headWriteMaxDeliveries = 1
	settler := &recordingSettler{}
	WithResultsSettler(settler)(tuning)
	client := intakeTestClient(t)
	startIntake(t, newIntake(tuning, client, intakePool, deliveryTestLeases(t, pool), fake.newTestClient(),
		events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor()))
	awaitBoundDurable(t, client)
	fields := openedForKey(number, issue, factSHA(0xd46))
	fields["action"], fields["merged"], fields["merge_commit_sha"] = "closed", "true", factSHA(0xd47)
	fields["author"] = "octocat"
	publishPullRequestEnvelope(t, client, "acme", "widgets", number, fields)
	awaitAcknowledged(t, client)
	if len(settler.issues()) != 0 {
		t.Fatal("the merge's Results census did not fail before settlement")
	}
	if !slices.ContainsFunc(logs(), func(record map[string]any) bool {
		err, _ := record["error"].(string)
		return strings.Contains(err, "read the issues behind a landing") &&
			strings.Contains(err, `relation "pull_request_heads" does not exist (SQLSTATE 42P01)`)
	}) {
		t.Fatal("the merge did not encounter the injected relation error during the results census")
	}
	if head := readHead(t, ctx, pool, deliveryRepo, number); head.State != "merged" || head.IssueKey == nil || *head.IssueKey != issue {
		t.Fatalf("the parked merge's head was %+v, want merged and credited to %s", head, issue)
	}
	var guid, payload string
	if err := pool.QueryRow(ctx, `select delivery_guid, payload from delivery_owed_envelopes where kind = 'pr' and action = 'closed'`).Scan(&guid, &payload); err != nil {
		t.Fatalf("read the parked merge: %v", err)
	}
	var debt struct {
		ResultsSettlement bool `json:"_dispatch_results_settlement_owed"`
	}
	if err := json.Unmarshal([]byte(payload), &debt); err != nil || !debt.ResultsSettlement {
		t.Fatalf("the parked merge did not retain its Results settlement debt: %s (%v)", payload, err)
	}

	reconcile := NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor()).
		ReadMergedHeadCI(newMergedHeadRecords(client, tuning.mergedHeadClock)).SettleSavedResults(settler)
	if _, err := reconcile.replayOwedDeliveries(ctx, &settings, time.Now(), false, nil); err != nil {
		t.Fatal(err)
	}
	if got := settler.issues(); len(got) != 0 {
		t.Fatalf("the head-only replay settled %v before the timeline replay, want none", got)
	}
	if _, err := reconcile.replayOwedDeliveries(ctx, &settings, time.Now(), true, nil); err != nil {
		t.Fatal(err)
	}
	if got := settler.issues(); !slices.Equal(got, []string{issue}) {
		t.Fatalf("saved merge replay settled %v, want exactly [%s]", got, issue)
	}
	var stillOwed bool
	if err := pool.QueryRow(ctx, `select (payload::jsonb ? '_dispatch_results_settlement_owed')
		from delivery_owed_envelopes where delivery_guid = $1`, guid).Scan(&stillOwed); err != nil || stillOwed {
		t.Fatalf("after settlement while the timeline is still owed: settlement marker %t, err %v", stillOwed, err)
	}

	labeled.Store(true)
	if _, err := pool.Exec(ctx, `update delivery_owed_envelopes set next_attempt_at = now() where delivery_guid = $1`, guid); err != nil {
		t.Fatal(err)
	}
	if _, err := reconcile.replayOwedDeliveries(ctx, &settings, time.Now(), true, nil); err != nil {
		t.Fatal(err)
	}
	var timelineStored bool
	if err := pool.QueryRow(ctx, `select exists (select from delivery_pull_requests where repo = $1 and number = $2)`,
		deliveryRepo, number).Scan(&timelineStored); err != nil || !timelineStored || owedCount(t, ctx, pool) != 0 {
		t.Fatalf("the recovered timeline was stored = %t, err = %v, want stored and no saved row", timelineStored, err)
	}
	if got := settler.issues(); !slices.Equal(got, []string{issue}) {
		t.Fatalf("replaying the remaining timeline work repeated settlement: %v, want [%s]", got, issue)
	}
}

type failLandingCensusOnce struct {
	store.Conn
	failed atomic.Bool
}

func (c *failLandingCensusOnce) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if !strings.HasPrefix(strings.TrimSpace(sql), "with recursive behind (") || !c.failed.CompareAndSwap(false, true) {
		return c.Conn.Query(ctx, sql, args...)
	}
	tx, err := c.Conn.BeginRead(ctx)
	if err != nil {
		return nil, err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if _, err := tx.Exec(ctx, `set local search_path = pg_catalog`); err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, sql, args...); err != nil {
		return nil, err
	}
	return nil, fmt.Errorf("the results census unexpectedly succeeded with search_path set to pg_catalog")
}

func TestAPullRequestWhoseDefaultBranchWriteFailsIsHandedBack(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const number, branch = 9103, "branch-owed"
	issue := seedHeadIssue(t, ctx, pool, number)
	if _, err := pool.Exec(ctx, `
		alter table repository_default_branches add constraint refuse_test_branch
		check (default_branch <> 'branch-owed')`); err != nil {
		t.Fatalf("block the default branch write: %v", err)
	}

	logs := captureIntakeLogs(t)
	ackWaitPastTheRun(t)
	tuning := tuningFor(t)
	tuning.headWriteRedeliverAfter = time.Second
	client := intakeTestClient(t)
	startIntake(t, newIntake(tuning, client, pool, deliveryTestLeases(t, pool),
		noGitHubRequests(t), events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor()))
	awaitBoundDurable(t, client)
	answers := durableAnswers(t, client)
	fields := openedForKey(number, issue, factSHA(0xd44))
	fields[defaultBranchField] = branch
	publishPullRequestEnvelope(t, client, "acme", "widgets", number, fields)

	first := testwait.Until(t, "the delivery durable's answer to the pull request", func() (string, bool) {
		if got := answers(); len(got) != 0 {
			return got[0], true
		}
		return "", false
	})
	if head := readHead(t, ctx, pool, deliveryRepo, number); head.IssueKey == nil || *head.IssueKey != issue {
		t.Fatalf("the first delivery stored head %+v, want credit for %s", head, issue)
	}
	var stored bool
	if err := pool.QueryRow(ctx, `
		select exists (select from repository_default_branches where repo = $1 and default_branch = $2)`,
		deliveryRepo, branch).Scan(&stored); err != nil || stored {
		t.Fatalf("the blocked default branch was present = %t, err = %v, want false", stored, err)
	}
	if !slices.ContainsFunc(logs(), func(record map[string]any) bool {
		err, _ := record["error"].(string)
		return strings.Contains(err, "refuse_test_branch")
	}) {
		t.Fatal("the pull request's default branch write did not hit the injected constraint")
	}
	if !strings.HasPrefix(first, "-NAK") {
		t.Fatalf("the pull request whose default branch write failed received %q, want a handback (-NAK)", first)
	}
	if _, err := pool.Exec(ctx, `alter table repository_default_branches drop constraint refuse_test_branch`); err != nil {
		t.Fatalf("allow the default branch write again: %v", err)
	}
	awaitAcknowledged(t, client)
	var got string
	if err := pool.QueryRow(ctx, `select default_branch from repository_default_branches where repo = $1`,
		deliveryRepo).Scan(&got); err != nil || got != branch {
		t.Fatalf("the branch after redelivery = %q, err = %v, want %q", got, err, branch)
	}
}

const headWriteHoldNumber = 9104

type headWriteProcess struct {
	intake  *Intake
	leases  *cuttableLeases
	reads   atomic.Int64
	release func()
}

func startHeadWriteProcess(t *testing.T, pool *store.Pool, natsURL string, hold bool, before func(*Intake)) *headWriteProcess {
	t.Helper()
	second := storetest.SecondProcess(t, &store.Store{Pool: pool})
	leasePool := deliveryTestLeases(t, second.Pool)
	client, err := envoybustest.Connect([]string{natsURL}, envoybustest.WithName(intakeConnectionName))
	if err != nil {
		t.Fatalf("connect the process's intake: %v", err)
	}
	t.Cleanup(func() { envoybustest.Close(t, client) })
	process := &headWriteProcess{leases: &cuttableLeases{pool: leasePool}}

	held := make(chan struct{})
	var first sync.Once
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/pulls/{number}/commits", func(w http.ResponseWriter, r *http.Request) {
		process.reads.Add(1)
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
		mustEncode(t, w, []any{})
	})
	github := fake.newHoldingClient()
	process.release = sync.OnceFunc(func() { close(held) })
	t.Cleanup(process.release)

	process.intake = newIntake(tuningFor(t), client, second.Pool, process.leases, github, events.NewBroker(),
		loadedSettingsCache(t, t.Context(), second.Pool), NewAttributor())
	before(process.intake)
	runIntake(t, process.intake)
	return process
}

func durableAnswers(t *testing.T, client *envoybustest.Client) func() []string {
	t.Helper()
	var mu sync.Mutex
	var answers []string
	sub, err := client.SubscribeCore("$JS.ACK."+testnatsstream.NotificationsStream+"."+consumernames.DispatchDeliveryDurable+".>",
		func(msg *natsgo.Msg) {
			mu.Lock()
			answers = append(answers, string(msg.Data))
			mu.Unlock()
		})
	if err != nil {
		t.Fatalf("subscribe to the delivery durable's answers: %v", err)
	}
	t.Cleanup(func() {
		if err := sub.Unsubscribe(); err != nil {
			t.Logf("unsubscribe from the delivery durable's answers: %v", err)
		}
	})
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(answers)
	}
}

func answersOnceAcknowledged(t *testing.T, answers func() []string, acks int) []string {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("%d acknowledgement(s), which the durable shows, to reach the record of its answers", acks), func() ([]string, bool) {
		recorded := answers()
		got := 0
		for _, answer := range recorded {
			if answer == "+ACK" {
				got++
			}
		}
		return recorded, got >= acks
	})
}

func TestAHolderWhoseHoldLapsedPublishesNoHandBackAndTheKeeperIsHandedTheEnvelopeOnce(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	seedDeliveryProject(t, ctx, pool)
	restoreBranchCommitReads := withoutBranchCommitReads(t, ctx, pool)
	natsURL := testnats.URL(t)
	publisher := intakeTestClient(t)
	answers := durableAnswers(t, publisher)

	ackWaitPastTheRun(t)
	holdClock := fakeIntakeClock()
	var holderTried <-chan struct{}
	holder := startHeadWriteProcess(t, pool, natsURL, true, func(intake *Intake) {
		intake.holdClock = holdClock
		holderTried = firstTryEnded(intake)
	})
	awaitBoundDurable(t, publisher)
	testwait.Receive(t, "the holder's first try for the hold to end", holderTried)
	keepHoldRowLive(t, pool, holder.intake.holder)
	tries := newHoldTries()
	keeper := startHeadWriteProcess(t, pool, natsURL, false, tries.on)
	tries.standBy(t, "the keeper, while the holder held the durable", 0)

	publishPullRequestEnvelope(t, publisher, "acme", "widgets", headWriteHoldNumber, map[string]string{
		"kind": "pr", "action": "closed", "merged": "true", "repo": "acme/widgets",
		"number": strconv.Itoa(headWriteHoldNumber), "author": "octocat",
		"base_ref": "integration/x", "head_ref": "topic/none", "head_repo": "acme/widgets",
		"head_sha":         "5555555555555555555555555555555555555555",
		"merge_commit_sha": "6666666666666666666666666666666666666666",
	})
	waitFor(t, func() bool { return holder.reads.Load() == 1 }, func() string {
		return "the holder's handler never reached the read this row holds it in: " + consumerState(publisher)
	})

	holder.leases.cut.Store(true)
	loseHold(t, holdClock, holder.intake)
	waitFor(t, func() bool { return keyedRunnerStopped(holder.intake) }, func() string {
		return "the holder never began stopping, though its hold is lost: " + consumerState(publisher)
	})
	holder.release()

	waitFor(t, func() bool {
		info, err := publisher.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
		return err == nil && !info.PushBound
	}, func() string {
		return "the holder has not let the durable go: " + consumerState(publisher)
	})
	waitFor(t, func() bool { return keyedRunnerIdle(holder.intake) }, func() string {
		return "the holder's handler has not returned with branch_commit_reads absent: " + consumerState(publisher)
	})
	restoreBranchCommitReads()

	lapseHoldRow(t, pool, holder.intake.holder)
	awaitDurableTakenOver(t, holder.intake, keeper.intake, publisher, tries)
	waitFor(t, func() bool { return keeper.reads.Load() >= 1 }, func() string {
		return fmt.Sprintf("the keeper was never handed the envelope the holder left unanswered: holder %d read(s), keeper %d; %s",
			holder.reads.Load(), keeper.reads.Load(), consumerState(publisher))
	})
	awaitEverythingAcknowledged(t, publisher)
	published := answersOnceAcknowledged(t, answers, 1)
	var handedBack []string
	for _, answer := range published {
		if strings.HasPrefix(answer, "-NAK") {
			handedBack = append(handedBack, answer)
		}
	}
	if len(handedBack) > 0 {
		t.Errorf("hand-backs published to the delivery durable = %q, want none: the holder's hold had lapsed, so its hand-back lands on the durable the keeper's take-over recreated",
			handedBack)
	}
	if read := keeper.reads.Load(); read != 1 {
		t.Errorf("the keeper handled the envelope %d time(s), want the one the take-over hands it: %s", read, consumerState(publisher))
	}
	if read := holder.reads.Load(); read != 1 {
		t.Errorf("the holder handled the envelope %d time(s), want the one its lapsed hold left unanswered", read)
	}
	var stored int
	if err := pool.QueryRow(ctx, "select count(*) from pull_request_heads where number = $1",
		headWriteHoldNumber).Scan(&stored); err != nil {
		t.Fatalf("read the head rows: %v", err)
	}
	if stored != 1 {
		t.Errorf("head rows of the pull request the holder could not store = %d, want the one the keeper wrote: the envelope was lost with the hold", stored)
	}
}

func TestADeliveryWhoseHoldHasLapsedAnswersNothingOfItsOwn(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	held := fakeIntakeClock()
	hold, err := duty.TryHold(ctx, deliveryTestLeases(t, pool), "delivery-test-lapsing-hold", uuid.New(),
		duty.HoldOptions{TTL: intakeHoldTTL, Renew: intakeHoldRenew, Margin: intakeHoldMargin, Clock: held})
	if err != nil {
		t.Fatalf("take the hold this row lapses: %v", err)
	}
	if hold == nil {
		t.Fatal("the hold this row lapses is held by another process, though the test's database is its own")
	}
	delivery := &intakeDelivery{hold: hold, holdClock: held, handling: ctx, subject: natsgo.NewInbox()}
	if !delivery.mayAnswer() {
		t.Fatal("a delivery under a live hold, with nothing stopped, reports that it may not answer the durable itself")
	}

	if err := hold.Lapse(ctx); err != nil {
		t.Fatalf("lapse the hold: %v", err)
	}
	if delivery.mayAnswer() {
		t.Fatal("a delivery whose hold has lapsed reports that it may still answer the durable: a hand-back it publishes reaches the durable the next holder's take-over recreated")
	}
}
