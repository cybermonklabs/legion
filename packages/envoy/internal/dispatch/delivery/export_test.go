package delivery

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var (
	MapRunConclusion    = mapRunConclusion
	MapRunConclusionPtr = mapRunConclusionPtr
	MapJobConclusion    = mapJobConclusion
)

func (in *Intake) route(ctx context.Context, settings *DeliverySettings, envelope *contracts.Envelope) (bool, []partFailure) {
	return in.routeWithinHold(ctx, ctx, settings, envelope)
}

// TestIntake is one intake of the merge window's repositories, for a test outside the package:
// Route routes an envelope through it as a running intake routes each envelope delivered to it.
type TestIntake struct{ in *Intake }

// NewTestIntake is an intake over pool that reads GitHub through client and attributes pull
// requests by attributor, for the merge window of windowRepos.
func NewTestIntake(t testing.TB, pool *store.Pool, client *githubapp.Client, attributor *Attributor, windowRepos []string) TestIntake {
	in := newIntake(tuningFor(t), nil, pool, nil, client, events.NewBroker(), nil, attributor)
	in.windowRepos = windowRepos
	return TestIntake{in: in}
}

// Route routes payload, as the envelope of delivery id carries it, failing the test on an error.
func (i TestIntake) Route(t testing.TB, id string, payload map[string]string) {
	t.Helper()
	encoded, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := i.in.route(t.Context(), nil, &contracts.Envelope{SourceEventID: id, Payload: string(encoded)}); err != nil {
		t.Fatalf("route the %s %s envelope %s: %v", payload["kind"], payload["action"], id, err)
	}
}

// ReconcilePullRequestHeads runs one pass of the delivery reconcile's reads of the head rows a
// write left unread, failing the test on an error.
func ReconcilePullRequestHeads(t testing.TB, pool *store.Pool, client *githubapp.Client, attributor *Attributor) {
	t.Helper()
	if err := NewReconcile(pool, client, events.NewBroker(), attributor).reconcilePullRequestHeads(t.Context(), time.Now()); err != nil {
		t.Fatalf("the delivery reconcile's pass of the head rows: %v", err)
	}
}

// ObserveCICopyPositionForTest sends a copy-stream position through the intake's gap watcher.
func ObserveCICopyPositionForTest(t testing.TB, pool *store.Pool, at time.Time, consumer int64, first uint64) int {
	t.Helper()
	reading := ciStreamReading{epoch: 101, consumerCreated: consumer, metadataOnly: true,
		ackFloor: 10, firstSeq: first, lastSeq: 15, now: at}
	_, counted, err := watchCIPosition(t.Context(), pool, bus.DispatchCICopiesPosition,
		func(context.Context, ciPosition) (ciStreamReading, error) { return reading, nil }, at)
	if err != nil {
		t.Fatal(err)
	}
	return len(counted)
}
