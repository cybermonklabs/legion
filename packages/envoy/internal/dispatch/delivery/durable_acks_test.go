package delivery

import (
	"encoding/json"
	"fmt"
	"slices"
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

// durableAckLines is each envoy.durable_ack line lines holds for durable, in the order written, as
// "<stream_seq> <subject_family> <outcome> <delivery_count>".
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

// awaitDurableAckLines waits for the lines of durable (durableAckLines) to be want, in any order,
// and fails naming the lines there are when they never come to it: a line is written once its
// answer is sent, so the server can have taken the answer a moment before.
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
// that it keeps for reconcile once the head-write cap is spent, an ack line since reconcile's replay
// applies it, and the acknowledgement that gives up one it could not keep, a give_up line and no ack
// line. The cap is shrunk to two deliveries (capHeadWriteDeliveriesAt), and branch_commits is away,
// so a merge's head write fails at every delivery (withoutBranchCommits), as
// TestAnEnvelopeWhoseHeadRowNeverStoresIsAcknowledgedAtTheCap drives it; with the table of owed
// envelopes away too, the keep fails until twice the cap's deliveries.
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
	// A workflow no setting names: the intake handles it by doing nothing, and acknowledges it.
	publishWorkflowEnvelope(t, natsClient, "acme", "widgets", ".github/workflows/lint.yml", 9202)
	handled := streamLastSeq(t, natsClient)
	awaitAcknowledged(t, natsClient)

	// A hand-back at the envelope's first delivery; its keep for reconcile at its second, the cap's
	// last; and an acknowledgement of the envelope handled.
	want := []string{
		fmt.Sprintf("%d github nak 1", kept),
		fmt.Sprintf("%d github ack 2", kept),
		fmt.Sprintf("%d github ack 1", handled),
	}
	awaitDurableAckLines(t, lines, bus.DispatchDeliveryDurable, want)

	if _, err := pool.Exec(ctx, "drop table delivery_owed_envelopes"); err != nil {
		t.Fatalf("drop delivery_owed_envelopes: %v", err)
	}
	lost := publishPullRequestEnvelope(t, natsClient, "acme", "widgets", 9203, map[string]string{
		"kind": "pr", "action": "closed", "merged": "true", "repo": "acme/widgets",
		"number": "9203", "author": "octocat", "base_ref": "integration/x",
		"head_sha":         "7777777777777777777777777777777777777777",
		"merge_commit_sha": "8888888888888888888888888888888888888888",
	})
	// Hand-backs while the keep fails, and a give-up and no acknowledgement at the fourth delivery,
	// twice the cap, with the envelope kept nowhere.
	awaitDurableAckLines(t, lines, bus.DispatchDeliveryDurable, append(want,
		fmt.Sprintf("%d github nak 1", lost),
		fmt.Sprintf("%d github nak 2", lost),
		fmt.Sprintf("%d github nak 3", lost),
		fmt.Sprintf("%d github give_up 4", lost),
	))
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
