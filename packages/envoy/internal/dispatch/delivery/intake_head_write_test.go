package delivery

import (
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
)

func TestAnEnvelopeWhoseHeadRowCouldNotBeStoredIsHandedBack(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	seedDeliveryProject(t, ctx, pool)
	withoutBranchCommits(t, ctx, pool)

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
		t.Fatalf("head rows stored while branch_commits is away = %d, want none", stored)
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
	restoreBranchCommits := withoutBranchCommits(t, ctx, pool)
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
		return "the holder's handler has not returned with branch_commits absent: " + consumerState(publisher)
	})
	restoreBranchCommits()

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
