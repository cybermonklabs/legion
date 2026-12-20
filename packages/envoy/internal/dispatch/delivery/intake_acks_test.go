package delivery

import (
	"context"
	"fmt"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// intakeAnswers is the count of outcome for durable's value on met
// (envoy_service_durable_acknowledgements_total, IntakeCounts).
func intakeAnswers(t *testing.T, met *metrics.Registry, durable, outcome string) float64 {
	t.Helper()
	return intakeSample(t, met, bus.DurableAcksMetric, fmt.Sprintf("durable=%q,outcome=%q", durable, outcome))
}

// intakeGiveUps is the count of give-ups of durable's value on met (IntakeGiveUpsMetric).
func intakeGiveUps(t *testing.T, met *metrics.Registry, durable string) float64 {
	t.Helper()
	return intakeSample(t, met, IntakeGiveUpsMetric, fmt.Sprintf("durable=%q", durable))
}

// intakeSample is the sample of metric with labels on met, which serves it from the start.
func intakeSample(t *testing.T, met *metrics.Registry, metric, labels string) float64 {
	t.Helper()
	series := metric + "{" + labels + "}"
	value, served := listenertest.SampleOf(t, string(met.Text(metric)), series)
	if !served {
		t.Fatalf("the intakes' registry serves no %s", series)
	}
	return value
}

// Both delivery intakes count each acknowledgement they send their durable, under its value: two
// GitHub envelopes no route handles (a review and a checks event of a pull request), which the
// delivery intake acknowledges with nothing written, and a job event of a repository the settings
// do not deploy, which delivery-events takes too (its filter is every GitHub subject) and the job
// intake acknowledges on receipt. So delivery-events counts three acked and delivery-jobs one, each
// what the server holds acknowledged with nothing pending, and nothing counts terminal or as a
// give-up: the durables set no delivery limit and the intakes send no term.
func TestDispatchCountsEachAcknowledgementOfItsDurables(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	natsURL := testnats.URL(t)
	publisher := intakeTestClient(t)
	met := metrics.New()
	tuning := tuningFor(t)
	tuning.counts = NewIntakeCounts(met)
	runCtx, cancel := context.WithCancel(ctx)
	stop, err := startIntakes(runCtx, tuning, func(name string) (*bus.Client, error) {
		return bus.Connect([]string{natsURL}, bus.WithName(name))
	}, pool, deliveryTestIntakeLeases(t, pool), newFakeGitHub(t).newTestClient(), events.NewBroker(), nil, nil, NewAttributor(), nil, nil, nil)
	if err != nil {
		cancel()
		t.Fatalf("start the intakes: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		testwait.Returns(t, "the intakes' stop to return once ctx ended", stop)
	})
	durableState := func(durable string) (*natsgo.ConsumerInfo, string) {
		info, err := publisher.JS().ConsumerInfo(bus.Stream, durable)
		if err != nil {
			return nil, err.Error()
		}
		return info, fmt.Sprintf("%s: push_bound=%t pending=%d ack_pending=%d ack_floor=%d", durable, info.PushBound, info.NumPending, info.NumAckPending, info.AckFloor.Stream)
	}
	for _, durable := range []string{bus.DispatchDeliveryDurable, bus.DispatchJobDurable} {
		testwait.Until(t, durable+" to be bound", func() (string, bool) {
			info, state := durableState(durable)
			return state, info != nil && info.PushBound
		})
	}

	publishPullRequestEnvelope(t, publisher, "acme", "widgets", 7101, map[string]string{"kind": "review", "repo": "acme/widgets", "number": "7101"})
	publishPullRequestEnvelope(t, publisher, "acme", "widgets", 7102, map[string]string{"kind": "checks", "repo": "acme/widgets", "number": "7102"})
	publishGitHubEnvelope(t, publisher, "notifications.github.acme.elsewhere.job.600.completed", jobPayload("acme/elsewhere", 600))
	last := streamLastSeq(t, publisher)
	want := map[string]float64{bus.DispatchDeliveryDurable: 3, bus.DispatchJobDurable: 1}
	for durable, acked := range want {
		testwait.Until(t, fmt.Sprintf("%s to hold every message through %d acknowledged", durable, last), func() (string, bool) {
			info, state := durableState(durable)
			return state, info != nil && info.NumPending == 0 && info.NumAckPending == 0 && info.AckFloor.Stream >= last
		})
		counted := testwait.Until(t, "the intake to count the acknowledgements of "+durable, func() (float64, bool) {
			counted := intakeAnswers(t, met, durable, bus.DurableAcked)
			return counted, counted >= acked
		})
		if terminal, givenUp := intakeAnswers(t, met, durable, bus.DurableTerminal), intakeGiveUps(t, met, durable); counted != acked || terminal != 0 || givenUp != 0 {
			t.Errorf("%s counts %v acked, %v terminal and %v given up, want the %v acknowledgements the server holds and nothing else", durable, counted, terminal, givenUp, acked)
		}
	}
}

// An envelope whose head row cannot be stored (branch_commits dropped under a merge, as
// TestAnEnvelopeWhoseHeadRowCouldNotBeStoredIsHandedBack makes it) is handed back while the
// intake's bound allows another delivery, and each hand-back counts nothing. At the bound
// (headWriteMaxDeliveries, three here) the intake gives it up: it acknowledges it, and that one
// acknowledgement counts once acked and once as a give-up of delivery-events, never as terminal.
// The durable's answers read at the server are the two hand-backs and that one acknowledgement.
func TestAGiveUpCountsAsAnAcknowledgementAndAsAGiveUp(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	seedDeliveryProject(t, ctx, pool)
	withoutBranchCommits(t, ctx, pool)

	natsClient := intakeTestClient(t)
	ackWaitPastTheRun(t)
	redeliverHeadWritesSoon(t)
	const bound = 3
	met := metrics.New()
	tuning := tuningFor(t)
	tuning.headWriteMaxDeliveries = bound
	tuning.counts = NewIntakeCounts(met)
	answers := durableAnswers(t, natsClient)
	startIntake(t, newIntake(tuning, natsClient, pool, deliveryTestLeases(t, pool),
		newFakeGitHub(t).newTestClient(), events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor()))
	awaitBoundDurable(t, natsClient)

	publishPullRequestEnvelope(t, natsClient, "acme", "widgets", 9121, map[string]string{
		"kind": "pr", "action": "closed", "merged": "true", "repo": "acme/widgets",
		"number": "9121", "author": "octocat", "base_ref": "integration/x",
		"head_sha":         "1111111111111111111111111111111111111111",
		"merge_commit_sha": "2222222222222222222222222222222222222222",
	})
	awaitAcknowledged(t, natsClient)
	recorded := answersOnceAcknowledged(t, answers, 1)
	handedBack := 0
	for _, answer := range recorded {
		if strings.HasPrefix(answer, "-NAK") {
			handedBack++
		}
	}
	if handedBack != bound-1 || len(recorded) != bound {
		t.Fatalf("the durable's answers are %q, want %d hand-backs and then one acknowledgement", recorded, bound-1)
	}
	durable := bus.DispatchDeliveryDurable
	counted := testwait.Until(t, "the intake to count its give-up", func() (float64, bool) {
		counted := intakeGiveUps(t, met, durable)
		return counted, counted >= 1
	})
	if acked, terminal := intakeAnswers(t, met, durable, bus.DurableAcked), intakeAnswers(t, met, durable, bus.DurableTerminal); counted != 1 || acked != 1 || terminal != 0 {
		t.Fatalf("%s counts %v given up, %v acked and %v terminal, want the one give-up counted once given up and once acked, and nothing terminal", durable, counted, acked, terminal)
	}
}

// The head-row bound of production's tuning is headWriteMaxDeliveries in a build that sets no
// headWriteMaxDeliveriesBuild, as every deployed build, and the count a test build's -X names
// otherwise (l-v-acks builds Dispatch with 3). A value that is no positive count stops the start.
func TestTheHeadWriteBoundTakesItsBuildValue(t *testing.T) {
	t.Parallel()
	if got := headWriteMaxDeliveriesOf(""); got != headWriteMaxDeliveries {
		t.Errorf("the bound of a build that sets none = %d, want headWriteMaxDeliveries (%d)", got, headWriteMaxDeliveries)
	}
	if got := headWriteMaxDeliveriesOf("3"); got != 3 {
		t.Errorf("the bound of a build that sets 3 = %d, want 3", got)
	}
	for _, build := range []string{"0", "-1", "three", "3s"} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("a build that sets the bound to %q started, want it stopped", build)
				}
			}()
			headWriteMaxDeliveriesOf(build)
		}()
	}
}
