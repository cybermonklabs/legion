package delivery

// The intake's durable: the filter subject it carries, the flow control bind stamps on it, its
// cutover from an earlier release's durable, and how it keeps up with a burst and a backlog.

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

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestIntakeStampsItsFlowControlOnADurableAnEarlierReleaseLeft holds what bind does to the
// durable production already has. An earlier release left it with a filter-subject set that
// withheld every workflow run on a hub below v2.15, and with the server's own flow control, 1,000
// messages outstanding against a 30-second ack wait, which redelivers faster than a handler doing
// its GitHub calls inline can acknowledge. Neither can be set once and forgotten, since the
// durable already exists: bind has to correct both, to this release's filter subjects
// (githubIntakeSubjects) and flow control, without an operator noticing a log line, which is what
// this holds.
func TestIntakeStampsItsFlowControlOnADurableAnEarlierReleaseLeft(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)

	natsClient := intakeTestClient(t)

	// The durable an earlier release left: its filter subjects, and the server's own flow control.
	legacy := natsgo.ConsumerConfig{
		Durable:        bus.DispatchDeliveryDurable,
		DeliverSubject: natsgo.NewInbox(),
		FilterSubjects: []string{
			"notifications.github.*.*.pr.*",
			contracts.GithubWorkflowSubject("acme", "widgets", pathBaseForTest(settings.DeployWorkflowPath), ">"),
			contracts.GithubWorkflowSubject("acme", "widgets", pathBaseForTest(settings.PRChecksWorkflowPath), ">"),
		},
		AckPolicy: natsgo.AckExplicitPolicy,
	}
	created, err := natsClient.JS().AddConsumer(bus.Stream, &legacy)
	if err != nil {
		t.Fatalf("pre-create the durable an earlier release left: %v", err)
	}
	if created.Config.MaxAckPending == intakeMaxAckPending || created.Config.AckWait == tuningFor(t).ackWait() {
		t.Fatalf("the pre-created durable already carries this release's flow control (%s/%d), so the test proves nothing",
			created.Config.AckWait, created.Config.MaxAckPending)
	}

	intake := newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), newFakeGitHub(t).newTestClient(), events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
	startIntake(t, intake)

	// bind replaces this durable (it carries a filter-subject set), deleting it and creating its
	// replacement, so a read can land between the two and find no durable at all; that is "not
	// yet", not a failure.
	var info *natsgo.ConsumerInfo
	waitFor(t, func() bool {
		read, err := natsClient.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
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
			return fmt.Sprintf("no durable named %s", bus.DispatchDeliveryDurable)
		}
		return fmt.Sprintf("durable ack_wait/max_ack_pending = %s/%d, want %s/%d (bind must correct an earlier release's flow control)",
			info.Config.AckWait, info.Config.MaxAckPending, tuningFor(t).ackWait(), intakeMaxAckPending)
	})
	if info.Config.FilterSubject != "" || !slices.Equal(info.Config.FilterSubjects, githubIntakeSubjects) {
		t.Fatalf("durable filter = %q / %v, want %v", info.Config.FilterSubject, info.Config.FilterSubjects, githubIntakeSubjects)
	}
	// The bound this release holds: what NATS may have outstanding has to be acknowledgeable
	// inside the ack wait, handled one at a time under intakeMessageTimeout.
	if worst := time.Duration(intakeMaxAckPending) * intakeMessageTimeout; worst >= tuningFor(t).ackWait() {
		t.Fatalf("intakeMaxAckPending*intakeMessageTimeout = %s, want less than the ack wait, intakeTuning.ackWait (%s)", worst, tuningFor(t).ackWait())
	}
}

// TestAnIntakeCreatesItsDurableWithItsOwnFlowControl holds that the flow control an intake is
// built with, and not production's, is what the durable it creates carries: its in-flight bound
// (intakeTuning.maxAckPending) and the ack wait derived from its message timeout
// (intakeTuning.messageTimeout, intakeTuning.ackWait). A row that gives its intakes a timeout past
// the run (ackWaitPastTheRun), so that the server's own redelivery never comes inside it, or more
// slots, rests on it.
func TestAnIntakeCreatesItsDurableWithItsOwnFlowControl(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	natsClient := intakeTestClient(t)
	const slots = intakeMaxAckPending + 1
	tuningFor(t).maxAckPending = slots
	ackWaitPastTheRun(t)
	runIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), newFakeGitHub(t).newTestClient(), events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor()))

	// The intake's durable bound with the row's in-flight bound, which awaitBoundDurable waits for.
	awaitBoundDurable(t, natsClient)
	info := deliveryConsumerInfo(t, natsClient)
	if want := time.Duration(slots)*messageTimeoutPastTheRun + intakeAckLanding; info.Config.AckWait != want || info.Config.MaxAckPending != slots {
		t.Fatalf("the durable the intake created has ack_wait/max_ack_pending %s/%d, want %s/%d: the intake's own message timeout (%s) and in-flight bound",
			info.Config.AckWait, info.Config.MaxAckPending, want, slots, messageTimeoutPastTheRun)
	}
}

// TestWhichFilterShapeDeliversAWorkflowSubject measures, on the server this module links, what
// each filter shape hands over. It stores the same workflow-run messages, then reads them through
// each shape in turn, and reports both what each claims (NumPending) and what it hands over. Every
// shape claims all of them. On nats-server v2.15.1 every shape hands all of them over too, the old
// filter set -- the wildcard pull-request subject beside the workflow subject -- included; below
// v2.15 that set handed over none of the runs while handing over every pull request, which is why
// the durable an earlier release left never recorded a workflow run. The table below is this
// measurement.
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
		info, err := natsClient.JS().AddConsumer(bus.Stream, &config)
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

	// The same filters on a push consumer -- one carrying a DeliverSubject -- which is what this
	// package's durable is. This is the axis the probes above do not cover.
	pushSingle := probe("push, FilterSubject = the workflow subject with >",
		natsgo.ConsumerConfig{DeliverSubject: natsgo.NewInbox(), FilterSubject: oldSet[1]})
	pushPluralOne := probe("push, FilterSubjects = [the workflow subject with >]",
		natsgo.ConsumerConfig{DeliverSubject: natsgo.NewInbox(), FilterSubjects: []string{oldSet[1]}})
	pushPluralAll := probe("push, FilterSubjects = the whole old set",
		natsgo.ConsumerConfig{DeliverSubject: natsgo.NewInbox(), FilterSubjects: oldSet})
	pushWide := probe("push, FilterSubjects = githubIntakeSubjects",
		natsgo.ConsumerConfig{DeliverSubject: natsgo.NewInbox(), FilterSubjects: githubIntakeSubjects})

	// NumPending is what the server reports; what it hands over is a separate question. Fetch
	// from a fresh pull durable of each shape by name, through the jetstream package, which binds
	// no subject, and count what actually arrives. Its requests wait as long as the test's other
	// waits on the server do (testnats.RequestTimeout), not nats.go's own five seconds.
	js, err := jetstream.New(natsClient.Conn, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open the jetstream API: %v", err)
	}
	// deleteOnCleanup removes a probe durable when the test ends, so each probe this test makes is
	// gone with it whether or not a later step fails.
	deleteOnCleanup := func(durable string) {
		t.Cleanup(func() { deleteProbeConsumer(t, natsClient, durable) })
	}
	// fetch creates a fresh pull durable carrying filters -- as the one FilterSubject when plural
	// is false, as FilterSubjects when it is true -- fetches want messages from it by name, the
	// fetch ending once they have arrived or at the shared wait's end (testwait.Context), and counts
	// by kind what arrives.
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
		consumer, err := js.CreateConsumer(t.Context(), bus.Stream, config)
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
	// The table this test measures, row for row: how many of the stored workflow runs each shape
	// hands over on the server this module links.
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

	// The whole config the stalled release built, field for field, under a name of its own: a
	// durable push consumer with the three filter subjects and this package's flow control. Kept
	// alive rather than probed, because the subscription bound to it below is the subject here.
	old, err := natsClient.JS().AddConsumer(bus.Stream, &natsgo.ConsumerConfig{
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

	// Bound with an empty subject, the only one nats.go accepts against a plural-filter consumer.
	// On this server the whole old set delivers its messages that way, as the fetches above show it
	// does however it is read; below v2.15 nothing arrived here, and a plural set the server did
	// deliver, bound the same way, separated the empty subject from the filter set.
	pushed := func(name, consumer, subject string, want int) {
		t.Helper()
		got := drain(t, natsClient, consumer, subject, want)
		t.Logf("%s: %d of %d arrived", name, got, stored)
		if got > want {
			t.Errorf("%s: %d of %d arrived, want %d: a message was delivered more than once", name, got, stored, want)
		}
	}
	pushed("bound to the old config with an empty subject", "probe-old-config", "", stored)
	if _, err := natsClient.JS().AddConsumer(bus.Stream, &natsgo.ConsumerConfig{
		Durable:        "probe-plural-delivering",
		DeliverSubject: natsgo.NewInbox(),
		FilterSubjects: []string{oldSet[1], oldSet[2]},
		AckPolicy:      natsgo.AckExplicitPolicy,
	}); err != nil {
		t.Fatalf("create the delivering plural-filter durable: %v", err)
	}
	deleteOnCleanup("probe-plural-delivering")
	pushed("bound to [workflow, PR-checks workflow] with an empty subject", "probe-plural-delivering", "", stored)
	set, err := natsClient.JS().AddConsumer(bus.Stream, &natsgo.ConsumerConfig{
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

	// The old set delivers pull requests as well. Add pull-request messages, which its first filter
	// names, and count by kind what a fresh durable of the whole old set hands over: on this server
	// both kinds, where below v2.15 it handed over the pull requests alone.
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
			Payload: string(payload), TraceID: id, IssuedAt: time.Now().Unix(),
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

// drain binds a push subscription to consumer on subject, the way this package's bind does, waits
// through the shared wait for want messages to reach its handler, and then for the consumer to
// have nothing left to deliver and nothing unacknowledged, and reports how many reached the
// handler. That count is final by then: the handler counts each message before it acknowledges it,
// so no delivery is still on its way, and a message delivered twice is in it. A shortfall fails the
// row at the first wait's give-up, which names how many arrived.
func drain(t *testing.T, natsClient *bus.Client, consumer, subject string, want int) int {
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
	}, natsgo.Bind(bus.Stream, consumer), natsgo.ManualAck())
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
		info, err := natsClient.JS().ConsumerInfo(bus.Stream, consumer)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("%d pending, %d unacknowledged", info.NumPending, info.NumAckPending), info.NumPending == 0 && info.NumAckPending == 0
	})
	mu.Lock()
	defer mu.Unlock()
	return arrived
}

// TestBindReplacesAPluralFilterDurableAtItsOwnAckFloor holds the cutover from the durable
// production already has: one carrying the plural filter, part way through its stream, with some
// messages acknowledged and the rest not. bind replaces it at its own ack floor, so the
// replacement delivers exactly the messages the old durable had not acknowledged -- none of the
// acknowledged ones come back, and none of the unacknowledged ones are skipped.
func TestBindReplacesAPluralFilterDurableAtItsOwnAckFloor(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	natsClient := intakeTestClient(t)

	const acknowledged, unacknowledged = 5, 7
	for i := range acknowledged + unacknowledged {
		publishWorkflowEnvelope(t, natsClient, "acme", "widgets", settings.DeployWorkflowPath, int64(9000+i))
	}

	// A plural-filter durable part way through its stream, which is what bind replaces. Its filter
	// set is the two workflow subjects alone rather than the whole set an earlier release carried:
	// on the hubs that set ran against, below v2.15, it never handed a workflow run over, so it
	// could not acknowledge one, and the replacement keys on the stream sequence of the ack floor
	// whichever plural set the durable carries. The first messages are acknowledged through a pull
	// fetch, which reaches them in stream order, so the ack floor sits at the last of them.
	if _, err := natsClient.JS().AddConsumer(bus.Stream, &natsgo.ConsumerConfig{
		Durable: bus.DispatchDeliveryDurable,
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
	legacy, err := js.Consumer(ctx, bus.Stream, bus.DispatchDeliveryDurable)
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
	before, err := natsClient.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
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
	// deliver handles a message before it acknowledges it, so once the replacement has
	// acknowledged every message the stream holds, an acknowledged message it wrongly replayed has
	// been fetched too: nothing is left for it to deliver.
	awaitAcknowledged(t, natsClient)
	t.Log(intakeStateReport(t, natsClient))

	after, err := natsClient.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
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

// burstFetchLatency is what the fake GitHub takes to answer each run in the burst below: a
// stand-in for the time a GitHub REST call takes in production, and the row's argument. With every
// fetch answered at once, a burst would never leave more messages outstanding than the consumer's
// bound allows, which is the case this row exists for. It is no wait the test reads -- the counts
// below are read once every message is acknowledged -- so it is a stand-in's latency, held on the
// clock the waits read (testwait.Pause).
const burstFetchLatency = 20 * time.Millisecond

// TestIntakeKeepsUpWithABurstOfDeliveryEvents publishes more events at once than the consumer may
// have outstanding and holds the whole path end to end: every one is stored, each costs exactly
// one GitHub fetch, nothing is redelivered and nothing is left outstanding. A burst larger than
// intakeMaxAckPending is the case that bound exists for, so a flow-control change that stalls the
// consumer -- an acknowledgement that never reaches the server, a credit never given back --
// fails here.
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

	// A redelivery, which flow control that did not fit the handler would cause, comes only for a
	// message still outstanding: once the durable's ack floor is at the stream's last message and
	// nothing is outstanding, none can come, and the counts read then are final. The server forgets
	// a message's redeliveries once it is acknowledged (NumRedelivered counts outstanding ones), so
	// what says none came is the durable's delivered count: one delivery per message.
	awaitAcknowledged(t, natsClient)
	info, err := natsClient.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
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

// TestIntakeDrainsABacklogPublishedBeforeItBinds: a backlog published while no process is bound to
// the durable, three times intakeMaxAckPending, drains in full once the intake comes up. Both
// intakes take a message timeout past the run (ackWaitPastTheRun), so the ack wait is a day and no
// run is stored by a redelivery after an ack wait.
// A first intake makes the durable and stops before the backlog is published: the durable's first
// bind starts at the stream's next message
// (TestAFirstBindStartsAtTheStreamsNextMessageAndATakeOverKeepsThatStart), so what the stream held
// before the durable existed is no backlog of the durable's.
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

// TestASecondProcessStandsByForADurableAnotherHolds: two envoy-dispatch processes serve one NATS
// and one Postgres, and one of them delivers from the durable: the one holding its hold. What
// admits one of them is Postgres -- the durable's hold, and the consumer lease its take-over
// runs under (intakeHoldName, consumerLease) -- and not NATS. The second is a standby, not a
// failure: it logs nothing at ERROR, says which process holds the durable, never binds it while
// the first holds it, and takes it over once the first stops -- which is how a stopped or dead
// process's delivery work is picked up. The standby tries for the hold on a fake hold clock the
// row moves one durableBindInterval at a time (holdTries), so it takes the durable over at a try the
// row brings once the holder has stopped, rather than at a poll of the machine's clock.
func TestASecondProcessStandsByForADurableAnotherHolds(t *testing.T) {
	t.Parallel()
	// No component that takes a logger may log at ERROR: both intakes (recordDeployed's lines among
	// theirs), the duty leases and holds they take, and every NATS client write to the test's logger,
	// which the loop below reads. It does not see the lines written to the default logger by what has
	// no seam to take the test's: the store's refusal of a second pooled connection (store.Pool's
	// logRefusal, whose error its caller gets as poolguard.ErrNestedAcquire too) and the GitHub client's
	// rate-limit lines (githubapp). #4445 and #5208 swapped the default logger for the row's
	// (captureLogs) and read those as well. This row runs in parallel, where the default logger is
	// every test's at once, so it reads its own components' lines alone (deliveryTestParallelism).
	// Neither line is a check a row can rely on. The store logs a refusal once per call site in the
	// process (loggedSites): a serial row that is the first to meet a site sees the line, but a row
	// that meets it after another test is told nothing, while the caller gets
	// poolguard.ErrNestedAcquire every time. The GitHub client logs only when GitHub limits it, which
	// this row's fake never does.
	logs, logger := captureTestLogs(t)
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	natsURL := testnats.URL(t)
	publisher := intakeTestClient(t, bus.WithLogger(logger))

	var holderTried <-chan struct{}
	holder := startIntakeProcessWith(t, pool, natsURL, nil, func(intake *Intake) { holderTried = firstTryEnded(intake) }, bus.WithLogger(logger))
	held := awaitPushBound(t, publisher, "", "the first process did not bind the durable")
	testwait.Receive(t, "the holder's first try for the hold to end", holderTried)
	tries := newHoldTries()
	startIntakeProcessWith(t, pool, natsURL, nil, tries.on, bus.WithLogger(logger))
	tries.standBy(t, "the standby, while the first process held the durable", 0)
	standingBy := "dispatch delivery: NATS consumer held by another process; standing by"
	waitFor(t, func() bool {
		for _, record := range logs() {
			if record["msg"] == standingBy && record["name"] == bus.DispatchDeliveryDurable {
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

	// The holder stops, and the standby takes the durable over on a deliver subject of its own.
	holder.stop()
	tries.untilDelivering(t, "the standby to take over the durable the first process let go")
	waitFor(t, func() bool {
		info, err := publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
		return err == nil && info.PushBound && info.Config.DeliverSubject != held.Config.DeliverSubject
	}, func() string {
		return "the standby never took over the durable the first process let go: " + consumerState(publisher)
	})
}

// TestAConsumerAnotherProcessIsBoundToIsLeftAlone: the take-over deletes the durable and recreates
// it at its ack floor, which would take the push binding away from the process that holds it and
// leave that process delivering nothing. A durable bound to a subject no hold recorded -- a
// process of the build before holds, which binds without one -- is therefore left exactly as it
// is, filter set and all, however much this release would otherwise replace it.
func TestAConsumerAnotherProcessIsBoundToIsLeftAlone(t *testing.T) {
	t.Parallel()
	// No component that takes a logger may log at ERROR: the intake (recordDeployed's lines among
	// its own), the duty lease and hold it takes, and both NATS clients write to the test's logger,
	// which the loop below reads. It does not see the lines written to the default logger by what has
	// no seam to take the test's: the store's refusal of a second pooled connection (store.Pool's
	// logRefusal, whose error its caller gets as poolguard.ErrNestedAcquire too) and the GitHub client's
	// rate-limit lines (githubapp). #4445 and #5208 swapped the default logger for the row's
	// (captureLogs) and read those as well. This row runs in parallel, where the default logger is
	// every test's at once, so it reads its own components' lines alone (deliveryTestParallelism).
	// Neither line is a check a row can rely on. The store logs a refusal once per call site in the
	// process (loggedSites): a serial row that is the first to meet a site sees the line, but a row
	// that meets it after another test is told nothing, while the caller gets
	// poolguard.ErrNestedAcquire every time. The GitHub client logs only when GitHub limits it, which
	// this row's fake never does.
	logs, logger := captureTestLogs(t)
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	natsURL := testnats.URL(t)
	holder := intakeTestClient(t, bus.WithLogger(logger))

	// The durable an earlier release left: a filter-subject set, which this release replaces
	// (TestBindReplacesAPluralFilterDurableAtItsOwnAckFloor), as a push consumer so a process can
	// be bound to it.
	legacy := natsgo.ConsumerConfig{
		Durable:        bus.DispatchDeliveryDurable,
		DeliverSubject: natsgo.NewInbox(),
		FilterSubjects: []string{
			"notifications.github.*.*.pr.*",
			contracts.GithubWorkflowSubject("acme", "widgets", pathBaseForTest(settings.DeployWorkflowPath), ">"),
		},
		AckPolicy: natsgo.AckExplicitPolicy,
	}
	before, err := holder.JS().AddConsumer(bus.Stream, &legacy)
	if err != nil {
		t.Fatalf("pre-create the durable an earlier release left: %v", err)
	}
	held, err := holder.Subscribe(legacy.FilterSubjects[0], func(*natsgo.Msg) {}, natsgo.Bind(bus.Stream, bus.DispatchDeliveryDurable), natsgo.ManualAck())
	if err != nil {
		t.Fatalf("bind the other process to the durable: %v", err)
	}
	t.Cleanup(func() { _ = held.Unsubscribe() })
	// The intake starts only once the server reports the other process bound to the durable:
	// that binding reaches the server a moment after Subscribe returns, and the branch under test
	// is the one a bound durable takes.
	awaitPushBound(t, holder, "", "the durable is not bound to the other process")

	// The intake tries for the hold on a fake hold clock the row moves one durableBindInterval at a
	// time (holdTries): its try at its start writes the standing-by line, and two more after it each
	// read the bound durable and leave it, counted rather than slept, so the durable is read after
	// those tries rather than before them. A try that takes the durable over ends the tries (the
	// intake then delivers and tries no more), and the checks below say what changed.
	tries := newHoldTries()
	startIntakeProcessWith(t, pool, natsURL, nil, tries.on, bus.WithLogger(logger))
	delivers := tries.first(t, "the intake's try for the hold as it starts")
	standingBy := "dispatch delivery: NATS consumer bound to a process that holds no hold; standing by until it lets go"
	waitFor(t, func() bool {
		for _, record := range logs() {
			if record["msg"] == standingBy && record["name"] == bus.DispatchDeliveryDurable {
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

// TestABindWhoseLeaseIsHeldElsewhereChangesNothing: every change to the durable runs under the
// durable's own consumer lease (consumerLease), which the reconciliation of the build before holds
// takes too, so that two processes never change one durable at once. With that lease held by
// another caller, an intake that holds the hold touches the durable in no way -- no delete, no
// create, however far the durable is from what this release wants -- and delivers nothing; once
// the lease is free, it takes the durable over. The lease taken here is the one the take-over
// takes, bus.DispatchDeliveryDurable's: a test holding any other durable's lease would leave the
// take-over free and prove nothing. The intake tries for the hold and the durable on a fake hold
// clock the row moves one durableBindInterval at a time (holdTries), so each try the row counts is
// one it brought, and the one after the lease is free is one too.
func TestABindWhoseLeaseIsHeldElsewhereChangesNothing(t *testing.T) {
	t.Parallel()
	// The row waits for duty's skip line, which the intake's take-over writes to the intake's
	// logger, the test's.
	logs, logger := captureTestLogs(t)
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	leases := deliveryTestLeases(t, pool)
	natsClient := intakeTestClient(t, bus.WithLogger(logger))

	// A durable this release would recreate: the right filter subjects, the server's own flow
	// control rather than this package's, and no subscriber.
	before, err := natsClient.JS().AddConsumer(bus.Stream, &natsgo.ConsumerConfig{
		Durable:        bus.DispatchDeliveryDurable,
		DeliverSubject: natsgo.NewInbox(),
		FilterSubjects: githubIntakeSubjects,
		AckPolicy:      natsgo.AckExplicitPolicy,
	})
	if err != nil {
		t.Fatalf("pre-create the durable: %v", err)
	}

	// Another caller holds the lease for as long as its pass runs, as the other process's own
	// reconciliation does. It takes no period, as the take-over itself does not.
	taken, release := make(chan struct{}), make(chan struct{})
	ran := make(chan bool, 1)
	go func() {
		ran <- duty.Exclusive(ctx, logger, leases, consumerLease(bus.DispatchDeliveryDurable), time.Time{}, 0, func(context.Context) {
			close(taken)
			<-release
		})
	}()
	releaseLease := sync.OnceFunc(func() { close(release) })
	t.Cleanup(releaseLease)
	testwait.Receive(t, fmt.Sprintf("the other caller to take the %s lease", consumerLease(bus.DispatchDeliveryDurable)), taken)

	// Its tries move a fake hold clock past the hold's renewals (dayLongHoldRows).
	intake := newIntake(tuningFor(t), natsClient, pool, dayLongHoldRows{leases}, newFakeGitHub(t).newTestClient(), events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
	tries := newHoldTries()
	tries.on(intake)
	startIntake(t, intake)
	skips := func() int {
		n := 0
		for _, record := range logs() {
			if record["msg"] == "dispatch duty: leased pass skipped" && record["lease"] == consumerLease(bus.DispatchDeliveryDurable) {
				n++
			}
		}
		return n
	}
	// Three of the take-over's tries, each skipped (duty writes the line as it skips, once a try):
	// the intake's try at its start and two after it, counted, not slept, so the durable is read
	// after those tries rather than before them. A try that takes the durable over ends the tries
	// (the intake then delivers and tries no more), and the checks below say what changed.
	delivers := tries.first(t, "the intake's try for the hold as it starts")
	for try := 1; try <= 2 && !delivers; try++ {
		delivers = tries.next(t, fmt.Sprintf("the intake's try %d after its start", try))
	}
	after, err := natsClient.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
	if err != nil {
		t.Fatalf("read the durable: %v", err)
	}
	if !after.Created.Equal(before.Created) || after.Config.DeliverSubject != before.Config.DeliverSubject || after.PushBound {
		t.Fatalf("the intake changed or bound a durable whose lease it did not hold: created %s deliver subject %s push-bound %t, was %s %s",
			after.Created, after.Config.DeliverSubject, after.PushBound, before.Created, before.Config.DeliverSubject)
	}
	if got := skips(); got < 3 {
		t.Fatalf("the intake skipped the %s lease %d times in its three tries, want 3: %v", consumerLease(bus.DispatchDeliveryDurable), got, logs())
	}

	releaseLease()
	if held := testwait.Receive(t, "the other caller's duty.Exclusive to return once the lease was released", ran); !held {
		t.Fatalf("the other caller never held the %s lease, so the take-over was free", consumerLease(bus.DispatchDeliveryDurable))
	}
	tries.untilDelivering(t, "the intake to take the durable over once the lease was free")
	takenOver := awaitPushBound(t, natsClient, "", "the intake did not take the durable over once the lease was free")
	if takenOver.Config.DeliverSubject == before.Config.DeliverSubject || takenOver.Config.MaxAckPending != intakeMaxAckPending || takenOver.Config.AckWait != tuningFor(t).ackWait() {
		t.Fatalf("the take-over left deliver subject %s ack_wait %s max_ack_pending %d, want a fresh subject and %s/%d",
			takenOver.Config.DeliverSubject, takenOver.Config.AckWait, takenOver.Config.MaxAckPending, tuningFor(t).ackWait(), intakeMaxAckPending)
	}
}

// awaitPushBound waits for the server to report the durable push-bound, to a deliver subject other
// than notOn ("" for any), and answers with the info it read. A subscription's binding reaches the
// server a moment after Subscribe returns, so a single ConsumerInfo straight after a bind reads a
// consumer that is about to be bound and fails on it (CI run 39535772120); every other state this
// package asserts about a durable is waited for the same way (awaitBoundDurable). notOn is how a
// test waits for a take-over's new binding while the durable it replaces may still read bound.
func awaitPushBound(t *testing.T, client *bus.Client, notOn, failure string) *natsgo.ConsumerInfo {
	t.Helper()
	var info *natsgo.ConsumerInfo
	var err error
	waitFor(t, func() bool {
		info, err = client.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
		return err == nil && info.PushBound && info.Config.DeliverSubject != notOn
	}, func() string {
		return fmt.Sprintf("%s: %+v, %v", failure, info, err)
	})
	return info
}

// consumerGenerationRow is one durable's config as a generation ships it: its one filter subject,
// or its filter subjects joined by commas.
type consumerGenerationRow struct {
	filterSubject  string
	filterSubjects string
	deliverPolicy  natsgo.DeliverPolicy
	ackPolicy      natsgo.AckPolicy
	ackWait        time.Duration
	maxAckPending  int
}

// consumerGenerations pins the config of each intake durable in every consumer generation a build
// has shipped. A row is never edited once a build carries it: a build that changes a durable's
// config ships a new generation (consumerConfigGeneration) and a new row, so a running older
// build, whose take-over keeps a durable of a higher generation as it is deployed, never reverts
// the change.
var consumerGenerations = map[int]map[string]consumerGenerationRow{
	1: {
		bus.DispatchDeliveryDurable: {
			filterSubject: "notifications.github.>",
			deliverPolicy: natsgo.DeliverAllPolicy,
			ackPolicy:     natsgo.AckExplicitPolicy,
			ackWait:       5 * time.Minute,
			maxAckPending: 4,
		},
		bus.DispatchJobDurable: {
			filterSubject: "notifications.github.*.*.job.>",
			deliverPolicy: natsgo.DeliverNewPolicy,
			ackPolicy:     natsgo.AckExplicitPolicy,
			ackWait:       30 * time.Second,
			maxAckPending: 64,
		},
	},
	// The events durable asks for new messages only, which a create with no start recorded makes
	// an explicit start at the stream's next sequence (heldDurable.takeOver): its first bind in a
	// deployment that never had it no longer hands it the stream's retained history.
	2: {
		bus.DispatchDeliveryDurable: {
			filterSubject: "notifications.github.>",
			deliverPolicy: natsgo.DeliverNewPolicy,
			ackPolicy:     natsgo.AckExplicitPolicy,
			ackWait:       5 * time.Minute,
			maxAckPending: 4,
		},
		bus.DispatchJobDurable: {
			filterSubject: "notifications.github.*.*.job.>",
			deliverPolicy: natsgo.DeliverNewPolicy,
			ackPolicy:     natsgo.AckExplicitPolicy,
			ackWait:       30 * time.Second,
			maxAckPending: 64,
		},
	},
	// The events durable hears every kind of GitHub's lane but those a reader gets only by naming
	// them (githubIntakeSubjects): each kind contracts.GithubTopicKinds names but ci and stream,
	// right after the repository and with more tokens after it. A kind added to GithubTopicKinds
	// and not named-only changes it, and takes a new generation.
	3: {
		bus.DispatchDeliveryDurable: {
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
		bus.DispatchJobDurable: {
			filterSubject: "notifications.github.*.*.job.>",
			deliverPolicy: natsgo.DeliverNewPolicy,
			ackPolicy:     natsgo.AckExplicitPolicy,
			ackWait:       30 * time.Second,
			maxAckPending: 64,
		},
	},
	// The events durable also names GitHub's Event Streams merge_conflict, of the stream kind a
	// reader gets only by naming it, for the merge window, which owes the pull request it names one
	// read (dispatch://INFRA-7964, t-window-events).
	4: {
		bus.DispatchDeliveryDurable: {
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
		bus.DispatchJobDurable: {
			filterSubject: "notifications.github.*.*.job.>",
			deliverPolicy: natsgo.DeliverNewPolicy,
			ackPolicy:     natsgo.AckExplicitPolicy,
			ackWait:       30 * time.Second,
			maxAckPending: 64,
		},
	},
	// Readiness events have an explicit filter separate from the repository authority lane.
	5: {
		bus.DispatchDeliveryDurable: {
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
		bus.DispatchJobDurable: {
			filterSubject: "notifications.github.*.*.job.>",
			deliverPolicy: natsgo.DeliverNewPolicy,
			ackPolicy:     natsgo.AckExplicitPolicy,
			ackWait:       30 * time.Second,
			maxAckPending: 64,
		},
	},
}

// Each durable this build creates has exactly the config pinned for its generation, and carries
// that generation: a change to the config without a new generation and a new row fails here. Each
// config is the one the intake newIntake builds, and the job intake newJobIntake builds, asks for
// (heldDurable.config), timed by production's tuning (newIntakeTuning), as StartIntakes builds
// them: an intake wired to another config function fails here too.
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

// The delivery durable's fallback config (deliveryFallbackConfig), made from the config this build
// creates it with, is exactly generation 2's pinned row and is stamped generation 2: a build of
// generation 2 keeps the durable a fallback made as its own, and the fallback delivers what
// generation 2 delivered.
func TestTheDeliveryFallbackConfigIsGenerationTwosPinnedRow(t *testing.T) {
	t.Parallel()
	tuning := newIntakeTuning()
	config := deliveryFallbackConfig(deliveryConsumerConfig(tuning))
	row := consumerGenerations[deliveryFallbackGeneration][bus.DispatchDeliveryDurable]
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
