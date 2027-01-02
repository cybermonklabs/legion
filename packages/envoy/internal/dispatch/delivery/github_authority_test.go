package delivery

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	wireevents "github.com/sjawhar/envoy/dispatchwire/events"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/github/githubtest"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/model/payloadcases"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	githubapitest "github.com/sjawhar/envoy/internal/githubtest"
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

// If this test fails because it is brittle, delete it.
func TestGitHubAuthorityEventFailedWriteIsRetriedWithoutAcknowledgement(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	githubtest.SeedGeneration(t, pool, "acme/widgets", 3130)
	restoreGenerations := githubtest.HideGenerations(t, pool)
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
	restoreGenerations()
	awaitAcknowledged(t, client)
	if generation, effects, notices := authorityApplicationState(t, ctx, pool); generation != 1 || effects != 1 || notices != 1 {
		t.Fatalf("retried application: generation=%d effects=%d browser events=%d, want 1, 1 and 1", generation, effects, notices)
	}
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
		if got := imports.recordedReaches(); !slices.Equal(got, want) {
			t.Fatalf("%s: duplicate delivery left marks %+v, want %+v", row.name, got, want)
		}
	}

	imports := &recordingPushes{markError: fmt.Errorf("the test refuses the mark")}
	in := &Intake{pool: pool, events: events.NewBroker(), attributor: NewAttributor(), pushes: imports, heldDurable: heldDurable{tuning: tuningFor(t)}}
	_, failures := in.route(ctx, nil, envelope(t, "a refused grant", "installation",
		map[string]any{"action": "created", "installation": installation, "repositories": widgets}))
	if len(failures) != 1 || failures[0].part != partAuthority || !errors.Is(failures[0].err, errGrantNotMarked) {
		t.Fatalf("a grant whose mark the importer refused routed to %v; want one authority failure wrapping errGrantNotMarked", failures)
	}
}

// A grant whose marks of the architecture sources it reaches fail on every delivery is handed back
// to NATS until the head write's delivery bound is spent, then acknowledged: a grant the importer
// never marks holds no in-flight slot past that bound.
func TestAGrantWhoseMarkFailsIsHandedBackUntilTheDeliveryBoundThenAcknowledged(t *testing.T) {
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
	if got := imports.markAttempts(); got != 3 {
		t.Fatalf("the grant's mark was tried %d times before the envelope was acknowledged; want 3, one for each delivery the bound allows", got)
	}
	if got := imports.recordedReaches(); len(got) != 0 {
		t.Fatalf("a grant whose every mark failed recorded %+v, want none", got)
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
// included, and each installation envelope again as the intake's own App's and as another App's,
// through an intake whose GitHub client counts every request it sends, whatever its answer:
// applying an authority event reads and writes Dispatch's own store alone. Each envelope that ends
// authority must be applied, so an envelope that never reaches the intake's authority step fails
// the test rather than passing it with no request.
func TestGitHubAuthorityEventsSendNoGitHubRequest(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	githubtest.SeedGeneration(t, pool, "acme/widgets", 3130)
	var requests atomic.Int32
	github := appClientAs(t, ownAuthorityApp, githubapitest.Spec{Record: func(*http.Request) { requests.Add(1) }, Handle: http.NotFound})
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
	ends := len(items) - len(grantPayloads)
	for _, item := range slices.Clone(items) {
		event, _, err := contracts.DecodeGitHubAuthorityEvent(item)
		if err != nil {
			t.Fatal(err)
		}
		if event.Kind != contracts.GitHubAuthorityKindInstallation && event.Kind != contracts.GitHubAuthorityKindInstallationRepositories {
			continue
		}
		for _, app := range []int64{ownAuthorityApp, otherAuthorityApp} {
			items = append(items, contracts.Envelope{Source: "github", SourceEventID: fmt.Sprintf("%s-app-%d", item.SourceEventID, app), Payload: withAppID(item.Payload, app)})
			if app == ownAuthorityApp && !event.Grants() {
				ends++
			}
		}
	}
	for _, item := range items {
		if _, failures := in.route(ctx, nil, &item); failures != nil {
			t.Fatalf("%s: route failed: %v", item.Payload, failures)
		}
		if sent := requests.Load(); sent != 0 {
			t.Fatalf("applying %s sent %d GitHub requests, want none", item.Payload, sent)
		}
	}
	if _, effects, _ := authorityApplicationState(t, ctx, pool); effects != ends {
		t.Fatalf("the github_authority effect holds %d of the %d deliveries that end the own App's authority, want each of them and no grant", effects, ends)
	}
	if _, err := github.Installation(ctx, "acme", "widgets"); err == nil || requests.Load() == 0 {
		t.Fatalf("the control request through the intake's client: error %v, %d requests counted; want its refusal, counted", err, requests.Load())
	}
}

// The Apps of the tests below: the one the intake's client signs as, and another App whose webhook
// also reaches the listener.
const (
	ownAuthorityApp   int64 = 7001
	otherAuthorityApp int64 = 7002
)

// appClientAs is newAppClient for the App appID: the client's AppID() answers appID.
func appClientAs(t *testing.T, appID int64, spec githubapitest.Spec) *githubapp.Client {
	t.Helper()
	key, err := fixtureAppKey()
	if err != nil {
		t.Fatalf("generate fixture key: %v", err)
	}
	pemText := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.testclient", PEM: pemText, ID: appID}, githubapitest.Server(t, spec))
	if err != nil || client == nil || client.AppID() != appID {
		t.Fatalf("new client of App %d: %v, %v", appID, client, err)
	}
	return client
}

// withAppID is payload as the listener publishes it for a delivery through App app's webhook.
func withAppID(payload string, app int64) string {
	return `{"app_id":"` + strconv.FormatInt(app, 10) + `",` + strings.TrimPrefix(payload, "{")
}

// An installation or installation_repositories event that came through another App's webhook
// changes that App's installation: the intake ends no authority, marks no grant and claims no
// delivery for it, and writes one log line. The same events through the intake's own App's webhook,
// or naming no App, are applied as before; so is another App's event at an intake whose client
// names no App.
func TestGitHubInstallationEventsOfAnotherAppChangeNothing(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	githubtest.SeedGeneration(t, pool, "acme/widgets", 3130)
	logs := captureIntakeLogs(t)
	var requests atomic.Int32
	github := appClientAs(t, ownAuthorityApp, githubapitest.Spec{Record: func(*http.Request) { requests.Add(1) }, Handle: http.NotFound})
	imports := &recordingPushes{}
	in := &Intake{pool: pool, github: github, events: events.NewBroker(), attributor: NewAttributor(), pushes: imports, heldDurable: heldDurable{tuning: tuningFor(t)}}
	removal := `{"kind":"installation_repositories","action":"removed","installation_id":"2","account":"acme","repository_ids":"3130"}`
	for index, payload := range append([]string{
		removal,
		`{"kind":"installation","action":"deleted","installation_id":"2","account":"acme","repositories_truncated":"true"}`,
		`{"kind":"installation","action":"suspend","installation_id":"2","account":"acme","repository_ids":""}`,
	}, grantPayloads...) {
		item := contracts.Envelope{Source: "github", SourceEventID: "other-app-" + strconv.Itoa(index), Payload: withAppID(payload, otherAuthorityApp)}
		if handled, failures := in.route(ctx, nil, &item); handled || failures != nil {
			t.Fatalf("%s: route: handled=%t failures=%v", item.Payload, handled, failures)
		}
		if generation, effects, notices := authorityApplicationState(t, ctx, pool); generation != 0 || effects != 0 || notices != 0 {
			t.Fatalf("%s: generation=%d effects=%d browser events=%d, want another App's event to change nothing", item.Payload, generation, effects, notices)
		}
		var lines []map[string]any
		for _, record := range logs() {
			if record["delivery_guid"] == item.SourceEventID {
				lines = append(lines, record)
			}
		}
		if len(lines) != 1 || lines[0]["msg"] != anotherAppsAuthorityEventLine || lines[0]["app_id"] != float64(otherAuthorityApp) ||
			lines[0]["own_app_id"] != float64(ownAuthorityApp) || lines[0]["installation_id"] != float64(2) {
			t.Fatalf("%s: logged %v, want the one line %q naming App %d, the own App %d and installation 2",
				item.Payload, lines, anotherAppsAuthorityEventLine, otherAuthorityApp, ownAuthorityApp)
		}
	}
	if marks := imports.markAttempts(); marks != 0 {
		t.Fatalf("another App's grants tried %d marks, want none", marks)
	}

	grant := contracts.Envelope{Source: "github", SourceEventID: "own-app-grant", Payload: withAppID(grantPayloads[1], ownAuthorityApp)}
	if _, failures := in.route(ctx, nil, &grant); failures != nil {
		t.Fatalf("the own App's grant: route: %v", failures)
	}
	if marks := imports.markAttempts(); marks != 1 {
		t.Fatalf("the own App's grant tried %d marks, want 1", marks)
	}
	for index, payload := range []string{withAppID(removal, ownAuthorityApp), removal} {
		item := contracts.Envelope{Source: "github", SourceEventID: "own-app-" + strconv.Itoa(index), Payload: payload}
		if _, failures := in.route(ctx, nil, &item); failures != nil {
			t.Fatalf("%s: route: %v", payload, failures)
		}
		if generation, effects, notices := authorityApplicationState(t, ctx, pool); generation != int64(index+1) || effects != index+2 || notices != index+1 {
			t.Fatalf("%s: generation=%d effects=%d browser events=%d, want %d, %d and %d", payload, generation, effects, notices, index+1, index+2, index+1)
		}
	}
	if sent := requests.Load(); sent != 0 {
		t.Fatalf("the intake sent %d GitHub requests, want none", sent)
	}

	appless := &Intake{pool: pool, events: events.NewBroker(), attributor: NewAttributor(), heldDurable: heldDurable{tuning: tuningFor(t)}}
	item := contracts.Envelope{Source: "github", SourceEventID: "appless", Payload: withAppID(removal, otherAuthorityApp)}
	if _, failures := appless.route(ctx, nil, &item); failures != nil {
		t.Fatalf("an intake with no App: route: %v", failures)
	}
	if generation, effects, notices := authorityApplicationState(t, ctx, pool); generation != 3 || effects != 4 || notices != 3 {
		t.Fatalf("another App's removal at an intake with no App: generation=%d effects=%d browser events=%d, want 3, 4 and 3", generation, effects, notices)
	}
}

// A repository made private reaches the listener through the webhook of each App that sees it, with
// one delivery id. Across an App switch, the intake applies the first copy and no other, whichever
// App's copy comes first and whichever App the intake's client signs as, and also while only the
// old App's webhook delivers and the intake already signs as the new App: one generation step and
// one notice, as with one webhook.
func TestOnePrivatizationThroughBothAppsIsAppliedOnce(t *testing.T) {
	t.Parallel()
	old, next := strconv.FormatInt(otherAuthorityApp, 10), strconv.FormatInt(ownAuthorityApp, 10)
	for _, tc := range []struct {
		name    string
		running int64
		through []string
	}{
		{"the intake on the old App, the old App's copy first", otherAuthorityApp, []string{old, next}},
		{"the intake on the old App, the new App's copy first", otherAuthorityApp, []string{next, old}},
		{"the intake on the new App, the old App's copy first", ownAuthorityApp, []string{old, next}},
		{"the intake on the new App, the new App's copy first", ownAuthorityApp, []string{next, old}},
		{"the intake on the new App, only the old App's webhook delivering", ownAuthorityApp, []string{old}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			githubtest.SeedGeneration(t, pool, "acme/widgets", 3130)
			var requests atomic.Int32
			github := appClientAs(t, tc.running, githubapitest.Spec{Record: func(*http.Request) { requests.Add(1) }, Handle: http.NotFound})
			in := &Intake{pool: pool, github: github, events: events.NewBroker(), attributor: NewAttributor(), heldDurable: heldDurable{tuning: tuningFor(t)}}
			for _, app := range tc.through {
				items := contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{Event: "repository", Delivery: "privatized-once",
					EventID: "event-" + app, TraceID: "trace-" + app, TargetApp: app, Body: map[string]any{
						"action": "privatized", "installation": map[string]any{"id": float64(2)},
						"repository": map[string]any{"id": int64(3130), "full_name": "acme/widgets"},
					}}, "@legion")
				if len(items) != 1 {
					t.Fatalf("App %s's copy: the normalizer published %d authority envelopes, want one", app, len(items))
				}
				if handled, failures := in.route(ctx, nil, &items[0]); handled || failures != nil {
					t.Fatalf("App %s's copy: route: handled=%t failures=%v", app, handled, failures)
				}
				if generation, effects, notices := authorityApplicationState(t, ctx, pool); generation != 1 || effects != 1 || notices != 1 {
					t.Fatalf("after App %s's copy: generation=%d effects=%d browser events=%d, want 1, 1 and 1", app, generation, effects, notices)
				}
			}
			if sent := requests.Load(); sent != 0 {
				t.Fatalf("the intake sent %d GitHub requests, want none", sent)
			}
		})
	}
}
