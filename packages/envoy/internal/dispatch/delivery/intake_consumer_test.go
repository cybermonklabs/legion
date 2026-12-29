package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

// If this test fails because it is brittle, delete it.
func TestIntakeStampsItsFlowControlOnADurableAnEarlierReleaseLeft(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)

	natsClient := intakeTestClient(t)

	legacy := natsgo.ConsumerConfig{
		Durable:        consumernames.DispatchDeliveryDurable,
		DeliverSubject: natsgo.NewInbox(),
		FilterSubjects: []string{
			"notifications.github.*.*.pr.*",
			contracts.GithubWorkflowSubject("acme", "widgets", pathBaseForTest(settings.DeployWorkflowPath), ">"),
			contracts.GithubWorkflowSubject("acme", "widgets", pathBaseForTest(settings.PRChecksWorkflowPath), ">"),
		},
		AckPolicy: natsgo.AckExplicitPolicy,
	}
	created, err := natsClient.JS().AddConsumer(testnatsstream.NotificationsStream, &legacy)
	if err != nil {
		t.Fatalf("pre-create the durable an earlier release left: %v", err)
	}
	if created.Config.MaxAckPending == intakeMaxAckPending || created.Config.AckWait == tuningFor(t).ackWait() {
		t.Fatalf("the pre-created durable already carries this release's flow control (%s/%d), so the test proves nothing",
			created.Config.AckWait, created.Config.MaxAckPending)
	}

	intake := newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), newFakeGitHub(t).newTestClient(), events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
	startIntake(t, intake)

	var info *natsgo.ConsumerInfo
	waitFor(t, func() bool {
		read, err := natsClient.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
		if errors.Is(err, natsgo.ErrConsumerNotFound) {
			return false
		}
		if err != nil {
			t.Fatalf("read consumer info: %v", err)
		}
		info = read
		return info.Config.MaxAckPending == intakeMaxAckPending && info.Config.AckWait == tuningFor(t).ackWait()
	}, func() string {
		if info == nil {
			return fmt.Sprintf("no durable named %s", consumernames.DispatchDeliveryDurable)
		}
		return fmt.Sprintf("durable ack_wait/max_ack_pending = %s/%d, want %s/%d (bind must correct an earlier release's flow control)",
			info.Config.AckWait, info.Config.MaxAckPending, tuningFor(t).ackWait(), intakeMaxAckPending)
	})
	if info.Config.FilterSubject != "" || !slices.Equal(info.Config.FilterSubjects, githubIntakeSubjects) {
		t.Fatalf("durable filter = %q / %v, want %v", info.Config.FilterSubject, info.Config.FilterSubjects, githubIntakeSubjects)
	}
	if worst := time.Duration(intakeMaxAckPending) * intakeMessageTimeout; worst >= tuningFor(t).ackWait() {
		t.Fatalf("intakeMaxAckPending*intakeMessageTimeout = %s, want less than the ack wait, intakeTuning.ackWait (%s)", worst, tuningFor(t).ackWait())
	}
}

// If this test fails because it is brittle, delete it.
func TestWhichFilterShapeDeliversAWorkflowSubject(t *testing.T) {
	t.Parallel()
	natsClient := intakeTestClient(t)
	const stored = 12
	for i := range stored {
		publishWorkflowEnvelope(t, natsClient, "acme", "widgets", ".github/workflows/deploy.yml", int64(6000+i))
	}
	subject := contracts.GithubWorkflowSubject("acme", "widgets", "deploy.yml", "in_progress")
	oldSet := []string{
		"notifications.github.*.*.pr.*",
		contracts.GithubWorkflowSubject("acme", "widgets", "deploy.yml", ">"),
		contracts.GithubWorkflowSubject("acme", "widgets", "pr-checks.yml", ">"),
	}
	t.Logf("stored %d messages on %q", stored, subject)

	probe := func(name string, config natsgo.ConsumerConfig) uint64 {
		t.Helper()
		config.AckPolicy = natsgo.AckExplicitPolicy
		info, err := natsClient.JS().AddConsumer(testnatsstream.NotificationsStream, &config)
		if err != nil {
			t.Logf("%s: AddConsumer refused: %v", name, err)
			return 0
		}
		defer deleteProbeConsumer(t, natsClient, info.Name)
		t.Logf("%s: pending=%d", name, info.NumPending)
		return info.NumPending
	}

	singleWorkflow := probe("FilterSubject = the workflow subject with >", natsgo.ConsumerConfig{FilterSubject: oldSet[1]})
	probe("FilterSubject = the PR subject", natsgo.ConsumerConfig{FilterSubject: oldSet[0]})
	probe("FilterSubject = the PR-checks workflow subject with >", natsgo.ConsumerConfig{FilterSubject: oldSet[2]})
	pluralOne := probe("pull, FilterSubjects = [the workflow subject with >]", natsgo.ConsumerConfig{FilterSubjects: []string{oldSet[1]}})
	pluralAll := probe("pull, FilterSubjects = the whole old set", natsgo.ConsumerConfig{FilterSubjects: oldSet})

	pushSingle := probe("push, FilterSubject = the workflow subject with >",
		natsgo.ConsumerConfig{DeliverSubject: natsgo.NewInbox(), FilterSubject: oldSet[1]})
	pushPluralOne := probe("push, FilterSubjects = [the workflow subject with >]",
		natsgo.ConsumerConfig{DeliverSubject: natsgo.NewInbox(), FilterSubjects: []string{oldSet[1]}})
	pushPluralAll := probe("push, FilterSubjects = the whole old set",
		natsgo.ConsumerConfig{DeliverSubject: natsgo.NewInbox(), FilterSubjects: oldSet})
	pushWide := probe("push, FilterSubjects = githubIntakeSubjects",
		natsgo.ConsumerConfig{DeliverSubject: natsgo.NewInbox(), FilterSubjects: githubIntakeSubjects})

	js, err := jetstream.New(natsClient.Conn, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open the jetstream API: %v", err)
	}
	deleteOnCleanup := func(durable string) {
		t.Cleanup(func() { deleteProbeConsumer(t, natsClient, durable) })
	}
	fetches := 0
	fetch := func(t *testing.T, name string, plural bool, want int, filters ...string) (runs, prs int) {
		t.Helper()
		fetches++
		config := jetstream.ConsumerConfig{Durable: fmt.Sprintf("probe-fetch-%d", fetches), AckPolicy: jetstream.AckExplicitPolicy}
		if plural {
			config.FilterSubjects = filters
		} else if len(filters) == 1 {
			config.FilterSubject = filters[0]
		} else {
			t.Fatalf("fetch %s: a single FilterSubject cannot hold %d filters", name, len(filters))
		}
		consumer, err := js.CreateConsumer(t.Context(), testnatsstream.NotificationsStream, config)
		if err != nil {
			t.Logf("fetch %s: create refused: %v", name, err)
			return 0, 0
		}
		deleteOnCleanup(config.Durable)
		batch, err := consumer.Fetch(want, jetstream.FetchContext(testwait.Context(t)))
		if err != nil {
			t.Logf("fetch %s: %v", name, err)
			return 0, 0
		}
		for msg := range batch.Messages() {
			if strings.Contains(msg.Subject(), ".pr.") {
				prs++
			} else {
				runs++
			}
			if err := msg.Ack(); err != nil {
				t.Logf("ack on %s: %v", name, err)
			}
		}
		t.Logf("fetch %s: %d of %d workflow runs and %d pull requests delivered (batch error %v)", name, runs, stored, prs, batch.Error())
		return runs, prs
	}
	for _, row := range []struct {
		name    string
		plural  bool
		filters []string
		runs    int
	}{
		{"single, the workflow subject", false, []string{oldSet[1]}, stored},
		{"plural, the workflow subject alone", true, []string{oldSet[1]}, stored},
		{"plural, the workflow subject then the PR-checks workflow subject", true, []string{oldSet[1], oldSet[2]}, stored},
		{"plural, a concrete PR subject then the workflow subject", true, []string{"notifications.github.acme.widgets.pr.1", oldSet[1]}, stored},
		{"plural, the PR subject then the workflow subject", true, []string{oldSet[0], oldSet[1]}, stored},
		{"plural, the workflow subject then the PR subject", true, []string{oldSet[1], oldSet[0]}, stored},
		{"plural, the whole old set", true, oldSet, stored},
	} {
		t.Run(row.name, func(t *testing.T) {
			if runs, _ := fetch(t, row.name, row.plural, stored, row.filters...); runs != row.runs {
				t.Errorf("delivered %d of %d workflow runs, want %d; revisit this table",
					runs, stored, row.runs)
			}
		})
	}

	old, err := natsClient.JS().AddConsumer(testnatsstream.NotificationsStream, &natsgo.ConsumerConfig{
		Durable:        "probe-old-config",
		DeliverSubject: natsgo.NewInbox(),
		FilterSubjects: oldSet,
		AckPolicy:      natsgo.AckExplicitPolicy,
		AckWait:        tuningFor(t).ackWait(),
		MaxAckPending:  intakeMaxAckPending,
	})
	if err != nil {
		t.Fatalf("create the old-config durable: %v", err)
	}
	deleteOnCleanup(old.Name)
	t.Logf("whole old config matched %d of %d stored messages", old.NumPending, stored)

	pushed := func(name, consumer, subject string, want int) {
		t.Helper()
		got := drain(t, natsClient, consumer, subject, want)
		t.Logf("%s: %d of %d arrived", name, got, stored)
		if got > want {
			t.Errorf("%s: %d of %d arrived, want %d: a message was delivered more than once", name, got, stored, want)
		}
	}
	pushed("bound to the old config with an empty subject", "probe-old-config", "", stored)
	if _, err := natsClient.JS().AddConsumer(testnatsstream.NotificationsStream, &natsgo.ConsumerConfig{
		Durable:        "probe-plural-delivering",
		DeliverSubject: natsgo.NewInbox(),
		FilterSubjects: []string{oldSet[1], oldSet[2]},
		AckPolicy:      natsgo.AckExplicitPolicy,
	}); err != nil {
		t.Fatalf("create the delivering plural-filter durable: %v", err)
	}
	deleteOnCleanup("probe-plural-delivering")
	pushed("bound to [workflow, PR-checks workflow] with an empty subject", "probe-plural-delivering", "", stored)
	set, err := natsClient.JS().AddConsumer(testnatsstream.NotificationsStream, &natsgo.ConsumerConfig{
		Durable:        "probe-new-config",
		DeliverSubject: natsgo.NewInbox(),
		FilterSubjects: githubIntakeSubjects,
		AckPolicy:      natsgo.AckExplicitPolicy,
		AckWait:        tuningFor(t).ackWait(),
		MaxAckPending:  intakeMaxAckPending,
	})
	if err != nil {
		t.Fatalf("create the durable of this release's filter subjects: %v", err)
	}
	deleteOnCleanup(set.Name)
	pushed("bound to the new config with an empty subject", set.Name, "", stored)

	if pushWide != stored {
		t.Fatalf("the push consumer this release creates matched %d of %d stored messages", pushWide, stored)
	}
	if singleWorkflow != stored {
		t.Fatalf("the workflow subject matched %d of %d stored messages as a single pull FilterSubject", singleWorkflow, stored)
	}
	t.Logf("verdict: pull single=%d plural-one=%d plural-all=%d | push single=%d plural-one=%d plural-all=%d wide=%d (of %d stored)",
		singleWorkflow, pluralOne, pluralAll, pushSingle, pushPluralOne, pushPluralAll, pushWide, stored)

	const prs = 5
	for n := range prs {
		payload, err := json.Marshal(map[string]string{"kind": "pr", "repo": "acme/widgets", "number": strconv.Itoa(n + 1)})
		if err != nil {
			t.Fatalf("encode pull request payload: %v", err)
		}
		id := fmt.Sprintf("%s-pr-%d", t.Name(), n+1)
		if err := natsClient.Publish(contracts.Envelope{
			EventID: id, Source: "github", SourceEventID: id, DedupeKey: "github." + id,
			Topic:   fmt.Sprintf("notifications.github.acme.widgets.pr.%d", n+1),
			Payload: string(payload), TraceID: id, IssuedAt: time.Now().UnixMilli(),
		}); err != nil {
			t.Fatalf("publish pull request envelope: %v", err)
		}
	}
	gotRuns, gotPRs := fetch(t, "plural, the whole old set, with pull requests stored too", true, stored+prs, oldSet...)
	if gotPRs != prs || gotRuns != stored {
		t.Fatalf("the old filter set delivered %d of %d pull requests and %d of %d workflow runs; this table says it delivers both kinds on this server, so revisit it",
			gotPRs, prs, gotRuns, stored)
	}
}

func drain(t *testing.T, natsClient *envoybustest.Client, consumer, subject string, want int) int {
	t.Helper()
	var mu sync.Mutex
	arrived := 0
	sub, err := natsClient.JS().Subscribe(subject, func(msg *natsgo.Msg) {
		mu.Lock()
		arrived++
		mu.Unlock()
		if err := msg.Ack(); err != nil {
			t.Logf("ack on %s: %v", consumer, err)
		}
	}, natsgo.Bind(testnatsstream.NotificationsStream, consumer), natsgo.ManualAck())
	if err != nil {
		t.Errorf("subscribe to %s on subject %q: %v", consumer, subject, err)
		return 0
	}
	defer func() {
		if err := sub.Unsubscribe(); err != nil {
			t.Logf("unsubscribe from %s: %v", consumer, err)
		}
	}()
	testwait.Until(t, fmt.Sprintf("%d messages to reach the subscription bound to %s on subject %q", want, consumer, subject), func() (int, bool) {
		mu.Lock()
		defer mu.Unlock()
		return arrived, arrived >= want
	})
	testwait.Until(t, fmt.Sprintf("the consumer %s to have nothing left to deliver and nothing unacknowledged", consumer), func() (string, bool) {
		info, err := natsClient.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumer)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("%d pending, %d unacknowledged", info.NumPending, info.NumAckPending), info.NumPending == 0 && info.NumAckPending == 0
	})
	mu.Lock()
	defer mu.Unlock()
	return arrived
}

func TestBindReplacesAPluralFilterDurableAtItsOwnAckFloor(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	natsClient := intakeTestClient(t)

	const acknowledged, unacknowledged = 5, 7
	for i := range acknowledged + unacknowledged {
		publishWorkflowEnvelope(t, natsClient, "acme", "widgets", settings.DeployWorkflowPath, int64(9000+i))
	}

	if _, err := natsClient.JS().AddConsumer(testnatsstream.NotificationsStream, &natsgo.ConsumerConfig{
		Durable: consumernames.DispatchDeliveryDurable,
		FilterSubjects: []string{
			contracts.GithubWorkflowSubject("acme", "widgets", pathBaseForTest(settings.DeployWorkflowPath), ">"),
			contracts.GithubWorkflowSubject("acme", "widgets", pathBaseForTest(settings.PRChecksWorkflowPath), ">"),
		},
		AckPolicy: natsgo.AckExplicitPolicy,
	}); err != nil {
		t.Fatalf("create the plural-filter durable: %v", err)
	}
	js, err := jetstream.New(natsClient.Conn, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open the jetstream API: %v", err)
	}
	legacy, err := js.Consumer(ctx, testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
	if err != nil {
		t.Fatalf("look up the plural-filter durable: %v", err)
	}
	batch, err := legacy.Fetch(acknowledged, jetstream.FetchContext(testwait.Context(t)))
	if err != nil {
		t.Fatalf("fetch from the plural-filter durable: %v", err)
	}
	got := 0
	for msg := range batch.Messages() {
		if err := msg.DoubleAck(ctx); err != nil {
			t.Fatalf("acknowledge a message on the plural-filter durable: %v", err)
		}
		got++
	}
	if err := batch.Error(); err != nil || got != acknowledged {
		t.Fatalf("fetch the first %d messages: got %d, err %v", acknowledged, got, err)
	}
	before, err := natsClient.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
	if err != nil {
		t.Fatalf("read the plural-filter durable: %v", err)
	}
	if before.AckFloor.Consumer != acknowledged {
		t.Fatalf("plural-filter durable ack floor = %d, want %d before the cutover", before.AckFloor.Consumer, acknowledged)
	}

	var mu sync.Mutex
	fetched := map[int64]int{}
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/actions/runs/{run_id}", func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.ParseInt(r.PathValue("run_id"), 10, 64)
		if err != nil {
			t.Errorf("parse run id %q: %v", r.PathValue("run_id"), err)
		}
		mu.Lock()
		fetched[id]++
		mu.Unlock()
		mustEncode(t, w, smallRun(id, time.Now().UTC()))
	})
	intake := newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
	startIntake(t, intake)

	awaitRuns(t, ctx, pool, natsClient, unacknowledged)
	awaitAcknowledged(t, natsClient)
	t.Log(intakeStateReport(t, natsClient))

	after, err := natsClient.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
	if err != nil {
		t.Fatalf("read the replacement durable: %v", err)
	}
	if after.Config.FilterSubject != "" || !slices.Equal(after.Config.FilterSubjects, githubIntakeSubjects) {
		t.Fatalf("replacement filter = %q / %v, want %v", after.Config.FilterSubject, after.Config.FilterSubjects, githubIntakeSubjects)
	}
	mu.Lock()
	defer mu.Unlock()
	for i := range acknowledged + unacknowledged {
		id, got := int64(9000+i), fetched[int64(9000+i)]
		if i < acknowledged && got != 0 {
			t.Errorf("run %d was acknowledged on the old durable and replayed %d times by the replacement", id, got)
		}
		if i >= acknowledged && got != 1 {
			t.Errorf("run %d was unacknowledged on the old durable and delivered %d times by the replacement, want 1", id, got)
		}
	}
}

const burstFetchLatency = 20 * time.Millisecond

func TestIntakeKeepsUpWithABurstOfDeliveryEvents(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)

	const burst = 30
	var mu sync.Mutex
	fetches := map[int64]int{}
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/actions/runs/{run_id}", func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.ParseInt(r.PathValue("run_id"), 10, 64)
		if err != nil {
			t.Errorf("parse run id %q: %v", r.PathValue("run_id"), err)
		}
		mu.Lock()
		fetches[id]++
		mu.Unlock()
		testwait.Pause(burstFetchLatency)
		mustEncode(t, w, smallRun(id, time.Now().UTC()))
	})

	natsClient := intakeTestClient(t)
	intake := newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
	startIntake(t, intake)
	awaitBoundDurable(t, natsClient)

	duplicates := 0
	for i := range burst {
		if publishWorkflowEnvelope(t, natsClient, "acme", "widgets", settings.DeployWorkflowPath, int64(4000+i)) {
			duplicates++
		}
	}
	if duplicates > 0 {
		t.Fatalf("%d of %d publishes were duplicates the stream already held, so the burst never reached the consumer", duplicates, burst)
	}
	awaitRuns(t, ctx, pool, natsClient, burst)
	t.Log(intakeStateReport(t, natsClient))

	awaitAcknowledged(t, natsClient)
	info, err := natsClient.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
	if err != nil {
		t.Fatalf("read consumer info: %v", err)
	}
	if info.NumRedelivered != 0 || info.NumAckPending != 0 || info.Delivered.Consumer != burst {
		t.Fatalf("consumer delivered=%d redelivered=%d ack_pending=%d, want %d/0/0 (every message delivered and acknowledged once, none redelivered)",
			info.Delivered.Consumer, info.NumRedelivered, info.NumAckPending, burst)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(fetches) != burst {
		t.Fatalf("distinct runs fetched = %d, want %d", len(fetches), burst)
	}
	for id, count := range fetches {
		if count != 1 {
			t.Fatalf("run %d fetched %d times, want exactly 1 (a redelivery repeats its GitHub calls)", id, count)
		}
	}
}

func TestIntakeDrainsABacklogPublishedBeforeItBinds(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)

	backlog := 3 * intakeMaxAckPending
	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/actions/runs/{run_id}", func(w http.ResponseWriter, r *http.Request) {
		id, err := strconv.ParseInt(r.PathValue("run_id"), 10, 64)
		if err != nil {
			t.Errorf("parse run id %q: %v", r.PathValue("run_id"), err)
		}
		mustEncode(t, w, smallRun(id, time.Now().UTC()))
	})

	natsClient := intakeTestClient(t)
	ackWaitPastTheRun(t)
	stopFirst := runIntake(t, newIntake(tuningFor(t), intakeTestClient(t), pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor()))
	awaitBoundDurable(t, natsClient)
	stopFirst()
	for i := range backlog {
		publishWorkflowEnvelope(t, natsClient, "acme", "widgets", settings.DeployWorkflowPath, int64(5000+i))
	}

	intake := newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
	startIntake(t, intake)

	awaitRuns(t, ctx, pool, natsClient, backlog)
	t.Log(intakeStateReport(t, natsClient))
}

// If this test fails because it is brittle, delete it.
func TestASecondProcessStandsByForADurableAnotherHolds(t *testing.T) {
	t.Parallel()
	logs, logger := captureTestLogs(t)
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	natsURL := testnats.URL(t)
	publisher := intakeTestClient(t, envoybustest.WithLogger(logger))

	var holderTried <-chan struct{}
	holder := startIntakeProcessWith(t, pool, natsURL, nil, func(intake *Intake) { holderTried = firstTryEnded(intake) }, envoybustest.WithLogger(logger))
	held := awaitPushBound(t, publisher, "", "the first process did not bind the durable")
	testwait.Receive(t, "the holder's first try for the hold to end", holderTried)
	tries := newHoldTries()
	startIntakeProcessWith(t, pool, natsURL, nil, tries.on, envoybustest.WithLogger(logger))
	tries.standBy(t, "the standby, while the first process held the durable", 0)
	standingBy := "dispatch delivery: NATS consumer held by another process; standing by"
	waitFor(t, func() bool {
		for _, record := range logs() {
			if record["msg"] == standingBy && record["name"] == consumernames.DispatchDeliveryDurable {
				return true
			}
		}
		return false
	}, func() string {
		return fmt.Sprintf("the standby said nothing about the durable it is standing by for: %v", logs())
	})
	for _, record := range logs() {
		if record["level"] == "ERROR" {
			t.Fatalf("standing by for a durable another process holds was logged as an error: %v", record)
		}
	}
	if info := awaitPushBound(t, publisher, "", "the first process lost the durable to the standby"); info.Config.DeliverSubject != held.Config.DeliverSubject || !info.Created.Equal(held.Created) {
		t.Fatalf("the standby changed the durable the first process holds: deliver subject %s created %s, was %s %s",
			info.Config.DeliverSubject, info.Created, held.Config.DeliverSubject, held.Created)
	}

	holder.stop()
	tries.untilDelivering(t, "the standby to take over the durable the first process let go")
	waitFor(t, func() bool {
		info, err := publisher.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
		return err == nil && info.PushBound && info.Config.DeliverSubject != held.Config.DeliverSubject
	}, func() string {
		return "the standby never took over the durable the first process let go: " + consumerState(publisher)
	})
}

// If this test fails because it is brittle, delete it.
func TestAConsumerAnotherProcessIsBoundToIsLeftAlone(t *testing.T) {
	t.Parallel()
	logs, logger := captureTestLogs(t)
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	natsURL := testnats.URL(t)
	holder := intakeTestClient(t, envoybustest.WithLogger(logger))

	legacy := natsgo.ConsumerConfig{
		Durable:        consumernames.DispatchDeliveryDurable,
		DeliverSubject: natsgo.NewInbox(),
		FilterSubjects: []string{
			"notifications.github.*.*.pr.*",
			contracts.GithubWorkflowSubject("acme", "widgets", pathBaseForTest(settings.DeployWorkflowPath), ">"),
		},
		AckPolicy: natsgo.AckExplicitPolicy,
	}
	before, err := holder.JS().AddConsumer(testnatsstream.NotificationsStream, &legacy)
	if err != nil {
		t.Fatalf("pre-create the durable an earlier release left: %v", err)
	}
	held, err := holder.Subscribe(legacy.FilterSubjects[0], func(*natsgo.Msg) {}, natsgo.Bind(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable), natsgo.ManualAck())
	if err != nil {
		t.Fatalf("bind the other process to the durable: %v", err)
	}
	t.Cleanup(func() { _ = held.Unsubscribe() })
	awaitPushBound(t, holder, "", "the durable is not bound to the other process")

	tries := newHoldTries()
	startIntakeProcessWith(t, pool, natsURL, nil, tries.on, envoybustest.WithLogger(logger))
	delivers := tries.first(t, "the intake's try for the hold as it starts")
	standingBy := "dispatch delivery: NATS consumer bound to a process that holds no hold; standing by until it lets go"
	waitFor(t, func() bool {
		for _, record := range logs() {
			if record["msg"] == standingBy && record["name"] == consumernames.DispatchDeliveryDurable {
				return true
			}
		}
		return false
	}, func() string {
		return fmt.Sprintf("the intake never said it was standing by for the bound durable: %v", logs())
	})
	for try := 1; try <= 2 && !delivers; try++ {
		delivers = tries.next(t, fmt.Sprintf("the intake's try %d after the one that stood by", try))
	}
	after := awaitPushBound(t, holder, "", "the other process lost its binding to the durable")
	if !slices.Equal(after.Config.FilterSubjects, legacy.FilterSubjects) || after.Config.FilterSubject != "" {
		t.Fatalf("the durable's filter is %q / %v, want the set it carried: %v",
			after.Config.FilterSubject, after.Config.FilterSubjects, legacy.FilterSubjects)
	}
	if !after.Created.Equal(before.Created) {
		t.Fatalf("the durable was recreated (created %s, was %s) while another process was bound to it", after.Created, before.Created)
	}
	if !held.IsValid() {
		t.Fatal("the other process lost the subscription it had bound to the durable")
	}
	for _, record := range logs() {
		if record["level"] == "ERROR" {
			t.Fatalf("leaving a bound consumer alone was logged as an error: %v", record)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestABindWhoseLeaseIsHeldElsewhereChangesNothing(t *testing.T) {
	t.Parallel()
	logs, logger := captureTestLogs(t)
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	leases := deliveryTestLeases(t, pool)
	natsClient := intakeTestClient(t, envoybustest.WithLogger(logger))

	before, err := natsClient.JS().AddConsumer(testnatsstream.NotificationsStream, &natsgo.ConsumerConfig{
		Durable:        consumernames.DispatchDeliveryDurable,
		DeliverSubject: natsgo.NewInbox(),
		FilterSubjects: githubIntakeSubjects,
		AckPolicy:      natsgo.AckExplicitPolicy,
	})
	if err != nil {
		t.Fatalf("pre-create the durable: %v", err)
	}

	taken, release := make(chan struct{}), make(chan struct{})
	ran := make(chan bool, 1)
	go func() {
		ran <- duty.Exclusive(ctx, logger, leases, consumerLease(consumernames.DispatchDeliveryDurable), time.Time{}, 0, func(context.Context) {
			close(taken)
			<-release
		})
	}()
	releaseLease := sync.OnceFunc(func() { close(release) })
	t.Cleanup(releaseLease)
	testwait.Receive(t, fmt.Sprintf("the other caller to take the %s lease", consumerLease(consumernames.DispatchDeliveryDurable)), taken)

	intake := newIntake(tuningFor(t), natsClient, pool, dayLongHoldRows{leases}, newFakeGitHub(t).newTestClient(), events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
	tries := newHoldTries()
	tries.on(intake)
	startIntake(t, intake)
	skips := func() int {
		n := 0
		for _, record := range logs() {
			if record["msg"] == "dispatch duty: leased pass skipped" && record["lease"] == consumerLease(consumernames.DispatchDeliveryDurable) {
				n++
			}
		}
		return n
	}
	delivers := tries.first(t, "the intake's try for the hold as it starts")
	for try := 1; try <= 2 && !delivers; try++ {
		delivers = tries.next(t, fmt.Sprintf("the intake's try %d after its start", try))
	}
	after, err := natsClient.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
	if err != nil {
		t.Fatalf("read the durable: %v", err)
	}
	if !after.Created.Equal(before.Created) || after.Config.DeliverSubject != before.Config.DeliverSubject || after.PushBound {
		t.Fatalf("the intake changed or bound a durable whose lease it did not hold: created %s deliver subject %s push-bound %t, was %s %s",
			after.Created, after.Config.DeliverSubject, after.PushBound, before.Created, before.Config.DeliverSubject)
	}
	if got := skips(); got < 3 {
		t.Fatalf("the intake skipped the %s lease %d times in its three tries, want 3: %v", consumerLease(consumernames.DispatchDeliveryDurable), got, logs())
	}

	releaseLease()
	if held := testwait.Receive(t, "the other caller's duty.Exclusive to return once the lease was released", ran); !held {
		t.Fatalf("the other caller never held the %s lease, so the take-over was free", consumerLease(consumernames.DispatchDeliveryDurable))
	}
	tries.untilDelivering(t, "the intake to take the durable over once the lease was free")
	takenOver := awaitPushBound(t, natsClient, "", "the intake did not take the durable over once the lease was free")
	if takenOver.Config.DeliverSubject == before.Config.DeliverSubject || takenOver.Config.MaxAckPending != intakeMaxAckPending || takenOver.Config.AckWait != tuningFor(t).ackWait() {
		t.Fatalf("the take-over left deliver subject %s ack_wait %s max_ack_pending %d, want a fresh subject and %s/%d",
			takenOver.Config.DeliverSubject, takenOver.Config.AckWait, takenOver.Config.MaxAckPending, tuningFor(t).ackWait(), intakeMaxAckPending)
	}
}

func awaitPushBound(t *testing.T, client *envoybustest.Client, notOn, failure string) *natsgo.ConsumerInfo {
	t.Helper()
	var info *natsgo.ConsumerInfo
	var err error
	waitFor(t, func() bool {
		info, err = client.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
		return err == nil && info.PushBound && info.Config.DeliverSubject != notOn
	}, func() string {
		return fmt.Sprintf("%s: %+v, %v", failure, info, err)
	})
	return info
}

type consumerGenerationRow struct {
	filterSubject  string
	filterSubjects string
	deliverPolicy  natsgo.DeliverPolicy
	ackPolicy      natsgo.AckPolicy
	ackWait        time.Duration
	maxAckPending  int
}

var consumerGenerations = map[int]map[string]consumerGenerationRow{
	1: {
		consumernames.DispatchDeliveryDurable: {
			filterSubject: "notifications.github.>",
			deliverPolicy: natsgo.DeliverAllPolicy,
			ackPolicy:     natsgo.AckExplicitPolicy,
			ackWait:       5 * time.Minute,
			maxAckPending: 4,
		},
		consumernames.DispatchJobDurable: {
			filterSubject: "notifications.github.*.*.job.>",
			deliverPolicy: natsgo.DeliverNewPolicy,
			ackPolicy:     natsgo.AckExplicitPolicy,
			ackWait:       30 * time.Second,
			maxAckPending: 64,
		},
	},
	2: {
		consumernames.DispatchDeliveryDurable: {
			filterSubject: "notifications.github.>",
			deliverPolicy: natsgo.DeliverNewPolicy,
			ackPolicy:     natsgo.AckExplicitPolicy,
			ackWait:       5 * time.Minute,
			maxAckPending: 4,
		},
		consumernames.DispatchJobDurable: {
			filterSubject: "notifications.github.*.*.job.>",
			deliverPolicy: natsgo.DeliverNewPolicy,
			ackPolicy:     natsgo.AckExplicitPolicy,
			ackWait:       30 * time.Second,
			maxAckPending: 64,
		},
	},
	3: {
		consumernames.DispatchDeliveryDurable: {
			filterSubjects: strings.Join([]string{
				"notifications.github.*.*.comment", "notifications.github.*.*.comment.>",
				"notifications.github.*.*.default_branch", "notifications.github.*.*.default_branch.>",
				"notifications.github.*.*.github_app_authorization", "notifications.github.*.*.github_app_authorization.>",
				"notifications.github.*.*.installation", "notifications.github.*.*.installation.>",
				"notifications.github.*.*.installation_repositories", "notifications.github.*.*.installation_repositories.>",
				"notifications.github.*.*.issue", "notifications.github.*.*.issue.>",
				"notifications.github.*.*.job", "notifications.github.*.*.job.>",
				"notifications.github.*.*.mention", "notifications.github.*.*.mention.>",
				"notifications.github.*.*.merge_group", "notifications.github.*.*.merge_group.>",
				"notifications.github.*.*.pr", "notifications.github.*.*.pr.>",
				"notifications.github.*.*.push", "notifications.github.*.*.push.>",
				"notifications.github.*.*.repository", "notifications.github.*.*.repository.>",
				"notifications.github.*.*.review", "notifications.github.*.*.review.>",
				"notifications.github.*.*.sub_issue", "notifications.github.*.*.sub_issue.>",
				"notifications.github.*.*.workflow", "notifications.github.*.*.workflow.>",
			}, ","),
			deliverPolicy: natsgo.DeliverNewPolicy,
			ackPolicy:     natsgo.AckExplicitPolicy,
			ackWait:       5 * time.Minute,
			maxAckPending: 4,
		},
		consumernames.DispatchJobDurable: {
			filterSubject: "notifications.github.*.*.job.>",
			deliverPolicy: natsgo.DeliverNewPolicy,
			ackPolicy:     natsgo.AckExplicitPolicy,
			ackWait:       30 * time.Second,
			maxAckPending: 64,
		},
	},
	4: {
		consumernames.DispatchDeliveryDurable: {
			filterSubjects: strings.Join([]string{
				"notifications.github.*.*.comment", "notifications.github.*.*.comment.>",
				"notifications.github.*.*.default_branch", "notifications.github.*.*.default_branch.>",
				"notifications.github.*.*.github_app_authorization", "notifications.github.*.*.github_app_authorization.>",
				"notifications.github.*.*.installation", "notifications.github.*.*.installation.>",
				"notifications.github.*.*.installation_repositories", "notifications.github.*.*.installation_repositories.>",
				"notifications.github.*.*.issue", "notifications.github.*.*.issue.>",
				"notifications.github.*.*.job", "notifications.github.*.*.job.>",
				"notifications.github.*.*.mention", "notifications.github.*.*.mention.>",
				"notifications.github.*.*.merge_group", "notifications.github.*.*.merge_group.>",
				"notifications.github.*.*.pr", "notifications.github.*.*.pr.>",
				"notifications.github.*.*.push", "notifications.github.*.*.push.>",
				"notifications.github.*.*.repository", "notifications.github.*.*.repository.>",
				"notifications.github.*.*.review", "notifications.github.*.*.review.>",
				"notifications.github.*.*.sub_issue", "notifications.github.*.*.sub_issue.>",
				"notifications.github.*.*.workflow", "notifications.github.*.*.workflow.>",
				"notifications.github.*.*.stream.*.merge_conflict",
			}, ","),
			deliverPolicy: natsgo.DeliverNewPolicy,
			ackPolicy:     natsgo.AckExplicitPolicy,
			ackWait:       5 * time.Minute,
			maxAckPending: 4,
		},
		consumernames.DispatchJobDurable: {
			filterSubject: "notifications.github.*.*.job.>",
			deliverPolicy: natsgo.DeliverNewPolicy,
			ackPolicy:     natsgo.AckExplicitPolicy,
			ackWait:       30 * time.Second,
			maxAckPending: 64,
		},
	},
	5: {
		consumernames.DispatchDeliveryDurable: {
			filterSubjects: strings.Join([]string{
				"notifications.github.*.*.comment", "notifications.github.*.*.comment.>",
				"notifications.github.*.*.default_branch", "notifications.github.*.*.default_branch.>",
				"notifications.github.*.*.github_app_authorization", "notifications.github.*.*.github_app_authorization.>",
				"notifications.github.*.*.installation", "notifications.github.*.*.installation.>",
				"notifications.github.*.*.installation_repositories", "notifications.github.*.*.installation_repositories.>",
				"notifications.github.*.*.issue", "notifications.github.*.*.issue.>",
				"notifications.github.*.*.job", "notifications.github.*.*.job.>",
				"notifications.github.*.*.mention", "notifications.github.*.*.mention.>",
				"notifications.github.*.*.merge_group", "notifications.github.*.*.merge_group.>",
				"notifications.github.*.*.pr", "notifications.github.*.*.pr.>",
				"notifications.github.*.*.push", "notifications.github.*.*.push.>",
				"notifications.github.*.*.repository", "notifications.github.*.*.repository.>",
				"notifications.github.*.*.review", "notifications.github.*.*.review.>",
				"notifications.github.*.*.sub_issue", "notifications.github.*.*.sub_issue.>",
				"notifications.github.*.*.workflow", "notifications.github.*.*.workflow.>",
				"notifications.github.*.*.stream.*.merge_conflict",
				"notifications.github.*.*.readiness",
			}, ","),
			deliverPolicy: natsgo.DeliverNewPolicy,
			ackPolicy:     natsgo.AckExplicitPolicy,
			ackWait:       5 * time.Minute,
			maxAckPending: 4,
		},
		consumernames.DispatchJobDurable: {
			filterSubject: "notifications.github.*.*.job.>",
			deliverPolicy: natsgo.DeliverNewPolicy,
			ackPolicy:     natsgo.AckExplicitPolicy,
			ackWait:       30 * time.Second,
			maxAckPending: 64,
		},
	},
}

func TestGitHubSubjectsKeepTheirRecordedNames(t *testing.T) {
	t.Parallel()
	config := deliveryConsumerConfig(&intakeTuning{maxAckPending: intakeMaxAckPending, messageTimeout: intakeMessageTimeout, ackLanding: intakeAckLanding})
	recorded := consumerGenerations[consumerConfigGeneration][consumernames.DispatchDeliveryDurable]
	if got := strings.Join(config.FilterSubjects, ","); got != recorded.filterSubjects {
		t.Errorf("GitHub intake filters = %s, recorded %s", got, recorded.filterSubjects)
	}
	builders := append(contracts.GithubFiltersWithoutNamedOnly(contracts.GithubFilter("*.*")),
		contracts.GithubFilter("*.*.stream.*.merge_conflict"), contracts.GithubFilter("*.*.readiness"))
	if !slices.Equal(config.FilterSubjects, builders) {
		t.Errorf("GitHub intake filters = %q, generated %q", config.FilterSubjects, builders)
	}
	if got := deliveryFallbackConfig(config).FilterSubject; got != "notifications.github.>" || got != contracts.GithubFilter(">") {
		t.Errorf("GitHub fallback filter = %q, recorded notifications.github.>", got)
	}
	if jobSubject != "notifications.github.*.*.job.>" || jobSubject != contracts.GithubFilter("*.*.job.>") {
		t.Errorf("GitHub job filter = %q, recorded notifications.github.*.*.job.>", jobSubject)
	}
}

// If this test fails because it is brittle, delete it.
func TestTheConsumerConfigEqualsItsGenerationsPinnedRow(t *testing.T) {
	t.Parallel()
	rows, ok := consumerGenerations[consumerConfigGeneration]
	if !ok {
		t.Fatalf("generation %d has no pinned rows; add them with the configs it ships", consumerConfigGeneration)
	}
	tuning := newIntakeTuning()
	delivery := newIntake(tuning, nil, nil, nil, nil, nil, nil, NewAttributor())
	jobs := newJobIntake(tuning, nil, nil, nil, nil, nil, nil)
	for _, config := range []natsgo.ConsumerConfig{delivery.config(delivery.tuning), jobs.config(jobs.tuning)} {
		row, ok := rows[config.Durable]
		if !ok {
			t.Errorf("generation %d has no pinned row for %s", consumerConfigGeneration, config.Durable)
			continue
		}
		got := consumerGenerationRow{
			filterSubject:  config.FilterSubject,
			filterSubjects: strings.Join(config.FilterSubjects, ","),
			deliverPolicy:  config.DeliverPolicy,
			ackPolicy:      config.AckPolicy,
			ackWait:        config.AckWait,
			maxAckPending:  config.MaxAckPending,
		}
		if got != row {
			t.Errorf("generation %d ships %s as %+v, but its pinned row is %+v; a changed config takes a new generation",
				consumerConfigGeneration, config.Durable, got, row)
		}
		if stamped := config.Metadata[generationKey]; stamped != strconv.Itoa(consumerConfigGeneration) {
			t.Errorf("%s is created stamped with generation %q, want %d", config.Durable, stamped, consumerConfigGeneration)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestTheDeliveryFallbackConfigIsGenerationTwosPinnedRow(t *testing.T) {
	t.Parallel()
	tuning := newIntakeTuning()
	config := deliveryFallbackConfig(deliveryConsumerConfig(tuning))
	row := consumerGenerations[deliveryFallbackGeneration][consumernames.DispatchDeliveryDurable]
	got := consumerGenerationRow{
		filterSubject:  config.FilterSubject,
		filterSubjects: strings.Join(config.FilterSubjects, ","),
		deliverPolicy:  config.DeliverPolicy,
		ackPolicy:      config.AckPolicy,
		ackWait:        config.AckWait,
		maxAckPending:  config.MaxAckPending,
	}
	if got != row {
		t.Errorf("the fallback config is %+v, but generation %d's pinned row is %+v", got, deliveryFallbackGeneration, row)
	}
	if stamped := config.Metadata[generationKey]; stamped != strconv.Itoa(deliveryFallbackGeneration) {
		t.Errorf("the fallback config is stamped with generation %q, want %d", stamped, deliveryFallbackGeneration)
	}
}
