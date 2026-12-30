package delivery

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/eventline/eventlinetest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/testwait"
)

func durableAckLines(t *testing.T, lines *eventlinetest.Lines, durable string) []string {
	t.Helper()
	var got []string
	for _, entry := range lines.Entries(t) {
		if entry["event"] == "envoy.durable_ack" && entry["durable"] == durable {
			got = append(got, fmt.Sprintf("%v %v %v %v", entry["stream_seq"], entry["subject_family"], entry["outcome"], entry["delivery_count"]))
		}
	}
	return got
}

func awaitDurableAckLines(t *testing.T, lines *eventlinetest.Lines, durable string, want []string) {
	t.Helper()
	want = slices.Sorted(slices.Values(want))
	var got []string
	waitFor(t, func() bool {
		got = slices.Sorted(slices.Values(durableAckLines(t, lines, durable)))
		return slices.Equal(got, want)
	}, func() string {
		return fmt.Sprintf("the lines of %s are %q, want %q", durable, got, want)
	})
}

// The delivery intake writes one line for each answer it sends its durable: an acknowledgement, a
// hand-back of an envelope whose head row was not stored, the acknowledgement of a merge's envelope
// that it keeps for reconcile once the head-write cap is spent, and a hand-back of one that it
// cannot keep, however many deliveries that takes. The cap is shrunk to two deliveries
// (capHeadWriteDeliveriesAt), and branch_commits is away, so a merge's head write fails at every
// delivery (withoutBranchCommits), as
// TestAnEnvelopeWhoseHeadRowNeverStoresIsAcknowledgedAtTheCap drives it; with the table of owed
// envelopes away too, the keep fails until the table is back.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestTheDeliveryIntakeWritesALineForEachAnswerToItsDurable(t *testing.T) {
	lines := eventlinetest.Install(t, eventline.Dispatch, "replica-a", time.Hour)
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	seedDeliveryProject(t, ctx, pool)
	withoutBranchCommits(t, ctx, pool)
	capHeadWriteDeliveriesAt(t, 2)
	redeliverHeadWritesSoon(t)
	ackWaitPastTheRun(t)

	natsClient := intakeTestClient(t)
	startIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool),
		newFakeGitHub(t).newTestClient(), events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor()))
	awaitBoundDurable(t, natsClient)

	kept := publishPullRequestEnvelope(t, natsClient, "acme", "widgets", 9201, map[string]string{
		"kind": "pr", "action": "closed", "merged": "true", "repo": "acme/widgets",
		"number": "9201", "author": "octocat", "base_ref": "integration/x",
		"head_sha":         "5555555555555555555555555555555555555555",
		"merge_commit_sha": "6666666666666666666666666666666666666666",
	})
	publishWorkflowEnvelope(t, natsClient, "acme", "widgets", ".github/workflows/lint.yml", 9202)
	handled := streamLastSeq(t, natsClient)
	awaitAcknowledged(t, natsClient)

	want := []string{
		fmt.Sprintf("%d github nak 1", kept),
		fmt.Sprintf("%d github ack 2", kept),
		fmt.Sprintf("%d github ack 1", handled),
	}
	awaitDurableAckLines(t, lines, bus.DispatchDeliveryDurable, want)

	if _, err := pool.Exec(ctx, "alter table delivery_owed_envelopes rename to delivery_owed_envelopes_away"); err != nil {
		t.Fatalf("take delivery_owed_envelopes away: %v", err)
	}
	unkept := publishPullRequestEnvelope(t, natsClient, "acme", "widgets", 9203, map[string]string{
		"kind": "pr", "action": "closed", "merged": "true", "repo": "acme/widgets",
		"number": "9203", "author": "octocat", "base_ref": "integration/x",
		"head_sha":         "7777777777777777777777777777777777777777",
		"merge_commit_sha": "8888888888888888888888888888888888888888",
	})
	outcomes := func() (of []string) {
		for _, line := range durableAckLines(t, lines, bus.DispatchDeliveryDurable) {
			if outcome, isOf := strings.CutPrefix(line, fmt.Sprintf("%d github ", unkept)); isOf {
				of = append(of, outcome)
			}
		}
		return of
	}
	waitFor(t, func() bool { return len(outcomes()) >= 5 }, func() string {
		return fmt.Sprintf("the event that could not be kept was answered %q, want a hand-back at more than twice the cap's deliveries", outcomes())
	})
	if _, err := pool.Exec(ctx, "alter table delivery_owed_envelopes_away rename to delivery_owed_envelopes"); err != nil {
		t.Fatalf("give delivery_owed_envelopes back: %v", err)
	}
	awaitAcknowledged(t, natsClient)
	var answered []string
	waitFor(t, func() bool {
		answered = outcomes()
		return strings.HasPrefix(answered[len(answered)-1], "ack ")
	}, func() string {
		return fmt.Sprintf("the event was answered %q, want an acknowledgement at last", answered)
	})
	for i, outcome := range answered[:len(answered)-1] {
		if want := fmt.Sprintf("nak %d", i+1); outcome != want {
			t.Errorf("answer %d of the event that could not be kept is %q, want %q", i+1, outcome, want)
		}
	}
}

// A merge's last delivery ends in one line even where its window record and its timeline row both
// failed. The record was stored by the first delivery, which the last one's ended deadline kept it
// from reading, and the intake keeps the envelope for reconcile: nothing is lost, so the line is ack.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestAMergeWhoseWindowRecordAnEarlierDeliveryStoredWritesAnAckLineAtTheCap(t *testing.T) {
	lines := eventlinetest.Install(t, eventline.Dispatch, "replica-a", time.Hour)
	m := newWindowCapMerge(t)
	m.deliverPastTheLastDeadline(t, nil)
	if saved := owedCount(t, m.ctx, m.pool); saved != 1 {
		t.Fatalf("after the last delivery's deadline: %d saved envelopes, want one", saved)
	}
	merge := streamLastSeq(t, m.nats)
	awaitDurableAckLines(t, lines, bus.DispatchDeliveryDurable, []string{
		fmt.Sprintf("%d github nak 1", merge),
		fmt.Sprintf("%d github ack 2", merge),
	})
}

// A merge whose window record and timeline row no delivery stored has a repair row for the one and
// the saved envelope for the other: nothing is lost, so its line is ack.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestAMergeWhoseWindowRecordAndTimelineRowAreKeptWritesAnAckLine(t *testing.T) {
	lines := eventlinetest.Install(t, eventline.Dispatch, "replica-a", time.Hour)
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	seedWindowRepository(t, ctx, pool)
	refuseFirstInsert(t, ctx, pool, "pull_request_window_facts")
	fake := newFakeGitHub(t)
	answerGitHub(t, fake, nil)
	var labeled atomic.Bool
	var reads atomic.Int32
	answerUnlabeledMergedPull(t, fake, 42, &labeled, &reads)
	natsClient := intakeTestClient(t)
	tuning := tuningFor(t)
	tuning.headWriteMaxDeliveries = 1
	intake := newIntake(tuning, natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(),
		events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
	intake.windowRepos = []string{"acme/widgets"}
	startIntake(t, intake)
	awaitBoundDurable(t, natsClient)
	merge := publishPullRequestEnvelope(t, natsClient, "acme", "widgets", 42, deployMergePayload(42))
	awaitAcknowledged(t, natsClient)
	if saved := owedCount(t, ctx, pool); saved != 1 {
		t.Fatalf("after the merge's one delivery: %d saved envelopes, want one", saved)
	}
	awaitDurableAckLines(t, lines, bus.DispatchDeliveryDurable, []string{fmt.Sprintf("%d github ack 1", merge)})
}

// The job intake acknowledges each job message as it takes it, and writes that acknowledgement's
// line, naming its own durable. The message's run is of a repository no setting names, so the
// intake reads nothing of it.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestTheJobIntakeWritesALineForEachAcknowledgement(t *testing.T) {
	lines := eventlinetest.Install(t, eventline.Dispatch, "replica-a", time.Hour)
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	natsClient := intakeTestClient(t)
	jobs := newJobIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), newFakeGitHub(t).newTestClient(), fakeIntakeClock(), loadedSettingsCache(t, ctx, pool))
	jobs.ctx = ctx

	wanted := jobConsumerConfig(tuningFor(t))
	if _, err := natsClient.JS().AddConsumer(bus.Stream, &wanted); err != nil {
		t.Fatalf("create the job durable: %v", err)
	}
	sub, err := jobs.subscribe(wanted.DeliverSubject)
	if err != nil {
		t.Fatalf("subscribe to the job durable: %v", err)
	}
	t.Cleanup(func() { _, _ = natsClient.DrainSubscription(sub) })

	payload, err := json.Marshal(map[string]string{"kind": "job", "repo": "acme/elsewhere", "run_id": "700"})
	if err != nil {
		t.Fatalf("encode the job payload: %v", err)
	}
	id := testID(t)
	stored, err := natsClient.PublishAckWithin(testwait.Context(t), contracts.Envelope{
		EventID: id, Source: "github", SourceEventID: id, Topic: "notifications.github.acme.elsewhere.job.700.completed",
		Payload: string(payload), TraceID: "test-trace", IssuedAt: time.Now().Unix(),
	})
	if err != nil {
		t.Fatalf("publish the job envelope: %v", err)
	}
	var info *natsgo.ConsumerInfo
	waitFor(t, func() bool {
		info, err = natsClient.JS().ConsumerInfo(bus.Stream, wanted.Durable)
		return err == nil && info.AckFloor.Stream >= stored.Sequence && info.NumAckPending == 0
	}, func() string {
		return fmt.Sprintf("the job intake has not acknowledged the job message at %d: %+v, %v", stored.Sequence, info, err)
	})

	awaitDurableAckLines(t, lines, bus.DispatchJobDurable, []string{fmt.Sprintf("%d github ack 1", stored.Sequence)})
	if got := durableAckLines(t, lines, bus.DispatchDeliveryDurable); len(got) != 0 {
		t.Fatalf("the job intake wrote lines naming the delivery durable: %q", got)
	}
}
