package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func authorityTestEnvelope(t *testing.T, delivery, action string) *contracts.Envelope {
	t.Helper()
	items := contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{Event: "repository", Delivery: delivery,
		EventID: "event-" + delivery, TraceID: "trace-" + delivery, Body: map[string]any{
			"action": action, "repository": map[string]any{"id": int64(3130), "full_name": "acme/widgets"},
		}}, "@legion")
	if len(items) != 1 {
		t.Fatalf("normalizer published %d authority envelopes", len(items))
	}
	return &items[0]
}

func seedAuthorityGeneration(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	if _, err := pool.Exec(ctx, `insert into github_repository_generations (repository,repository_id) values ('acme/widgets',3130)`); err != nil {
		t.Fatal(err)
	}
}

func authorityApplicationState(t *testing.T, ctx context.Context, pool *store.Pool) (generation, effects, notices int) {
	t.Helper()
	if err := pool.QueryRow(ctx, `select generation,
		(select count(*) from applied_deliveries where effect = 'github_authority'),
		(select count(*) from events where type = 'github_repository.invalidated')
		from github_repository_generations where repository = 'acme/widgets'`).Scan(&generation, &effects, &notices); err != nil {
		t.Fatal(err)
	}
	return
}

func TestGitHubAuthorityEventDuplicateAndLateEventsOnlyInvalidate(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedAuthorityGeneration(t, ctx, pool)
	in := &Intake{pool: pool, events: events.NewBroker(), attributor: unrenamed(), heldDurable: heldDurable{tuning: tuningFor(t)}}
	first := authorityTestEnvelope(t, "first", "privatized")
	for index := range 2 {
		first.EventID = fmt.Sprintf("new-listener-event-%d", index)
		if handled, err := in.route(ctx, nil, first); handled || err != nil {
			t.Fatalf("route delivery %d: handled=%t error=%v", index, handled, err)
		}
		if generation, effects, notices := authorityApplicationState(t, ctx, pool); generation != 1 || effects != 1 || notices != 1 {
			t.Fatalf("after delivery %d: generation=%d effects=%d browser events=%d", index, generation, effects, notices)
		}
	}
	if _, err := in.route(ctx, nil, authorityTestEnvelope(t, "late", "publicized")); err != nil {
		t.Fatal(err)
	}
	if generation, effects, notices := authorityApplicationState(t, ctx, pool); generation != 2 || effects != 2 || notices != 2 {
		t.Fatalf("late event: generation=%d effects=%d browser events=%d", generation, effects, notices)
	}
	var grants int
	if err := pool.QueryRow(ctx, `select (select count(*) from github_repository_visibility) +
		(select count(*) from github_reader_proofs)`).Scan(&grants); err != nil || grants != 0 {
		t.Fatalf("event created %d grant records: %v", grants, err)
	}
	var raw []byte
	var notify bool
	var seq int
	if err := pool.QueryRow(ctx, `select payload, notify, seq from events where type = $1 order by id limit 1`,
		model.GitHubRepositoryInvalidatedEvent).Scan(&raw, &notify, &seq); err != nil {
		t.Fatal(err)
	}
	var payload model.GitHubRepositoryInvalidatedEventPayload
	if err := json.Unmarshal(raw, &payload); err != nil || len(payload.RepositoryIDs) != 1 || payload.RepositoryIDs[0] != "3130" || payload.EveryRepository || notify || seq != 0 {
		t.Fatalf("browser event payload=%s notify=%t seq=%d error=%v", raw, notify, seq, err)
	}
}

func TestGitHubAuthorityEventFailedWriteIsRetriedWithoutAcknowledgement(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedAuthorityGeneration(t, ctx, pool)
	// The claim succeeds, then the generation write fails. Both must roll back.
	if _, err := pool.Exec(ctx, `alter table github_repository_generations rename to github_generations_away`); err != nil {
		t.Fatal(err)
	}
	client := intakeTestClient(t)
	tuning := tuningFor(t)
	tuning.headWriteRedeliverAfter = 20 * time.Millisecond
	tuning.headWriteMaxDeliveries = 1 // Authority must retry even past the head-write cap.
	in := newIntake(tuning, client, pool, deliveryTestLeases(t, pool), noGitHubRequests(t), events.NewBroker(),
		loadedSettingsCache(t, ctx, pool), unrenamed())
	startIntake(t, in)
	awaitBoundDurable(t, client)
	before := deliveryConsumerInfo(t, client).Delivered.Consumer
	if err := client.Publish(*authorityTestEnvelope(t, "retry", "privatized")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return deliveryConsumerInfo(t, client).Delivered.Consumer >= before+3 },
		func() string { return fmt.Sprint(deliveryConsumerInfo(t, client)) })
	info := deliveryConsumerInfo(t, client)
	if info.AckFloor.Stream >= streamLastSeq(t, client) {
		t.Fatalf("failed application was acknowledged: %+v", info)
	}
	var effects int
	if err := pool.QueryRow(ctx, `select count(*) from applied_deliveries where delivery_id = 'retry'`).Scan(&effects); err != nil || effects != 0 {
		t.Fatalf("rolled-back delivery left %d effects: %v", effects, err)
	}
	if _, err := pool.Exec(ctx, `alter table github_generations_away rename to github_repository_generations`); err != nil {
		t.Fatal(err)
	}
	awaitAcknowledged(t, client)
	if generation, effects, notices := authorityApplicationState(t, ctx, pool); generation != 1 || effects != 1 || notices != 1 {
		t.Fatalf("retried application: generation=%d effects=%d browser events=%d", generation, effects, notices)
	}
}
