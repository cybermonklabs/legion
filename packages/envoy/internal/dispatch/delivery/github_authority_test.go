package delivery

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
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

// noGitHubRequests is an App client whose GitHub fails the test on any request at all.
func noGitHubRequests(t *testing.T) *githubapp.Client {
	t.Helper()
	return newAppClient(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) { githubtest.Unexpected(t, w, r) }})
}

func seedAuthorityGeneration(t *testing.T, ctx context.Context, pool *store.Pool) {
	t.Helper()
	if _, err := pool.Exec(ctx, `insert into github_repository_generations (repository,repository_id) values ('acme/widgets',3130)`); err != nil {
		t.Fatal(err)
	}
}

// authorityApplicationState is the generation of acme/widgets, how many deliveries the
// github_authority effect recorded, and how many github_repository.invalidated events the log holds.
func authorityApplicationState(t *testing.T, ctx context.Context, pool *store.Pool) (generation, effects, notices int) {
	t.Helper()
	if err := pool.QueryRow(ctx, `select generation,
		(select count(*) from applied_deliveries where effect = 'github_authority'),
		(select count(*) from events where type = $1)
		from github_repository_generations where repository = 'acme/widgets'`, model.GitHubRepositoryInvalidatedEvent).Scan(&generation, &effects, &notices); err != nil {
		t.Fatal(err)
	}
	return
}

// A repository event moves the repository's generation once, however often it is delivered, and a
// later event moves it again; none of them appends github_repository.invalidated, which this
// release withholds from the log (applyGitHubAuthority): a page of legion-envoy-v37.0.0 knows no
// such type, and one stored before a rollback would stay in the log that page reads.
func TestGitHubAuthorityEventDuplicateAndLateEventsOnlyInvalidate(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedAuthorityGeneration(t, ctx, pool)
	in := &Intake{pool: pool, events: events.NewBroker(), attributor: NewAttributor(), heldDurable: heldDurable{tuning: tuningFor(t)}}
	first := authorityTestEnvelope(t, "first", "privatized")
	for index := range 2 {
		first.EventID = fmt.Sprintf("new-listener-event-%d", index)
		if handled, err := in.route(ctx, nil, first); handled || err != nil {
			t.Fatalf("route delivery %d: handled=%t error=%v", index, handled, err)
		}
		if generation, effects, notices := authorityApplicationState(t, ctx, pool); generation != 1 || effects != 1 || notices != 0 {
			t.Fatalf("after delivery %d: generation=%d effects=%d browser events=%d, want 1, 1 and none", index, generation, effects, notices)
		}
	}
	if _, err := in.route(ctx, nil, authorityTestEnvelope(t, "late", "publicized")); err != nil {
		t.Fatal(err)
	}
	if generation, effects, notices := authorityApplicationState(t, ctx, pool); generation != 2 || effects != 2 || notices != 0 {
		t.Fatalf("late event: generation=%d effects=%d browser events=%d, want 2, 2 and none", generation, effects, notices)
	}
	var grants int
	if err := pool.QueryRow(ctx, `select (select count(*) from github_repository_visibility) +
		(select count(*) from github_reader_proofs)`).Scan(&grants); err != nil || grants != 0 {
		t.Fatalf("event created %d grant records: %v", grants, err)
	}
}

// A failed authority event keeps retrying past the head-write cap, logging WARN through the cap
// and ERROR after it. The test lowers the cap to two and waits for four deliveries so both levels
// have logged before it restores the table. The eventual application must still commit once.
func TestGitHubAuthorityEventFailedWriteIsRetriedWithoutAcknowledgement(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedAuthorityGeneration(t, ctx, pool)
	// The claim succeeds, then the generation write fails. Both must roll back.
	if _, err := pool.Exec(ctx, `alter table github_repository_generations rename to github_generations_away`); err != nil {
		t.Fatal(err)
	}
	logs := captureIntakeLogs(t)
	capHeadWriteDeliveriesAt(t, 2)
	redeliverHeadWritesSoon(t)
	ackWaitPastTheRun(t)
	client := intakeTestClient(t)
	in := newIntake(tuningFor(t), client, pool, deliveryTestLeases(t, pool), noGitHubRequests(t), events.NewBroker(),
		loadedSettingsCache(t, ctx, pool), NewAttributor())
	startIntake(t, in)
	awaitBoundDurable(t, client)
	before := deliveryConsumerInfo(t, client).Delivered.Consumer
	envelope := authorityTestEnvelope(t, "retry", "privatized")
	if err := client.Publish(*envelope); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return deliveryConsumerInfo(t, client).Delivered.Consumer >= before+4 },
		func() string { return fmt.Sprint(deliveryConsumerInfo(t, client)) })
	warned, failed := 0, 0
	for _, record := range logs() {
		if record["delivery_guid"] != envelope.SourceEventID {
			continue
		}
		switch record["msg"] {
		case "dispatch delivery: a GitHub authority event was not applied; handing the envelope back":
			if delivery, _ := record["delivery"].(float64); record["level"] != "WARN" || delivery != float64(warned+1) || record["subject"] != envelope.Topic || record["error"] == nil {
				t.Errorf("hand-back through the cap = %v, want WARN at delivery %d with subject %s and the error", record, warned+1, envelope.Topic)
			}
			warned++
		case "dispatch delivery: a GitHub authority event was not applied past the head-write delivery cap; handing the envelope back, still holding an in-flight slot":
			if deliveries, _ := record["deliveries"].(float64); record["level"] != "ERROR" || deliveries <= 2 || record["subject"] != envelope.Topic || record["error"] == nil {
				t.Errorf("hand-back past the cap = %v, want ERROR after delivery 2 with subject %s and the error", record, envelope.Topic)
			}
			failed++
		}
	}
	// The fourth delivery follows the third's hand-back, which logs before publishing its Nak.
	if warned != 2 || failed == 0 {
		t.Fatalf("hand-backs logged %d WARN and %d ERROR lines, want two WARN lines and at least one ERROR: %v", warned, failed, logs())
	}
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
	if generation, effects, notices := authorityApplicationState(t, ctx, pool); generation != 1 || effects != 1 || notices != 0 {
		t.Fatalf("retried application: generation=%d effects=%d browser events=%d, want 1, 1 and none", generation, effects, notices)
	}
}
