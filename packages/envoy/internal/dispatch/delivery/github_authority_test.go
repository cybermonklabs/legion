package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	wireevents "github.com/sjawhar/envoy/dispatchwire/events"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/model/payloadcases"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/metrics"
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
		(select count(*) from events where type = $1)
		from github_repository_generations where repository = 'acme/widgets'`, wireevents.GitHubRepositoryInvalidatedEvent).Scan(&generation, &effects, &notices); err != nil {
		t.Fatal(err)
	}
	return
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
	seedAuthorityGeneration(t, ctx, pool)
	broker, registry := events.NewBroker(), metrics.New()
	broker.Count(registry)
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
	if _, err := in.route(ctx, nil, authorityTestEnvelope(t, "late", "publicized")); err != nil {
		t.Fatal(err)
	}
	if generation, effects, notices := authorityApplicationState(t, ctx, pool); generation != 2 || effects != 2 || notices != 2 {
		t.Fatalf("late event: generation=%d effects=%d browser events=%d, want 2, 2 and 2", generation, effects, notices)
	}
	if counted := invalidatedCounted(t, registry); counted != 2 {
		t.Fatalf("after the late event the broker counted %d committed %s, want 2", counted, wireevents.GitHubRepositoryInvalidatedEvent)
	}
	var grants int
	if err := pool.QueryRow(ctx, `select (select count(*) from github_repository_visibility) +
		(select count(*) from github_reader_proofs)`).Scan(&grants); err != nil || grants != 0 {
		t.Fatalf("event created %d grant records: %v", grants, err)
	}
	for index, event := range invalidatedEvents(t, ctx, pool) {
		requireInvalidatedEvent(t, fmt.Sprintf("browser event %d", index), event, false, "3130")
	}
	payloadcases.RequireNewest(t, pool, "../model/testdata/event_payloads/github_repository.invalidated-writer.json", map[string]any{
		"repository_ids": []string{"3130"},
	})
}

// If this test fails because it is brittle, delete it.
func TestGitHubAuthorityEventFailedWriteIsRetriedWithoutAcknowledgement(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedAuthorityGeneration(t, ctx, pool)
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
		if record["msg"] != eventHandedBackLine {
			continue
		}
		level := "WARN"
		if delivery, _ := record["delivery"].(float64); delivery > 2 {
			level = "ERROR"
			failed++
		} else {
			warned++
			if delivery != float64(warned) {
				t.Errorf("hand-back through the cap = %v, want delivery %d", record, warned)
			}
		}
		if record["level"] != level || record["subject"] != envelope.Topic || record["error"] == nil {
			t.Errorf("hand-back = %v, want %s with subject %s and the error", record, level, envelope.Topic)
		}
	}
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
	if generation, effects, notices := authorityApplicationState(t, ctx, pool); generation != 1 || effects != 1 || notices != 1 {
		t.Fatalf("retried application: generation=%d effects=%d browser events=%d, want 1, 1 and 1", generation, effects, notices)
	}
}

func TestGitHubAuthorityEventInstallationsNameTheirRepositoriesToPages(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedAuthorityGeneration(t, ctx, pool)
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

var grantPayloads = []string{
	`{"kind":"installation_repositories","action":"added","installation_id":"2","account":"acme","repository_ids":"3130"}`,
	`{"kind":"installation","action":"created","installation_id":"2","account":"acme","repository_ids":"3130"}`,
	`{"kind":"installation","action":"new_permissions_accepted","installation_id":"2","account":"acme","repositories_truncated":"true"}`,
	`{"kind":"installation","action":"unsuspend","installation_id":"2","account":"acme","repository_ids":""}`,
}

func TestGitHubAuthorityEventGrantEndsNoAuthority(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedAuthorityGeneration(t, ctx, pool)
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
	seedAuthorityGeneration(t, ctx, pool)
	var requests atomic.Int32
	github := newAppClient(t, githubtest.Spec{Record: func(*http.Request) { requests.Add(1) }, Handle: http.NotFound})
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
