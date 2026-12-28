package delivery

// RED PORT (INFRA-3663 round 4, never merged): round 4's test 7
// (github_authority_test.go at 2341669f) written against 59d9bdc4's API. At 59d9bdc4 a grant's
// mark is the importer's Granted, and the fake recordingPushes records each call of it, refused
// ones included, so the calls it recorded are the grant's mark attempts.

import (
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
)

func TestAGrantWhoseMarkFailsIsHandedBackUntilTheDeliveryBoundThenAcknowledged(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	redeliverHeadWritesSoon(t)
	ackWaitPastTheRun(t)
	tuning := tuningFor(t)
	tuning.headWriteMaxDeliveries = 3
	natsClient := intakeTestClient(t)
	imports := &recordingPushes{grantError: fmt.Errorf("the test refuses the mark")}
	intake := newIntake(tuning, natsClient, pool, deliveryTestLeases(t, pool), newFakeGitHub(t).newTestClient(), events.NewBroker(),
		loadedSettingsCache(t, ctx, pool), NewAttributor())
	intake.pushes = imports
	startIntake(t, intake)
	awaitBoundDurable(t, natsClient)

	items := contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{Event: "installation", Delivery: "grant-capped",
		EventID: "event-grant-capped", TraceID: "trace-grant-capped", Body: map[string]any{
			"action": "created", "installation": map[string]any{"id": float64(2), "account": map[string]any{"login": "acme"}},
			"repositories": []any{map[string]any{"id": float64(3130), "name": "widgets", "full_name": "acme/widgets"}},
		}}, "@legion")
	if len(items) != 1 {
		t.Fatalf("the normalizer published %d grant envelopes, want one", len(items))
	}
	if err := natsClient.Publish(items[0]); err != nil {
		t.Fatalf("publish %s: %v", items[0].Topic, err)
	}
	awaitAcknowledged(t, natsClient)
	if got := len(imports.recordedGrants()); got != 3 {
		t.Fatalf("the grant's mark was tried %d times before the envelope was acknowledged; want 3, one for each delivery the bound allows", got)
	}
}
