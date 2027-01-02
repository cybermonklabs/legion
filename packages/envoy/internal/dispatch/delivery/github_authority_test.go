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
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"
	wireevents "github.com/sjawhar/envoy/dispatchwire/events"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/github"
	"github.com/sjawhar/envoy/internal/dispatch/github/githubtest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/model/payloadcases"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/hubtest"
	githubapitest "github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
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

func authorityApplicationState(t *testing.T, ctx context.Context, pool *store.Pool) (generation int64, effects, notices int) {
	t.Helper()
	if err := pool.QueryRow(ctx, `select (select count(*) from applied_deliveries where effect = 'github_authority'),
		(select count(*) from events where type = $1)`, wireevents.GitHubRepositoryInvalidatedEvent).Scan(&effects, &notices); err != nil {
		t.Fatal(err)
	}
	return githubtest.Generation(t, pool, "acme/widgets"), effects, notices
}

type invalidatedEvent struct {
	payload wireevents.GitHubRepositoryInvalidatedEventPayload
	actor   model.Actor
	notify  bool
	seq     int
}

func invalidatedEvents(t *testing.T, ctx context.Context, pool *store.Pool) []invalidatedEvent {
	t.Helper()
	rows, err := pool.Query(ctx, `select payload, actor, notify, seq from events where type = $1 order by id`,
		wireevents.GitHubRepositoryInvalidatedEvent)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var logged []invalidatedEvent
	for rows.Next() {
		var payload, actor []byte
		var event invalidatedEvent
		if err := rows.Scan(&payload, &actor, &event.notify, &event.seq); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(payload, &event.payload); err != nil {
			t.Fatalf("payload %s: %v", payload, err)
		}
		if err := json.Unmarshal(actor, &event.actor); err != nil {
			t.Fatalf("actor %s: %v", actor, err)
		}
		logged = append(logged, event)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return logged
}

func requireInvalidatedEvent(t *testing.T, what string, event invalidatedEvent, every bool, ids ...string) {
	t.Helper()
	if !slices.Equal(event.payload.RepositoryIDs, ids) || event.payload.RepositoryIDs == nil || event.payload.EveryRepository != every ||
		event.actor != (model.Actor{Kind: "system", ID: "github-events"}) || event.notify || event.seq != 0 {
		t.Fatalf("%s: %+v, want repository_ids %q and every_repository %t from the system actor github-events, notifying no one, at seq 0",
			what, event, ids, every)
	}
}

func invalidatedCounted(t *testing.T, registry *metrics.Registry) int64 {
	t.Helper()
	prefix := events.CommittedMetric + `{type="` + wireevents.GitHubRepositoryInvalidatedEvent + `"} `
	for line := range strings.SplitSeq(string(registry.Text(events.CommittedMetric)), "\n") {
		if value, found := strings.CutPrefix(line, prefix); found {
			counted, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				t.Fatalf("the sample %q: %v", line, err)
			}
			return counted
		}
	}
	return 0
}

func TestGitHubAuthorityEventDuplicateAndLateEventsOnlyInvalidate(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	githubtest.SeedGeneration(t, pool, "acme/widgets", 3130)
	broker, registry := events.NewBroker(), metrics.New()
	t.Cleanup(broker.Count(registry, pool))
	in := &Intake{pool: pool, events: broker, attributor: NewAttributor(), heldDurable: heldDurable{tuning: tuningFor(t)}}
	first := authorityTestEnvelope(t, "first", "privatized")
	for index := range 2 {
		first.EventID = fmt.Sprintf("new-listener-event-%d", index)
		if handled, err := in.route(ctx, nil, first); handled || err != nil {
			t.Fatalf("route delivery %d: handled=%t error=%v", index, handled, err)
		}
		if generation, effects, notices := authorityApplicationState(t, ctx, pool); generation != 1 || effects != 1 || notices != 1 {
			t.Fatalf("after delivery %d: generation=%d effects=%d browser events=%d, want 1, 1 and 1", index, generation, effects, notices)
		}
		if counted := invalidatedCounted(t, registry); counted != 1 {
			t.Fatalf("after delivery %d the broker counted %d committed %s, want the 1 the first delivery committed", index, counted, wireevents.GitHubRepositoryInvalidatedEvent)
		}
	}
	if _, err := pool.Exec(ctx, `
		create function refuse_invalidation() returns trigger language plpgsql as $$
		begin
			raise exception 'the test refuses this event at its commit';
		end $$;
		create constraint trigger refuse_invalidation after insert on events
			deferrable initially deferred for each row when (new.type = '`+wireevents.GitHubRepositoryInvalidatedEvent+`')
			execute function refuse_invalidation();
	`); err != nil {
		t.Fatalf("install the commit's refusal: %v", err)
	}
	if _, failures := in.route(ctx, nil, authorityTestEnvelope(t, "refused", "privatized")); len(failures) != 1 || failures[0].part != partAuthority {
		t.Fatalf("a delivery whose commit is refused routed the failures %v, want one of the authority", failures)
	}
	if counted := invalidatedCounted(t, registry); counted != 1 {
		t.Fatalf("a delivery whose commit was refused left the broker counting %d committed %s, want the 1 committed before it", counted, wireevents.GitHubRepositoryInvalidatedEvent)
	}
	if _, err := pool.Exec(ctx, `drop trigger refuse_invalidation on events; drop function refuse_invalidation()`); err != nil {
		t.Fatalf("remove the commit's refusal: %v", err)
	}
	if _, failures := in.route(ctx, nil, authorityTestEnvelope(t, "late", "publicized")); len(failures) != 0 {
		t.Fatal(failures)
	}
	if generation, effects, notices := authorityApplicationState(t, ctx, pool); generation != 2 || effects != 2 || notices != 2 {
		t.Fatalf("late event: generation=%d effects=%d browser events=%d, want 2, 2 and 2", generation, effects, notices)
	}
	if counted := invalidatedCounted(t, registry); counted != 2 {
		t.Fatalf("after the late event the broker counted %d committed %s, want 2", counted, wireevents.GitHubRepositoryInvalidatedEvent)
	}
	if grants := githubtest.CountGrants(t, pool); grants != 0 {
		t.Fatalf("event created %d grant records", grants)
	}
	for index, event := range invalidatedEvents(t, ctx, pool) {
		requireInvalidatedEvent(t, fmt.Sprintf("browser event %d", index), event, false, "3130")
	}
	payloadcases.RequireNewest(t, pool, "../model/testdata/event_payloads/github_repository.invalidated-writer.json", map[string]any{
		"repository_ids": []string{"3130"},
	})
}

func TestAnAuthorityWriteThatNeverCommitsHasARecoverableEnd(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	githubtest.SeedGeneration(t, pool, "acme/widgets", 3130)
	restoreGenerations := githubtest.HideGenerations(t, pool)
	logs := captureIntakeLogs(t)
	capHeadWriteDeliveriesAt(t, 2)
	redeliverHeadWritesSoon(t)
	ackWaitPastTheRun(t)
	client := intakeTestClient(t)
	wake := hubtest.Wakes(t, &store.Store{Pool: pool}, AuthorityRetryChannel)[0]
	testwait.Receive(t, "the authority retry LISTEN to begin", wake)
	in := newIntake(tuningFor(t), client, pool, deliveryTestLeases(t, pool), noGitHubRequests(t), events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
	in.authorityWake = wake
	startIntake(t, in)
	awaitBoundDurable(t, client)
	before := deliveryConsumerInfo(t, client).Delivered.Consumer
	envelope := authorityTestEnvelope(t, "retry", "privatized")
	if err := client.Publish(*envelope); err != nil {
		t.Fatal(err)
	}
	awaitAcknowledged(t, client)
	requireAuthorityGiveUp(t, pool, envelope, 2, "github_repository_generations")
	waitFor(t, func() bool {
		return slices.ContainsFunc(logs(), func(record map[string]any) bool {
			return record["msg"] == eventGivenUpLine && record["part"] == string(partAuthority) &&
				record["delivery_guid"] == envelope.SourceEventID && record["delivery"] == float64(2)
		})
	}, func() string { return fmt.Sprintf("no give-up line names the stopped authority write: %v", logs()) })
	if deliveries := deliveryConsumerInfo(t, client).Delivered.Consumer - before; deliveries != 1 {
		t.Fatalf("revocation used %d JetStream deliveries, want one", deliveries)
	}
	restoreGenerations()
	if _, err := pool.Exec(ctx, `
		with marker as (
			select delivery_guid from delivery_authority_retry_attempts where delivery_guid = $1 for update
		), rearmed as (
			update delivery_owed_envelopes set attempts = 0, next_attempt_at = now()
			where delivery_guid = coalesce((select delivery_guid from marker), $1::text) and next_attempt_at = 'infinity'
				and not exists (select from applied_deliveries where delivery_id = $1 and effect = 'github_authority')
			returning delivery_guid
		), cleared as (
			delete from delivery_authority_retry_attempts f using rearmed r where f.delivery_guid = r.delivery_guid
		)
		select delivery_guid, pg_notify('dispatch_delivery_authority_retry', '') from rearmed`, envelope.SourceEventID); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		generation, effects, notices := authorityApplicationState(t, ctx, pool)
		return generation == 1 && effects == 1 && notices == 1 &&
			count(t, ctx, pool, `select count(*) from delivery_owed_envelopes where delivery_guid = 'retry'`) == 0
	}, func() string { return "the recovered revocation did not commit or its retry did not clear" })
}

func TestAnAccessEventWhoseRetryCannotBeSavedLeavesARecoverableLog(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	githubtest.SeedGeneration(t, pool, "acme/widgets", 3130)
	githubtest.HideGenerations(t, pool)
	if _, err := pool.Exec(ctx, `alter table delivery_owed_envelopes add constraint refuse_authority_retry check (false) not valid`); err != nil {
		t.Fatal(err)
	}
	logs := captureIntakeLogs(t)
	client := intakeTestClient(t)
	in := newIntake(tuningFor(t), client, pool, deliveryTestLeases(t, pool), noGitHubRequests(t), events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
	startIntake(t, in)
	awaitBoundDurable(t, client)
	before := deliveryConsumerInfo(t, client).Delivered.Consumer
	envelope := authorityTestEnvelope(t, "retry-save-refused", "privatized")
	if err := client.Publish(*envelope); err != nil {
		t.Fatal(err)
	}
	awaitAcknowledged(t, client)
	if deliveries := deliveryConsumerInfo(t, client).Delivered.Consumer - before; deliveries != 1 {
		t.Fatalf("the save was permanently refused after %d deliveries, want one", deliveries)
	}
	waitFor(t, func() bool {
		return slices.ContainsFunc(logs(), func(record map[string]any) bool {
			return record["msg"] == eventGivenUpLine && record["part"] == string(partAuthority) &&
				record["delivery_guid"] == envelope.SourceEventID && record["subject"] == envelope.Topic &&
				record["payload"] == envelope.Payload && record["save_error"] != nil
		})
	}, func() string {
		return fmt.Sprintf("the original envelope was not logged with the save error: %v", logs())
	})
}

func TestAnAccessEventSurvivesATemporaryFailureToSaveItsRetry(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	githubtest.SeedGeneration(t, pool, "acme/widgets", 3130)
	restoreGenerations := githubtest.HideGenerations(t, pool)
	if _, err := pool.Exec(ctx, `
		create sequence authority_saves;
		create function briefly_refuse_authority_save() returns trigger language plpgsql as $$
		begin
			if nextval('authority_saves') <= 2 then
				raise lock_not_available using message = 'the test temporarily refuses the retry save';
			end if;
			return new;
		end $$;
		create trigger briefly_refuse_authority_save before insert on delivery_owed_envelopes
			for each row execute function briefly_refuse_authority_save()
	`); err != nil {
		t.Fatal(err)
	}
	redeliverHeadWritesSoon(t)
	ackWaitPastTheRun(t)
	client := intakeTestClient(t)
	in := newIntake(tuningFor(t), client, pool, deliveryTestLeases(t, pool), noGitHubRequests(t), events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
	startIntake(t, in)
	awaitBoundDurable(t, client)
	envelope := authorityTestEnvelope(t, "retry-save-recovers", "privatized")
	if err := client.Publish(*envelope); err != nil {
		t.Fatal(err)
	}
	awaitAcknowledged(t, client)
	if saved := count(t, ctx, pool, `select count(*) from delivery_owed_envelopes where delivery_guid = 'retry-save-recovers'`); saved != 1 {
		t.Fatalf("saved %d retries after the first two saves were refused, want one", saved)
	}
	restoreGenerations()
	waitFor(t, func() bool {
		generation, effects, notices := authorityApplicationState(t, ctx, pool)
		return generation == 1 && effects == 1 && notices == 1 &&
			count(t, ctx, pool, `select count(*) from delivery_owed_envelopes where delivery_guid = 'retry-save-recovers'`) == 0
	}, func() string { return "the saved revocation did not retry automatically after its write was restored" })
}

func TestGitHubAuthorityEventInstallationsNameTheirRepositoriesToPages(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	githubtest.SeedGeneration(t, pool, "acme/widgets", 3130)
	in := &Intake{pool: pool, events: events.NewBroker(), attributor: NewAttributor(), heldDurable: heldDurable{tuning: tuningFor(t)}}
	installation := map[string]any{"id": float64(2), "account": map[string]any{"login": "acme"}}
	var past []any
	for index := range 400 {
		past = append(past, map[string]any{"id": float64(1_000_000_000 + index), "full_name": "acme/r" + strconv.Itoa(index)})
	}
	recorded := func() (count int) {
		if err := pool.QueryRow(ctx, `select count(*) from applied_deliveries where effect = 'github_authority'`).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	for _, row := range []struct {
		name, event string
		body        map[string]any
		payload     string
		every       bool
		ids         []string
	}{
		{name: "removed repositories", event: "installation_repositories", body: map[string]any{"action": "removed", "installation": installation,
			"repositories_removed": []any{map[string]any{"id": float64(3130), "full_name": "acme/widgets"}, map[string]any{"id": float64(7), "full_name": "acme/other"}}},
			ids: []string{"3130", "7"}},
		{name: "a deletion past the field bound", event: "installation", body: map[string]any{"action": "deleted", "installation": installation, "repositories": past},
			every: true},
		{name: "a list beside the truncation mark", payload: `{"kind":"installation","action":"deleted","installation_id":"2",` +
			`"repositories_truncated":"true","repository_ids":"3130"}`, every: true},
		{name: "a suspension", event: "installation", body: map[string]any{"action": "suspend", "installation": installation}},
		{name: "a revocation", event: "github_app_authorization", body: map[string]any{"action": "revoked",
			"sender": map[string]any{"id": float64(1), "login": "octocat", "type": "User"}}},
	} {
		before, deliveries := len(invalidatedEvents(t, ctx, pool)), recorded()
		items := []contracts.Envelope{{Source: "github", SourceEventID: row.name, Payload: row.payload}}
		if row.payload == "" {
			items = contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{Event: row.event, Delivery: row.name,
				EventID: "event-" + row.name, TraceID: "trace-" + row.name, Body: row.body}, "@legion")
		}
		if len(items) != 1 {
			t.Fatalf("%s: normalizer published %d authority envelopes", row.name, len(items))
		}
		if handled, err := in.route(ctx, nil, &items[0]); handled || err != nil {
			t.Fatalf("%s: route: handled=%t error=%v", row.name, handled, err)
		}
		if now := recorded(); now != deliveries+1 {
			t.Fatalf("%s: the github_authority effect holds %d deliveries, want %d: the delivery was not applied once", row.name, now, deliveries+1)
		}
		logged := invalidatedEvents(t, ctx, pool)[before:]
		if row.ids == nil && !row.every {
			if len(logged) != 0 {
				t.Fatalf("%s appended %+v, want no browser event", row.name, logged)
			}
			continue
		}
		if len(logged) != 1 {
			t.Fatalf("%s appended %+v, want one browser event", row.name, logged)
		}
		requireInvalidatedEvent(t, row.name, logged[0], row.every, row.ids...)
		if row.every {
			payloadcases.RequireNewest(t, pool, "../model/testdata/event_payloads/github_repository.invalidated-writer-every-repository.json", nil)
		}
	}
}

func TestGitHubAuthorityEventGrantsEndNothing(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	githubtest.SeedGeneration(t, pool, deliveryRepo, 3130)
	in := &Intake{pool: pool, events: events.NewBroker(), attributor: NewAttributor(), heldDurable: heldDurable{tuning: tuningFor(t)}}
	installation := map[string]any{"id": float64(2), "account": map[string]any{"login": "acme"}}
	widgets := []any{map[string]any{"id": float64(3130), "name": "widgets", "full_name": "acme/widgets"}}
	for _, row := range []struct {
		name, event string
		body        map[string]any
	}{
		{"an installation", "installation", map[string]any{"action": "created", "installation": installation, "repositories": widgets}},
		{"an unsuspension", "installation", map[string]any{"action": "unsuspend", "installation": installation, "repositories": widgets}},
		{"an acceptance of new permissions", "installation", map[string]any{"action": "new_permissions_accepted", "installation": installation}},
		{"added repositories", "installation_repositories", map[string]any{"action": "added", "installation": installation,
			"repositories_added": widgets, "repositories_removed": []any{}}},
	} {
		items := contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{Event: row.event, Delivery: row.name,
			EventID: "event-" + row.name, TraceID: "trace-" + row.name, Body: row.body}, "@legion")
		if len(items) != 1 {
			t.Fatalf("%s: normalizer published %d authority envelopes, want one", row.name, len(items))
		}
		if handled, err := in.route(ctx, nil, &items[0]); handled || err != nil {
			t.Fatalf("%s: route: handled=%t error=%v", row.name, handled, err)
		}
		if generation, effects, notices := authorityApplicationState(t, ctx, pool); generation != 0 || effects != 0 || notices != 0 {
			t.Fatalf("%s: generation=%d effects=%d browser events=%d, want 0, 0 and 0: a grant ends no authority", row.name, generation, effects, notices)
		}
	}
}

func TestGitHubAuthorityEventsMarkTheReachedArchitectureSources(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	githubtest.SeedGeneration(t, pool, deliveryRepo, 3130)
	installation := map[string]any{"id": float64(2), "account": map[string]any{"login": "acme"}}
	widgets := []any{map[string]any{"id": float64(3130), "name": "widgets", "full_name": "acme/widgets"}}
	envelope := func(t *testing.T, name, event string, body map[string]any) *contracts.Envelope {
		t.Helper()
		items := contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{Event: event, Delivery: name,
			EventID: "event-" + name, TraceID: "trace-" + name, Body: body}, "@legion")
		if len(items) != 1 {
			t.Fatalf("%s: normalizer published %d authority envelopes, want one", name, len(items))
		}
		return &items[0]
	}
	for _, row := range []struct {
		name, event string
		body        map[string]any
		reach       recordedReach
	}{
		{"an installation", "installation", map[string]any{"action": "created", "installation": installation, "repositories": widgets},
			recordedReach{installationID: 2, account: "acme"}},
		{"an unsuspension", "installation", map[string]any{"action": "unsuspend", "installation": installation, "repositories": widgets},
			recordedReach{installationID: 2, account: "acme"}},
		{"an acceptance of new permissions", "installation", map[string]any{"action": "new_permissions_accepted", "installation": installation},
			recordedReach{installationID: 2, account: "acme"}},
		{"added repositories", "installation_repositories", map[string]any{"action": "added", "installation": installation,
			"repositories_added": widgets, "repositories_removed": []any{}}, recordedReach{installationID: 2, account: "acme", repo: "acme/widgets"}},
		{"an old added event with no names", "installation_repositories", map[string]any{"action": "added", "installation": installation}, recordedReach{}},
		{"a suspension", "installation", map[string]any{"action": "suspend", "installation": installation, "repositories": widgets},
			recordedReach{}},
		{"removed repositories", "installation_repositories", map[string]any{"action": "removed", "installation": installation,
			"repositories_added": []any{}, "repositories_removed": widgets}, recordedReach{}},
		{"a repository made private", "repository", map[string]any{"action": "privatized", "installation": map[string]any{"id": float64(2)},
			"repository": map[string]any{"id": float64(3130), "name": "widgets", "full_name": "acme/widgets", "owner": map[string]any{"login": "acme"}}},
			recordedReach{}},
	} {
		imports := &recordingPushes{}
		in := &Intake{pool: pool, events: events.NewBroker(), attributor: NewAttributor(), pushes: imports, heldDurable: heldDurable{tuning: tuningFor(t)}}
		if _, failures := in.route(ctx, nil, envelope(t, row.name, row.event, row.body)); len(failures) != 0 {
			t.Fatalf("%s: route: %v", row.name, failures)
		}
		if _, err := in.retryNextAuthority(ctx); err != nil {
			t.Fatalf("%s: apply the saved grant: %v", row.name, err)
		}
		var want []recordedReach
		if row.reach != (recordedReach{}) {
			want = []recordedReach{row.reach}
		}
		if got := imports.recordedReaches(); !slices.Equal(got, want) {
			t.Fatalf("%s: marked %+v, want %+v", row.name, got, want)
		}
		if _, failures := in.route(ctx, nil, envelope(t, row.name, row.event, row.body)); len(failures) != 0 {
			t.Fatalf("%s: route again: %v", row.name, failures)
		}
		if _, err := in.retryNextAuthority(ctx); err != nil {
			t.Fatalf("%s: replay the duplicate grant: %v", row.name, err)
		}
		if got := imports.recordedReaches(); !slices.Equal(got, want) {
			t.Fatalf("%s: duplicate delivery left marks %+v, want %+v", row.name, got, want)
		}
	}

	imports := &recordingPushes{markError: fmt.Errorf("the test refuses the mark")}
	tuning := tuningFor(t)
	tuning.headWriteMaxDeliveries = 1
	in := &Intake{pool: pool, events: events.NewBroker(), attributor: NewAttributor(), pushes: imports, heldDurable: heldDurable{tuning: tuning}}
	refused := envelope(t, "a refused grant", "installation",
		map[string]any{"action": "created", "installation": installation, "repositories": widgets})
	if _, failures := in.route(ctx, nil, refused); len(failures) != 0 {
		t.Fatalf("save the grant before its mark: %v", failures)
	}
	if _, err := in.retryNextAuthority(ctx); err != nil {
		t.Fatalf("retry the grant after saving: %v", err)
	}
	requireAuthorityGiveUp(t, pool, refused, 1, errGrantNotMarked.Error())
}

func TestAGrantWhoseMarkFailsStopsAtTheRetryBoundWithItsPayload(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	redeliverHeadWritesSoon(t)
	ackWaitPastTheRun(t)
	tuning := tuningFor(t)
	tuning.headWriteMaxDeliveries = 3
	natsClient := intakeTestClient(t)
	imports := &recordingPushes{markError: fmt.Errorf("the test refuses the mark")}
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
	requireAuthorityGiveUp(t, pool, &items[0], 3, "the test refuses the mark")
	if got := imports.markAttempts(); got != 3 {
		t.Fatalf("the grant's mark was tried %d times before giving up, want three", got)
	}
	if got := imports.recordedReaches(); len(got) != 0 {
		t.Fatalf("a grant whose every mark failed recorded %+v, want none", got)
	}
}

func requireAuthorityGiveUp(t *testing.T, pool *store.Pool, envelope *contracts.Envelope, bound int64, wantError string) {
	t.Helper()
	var attempts int64
	var subject, payload, lastError string
	var err error
	waitFor(t, func() bool {
		err = pool.QueryRow(t.Context(), `
			select attempts, subject, payload, last_error from delivery_owed_envelopes
			where delivery_guid = $1 and next_attempt_at = 'infinity'`, envelope.SourceEventID).
			Scan(&attempts, &subject, &payload, &lastError)
		return err == nil
	}, func() string {
		return fmt.Sprintf("read terminal authority delivery %s: %v", envelope.SourceEventID, err)
	})
	if attempts != bound || subject != envelope.Topic || payload != envelope.Payload || !strings.Contains(lastError, wantError) {
		t.Fatalf("terminal authority delivery has attempts=%d, subject=%q, payload=%q, error=%q",
			attempts, subject, payload, lastError)
	}
}

var grantPayloads = []string{
	`{"kind":"installation_repositories","action":"added","installation_id":"2","account":"acme","repository_ids":"3130"}`,
	`{"kind":"installation","action":"created","installation_id":"2","account":"acme","repository_ids":"3130"}`,
	`{"kind":"installation","action":"new_permissions_accepted","installation_id":"2","account":"acme","repositories_truncated":"true"}`,
	`{"kind":"installation","action":"unsuspend","installation_id":"2","account":"acme","repository_ids":""}`,
}

func TestGitHubAuthorityEventGrantEndsNoAuthority(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	githubtest.SeedGeneration(t, pool, "acme/widgets", 3130)
	in := &Intake{pool: pool, events: events.NewBroker(), attributor: NewAttributor(), heldDurable: heldDurable{tuning: tuningFor(t)}}
	for index, payload := range grantPayloads {
		item := contracts.Envelope{Source: "github", SourceEventID: "grant-" + strconv.Itoa(index), Payload: payload}
		if handled, failures := in.route(ctx, nil, &item); handled || failures != nil {
			t.Fatalf("%s: route: handled=%t failures=%v", payload, handled, failures)
		}
		if generation, effects, notices := authorityApplicationState(t, ctx, pool); generation != 0 || effects != 0 || notices != 0 {
			t.Fatalf("%s: generation=%d effects=%d browser events=%d, want a grant to end nothing", payload, generation, effects, notices)
		}
	}
	removed := contracts.Envelope{Source: "github", SourceEventID: "removed",
		Payload: `{"kind":"installation_repositories","action":"removed","installation_id":"2","repository_ids":"3130"}`}
	if handled, failures := in.route(ctx, nil, &removed); handled || failures != nil {
		t.Fatalf("removal: route: handled=%t failures=%v", handled, failures)
	}
	if generation, effects, notices := authorityApplicationState(t, ctx, pool); generation != 1 || effects != 1 || notices != 1 {
		t.Fatalf("removal: generation=%d effects=%d browser events=%d, want 1, 1 and 1", generation, effects, notices)
	}
}

// TestGitHubAuthorityEventsSendNoGitHubRequest routes an envelope of each authority action, grants
// included, through an intake whose GitHub client counts every request it sends, whatever its
// answer: applying an authority event reads and writes Dispatch's own store alone. Each envelope
// that ends authority must be applied, so an envelope that never reaches the intake's authority
// step fails the test rather than passing it with no request.
func TestGitHubAuthorityEventsSendNoGitHubRequest(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	githubtest.SeedGeneration(t, pool, "acme/widgets", 3130)
	var requests atomic.Int32
	github := newAppClient(t, githubapitest.Spec{Record: func(*http.Request) { requests.Add(1) }, Handle: http.NotFound})
	in := &Intake{pool: pool, github: github, events: events.NewBroker(), attributor: NewAttributor(), heldDurable: heldDurable{tuning: tuningFor(t)}}
	var items []contracts.Envelope
	for _, action := range []string{"created", "deleted", "renamed", "transferred", "publicized", "privatized", "archived", "unarchived"} {
		items = append(items, *authorityTestEnvelope(t, "repository-"+action, action))
	}
	for index, payload := range append([]string{
		`{"kind":"installation_repositories","action":"removed","installation_id":"2","account":"acme","repository_ids":"3130"}`,
		`{"kind":"installation","action":"deleted","installation_id":"2","account":"acme","repositories_truncated":"true"}`,
		`{"kind":"installation","action":"suspend","installation_id":"2","account":"acme","repository_ids":""}`,
		`{"kind":"github_app_authorization","action":"revoked","github_user_id":"1","sender":"octocat"}`,
	}, grantPayloads...) {
		items = append(items, contracts.Envelope{Source: "github", SourceEventID: "installation-" + strconv.Itoa(index), Payload: payload})
	}
	for _, item := range items {
		if _, failures := in.route(ctx, nil, &item); failures != nil {
			t.Fatalf("%s: route failed: %v", item.Payload, failures)
		}
		if sent := requests.Load(); sent != 0 {
			t.Fatalf("applying %s sent %d GitHub requests, want none", item.Payload, sent)
		}
	}
	if _, effects, _ := authorityApplicationState(t, ctx, pool); effects != len(items)-len(grantPayloads) {
		t.Fatalf("the github_authority effect holds %d of the %d deliveries that end authority, want each of them and no grant", effects, len(items)-len(grantPayloads))
	}
	if _, err := github.Installation(ctx, "acme", "widgets"); err == nil || requests.Load() == 0 {
		t.Fatalf("the control request through the intake's client: error %v, %d requests counted; want its refusal, counted", err, requests.Load())
	}
}

func TestFourFailedAccessEventsDoNotHoldTheNextPullRequest(t *testing.T) {
	t.Parallel()
	for _, grant := range []bool{false, true} {
		name := "revocations"
		if grant {
			name = "grants"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			seedDeliveryProject(t, ctx, pool)
			githubtest.SeedGeneration(t, pool, "acme/poison", 3130)
			if _, err := pool.Exec(ctx, `
				create sequence failed_access_writes;
				create function refuse_poison_authority() returns trigger language plpgsql as $$
				begin
					perform nextval('failed_access_writes');
					raise exception 'the test refuses the authority write';
				end $$;
				create trigger refuse_poison_authority before update on github_repository_generations
					for each row when (old.repository = 'acme/poison') execute function refuse_poison_authority()
			`); err != nil {
				t.Fatal(err)
			}

			client := intakeTestClient(t)
			tuning := tuningFor(t)
			tuning.headWriteRedeliverAfter = time.Minute
			imports := &recordingPushes{markError: errors.New("the test refuses the grant mark")}
			in := newIntake(tuning, client, pool, deliveryTestLeases(t, pool),
				noGitHubRequests(t), events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
			in.pushes = imports
			startIntake(t, in)
			awaitBoundDurable(t, client)

			topic := "notifications.github.unknown.unknown.installation_repositories"
			payload := `{"kind":"installation_repositories","action":"removed","installation_id":"2","account":"acme","repository_ids":"3130"}`
			if grant {
				payload = `{"kind":"installation_repositories","action":"added","installation_id":"2","account":"acme","repository_ids":"3130","added_repositories":"acme/poison"}`
			}
			for range 4 {
				publishGitHubEnvelope(t, client, topic, payload)
			}
			publishPullRequestEnvelope(t, client, "acme", "widgets", 42, map[string]string{
				"kind": "pr", "action": "opened", "repo": "acme/widgets", "number": "42",
				"state": "open", "body_truncated": "true",
				"head_repo": "acme/widgets", "head_ref": "feature", "base_ref": "main",
				"head_sha": "5555555555555555555555555555555555555555",
			})

			wait, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			tick := time.NewTicker(20 * time.Millisecond)
			defer tick.Stop()
			var applied bool
			var attempts int
			for wait.Err() == nil {
				if err := pool.QueryRow(wait, `select exists (
					select 1 from pull_request_heads where repo = 'acme/widgets' and number = 42
				)`).Scan(&applied); err != nil && wait.Err() == nil {
					t.Fatal(err)
				}
				attempts = imports.markAttempts()
				if !grant {
					if err := pool.QueryRow(wait, `select case when is_called then last_value else 0 end from failed_access_writes`).Scan(&attempts); err != nil && wait.Err() == nil {
						t.Fatal(err)
					}
				}
				if applied && attempts == 4 {
					break
				}
				select {
				case <-tick.C:
				case <-wait.Done():
				}
			}
			if attempts != 4 || !applied {
				t.Fatalf("%d of 4 access writes reached their fault, later pull request applied = %v before redelivery", attempts, applied)
			}
		})
	}
}

func TestBlockedGrantMarksDoNotHoldTheNextPullRequest(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliveryProject(t, ctx, pool)
	lock, err := pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Rollback(ctx) }()
	if _, err := lock.Exec(ctx, `select pg_advisory_xact_lock(3663)`); err != nil {
		t.Fatal(err)
	}

	client := intakeTestClient(t)
	in := newIntake(tuningFor(t), client, pool, deliveryTestLeases(t, pool),
		noGitHubRequests(t), events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
	in.pushes = &blockedGrantMark{}
	startIntake(t, in)
	awaitBoundDurable(t, client)
	for range 4 {
		publishGitHubEnvelope(t, client, "notifications.github.unknown.unknown.installation",
			`{"kind":"installation","action":"created","installation_id":"2","account":"acme"}`)
	}
	waitFor(t, func() bool {
		var blocked bool
		err := pool.QueryRow(ctx, `select exists (
			select from pg_stat_activity where datname = current_database()
			and wait_event = 'advisory' and query like '%refuse a grant mark%'
		)`).Scan(&blocked)
		if err != nil {
			t.Fatal(err)
		}
		return blocked
	}, func() string { return "the injected grant-mark lock was never reached" })
	requirePullRequestBesideBlockedAccessWrite(t, ctx, pool, client, "grant mark")
}

func TestBlockedAccessWritesDoNotHoldTheNextPullRequest(t *testing.T) {
	t.Parallel()
	const revoke = `{"kind":"installation","action":"deleted","installation_id":"2","repository_ids":"3130"}`
	const grant = `{"kind":"installation","action":"created","installation_id":"2","account":"acme"}`
	const lockRevocation = `select generation from github_repository_generations where repository_id = 3130 for update`
	for _, row := range []struct {
		name, sql string
		payloads  []string
	}{
		{"first revocation", lockRevocation, []string{revoke, revoke, revoke, revoke}},
		{"grant save", `lock table delivery_owed_envelopes in share mode`, []string{grant, grant, grant, grant}},
		{"mixed", lockRevocation, []string{revoke, grant, revoke, grant}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			seedDeliveryProject(t, ctx, pool)
			githubtest.SeedGeneration(t, pool, "acme/widgets", 3130)
			lock, err := pool.BeginTx(ctx, pgx.TxOptions{})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = lock.Rollback(ctx) }()
			if _, err := lock.Exec(ctx, row.sql); err != nil {
				t.Fatal(err)
			}
			var pid int32
			if err := lock.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
				t.Fatal(err)
			}

			publisher := intakeTestClient(t)
			running, cancel := context.WithCancel(ctx)
			defer cancel()
			stop, err := startIntakes(running, tuningFor(t), IntakeDeps{
				Connect: func(string) (*envoybustest.Client, error) { return intakeTestClient(t), nil },
				Pool:    pool, Leases: deliveryTestIntakeLeases(t, pool), GitHub: noGitHubRequests(t),
				Broker: events.NewBroker(), Attributor: NewAttributor(),
				Pushes: &recordingPushes{markError: errors.New("the test refuses the grant mark")},
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				cancel()
				stop()
			})
			awaitBoundDurable(t, publisher)
			for _, payload := range row.payloads {
				publishGitHubEnvelope(t, publisher, "notifications.github.unknown.unknown.installation", payload)
			}
			waitFor(t, func() bool {
				var blocked bool
				err := pool.QueryRow(ctx, `select exists (
					select from pg_stat_activity where datname = current_database()
					and $1 = any(pg_blocking_pids(pid))
				)`, pid).Scan(&blocked)
				if err != nil {
					t.Fatal(err)
				}
				return blocked
			}, func() string { return "the intake never waited on the " + row.name + " lock" })

			requirePullRequestBesideBlockedAccessWrite(t, ctx, pool, publisher, row.name)
			waitForAuthorityConsumer(t, publisher, func(info *natsgo.ConsumerInfo) bool {
				return info.NumAckPending == len(row.payloads) && info.NumPending == 0
			})
		})
	}
}

func TestNewAuthorityConsumerRecoversTheSharedConsumersPendingRevocation(t *testing.T) {
	t.Parallel()
	t.Run("authority starts at the shared floor", func(t *testing.T) {
		checkPendingSharedRevocation(t, false)
	})
	t.Run("authority starts after the revocation", func(t *testing.T) {
		checkPendingSharedRevocation(t, true)
	})
}

func checkPendingSharedRevocation(t *testing.T, startsLate bool) {
	t.Helper()
	pool, ctx := deliveryTestPool(t)
	githubtest.SeedGeneration(t, pool, "acme/widgets", 3130)
	publisher := intakeTestClient(t)
	config := startingAt(deliveryConsumerConfig(tuningFor(t)), 1)
	if _, err := publisher.JS().AddConsumer(bus.Stream, &config, natsgo.Context(ctx)); err != nil {
		t.Fatal(err)
	}
	id := publishGitHubEnvelope(t, publisher, "notifications.github.unknown.unknown.installation",
		`{"kind":"installation","action":"deleted","installation_id":"2","repository_ids":"3130"}`)
	if info := deliveryConsumerInfo(t, publisher); info.NumPending != 1 || info.AckFloor.Stream != 0 {
		t.Fatalf("the old shared consumer did not retain the unpublished effect: %+v", info)
	}
	var retryWake, appliedWake <-chan struct{}
	var firstScan <-chan struct{}
	var saving pgx.Tx
	intakePool := pool
	if startsLate {
		config := startingAt(authorityConsumerConfig(tuningFor(t)), 2)
		if _, err := publisher.JS().AddConsumer(bus.Stream, &config, natsgo.Context(ctx)); err != nil {
			t.Fatal(err)
		}
		wakes := hubtest.Wakes(t, &store.Store{Pool: pool}, AuthorityRetryChannel, github.AuthorityChannel)
		retryWake, appliedWake = wakes[0], wakes[1]
		testwait.Receive(t, "the authority retry LISTEN to begin", retryWake)
		testwait.Receive(t, "the GitHub authority LISTEN to begin", appliedWake)

		var err error
		saving, err = pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = saving.Rollback(ctx) }()
		if _, err := saving.Exec(ctx, `lock table delivery_owed_envelopes in share mode`); err != nil {
			t.Fatal(err)
		}
		scanned := make(chan struct{})
		firstScan = scanned
		scan := storetest.NewCommitBetweenReads("from delivery_owed_envelopes o")
		scan.Arm(func() { close(scanned) })
		intakePool = storetest.Traced(t, pool, scan, nil)
	}
	run, cancel := context.WithCancel(ctx)
	defer cancel()
	stop, err := startIntakes(run, tuningFor(t), IntakeDeps{
		Connect: func(string) (*envoybustest.Client, error) { return intakeTestClient(t), nil },
		Pool:    intakePool, Leases: deliveryTestIntakeLeases(t, pool), GitHub: noGitHubRequests(t),
		Broker: events.NewBroker(), Attributor: NewAttributor(), AuthorityRetryWake: retryWake,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		stop()
	})
	if startsLate {
		testwait.Receive(t, "the retry worker's first scan before the shared save", firstScan)
		if err := saving.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		waitForAuthorityConsumer(t, publisher, func(info *natsgo.ConsumerInfo) bool {
			return info.PushBound && info.Config.OptStartSeq == 2
		})
		awaitBoundDurable(t, publisher)
		awaitAcknowledged(t, publisher)
		testwait.Receive(t, "the pending revocation to commit after the retry wake", appliedWake)
	} else {
		waitForAuthorityConsumer(t, publisher, func(info *natsgo.ConsumerInfo) bool {
			return info.AckFloor.Consumer == 1 && info.AckFloor.Stream == 1
		})
	}
	if effects := appliedEffects(t, ctx, pool, id); effects[effectGitHubAuthority] != 1 {
		t.Fatalf("authority effects for the shared consumer's pending revocation: %v", effects)
	}
}

func TestTheSharedIntakeAppliesRevocationsBeforeTheAuthorityGrantArrives(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	githubtest.SeedGeneration(t, pool, "acme/widgets", 3130)
	publisher := intakeTestClient(t)
	wakes := hubtest.Wakes(t, &store.Store{Pool: pool}, AuthorityRetryChannel, github.AuthorityChannel)
	testwait.Receive(t, "the authority retry LISTEN to begin", wakes[0])
	testwait.Receive(t, "the GitHub authority LISTEN to begin", wakes[1])
	saved := authorityTestEnvelope(t, "already-owed-before-grant", "privatized")
	in := &Intake{pool: pool, heldDurable: heldDurable{tuning: tuningFor(t)}}
	if stored, err := in.saveAuthorityEnvelope(ctx, saved, saved.Topic, 1, 0, "refused", false); err != nil || !stored {
		t.Fatalf("seed a revocation that was already saved: stored=%t, err=%v", stored, err)
	}
	var refused atomic.Bool
	tuning := tuningFor(t)
	tuning.createDurable = func(js natsgo.JetStreamContext, config *natsgo.ConsumerConfig, opts ...natsgo.JSOpt) (*natsgo.ConsumerInfo, error) {
		if config.Durable == bus.DispatchAuthorityDurable {
			refused.Store(true)
			return nil, bus.ErrPublishDenied
		}
		return addDurable(js, config, opts...)
	}
	run, cancel := context.WithCancel(ctx)
	defer cancel()
	stop, err := startIntakes(run, tuning, IntakeDeps{
		Connect: func(string) (*envoybustest.Client, error) { return intakeTestClient(t), nil },
		Pool:    pool, Leases: deliveryTestIntakeLeases(t, pool), GitHub: noGitHubRequests(t),
		Broker: events.NewBroker(), Attributor: NewAttributor(), AuthorityRetryWake: wakes[0],
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		stop()
	})
	awaitBoundDurable(t, publisher)
	if !refused.Load() {
		t.Fatal("the older grant was not exercised")
	}
	waitFor(t, func() bool {
		return count(t, ctx, pool, `select count(*) from delivery_owed_envelopes where delivery_guid = $1`, saved.SourceEventID) == 0
	}, func() string { return "the refused consumer grant stranded a previously saved revocation" })
	if effects := appliedEffects(t, ctx, pool, saved.SourceEventID); effects[effectGitHubAuthority] != 1 {
		t.Fatalf("previously saved revocation effects while the broker grant was missing: %v", effects)
	}
	testwait.Receive(t, "the previously saved revocation to notify its commit", wakes[1])

	lock, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Rollback(ctx) }()
	if _, err := lock.Exec(ctx, `select generation from github_repository_generations where repository_id = 3130 for update`); err != nil {
		t.Fatal(err)
	}
	id := publishGitHubEnvelope(t, publisher, "notifications.github.unknown.unknown.installation",
		`{"kind":"installation","action":"deleted","installation_id":"2","repository_ids":"3130"}`)
	awaitAcknowledged(t, publisher)
	if effects := appliedEffects(t, ctx, pool, id); len(effects) != 0 {
		t.Fatalf("the shared copy already applied the locked revocation: %v", effects)
	}
	if saved := count(t, ctx, pool, `select count(*) from delivery_owed_envelopes where delivery_guid = $1`, id); saved != 1 {
		t.Fatalf("the shared acknowledgment left %d saved revocations under the older broker grant, want one", saved)
	}
	if err := lock.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the shared copy to commit through the retry worker under the older broker grant", wakes[1])
	if effects := appliedEffects(t, ctx, pool, id); effects[effectGitHubAuthority] != 1 {
		t.Fatalf("the retry worker's revocation effects under the older broker grant: %v", effects)
	}
}

func TestAnAccessRetryKeepsItsLimitWhenTheAuthorityGrantArrives(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	publisher := intakeTestClient(t)
	imports := &recordingPushes{markError: errors.New("the test refuses every grant mark")}
	wake := hubtest.Wakes(t, &store.Store{Pool: pool}, AuthorityRetryChannel)[0]
	testwait.Receive(t, "the authority retry LISTEN to begin", wake)
	tuning := tuningFor(t)
	tuning.headWriteMaxDeliveries = 2
	tuning.headWriteRedeliverAfter = 200 * time.Millisecond
	var grantAvailable atomic.Bool
	tuning.createDurable = func(js natsgo.JetStreamContext, config *natsgo.ConsumerConfig, opts ...natsgo.JSOpt) (*natsgo.ConsumerInfo, error) {
		if config.Durable == bus.DispatchAuthorityDurable && !grantAvailable.Load() {
			return nil, bus.ErrPublishDenied
		}
		return addDurable(js, config, opts...)
	}
	run, cancel := context.WithCancel(ctx)
	stop, err := startIntakes(run, tuning, IntakeDeps{
		Connect: func(string) (*envoybustest.Client, error) { return intakeTestClient(t), nil },
		Pool:    pool, Leases: deliveryTestIntakeLeases(t, pool), GitHub: noGitHubRequests(t),
		Broker: events.NewBroker(), Attributor: NewAttributor(), Pushes: imports, AuthorityRetryWake: wake,
	})
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		stop()
	})
	awaitBoundDurable(t, publisher)
	envelope := &contracts.Envelope{
		Topic:   "notifications.github.unknown.unknown.installation",
		Payload: `{"kind":"installation","action":"created","installation_id":"2","account":"acme"}`,
	}
	envelope.SourceEventID = publishGitHubEnvelope(t, publisher, envelope.Topic, envelope.Payload)
	waitFor(t, func() bool { return imports.markAttempts() >= 1 },
		func() string {
			return "the first grant attempt did not reach the importer under the older broker grant"
		})
	grantAvailable.Store(true)
	waitForAuthorityConsumer(t, publisher, func(info *natsgo.ConsumerInfo) bool {
		return info.AckFloor.Consumer == 1 && info.NumAckPending == 0
	})
	requireAuthorityGiveUp(t, pool, envelope, 2, "the test refuses every grant mark")
	if got := imports.markAttempts(); got != 2 {
		t.Fatalf("the authority consumer restarted the retry limit: got %d grant attempts, want 2 across both consumers", got)
	}
}

func TestAnAuthorityConsumerWithNoCursorRecoversRetainedRevocations(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	githubtest.SeedGeneration(t, pool, "acme/widgets", 3130)
	publisher := intakeTestClient(t)
	leases := deliveryTestIntakeLeases(t, pool)
	if _, err := duty.AdvanceGeneration(ctx, leases.events, intakeHoldName(bus.DispatchAuthorityDurable)); err != nil {
		t.Fatal(err)
	}
	id := publishGitHubEnvelope(t, publisher, "notifications.github.unknown.unknown.installation",
		`{"kind":"installation","action":"deleted","installation_id":"2","repository_ids":"3130"}`)
	run, cancel := context.WithCancel(ctx)
	stop, err := startIntakes(run, tuningFor(t), IntakeDeps{
		Connect: func(string) (*envoybustest.Client, error) { return intakeTestClient(t), nil },
		Pool:    pool, Leases: leases, GitHub: noGitHubRequests(t), Broker: events.NewBroker(), Attributor: NewAttributor(),
	})
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		stop()
	})
	waitForAuthorityConsumer(t, publisher, func(info *natsgo.ConsumerInfo) bool {
		return info.AckFloor.Consumer == 1 && info.AckFloor.Stream == 1
	})
	if effects := appliedEffects(t, ctx, pool, id); effects[effectGitHubAuthority] != 1 {
		t.Fatalf("retained revocation effects after cursor loss: %v", effects)
	}
}

func TestTheAuthorityConsumerAppliesOnlyItsConfiguredRepository(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	githubtest.SeedGeneration(t, pool, "acme/widgets", 3130)
	githubtest.SeedGeneration(t, pool, "acme/gadgets", 3131)
	publisher := intakeTestClient(t)
	tuning := tuningFor(t)
	WithIntakeRepository("ACME/Widgets")(tuning)
	run, cancel := context.WithCancel(ctx)
	stop, err := startIntakes(run, tuning, IntakeDeps{
		Connect: func(string) (*envoybustest.Client, error) { return intakeTestClient(t), nil },
		Pool:    pool, Leases: deliveryTestIntakeLeases(t, pool), GitHub: noGitHubRequests(t),
		Broker: events.NewBroker(), Attributor: NewAttributor(),
	})
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		stop()
	})
	awaitBoundDurable(t, publisher)
	outside := publishGitHubEnvelope(t, publisher, "notifications.github.acme.gadgets.repository",
		`{"kind":"repository","action":"privatized","repo":"acme/gadgets","repository_id":"3131"}`)
	inside := publishGitHubEnvelope(t, publisher, "notifications.github.acme.widgets.repository",
		`{"kind":"repository","action":"privatized","repo":"acme/widgets","repository_id":"3130"}`)
	waitForAuthorityConsumer(t, publisher, func(info *natsgo.ConsumerInfo) bool {
		return info.AckFloor.Consumer == 2
	})
	if effects := appliedEffects(t, ctx, pool, outside); len(effects) != 0 {
		t.Fatalf("the authority consumer applied a revocation outside its repository scope: %v", effects)
	}
	if effects := appliedEffects(t, ctx, pool, inside); effects[effectGitHubAuthority] != 1 {
		t.Fatalf("the authority consumer missed its configured repository: %v", effects)
	}
}

func TestTheAuthorityConsumerAppliesARevokedGitHubAuthorization(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	reader := github.ReaderKey{Issuer: "https://issuer.example", Subject: "alice", GitHubUserID: 10, ConnectionGeneration: 3, TokenGeneration: 5}
	githubtest.SeedRefreshingConnection(t, pool, reader, "octo-alice")
	githubtest.SeedGeneration(t, pool, "acme/widgets", 3130)
	publisher := intakeTestClient(t)
	run, cancel := context.WithCancel(ctx)
	defer cancel()
	stop, err := startIntakes(run, tuningFor(t), IntakeDeps{
		Connect: func(string) (*envoybustest.Client, error) { return intakeTestClient(t), nil },
		Pool:    pool, Leases: deliveryTestIntakeLeases(t, pool), GitHub: noGitHubRequests(t),
		Broker: events.NewBroker(), Attributor: NewAttributor(),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		stop()
	})
	awaitBoundDurable(t, publisher)
	id := testID(t)
	envelopes := contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{
		Event: "github_app_authorization", Delivery: id, EventID: "event-" + id, TraceID: "trace-" + id,
		Body: map[string]any{"action": "revoked", "sender": map[string]any{"id": float64(10), "login": "octo-alice", "type": "User"}},
	}, "@legion")
	if len(envelopes) != 1 {
		t.Fatalf("the listener normalized the revoked authorization to %d envelopes, want one", len(envelopes))
	}
	if _, err := publisher.PublishAckWithin(ctx, envelopes[0]); err != nil {
		t.Fatal(err)
	}
	later := publishGitHubEnvelope(t, publisher, "notifications.github.unknown.unknown.installation",
		`{"kind":"installation","action":"deleted","installation_id":"2","repository_ids":"3130"}`)
	last := streamLastSeq(t, publisher)
	info := waitForAuthorityConsumer(t, publisher, func(info *natsgo.ConsumerInfo) bool {
		return info.AckFloor.Stream == last
	})
	if info.AckFloor.Consumer != 2 {
		t.Fatalf("the dedicated consumer acknowledged %d messages through the installation deletion, want both the authorization and deletion", info.AckFloor.Consumer)
	}
	for _, delivery := range []string{id, later} {
		if effects := appliedEffects(t, ctx, pool, delivery); effects[effectGitHubAuthority] != 1 {
			t.Fatalf("effects for %s: %v, want one committed access effect", delivery, effects)
		}
	}
	if link := githubtest.StoredLinks(t, pool).Connections[reader.Subject]; link["state"] != "reconnect_required" {
		t.Fatalf("the revoked authorization left the GitHub connection in state %v", link["state"])
	}
}

func TestSharedIntakeSavesRevocationsWhenDispatchDoesNotOwnTheAuthorityBinding(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	githubtest.SeedGeneration(t, pool, "acme/widgets", 3130)
	publisher := intakeTestClient(t)
	config := startingAt(authorityConsumerConfig(tuningFor(t)), 1)
	config.DeliverSubject = natsgo.NewInbox()
	subscription, err := publisher.Conn.SubscribeSync(config.DeliverSubject)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = subscription.Unsubscribe() })
	if _, err := publisher.JS().AddConsumer(bus.Stream, &config, natsgo.Context(ctx)); err != nil {
		t.Fatal(err)
	}
	waitForAuthorityConsumer(t, publisher, func(info *natsgo.ConsumerInfo) bool {
		return info.PushBound && info.Config.DeliverSubject == config.DeliverSubject
	})

	wakes := hubtest.Wakes(t, &store.Store{Pool: pool}, AuthorityRetryChannel, github.AuthorityChannel)
	testwait.Receive(t, "the authority retry LISTEN to begin", wakes[0])
	testwait.Receive(t, "the GitHub authority LISTEN to begin", wakes[1])
	leases := deliveryTestIntakeLeases(t, pool)
	run, cancel := context.WithCancel(ctx)
	defer cancel()
	stop, err := startIntakes(run, tuningFor(t), IntakeDeps{
		Connect: func(string) (*envoybustest.Client, error) { return intakeTestClient(t), nil },
		Pool:    pool, Leases: leases, GitHub: noGitHubRequests(t), Broker: events.NewBroker(),
		Attributor: NewAttributor(), AuthorityRetryWake: wakes[0],
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		stop()
	})
	awaitBoundDurable(t, publisher)
	token, left, err := duty.HoldToken(ctx, leases.events, intakeHoldName(bus.DispatchAuthorityDurable))
	if err != nil || left <= 0 || parseIntakeHoldToken(token).subject == config.DeliverSubject {
		t.Fatalf("the control needs a live Dispatch hold without the bound subject: token=%q, left=%s, err=%v", token, left, err)
	}

	lock, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Rollback(ctx) }()
	if _, err := lock.Exec(ctx, `select generation from github_repository_generations where repository_id = 3130 for update`); err != nil {
		t.Fatal(err)
	}
	id := publishGitHubEnvelope(t, publisher, "notifications.github.unknown.unknown.installation",
		`{"kind":"installation","action":"deleted","installation_id":"2","repository_ids":"3130"}`)
	if _, err := subscription.NextMsgWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("the unrelated subscriber did not receive the revocation: %v", err)
	}
	awaitAcknowledged(t, publisher)
	if saved := count(t, ctx, pool, `select count(*) from delivery_owed_envelopes where delivery_guid = $1`, id); saved != 1 {
		t.Fatalf("shared acknowledged a revocation behind an unowned binding and left %d saved rows, want one", saved)
	}
	if err := lock.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the Dispatch holder to commit the saved revocation", wakes[1])
	if effects := appliedEffects(t, ctx, pool, id); effects[effectGitHubAuthority] != 1 {
		t.Fatalf("the saved revocation left effects %v, want one committed access effect", effects)
	}
}

func TestARepositoryScopedAuthorityHolderLeavesOtherSavedRevocations(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	githubtest.SeedGeneration(t, pool, "acme/widgets", 3130)
	githubtest.SeedGeneration(t, pool, "acme/gadgets", 3131)
	intake := &Intake{pool: pool, events: events.NewBroker(), heldDurable: heldDurable{tuning: tuningFor(t)}}
	outside := &contracts.Envelope{
		SourceEventID: "outside-before-scope", Topic: "notifications.github.acme.gadgets.repository",
		Payload: `{"kind":"repository","action":"privatized","repo":"acme/gadgets","repository_id":"3131"}`,
	}
	inside := authorityTestEnvelope(t, "inside-before-scope", "privatized")
	for _, envelope := range []*contracts.Envelope{outside, inside} {
		if saved, err := intake.saveAuthorityEnvelope(ctx, envelope, envelope.Topic, 0, 0, "", false); err != nil || !saved {
			t.Fatalf("save %s before narrowing the scope: saved=%t, err=%v", envelope.SourceEventID, saved, err)
		}
	}
	WithIntakeRepository("ACME/Widgets")(intake.tuning)
	if _, err := intake.retryNextAuthority(ctx); err != nil {
		t.Fatal(err)
	}
	if untried := count(t, ctx, pool, `select count(*) from delivery_owed_envelopes where delivery_guid = $1 and attempts = 0`, outside.SourceEventID); untried != 1 {
		t.Fatalf("the scoped retry worker left %d untried rows for %s, want one", untried, outside.SourceEventID)
	}
	if effects := appliedEffects(t, ctx, pool, inside.SourceEventID); effects[effectGitHubAuthority] != 1 {
		t.Fatalf("the scoped retry worker missed its configured repository: %v", effects)
	}
	if wait, err := intake.retryNextAuthority(ctx); err != nil || wait >= 0 {
		t.Fatalf("the scoped retry worker selected a saved revocation outside its repository: wait=%v, err=%v", wait, err)
	}
}

func TestAuthorityTakeoverDuringRollbackDrainsWhatSharedAcknowledged(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliveryProject(t, ctx, pool)
	githubtest.SeedGeneration(t, pool, "acme/widgets", 3130)
	publisher := intakeTestClient(t)
	leases := deliveryTestIntakeLeases(t, pool)
	deps := IntakeDeps{
		Connect: func(string) (*envoybustest.Client, error) { return intakeTestClient(t), nil },
		Pool:    pool, Leases: leases, GitHub: noGitHubRequests(t),
		Broker: events.NewBroker(), Attributor: NewAttributor(),
	}
	start := func(compatibility bool) func() {
		t.Helper()
		run, cancel := context.WithCancel(ctx)
		deps.AuthorityOnShared = compatibility
		tuning := tuningFor(t)
		tuning.stopBudget = 500 * time.Millisecond
		stop, err := startIntakes(run, tuning, deps)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		done := func() {
			cancel()
			stop()
		}
		t.Cleanup(done)
		return done
	}
	stopSplit := start(false)
	awaitBoundDurable(t, publisher)
	before := waitForAuthorityConsumer(t, publisher, func(info *natsgo.ConsumerInfo) bool { return info.PushBound })
	sharedBefore := deliveryConsumerInfo(t, publisher)

	lock, err := pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Rollback(ctx) }()
	var generation int64
	if err := lock.QueryRow(ctx, `select generation from github_repository_generations
		where repository_id = 3130 for update`).Scan(&generation); err != nil {
		t.Fatal(err)
	}
	id := publishGitHubEnvelope(t, publisher, "notifications.github.unknown.unknown.installation",
		`{"kind":"installation","action":"deleted","installation_id":"2","repository_ids":"3130"}`)
	waitForAuthorityConsumer(t, publisher, func(info *natsgo.ConsumerInfo) bool { return info.NumAckPending == 1 })
	waitFor(t, func() bool {
		shared := deliveryConsumerInfo(t, publisher)
		return shared.AckFloor.Stream > sharedBefore.AckFloor.Stream && shared.NumAckPending == 0
	}, func() string { return "the shared consumer did not acknowledge the blocked revocation" })
	if effects := appliedEffects(t, ctx, pool, id); len(effects) != 0 {
		t.Fatalf("the locked revocation already committed: %v", effects)
	}

	stopSplit()
	start(true)
	after := waitForAuthorityConsumer(t, publisher, func(info *natsgo.ConsumerInfo) bool {
		return info.PushBound && info.Config.DeliverSubject != before.Config.DeliverSubject
	})
	if after.AckFloor.Stream >= deliveryConsumerInfo(t, publisher).AckFloor.Stream {
		t.Fatal("the new authority holder skipped the revocation that only the shared consumer acknowledged")
	}
	awaitBoundDurable(t, publisher)
	requirePullRequestBesideBlockedAccessWrite(t, ctx, pool, publisher, "revocation during rollback")

	if err := lock.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	waitForAuthorityConsumer(t, publisher, func(info *natsgo.ConsumerInfo) bool {
		return info.AckFloor.Stream > before.AckFloor.Stream && info.NumAckPending == 0
	})
	if effects := appliedEffects(t, ctx, pool, id); effects[effectGitHubAuthority] != 1 {
		t.Fatalf("authority effects for %s after rollback: %v", id, effects)
	}
	var got int64
	if err := pool.QueryRow(ctx, `select generation from github_repository_generations
		where repository_id = 3130`).Scan(&got); err != nil || got != generation+1 {
		t.Fatalf("generation after rollback = %d, %v, want %d", got, err, generation+1)
	}
}

func waitForAuthorityConsumer(t *testing.T, publisher *envoybustest.Client, ready func(*natsgo.ConsumerInfo) bool) *natsgo.ConsumerInfo {
	t.Helper()
	var info *natsgo.ConsumerInfo
	var err error
	waitFor(t, func() bool {
		info, err = publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchAuthorityDurable, natsgo.Context(t.Context()))
		return err == nil && ready(info)
	}, func() string {
		return fmt.Sprintf("authority consumer did not reach its expected state: %+v, %v", info, err)
	})
	return info
}

func requirePullRequestBesideBlockedAccessWrite(t *testing.T, ctx context.Context, pool *store.Pool, client *envoybustest.Client, blockedWrite string) {
	t.Helper()
	publishPullRequestEnvelope(t, client, "acme", "widgets", 42, map[string]string{
		"kind": "pr", "action": "opened", "repo": "acme/widgets", "number": "42",
		"state": "open", "body_truncated": "true",
		"head_repo": "acme/widgets", "head_ref": "feature", "base_ref": "main",
		"head_sha": "5555555555555555555555555555555555555555",
	})

	wait, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for wait.Err() == nil {
		var applied bool
		if err := pool.QueryRow(wait, `select exists (
			select from pull_request_heads where repo = 'acme/widgets' and number = 42
		)`).Scan(&applied); err != nil && wait.Err() == nil {
			t.Fatal(err)
		}
		if applied {
			return
		}
		select {
		case <-tick.C:
		case <-wait.Done():
		}
	}
	t.Fatalf("the later pull request did not apply while the %s waited on a lock", blockedWrite)
}

type blockedGrantMark struct{ recordingPushes }

func (*blockedGrantMark) MarkGranted(ctx context.Context, tx pgx.Tx, _ int64, _ string, _ []string) error {
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(3663) /* refuse a grant mark */`); err != nil {
		return err
	}
	return errors.New("the test refuses the grant mark")
}

func TestACommittedAccessSaveWakesAnIdleRetryWorker(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	githubtest.SeedGeneration(t, pool, "acme/widgets", 3130)
	wake := hubtest.Wakes(t, &store.Store{Pool: pool}, AuthorityRetryChannel)[0]
	testwait.Receive(t, "the authority retry LISTEN to begin", wake)
	in := &Intake{pool: pool, events: events.NewBroker(), heldDurable: heldDurable{tuning: tuningFor(t)}}
	if wait, err := in.retryNextAuthority(ctx); wait >= 0 || err != nil {
		t.Fatalf("the empty worker waited %s with error %v", wait, err)
	}
	envelope := authorityTestEnvelope(t, "committed-save", "privatized")
	if _, err := in.saveAuthorityEnvelope(ctx, envelope, envelope.Topic, 1, 0, "refused", false); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the saved row's commit to wake the idle worker without an intake signal", wake)
	if _, err := in.retryNextAuthority(ctx); err != nil {
		t.Fatal(err)
	}
	if generation, effects, notices := authorityApplicationState(t, ctx, pool); generation != 1 || effects != 1 || notices != 1 {
		t.Fatalf("the wake left generation=%d, effects=%d, notices=%d; want one of each", generation, effects, notices)
	}
}

func TestAnInlineFailureRecordsItsAttemptOnAnUntriedSavedAccessEvent(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	in := &Intake{pool: pool, heldDurable: heldDurable{tuning: tuningFor(t)}}
	envelope := authorityTestEnvelope(t, "failed-inline", "privatized")
	if saved, err := in.saveAuthorityEnvelope(ctx, envelope, envelope.Topic, 0, 0, "", false); err != nil || !saved {
		t.Fatalf("save the untried shared copy: saved=%t error=%v", saved, err)
	}
	if saved, err := in.saveAuthorityEnvelope(ctx, envelope, envelope.Topic, 1, 0, "the inline write failed", true); err != nil || !saved {
		t.Fatalf("record the inline failure on the untried shared copy: saved=%t error=%v", saved, err)
	}
	requireAuthorityGiveUp(t, pool, envelope, 1, "the inline write failed")
}

func TestASavedAccessEventWaitsForItsInlineAttempt(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	githubtest.SeedGeneration(t, pool, "acme/widgets", 3130)
	in := &Intake{pool: pool, events: events.NewBroker(), authoritySaved: make(chan struct{}, 1),
		heldDurable: heldDurable{tuning: tuningFor(t)}}
	envelope := authorityTestEnvelope(t, "in-flight-inline", "privatized")
	if started, _ := in.beginAuthorityAttempt(envelope.SourceEventID, false); !started {
		t.Fatal("the inline attempt did not start")
	}
	if saved, err := in.saveAuthorityEnvelope(ctx, envelope, envelope.Topic, 0, 0, "", false); err != nil || !saved {
		t.Fatalf("save the shared copy during the inline attempt: saved=%t error=%v", saved, err)
	}
	if _, err := in.retryNextAuthority(ctx); err != nil {
		t.Fatal(err)
	}
	if saved := count(t, ctx, pool, `select count(*) from delivery_owed_envelopes where delivery_guid = $1 and attempts = 0`, envelope.SourceEventID); saved != 1 {
		t.Fatalf("the retry worker spent an attempt while the inline copy still owned it")
	}
	in.endAuthorityAttempt(envelope.SourceEventID)
	testwait.Receive(t, "the inline attempt's release to wake the retry worker", in.authoritySaved)
	if _, err := in.retryNextAuthority(ctx); err != nil {
		t.Fatal(err)
	}
	if generation, effects, notices := authorityApplicationState(t, ctx, pool); generation != 1 || effects != 1 || notices != 1 {
		t.Fatalf("the resumed retry left generation=%d, effects=%d, notices=%d; want one of each", generation, effects, notices)
	}
}

func TestAResultsOnlyHolderLeavesAGrantForAnAppHolder(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	githubtest.SeedGeneration(t, pool, "acme/widgets", 3130)
	grant := &contracts.Envelope{Source: "github", SourceEventID: "saved-grant",
		Topic:   "notifications.github.unknown.unknown.installation",
		Payload: `{"kind":"installation","action":"created","installation_id":"2","account":"acme"}`}
	revocation := authorityTestEnvelope(t, "saved-revocation", "privatized")
	in := &Intake{pool: pool, events: events.NewBroker(), pushes: &resultsOnlyGrantMarker{},
		heldDurable: heldDurable{tuning: tuningFor(t)}}
	for _, envelope := range []*contracts.Envelope{grant, revocation} {
		if saved, err := in.saveAuthorityEnvelope(ctx, envelope, envelope.Topic, 0, 0, "", false); err != nil || !saved {
			t.Fatalf("save %s: saved=%t error=%v", envelope.SourceEventID, saved, err)
		}
	}
	if _, err := in.retryNextAuthority(ctx); err != nil {
		t.Fatal(err)
	}
	if generation, effects, notices := authorityApplicationState(t, ctx, pool); generation != 1 || effects != 1 || notices != 1 {
		t.Fatalf("the results-only holder left generation=%d, effects=%d, notices=%d; want only the revocation", generation, effects, notices)
	}
	if pending := count(t, ctx, pool, `select count(*) from delivery_owed_envelopes where delivery_guid = 'saved-grant' and attempts = 0`); pending != 1 {
		t.Fatalf("the results-only holder left %d untried grants, want one", pending)
	}
	imports := &recordingPushes{}
	in.pushes = imports
	if _, err := in.retryNextAuthority(ctx); err != nil {
		t.Fatal(err)
	}
	if got := imports.recordedReaches(); !slices.Equal(got, []recordedReach{{installationID: 2, account: "acme"}}) {
		t.Fatalf("the App holder marked %+v, want the stored grant", got)
	}
}

type resultsOnlyGrantMarker struct{ recordingPushes }

func (*resultsOnlyGrantMarker) CanMarkGrant() bool { return false }

func TestACommittedRevocationIsNotSavedAsExhausted(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	githubtest.SeedGeneration(t, pool, "acme/widgets", 3130)
	in := &Intake{pool: pool, events: events.NewBroker(), heldDurable: heldDurable{tuning: tuningFor(t)}}
	envelope := authorityTestEnvelope(t, "already-committed", "privatized")
	if _, failures := in.route(ctx, nil, envelope); len(failures) != 0 {
		t.Fatal(failures)
	}
	if saved, err := in.saveAuthorityEnvelope(ctx, envelope, envelope.Topic, 30, 0, "commit reply lost", true); err != nil || saved {
		t.Fatalf("last delivery reported saved=%t error=%v after the revocation had committed", saved, err)
	}
	if rows := count(t, ctx, pool, `select count(*) from delivery_owed_envelopes where delivery_guid = 'already-committed'`); rows != 0 {
		t.Fatalf("the already committed revocation left %d stopped rows, want none", rows)
	}
}

func TestARestrictedAuthorityTakeoverKeepsTheBroaderHoldersRevocation(t *testing.T) {
	t.Parallel()
	for _, scenario := range []struct {
		name       string
		staged     bool
		cursorLost bool
	}{
		{"split with pending cursor", false, false},
		{"split with missing cursor", false, true},
		{"staged with pending cursor", true, false},
		{"staged with missing cursor", true, true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			t.Parallel()
			checkRestrictedAuthorityTakeover(t, scenario.staged, scenario.cursorLost)
		})
	}
}

func checkRestrictedAuthorityTakeover(t *testing.T, stage bool, cursorLost bool) {
	t.Helper()
	pool, ctx := deliveryTestPool(t)
	githubtest.SeedGeneration(t, pool, "acme/widgets", 3130)
	githubtest.SeedGeneration(t, pool, "acme/gadgets", 3131)
	publisher := intakeTestClient(t)
	leases := deliveryTestIntakeLeases(t, pool)
	deps := IntakeDeps{
		Connect: func(string) (*envoybustest.Client, error) { return intakeTestClient(t), nil },
		Pool:    pool, Leases: leases, Broker: events.NewBroker(), GitHub: noGitHubRequests(t), Attributor: NewAttributor(),
	}
	logs := captureIntakeLogs(t)
	wide := tuningFor(t)
	narrow := copyTuning(wide)
	WithIntakeRepository("acme/widgets")(narrow)

	start := func(run func(context.Context)) func() {
		t.Helper()
		ctx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() {
			defer close(done)
			run(ctx)
		}()
		stop := sync.OnceFunc(func() {
			cancel()
			testwait.Receive(t, "the intake to stop", done)
		})
		t.Cleanup(stop)
		return stop
	}
	startStaged := func() func() {
		t.Helper()
		configured := deps
		configured.AuthorityOnShared = true
		run, cancel := context.WithCancel(ctx)
		stop, err := startIntakes(run, narrow, configured)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		stopBoth := sync.OnceFunc(func() {
			cancel()
			stop()
		})
		t.Cleanup(stopBoth)
		awaitBoundDurable(t, publisher)
		return stopBoth
	}
	parked := newAuthorityIntake(wide, intakeTestClient(t), deps)
	parked.handle = func(*intakeDelivery, intakeMessage) {}
	stopWide := start(parked.runAuthority)
	waitForAuthorityConsumer(t, publisher, func(info *natsgo.ConsumerInfo) bool {
		if !info.PushBound || info.Config.Metadata[authorityScopeKey] != "*" {
			return false
		}
		token, left, err := duty.HoldToken(ctx, leases.events, intakeHoldName(bus.DispatchAuthorityDurable))
		held := parseIntakeHoldToken(token)
		return err == nil && left > 0 && held.subject == info.Config.DeliverSubject && held.scope == "*"
	})
	shared := newIntake(wide, intakeTestClient(t), pool, leases.events, deps.GitHub, deps.Broker,
		loadedSettingsCache(t, ctx, pool), deps.Attributor)
	shared.sharedAuthority = true
	shared.refreshPeer = shared.checkAuthorityCoverage
	stopShared := start(shared.Run)
	awaitBoundDurable(t, publisher)

	id := publishGitHubEnvelope(t, publisher, "notifications.github.acme.gadgets.repository",
		`{"kind":"repository","action":"privatized","repo":"acme/gadgets","repository_id":"3131"}`)
	seq := streamLastSeq(t, publisher)
	awaitAcknowledged(t, publisher)
	waitForAuthorityConsumer(t, publisher, func(info *natsgo.ConsumerInfo) bool {
		return info.NumAckPending == 1 && info.Delivered.Stream == seq && info.AckFloor.Stream < seq
	})
	if saved := count(t, ctx, pool, `select count(*) from delivery_owed_envelopes where delivery_guid = $1`, id); saved != 0 {
		t.Fatalf("shared saved %d rows instead of ceding the revocation to the broader consumer", saved)
	}
	if effects := appliedEffects(t, ctx, pool, id); len(effects) != 0 {
		t.Fatalf("the parked revocation was already applied: %v", effects)
	}

	stopWide()
	if cursorLost {
		if err := publisher.JS().DeleteConsumer(bus.Stream, bus.DispatchAuthorityDurable, natsgo.Context(ctx)); err != nil {
			t.Fatalf("delete the broader consumer's cursor: %v", err)
		}
	}
	var stopNarrow func()
	if stage {
		stopShared()
		stopNarrow = startStaged()
	} else {
		standby := newAuthorityIntake(narrow, intakeTestClient(t), deps)
		stopNarrow = start(standby.runAuthority)
	}
	waitFor(t, func() bool {
		info, err := publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchAuthorityDurable, natsgo.Context(ctx))
		if err == nil && info.Config.Metadata[authorityScopeKey] == "acme/widgets" {
			t.Fatal("the narrower holder bound before the broader cursor was drained")
		}
		return slices.ContainsFunc(logs(), func(record map[string]any) bool {
			return record["msg"] == authorityScopeNotDrained && record["name"] == bus.DispatchAuthorityDurable
		})
	}, func() string { return "the narrower holder did not refuse the broader cursor" })
	info, err := publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchAuthorityDurable, natsgo.Context(ctx))
	if cursorLost {
		if !errors.Is(err, natsgo.ErrConsumerNotFound) {
			t.Fatalf("the narrower holder recreated the broader consumer: info=%+v, err=%v", info, err)
		}
	} else if err != nil || info.Config.Metadata[authorityScopeKey] != "*" ||
		info.PushBound || info.AckFloor.Stream >= seq || (info.NumPending == 0 && info.NumAckPending == 0) {
		t.Fatalf("the narrower holder did not leave the revocation pending: info=%+v, err=%v", info, err)
	}
	recovered := newAuthorityIntake(wide, intakeTestClient(t), deps)
	stopRecovered := start(recovered.runAuthority)
	waitForAuthorityConsumer(t, publisher, func(info *natsgo.ConsumerInfo) bool {
		return info.Config.Metadata[authorityScopeKey] == "*" && info.AckFloor.Stream >= seq &&
			info.NumPending == 0 && info.NumAckPending == 0
	})
	if effects := appliedEffects(t, ctx, pool, id); effects[effectGitHubAuthority] != 1 {
		t.Fatalf("the broader successor left effects %v, want one committed revocation", effects)
	}
	if pending := count(t, ctx, pool, `select count(*) from delivery_owed_envelopes where next_attempt_at < 'infinity'`); pending != 0 {
		t.Fatalf("the cutover still has %d scheduled retries", pending)
	}
	stopNarrow()
	stopRecovered()
	stopShared()
	startStaged()
	waitForAuthorityConsumer(t, publisher, func(info *natsgo.ConsumerInfo) bool {
		return info.PushBound && info.Config.Metadata[authorityScopeKey] == "acme/widgets"
	})
}

func TestAnUnsavedAccessRetryDoesNotRestartItsLimitWhenTheCursorIsLost(t *testing.T) {
	t.Parallel()
	checkUnsavedAuthorityCursorLoss(t, false, false)
}

func TestAnUnsavedAccessRetryKeepsItsBudgetWhenThePrimarySaveRecovers(t *testing.T) {
	t.Parallel()
	checkUnsavedAuthorityCursorLoss(t, true, false)
}

func TestATerminalAccessRetryWaitsForOperatorRearmAcrossCursorLoss(t *testing.T) {
	t.Parallel()
	checkUnsavedAuthorityCursorLoss(t, false, true)
}

func checkUnsavedAuthorityCursorLoss(t *testing.T, saveRecovers, rearmTerminal bool) {
	t.Helper()
	pool, ctx := deliveryTestPool(t)
	githubtest.SeedGeneration(t, pool, "acme/widgets", 3130)
	if _, err := pool.Exec(ctx, `
		create sequence unsaved_access_writes;
		create function refuse_unsaved_access_write() returns trigger language plpgsql as $$
		begin
			perform nextval('unsaved_access_writes');
			raise lock_not_available using message = 'the access write is still blocked';
		end $$;
		create trigger refuse_unsaved_access_write before update on github_repository_generations
			for each row execute function refuse_unsaved_access_write();
		create function refuse_unsaved_access_retry() returns trigger language plpgsql as $$
		begin
			raise lock_not_available using message = 'the retry envelope still cannot be saved';
		end $$;
		create trigger refuse_unsaved_access_retry before insert on delivery_owed_envelopes
			for each row execute function refuse_unsaved_access_retry();
	`); err != nil {
		t.Fatal(err)
	}
	logs := captureIntakeLogs(t)
	publisher := intakeTestClient(t)
	wake := hubtest.Wakes(t, &store.Store{Pool: pool}, AuthorityRetryChannel)[0]
	testwait.Receive(t, "the authority retry LISTEN to begin", wake)
	deps := IntakeDeps{Pool: pool, Leases: deliveryTestIntakeLeases(t, pool), Broker: events.NewBroker(), AuthorityRetryWake: wake}
	limit := uint64(2)
	if saveRecovers {
		limit = 3
	}
	start := func(delay time.Duration) func() {
		t.Helper()
		tuning := copyTuning(tuningFor(t))
		tuning.headWriteMaxDeliveries = limit
		tuning.headWriteRedeliverAfter = delay
		intake := newAuthorityIntake(tuning, intakeTestClient(t), deps)
		run, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() {
			defer close(done)
			intake.runAuthority(run)
		}()
		stop := sync.OnceFunc(func() {
			cancel()
			testwait.Receive(t, "the authority intake to stop", done)
		})
		t.Cleanup(stop)
		return stop
	}
	stopFirst := start(time.Minute)
	waitForAuthorityConsumer(t, publisher, func(info *natsgo.ConsumerInfo) bool { return info.PushBound })
	envelope := authorityTestEnvelope(t, "unsaved-across-cursor-loss", "privatized")
	if err := publisher.Publish(*envelope); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool {
		return slices.ContainsFunc(logs(), func(record map[string]any) bool {
			return record["msg"] == eventHandedBackLine && record["delivery_guid"] == envelope.SourceEventID &&
				record["save_error"] != nil
		})
	}, func() string { return "the first live copy did not reach the retryable save error" })
	waitForAuthorityConsumer(t, publisher, func(info *natsgo.ConsumerInfo) bool {
		return info.Delivered.Consumer == 1 && info.NumAckPending == 1
	})
	if got := count(t, ctx, pool, `
		select count(*) from delivery_authority_retry_attempts where delivery_guid = $1 and attempts = 1 and not terminal`,
		envelope.SourceEventID); got != 1 {
		t.Fatalf("the first holder left %d durable records of its handback, want one", got)
	}
	if got := count(t, ctx, pool, `select last_value from unsaved_access_writes`); got != 1 {
		t.Fatalf("the first holder made %d failed access writes, want one", got)
	}
	replaceCursor := func(stop func()) {
		t.Helper()
		stop()
		if err := publisher.JS().DeleteConsumer(bus.Stream, bus.DispatchAuthorityDurable, natsgo.Context(ctx)); err != nil {
			t.Fatalf("delete the failed envelope's cursor: %v", err)
		}
		if _, err := publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchAuthorityDurable, natsgo.Context(ctx)); !errors.Is(err, natsgo.ErrConsumerNotFound) {
			t.Fatalf("read the missing authority cursor: %v", err)
		}
	}
	replaceCursor(stopFirst)
	allowSave := func() {
		t.Helper()
		if _, err := pool.Exec(ctx, `drop trigger refuse_unsaved_access_retry on delivery_owed_envelopes`); err != nil {
			t.Fatal(err)
		}
	}
	secondDelay := 100 * time.Millisecond
	if saveRecovers {
		allowSave()
		secondDelay = time.Minute
	}
	stopSecond := start(secondDelay)
	waitForAuthorityConsumer(t, publisher, func(info *natsgo.ConsumerInfo) bool {
		return info.AckFloor.Stream == 1 && info.NumAckPending == 0
	})
	if saveRecovers {
		if got := count(t, ctx, pool, `select attempts from delivery_owed_envelopes where delivery_guid = $1`, envelope.SourceEventID); got != 2 {
			t.Fatalf("the recovered primary row has %d attempts, want two spent and one remaining", got)
		}
		if got := count(t, ctx, pool, `select count(*) from delivery_authority_retry_attempts where delivery_guid = $1`, envelope.SourceEventID); got != 0 {
			t.Fatalf("the successful retry save left %d fallback rows, want none", got)
		}
		if got := count(t, ctx, pool, `select last_value from unsaved_access_writes`); got != 2 {
			t.Fatalf("losing the cursor before the save became writable used %d access writes, want two", got)
		}
		if _, err := pool.Exec(ctx, `
			with due as (
				update delivery_owed_envelopes set next_attempt_at = now()
				where delivery_guid = $1 returning delivery_guid
			)
			select pg_notify($2, '') from due`, envelope.SourceEventID, AuthorityRetryChannel); err != nil {
			t.Fatal(err)
		}
		requireAuthorityGiveUp(t, pool, envelope, 3, "the access write is still blocked")
		if got := count(t, ctx, pool, `select last_value from unsaved_access_writes`); got != 3 {
			t.Fatalf("the recovered retry made %d access writes, want three across both holders", got)
		}
		return
	}
	waitFor(t, func() bool {
		return slices.ContainsFunc(logs(), func(record map[string]any) bool {
			return record["msg"] == eventGivenUpLine && record["delivery_guid"] == envelope.SourceEventID &&
				record["payload"] == envelope.Payload && record["save_error"] != nil
		})
	}, func() string { return "the replacement cursor did not leave the original envelope in a terminal log" })
	if got := count(t, ctx, pool, `select last_value from unsaved_access_writes`); got != 2 {
		t.Fatalf("losing the cursor let the same access change use %d writes, want two across both holders", got)
	}
	if !rearmTerminal {
		return
	}

	replaceCursor(stopSecond)
	allowSave()
	start(100 * time.Millisecond)
	waitForAuthorityConsumer(t, publisher, func(info *natsgo.ConsumerInfo) bool {
		return info.AckFloor.Stream == 1 && info.NumAckPending == 0
	})
	if got := count(t, ctx, pool, `select last_value from unsaved_access_writes`); got != 2 {
		t.Fatalf("replaying a stopped delivery spent %d access writes, want two", got)
	}
	if got := count(t, ctx, pool, `select count(*) from delivery_owed_envelopes where delivery_guid = $1`, envelope.SourceEventID); got != 0 {
		t.Fatalf("replaying a stopped delivery created %d primary retry rows", got)
	}
	if _, err := pool.Exec(ctx, `
		create or replace function refuse_unsaved_access_write() returns trigger language plpgsql as $$
		begin
			perform nextval('unsaved_access_writes');
			return new;
		end $$;
	`); err != nil {
		t.Fatal(err)
	}
	rearm := func(want int64) {
		t.Helper()
		tag, err := pool.Exec(ctx, `
			with stopped as (
				select delivery_guid, terminal from delivery_authority_retry_attempts
				where delivery_guid = $1 for update
			), rearmed as (
				insert into delivery_owed_envelopes as owed
					(delivery_guid, subject, payload, kind, action, received_at, last_error, attempts, next_attempt_at)
				select coalesce((select delivery_guid from stopped), $1::text), $2, $3, $4, $5, coalesce($6::timestamptz, now()), $7, 0, now()
				where not exists (select from applied_deliveries where delivery_id = $1 and effect = 'github_authority')
				on conflict (delivery_guid) do update set attempts = 0, next_attempt_at = now()
				where owed.next_attempt_at = 'infinity' or exists (select from stopped where terminal)
				returning delivery_guid
			), cleared as (
				delete from delivery_authority_retry_attempts f using rearmed r where f.delivery_guid = r.delivery_guid
			)
			select delivery_guid, pg_notify('dispatch_delivery_authority_retry', '') from rearmed`,
			envelope.SourceEventID, envelope.Topic, envelope.Payload, "repository", "privatized",
			envelopeReceivedAt(envelope), "the access write is still blocked")
		if err != nil || tag.RowsAffected() != want {
			t.Fatalf("rearm affected %d rows, want %d (error %v)", tag.RowsAffected(), want, err)
		}
	}
	rearm(1)
	waitFor(t, func() bool {
		generation, effects, notices := authorityApplicationState(t, ctx, pool)
		return generation == 1 && effects == 1 && notices == 1 &&
			count(t, ctx, pool, `select count(*) from delivery_owed_envelopes where delivery_guid = $1`, envelope.SourceEventID) == 0
	}, func() string { return "the reconstructed access change did not commit and clear its saved retry" })
	rearm(0)
	if got := count(t, ctx, pool, `
		select (select count(*) from delivery_owed_envelopes where delivery_guid = $1)
		     + (select count(*) from delivery_authority_retry_attempts where delivery_guid = $1)`, envelope.SourceEventID); got != 0 {
		t.Fatalf("rearming an applied access change left %d retry records, want none", got)
	}
	if got := count(t, ctx, pool, `select last_value from unsaved_access_writes`); got != 3 {
		t.Fatalf("operator rearm left %d access writes, want two failures followed by one success", got)
	}
}

func TestAnUnattemptedRetainedAccessEventCanRetryATemporarySaveFailure(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	githubtest.SeedGeneration(t, pool, "acme/widgets", 3130)
	restoreEffect := githubtest.HideGenerations(t, pool)
	if _, err := pool.Exec(ctx, `
		create sequence retained_access_saves;
		create function temporarily_refuse_retained_access_save() returns trigger language plpgsql as $$
		begin
			if nextval('retained_access_saves') = 1 then
				raise lock_not_available using message = 'the retained envelope could not be saved on its first attempt';
			end if;
			return new;
		end $$;
		create trigger temporarily_refuse_retained_access_save before insert on delivery_owed_envelopes
			for each row execute function temporarily_refuse_retained_access_save();
	`); err != nil {
		t.Fatal(err)
	}
	publisher := intakeTestClient(t)
	leases := deliveryTestIntakeLeases(t, pool)
	if _, err := duty.AdvanceGeneration(ctx, leases.events, intakeHoldName(bus.DispatchAuthorityDurable)); err != nil {
		t.Fatal(err)
	}
	envelope := authorityTestEnvelope(t, "unattempted-before-cursor-loss", "privatized")
	if err := publisher.Publish(*envelope); err != nil {
		t.Fatal(err)
	}
	tuning := tuningFor(t)
	tuning.headWriteMaxDeliveries = 4
	tuning.headWriteRedeliverAfter = time.Second
	deps := IntakeDeps{Pool: pool, Leases: leases, Broker: events.NewBroker()}
	intake := newAuthorityIntake(tuning, intakeTestClient(t), deps)
	run, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		intake.runAuthority(run)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the authority intake to stop", done)
	})
	waitForAuthorityConsumer(t, publisher, func(info *natsgo.ConsumerInfo) bool {
		return info.AckFloor.Stream == 1 && info.NumAckPending == 0
	})
	if got := count(t, ctx, pool, `select last_value from retained_access_saves`); got != 2 {
		t.Fatalf("the first save was refused and the retained envelope recorded %d saves, want its automatic second attempt", got)
	}
	if saved := count(t, ctx, pool, `select count(*) from delivery_owed_envelopes where delivery_guid = $1`, envelope.SourceEventID); saved != 1 {
		t.Fatalf("the retained envelope left %d saved access retries after its temporary refusal, want one", saved)
	}
	restoreEffect()
	waitFor(t, func() bool {
		return appliedEffects(t, ctx, pool, envelope.SourceEventID)[effectGitHubAuthority] == 1
	}, func() string { return "the retained access effect did not recover without an operator" })
}

func TestAnAccessRetryMarkerSurvivesAnUnchangedPrimarySave(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	githubtest.SeedGeneration(t, pool, "acme/widgets", 3130)
	tuning := copyTuning(tuningFor(t))
	tuning.headWriteMaxDeliveries = 2
	in := &Intake{pool: pool, events: events.NewBroker(), heldDurable: heldDurable{tuning: tuning}}
	envelope := authorityTestEnvelope(t, "ambiguous-access-save", "privatized")
	if saved, err := in.saveAuthorityEnvelope(ctx, envelope, envelope.Topic, 1, 0, "saved but unconfirmed", false); err != nil || !saved {
		t.Fatalf("save the first copy: saved=%t error=%v", saved, err)
	}
	if _, err := pool.Exec(ctx, `
		insert into delivery_authority_retry_attempts (delivery_guid, attempts, terminal, last_error, subject, payload, issued_at)
		values ($1, 1, false, 'save reply lost', $2, $3, $4)`,
		envelope.SourceEventID, envelope.Topic, envelope.Payload, envelope.IssuedAt); err != nil {
		t.Fatal(err)
	}
	if saved, err := in.saveAuthorityEnvelope(ctx, envelope, envelope.Topic, 0, 0, "", false); err != nil || saved {
		t.Fatalf("save the shared copy with an unchanged budget: saved=%t error=%v", saved, err)
	}
	if got := count(t, ctx, pool, `select count(*) from delivery_authority_retry_attempts where delivery_guid = $1 and attempts = 1`, envelope.SourceEventID); got != 1 {
		t.Fatalf("a save that changed no primary row left %d fallback markers, want one", got)
	}
	restore := githubtest.HideGenerations(t, pool)
	defer restore()
	if _, err := in.retryNextAuthority(ctx); err != nil {
		t.Fatal(err)
	}
	requireAuthorityGiveUp(t, pool, envelope, 2, "github_repository_generations")
	if got := count(t, ctx, pool, `select count(*) from delivery_authority_retry_attempts where delivery_guid = $1`, envelope.SourceEventID); got != 0 {
		t.Fatalf("the successful due-row reservation left %d fallback markers, want none", got)
	}
}

func TestAnAccessRetryHandsBackWhenNeitherRetryWriteCanCommit(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	githubtest.SeedGeneration(t, pool, "acme/widgets", 3130)
	githubtest.HideGenerations(t, pool)
	if _, err := pool.Exec(ctx, `
		create function refuse_either_access_retry_record() returns trigger language plpgsql as $$
		begin
			raise lock_not_available using message = 'neither retry write can commit';
		end $$;
		create trigger refuse_primary_access_retry before insert on delivery_owed_envelopes
			for each row execute function refuse_either_access_retry_record();
		create trigger refuse_fallback_access_retry before insert on delivery_authority_retry_attempts
			for each row execute function refuse_either_access_retry_record();
	`); err != nil {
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
	envelope := authorityTestEnvelope(t, "neither-retry-write-commits", "privatized")
	if err := client.Publish(*envelope); err != nil {
		t.Fatal(err)
	}
	awaitAcknowledged(t, client)
	if got := deliveryConsumerInfo(t, client).Delivered.Consumer - before; got != 2 {
		t.Fatalf("an access event whose retry writes were both refused had %d deliveries, want two", got)
	}
	for _, want := range []struct {
		line     string
		delivery float64
	}{
		{eventHandedBackLine, 1},
		{eventGivenUpLine, 2},
	} {
		if !slices.ContainsFunc(logs(), func(record map[string]any) bool {
			return record["msg"] == want.line && record["delivery_guid"] == envelope.SourceEventID &&
				record["delivery"] == want.delivery && record["save_error"] != nil && record["retry_record_error"] != nil &&
				(want.line != eventGivenUpLine || record["payload"] == envelope.Payload)
		}) {
			t.Fatalf("missing %q log for delivery %.0f with both save errors", want.line, want.delivery)
		}
	}
}

func TestATerminalAccessMarkerStopsAnAlreadyReservedRetry(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	githubtest.SeedGeneration(t, pool, "acme/widgets", 3130)
	in := &Intake{pool: pool, events: events.NewBroker(), heldDurable: heldDurable{tuning: tuningFor(t)}}
	envelope := authorityTestEnvelope(t, "reserved-before-terminal-marker", "privatized")
	if saved, err := in.saveAuthorityEnvelope(ctx, envelope, envelope.Topic, 1, 0, "the write was refused", false); err != nil || !saved {
		t.Fatalf("save the reserved attempt: saved=%t error=%v", saved, err)
	}
	if _, err := pool.Exec(ctx, `
		insert into delivery_authority_retry_attempts (delivery_guid, attempts, terminal, last_error, subject, payload, issued_at)
		values ($1, 30, true, 'stopped after reservation', $2, $3, $4)`,
		envelope.SourceEventID, envelope.Topic, envelope.Payload, envelope.IssuedAt); err != nil {
		t.Fatal(err)
	}
	reserved := context.WithValue(withDeliveryID(ctx, envelope.SourceEventID), authorityRetryKey{}, true)
	if err := in.applyGitHubAuthority(reserved, envelope, "acme/widgets"); err != nil {
		t.Fatal(err)
	}
	if _, err := in.retryNextAuthority(ctx); err != nil {
		t.Fatal(err)
	}
	if generations, effects, notices := authorityApplicationState(t, ctx, pool); generations != 0 || effects != 0 || notices != 0 {
		t.Fatalf("a terminal marker beside a reserved retry left generations=%d, effects=%d, notices=%d", generations, effects, notices)
	}
	if got := count(t, ctx, pool, `select attempts from delivery_owed_envelopes where delivery_guid = $1`, envelope.SourceEventID); got != 1 {
		t.Fatalf("draining terminal work left a retry at %d attempts, want the original reservation", got)
	}
}

func TestACommittedTerminalAccessRetryIsRecoverableWithoutItsOriginalLog(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	githubtest.SeedGeneration(t, pool, "acme/widgets", 3130)
	logs := captureIntakeLogs(t)
	tuning := copyTuning(tuningFor(t))
	tuning.headWriteMaxDeliveries = 2
	seeding := &Intake{pool: pool, heldDurable: heldDurable{tuning: tuning}}
	fallback := authorityTestEnvelope(t, "terminal-marker-without-log", "privatized")
	primary := authorityTestEnvelope(t, "terminal-primary-without-log", "privatized")
	fallback.IssuedAt = time.Now().UnixMilli()
	primary.IssuedAt = fallback.IssuedAt
	const failure = "the effect was refused before its terminal write committed"
	for _, wantTerminal := range []bool{false, true} {
		recorded, err := seeding.recordAuthoritySaveFailure(ctx, fallback, fallback.Topic, 1, false, failure)
		if err != nil || len(recorded) != 1 || recorded[0].Terminal != wantTerminal {
			t.Fatalf("record terminal=%t at broker delivery one: %v, %v", wantTerminal, recorded, err)
		}
	}
	var subject, payload, lastError string
	var issued, attempts int64
	if err := pool.QueryRow(ctx, `
		select subject, payload, issued_at, last_error, attempts
		from delivery_authority_retry_attempts where delivery_guid = $1 and terminal`,
		fallback.SourceEventID).Scan(&subject, &payload, &issued, &lastError, &attempts); err != nil {
		t.Fatal(err)
	}
	if subject != fallback.Topic || payload != fallback.Payload || issued != fallback.IssuedAt || lastError != failure || attempts != 2 {
		t.Fatalf("terminal marker holds subject=%q payload=%q issued_at=%d error=%q attempts=%d",
			subject, payload, issued, lastError, attempts)
	}
	if saved, err := seeding.saveAuthorityEnvelope(ctx, primary, primary.Topic, 2, 0, failure, true); err != nil || !saved {
		t.Fatalf("save terminal primary row without settlement: saved=%t error=%v", saved, err)
	}

	publisher := intakeTestClient(t)
	leases := deliveryTestIntakeLeases(t, pool)
	if _, err := duty.AdvanceGeneration(ctx, leases.events, intakeHoldName(bus.DispatchAuthorityDurable)); err != nil {
		t.Fatal(err)
	}
	for _, envelope := range []*contracts.Envelope{fallback, primary} {
		if err := publisher.Publish(*envelope); err != nil {
			t.Fatal(err)
		}
	}
	deps := IntakeDeps{Pool: pool, Leases: leases, Broker: events.NewBroker()}
	intake := newAuthorityIntake(tuning, intakeTestClient(t), deps)
	run, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		intake.runAuthority(run)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the authority intake to stop", done)
	})
	waitForAuthorityConsumer(t, publisher, func(info *natsgo.ConsumerInfo) bool {
		return info.AckFloor.Stream == 2 && info.NumAckPending == 0
	})
	requireReports := func(want int) {
		t.Helper()
		for _, envelope := range []*contracts.Envelope{fallback, primary} {
			var got int
			for _, record := range logs() {
				if record["msg"] == eventGivenUpLine && record["delivery_guid"] == envelope.SourceEventID &&
					record["subject"] == envelope.Topic && record["payload"] == envelope.Payload &&
					record["issued_at"] == float64(envelope.IssuedAt) && record["error"] == failure && record["delivery"] == float64(2) {
					got++
				}
			}
			if got != want {
				t.Errorf("%s left %d recoverable terminal reports, want %d", envelope.SourceEventID, got, want)
			}
		}
	}
	requireReports(1)
	shared := &Intake{pool: pool, sharedAuthority: true, heldDurable: heldDurable{tuning: tuning}}
	for _, envelope := range []*contracts.Envelope{fallback, primary} {
		if _, failures := shared.route(ctx, nil, envelope); len(failures) != 0 {
			t.Fatalf("shared replay of %s: %v", envelope.SourceEventID, failures)
		}
	}
	requireReports(2)
	if generation, effects, notices := authorityApplicationState(t, ctx, pool); generation != 0 || effects != 0 || notices != 0 {
		t.Fatalf("replaying stopped events left generation=%d, effects=%d, notices=%d", generation, effects, notices)
	}
}

func TestAnAppliedAuthorityEffectClearsBothRetryRecords(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	githubtest.SeedGeneration(t, pool, "acme/widgets", 3130)
	in := &Intake{pool: pool, events: events.NewBroker(), heldDurable: heldDurable{tuning: tuningFor(t)}}
	envelope := authorityTestEnvelope(t, "applied-before-terminal-marker", "privatized")
	if _, failures := in.route(ctx, nil, envelope); len(failures) != 0 {
		t.Fatal(failures)
	}
	if _, err := pool.Exec(ctx, `
		with owed as (
			insert into delivery_owed_envelopes (delivery_guid, subject, payload, kind, action, attempts)
			values ($1, $2, $3, 'repository', 'privatized', 1)
		)
		insert into delivery_authority_retry_attempts (delivery_guid, attempts, terminal, last_error, subject, payload, issued_at)
		values ($1, 30, true, 'stopped after the effect applied', $2, $3, $4)`,
		envelope.SourceEventID, envelope.Topic, envelope.Payload, envelope.IssuedAt); err != nil {
		t.Fatal(err)
	}
	if wait, err := in.retryNextAuthority(ctx); err != nil || wait != 0 {
		t.Fatalf("clear already-applied work with a terminal marker: wait=%s error=%v", wait, err)
	}
	if got := count(t, ctx, pool, `
		select (select count(*) from delivery_owed_envelopes where delivery_guid = $1)
		     + (select count(*) from delivery_authority_retry_attempts where delivery_guid = $1)`, envelope.SourceEventID); got != 0 {
		t.Fatalf("the already-applied retry left %d records, want none", got)
	}
	if generation, effects, notices := authorityApplicationState(t, ctx, pool); generation != 1 || effects != 1 || notices != 1 {
		t.Fatalf("cleaning applied work left generation=%d, effects=%d, notices=%d, want one of each", generation, effects, notices)
	}
}
