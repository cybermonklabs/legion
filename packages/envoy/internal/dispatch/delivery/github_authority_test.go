package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	wireevents "github.com/sjawhar/envoy/dispatchwire/events"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githuboauth"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

func authorityTestEnvelope(t *testing.T, delivery, action string) *contracts.Envelope {
	t.Helper()
	return githubAuthorityEnvelope(t, "repository", delivery, map[string]any{
		"action": action, "repository": map[string]any{"id": int64(3130), "full_name": "acme/widgets"},
	})
}

func githubAuthorityEnvelope(t *testing.T, event, delivery string, body map[string]any) *contracts.Envelope {
	t.Helper()
	items := contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{Event: event, Delivery: delivery,
		EventID: "event-" + delivery, TraceID: "trace-" + delivery, Body: body}, "@legion")
	if len(items) != 1 {
		t.Fatalf("normalizer published %d authority envelopes for a %s event", len(items), event)
	}
	return &items[0]
}

// parkAuthorityEnvelope keeps envelope in delivery_owed_envelopes as the intake parks it past the
// cap (githubAuthorityHandBack).
func parkAuthorityEnvelope(t *testing.T, ctx context.Context, pool *store.Pool, envelope *contracts.Envelope) {
	t.Helper()
	if saved, err := saveOwedEnvelope(ctx, pool, envelope.SourceEventID, envelope.Topic, envelope.Payload,
		"the authority transaction failed", envelopeReceivedAt(envelope)); err != nil || !saved {
		t.Fatalf("park the %s envelope: saved %t, %v", envelope.SourceEventID, saved, err)
	}
}

func owedRows(t *testing.T, ctx context.Context, pool *store.Pool, guid string) int {
	t.Helper()
	var owed int
	if err := pool.QueryRow(ctx, `select count(*) from delivery_owed_envelopes where delivery_guid = $1`, guid).Scan(&owed); err != nil {
		t.Fatal(err)
	}
	return owed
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
	if _, err := in.route(ctx, nil, authorityTestEnvelope(t, "refused", "privatized")); !errors.Is(err, errGitHubAuthorityNotApplied) {
		t.Fatalf("a delivery whose commit is refused routed %v, want %v", err, errGitHubAuthorityNotApplied)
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
}

// A GitHub authority event whose transaction fails is handed back while it is younger than the
// park age. From then it is kept in delivery_owed_envelopes and acknowledged, so the durable's ack
// floor moves past it, and the reconcile's replay applies it once its transaction can commit. While
// the envelope cannot be kept either, it is not acknowledged. The transaction fails because
// github_repository_generations, which a privatized repository updates, is renamed away; the
// owed table is renamed away too until the park may succeed, and a delivery whose read of its row
// fails applies the event with no time of a park, so each hand-back comes from the transaction.
// The age passes the park age when the test moves the intake's clock (shiftIntakeClock), once the
// envelope has been handed back.
//
// Fails where the hand-back has no bound (the envelope holds the floor and is never kept), where
// the envelope is acknowledged without being kept, and where the replay knows no authority kind.
func TestAGitHubAuthorityEventPastTheParkAgeIsParkedAcknowledgedAndAppliedByTheReconcile(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedAuthorityGeneration(t, ctx, pool)
	rename := func(from, to string) {
		t.Helper()
		if _, err := pool.Exec(ctx, `alter table `+from+` rename to `+to); err != nil {
			t.Fatal(err)
		}
	}
	rename("github_repository_generations", "github_generations_away")
	rename("delivery_owed_envelopes", "delivery_owed_envelopes_away")
	logs := captureIntakeLogs(t)
	const parkAge = time.Hour
	tuningFor(t).envelopeParkAge = parkAge
	shift, _ := shiftIntakeClock(t)
	redeliverHeadWritesSoon(t)
	ackWaitPastTheRun(t)
	registry := metrics.New()
	WithMetrics(registry)(tuningFor(t))
	client := intakeTestClient(t)
	in := newIntake(tuningFor(t), client, pool, deliveryTestLeases(t, pool), noGitHubRequests(t), events.NewBroker(),
		loadedSettingsCache(t, ctx, pool), NewAttributor())
	startIntake(t, in)
	awaitBoundDurable(t, client)
	envelope := authorityTestEnvelope(t, "parked", "privatized")
	if err := client.Publish(*envelope); err != nil {
		t.Fatal(err)
	}
	logged := func(message string) []map[string]any {
		return authorityRecords(logs(), envelope.SourceEventID, message)
	}

	waitFor(t, func() bool { return len(logged(authorityHandedBack)) >= 1 }, func() string { return fmt.Sprint(logs()) })
	shift(parkAge)
	waitFor(t, func() bool { return len(logged(authorityParkFailed)) >= 2 }, func() string { return fmt.Sprint(logs()) })
	if info := deliveryConsumerInfo(t, client); info.AckFloor.Stream >= streamLastSeq(t, client) {
		t.Fatalf("the envelope was acknowledged past the park age while delivery_owed_envelopes could not keep it: %+v", info)
	}
	warned := logged(authorityHandedBack)
	for index, record := range warned {
		delivery, _ := record["delivery"].(float64)
		if record["level"] != "WARN" || delivery != float64(index+1) || loggedAge(t, record) >= parkAge || record["subject"] != envelope.Topic || record["error"] == nil {
			t.Errorf("hand-back %d = %v, want WARN at delivery %d below the park age %s with subject %s and the error", index+1, record, index+1, parkAge, envelope.Topic)
		}
	}
	unkept := logged(authorityParkFailed)
	first, _ := unkept[0]["deliveries"].(float64)
	if unkept[0]["level"] != "ERROR" || first != float64(len(warned)+1) || unkept[0]["park_error"] == nil || unkept[0]["error"] == nil {
		t.Fatalf("the first failed park = %v, want ERROR at delivery %d, the one after the last hand-back, with the authority error and the park's", unkept[0], len(warned)+1)
	}
	if age := loggedAge(t, unkept[0]); age < parkAge {
		t.Fatalf("the first park was tried at an age of %s, want at least the park age %s", age, parkAge)
	}

	rename("delivery_owed_envelopes_away", "delivery_owed_envelopes")
	awaitAcknowledged(t, client)
	parked := logged(authorityParked)
	if len(parked) != 1 {
		t.Fatalf("logged %d parks, want one: %v", len(parked), parked)
	}
	if deliveries, _ := parked[0]["deliveries"].(float64); parked[0]["level"] != "ERROR" || parked[0]["kind"] != contracts.GitHubAuthorityKindRepository ||
		deliveries <= first || parked[0]["subject"] != envelope.Topic || parked[0]["error"] == nil {
		t.Fatalf("the park = %v, want ERROR naming kind %s, the subject, the error and a delivery past %v", parked[0], contracts.GitHubAuthorityKindRepository, first)
	}
	var kind, payload string
	if err := pool.QueryRow(ctx, `select kind, payload from delivery_owed_envelopes where delivery_guid = $1`, envelope.SourceEventID).Scan(&kind, &payload); err != nil {
		t.Fatalf("read the parked envelope: %v", err)
	}
	if kind != contracts.GitHubAuthorityKindRepository || payload != envelope.Payload {
		t.Fatalf("the parked envelope holds kind %q and payload %s, want %s and the envelope's payload %s", kind, payload, contracts.GitHubAuthorityKindRepository, envelope.Payload)
	}
	if got := registryValue(registry, "dispatch_delivery_envelopes_parked_total", `kind="repository"`); got != "1" {
		t.Fatalf("the parked counter of kind repository reads %q, want 1:\n%s", got, registry.Text("dispatch_delivery_envelopes_parked_total"))
	}
	var effects int
	if err := pool.QueryRow(ctx, `select count(*) from applied_deliveries where delivery_id = $1`, envelope.SourceEventID).Scan(&effects); err != nil || effects != 0 {
		t.Fatalf("the failed transactions left %d effects: %v", effects, err)
	}

	rename("github_generations_away", "github_repository_generations")
	if _, err := NewReconcile(pool, nil, events.NewBroker(), NewAttributor()).replayOwedDeliveries(ctx, nil, time.Now(), false, nil); err != nil {
		t.Fatalf("replay the owed envelopes: %v", err)
	}
	var owed int
	if err := pool.QueryRow(ctx, `select count(*) from delivery_owed_envelopes where delivery_guid = $1`, envelope.SourceEventID).Scan(&owed); err != nil || owed != 0 {
		t.Fatalf("after the replay %d rows still owe the envelope (%v), want none", owed, err)
	}
	if generation, effects, notices := authorityApplicationState(t, ctx, pool); generation != 1 || effects != 1 || notices != 1 {
		t.Fatalf("replayed application: generation=%d effects=%d browser events=%d, want 1, 1 and 1", generation, effects, notices)
	}
}

// The reconcile applies a parked GitHub authority envelope of each kind through the transaction
// the intake runs, and then no row owes it: in a pass without delivery settings, and in a pass with
// them that is not the timeline pass, which keeps a pull request applied without its timeline owed.
//
// Fails where the replay does not choose the rows of a kind, does not know a kind, or keeps an
// authority envelope owed for the timeline pass.
func TestAParkedGitHubAuthorityEnvelopeOfEachKindIsAppliedByTheReconcile(t *testing.T) {
	t.Parallel()
	const user = 42
	installation := map[string]any{"id": float64(2), "account": map[string]any{"login": "acme"}}
	widgets := map[string]any{"id": float64(3130), "full_name": "acme/widgets"}
	for _, kind := range []struct {
		event      string
		body       map[string]any
		generation int
		state      string
	}{
		{event: "repository", body: map[string]any{"action": "privatized", "repository": widgets},
			generation: 1, state: "connected"},
		{event: "installation", body: map[string]any{"action": "deleted", "installation": installation, "repositories": []any{widgets}},
			generation: 1, state: "connected"},
		{event: "installation_repositories", body: map[string]any{"action": "removed", "installation": installation, "repositories_removed": []any{widgets}},
			generation: 1, state: "connected"},
		{event: "github_app_authorization", body: map[string]any{"action": "revoked", "sender": map[string]any{"id": float64(user), "login": "octocat", "type": "User"}},
			state: "reconnect_required"},
	} {
		for _, pass := range []struct {
			name     string
			settings *DeliverySettings
		}{
			{name: "without delivery settings"},
			{name: "with delivery settings outside the timeline pass", settings: &DeliverySettings{}},
		} {
			t.Run(kind.event+" "+pass.name, func(t *testing.T) {
				t.Parallel()
				pool, ctx := deliveryTestPool(t)
				seedAuthorityGeneration(t, ctx, pool)
				if _, err := pool.Exec(ctx, `insert into github_connections (issuer, subject, state, github_user_id, github_login, access_token, updated_at)
					values ('https://issuer.example', 'octocat', 'connected', $1, 'octocat', 'gh1:linked-before', clock_timestamp() - interval '1 minute')`, user); err != nil {
					t.Fatal(err)
				}
				envelope := githubAuthorityEnvelope(t, kind.event, "parked-"+kind.event, kind.body)
				parkAuthorityEnvelope(t, ctx, pool, envelope)
				if _, err := NewReconcile(pool, nil, events.NewBroker(), NewAttributor()).replayOwedDeliveries(ctx, pass.settings, time.Now(), false, nil); err != nil {
					t.Fatalf("replay the owed envelopes: %v", err)
				}
				if owed := owedRows(t, ctx, pool, envelope.SourceEventID); owed != 0 {
					t.Fatalf("after the replay %d rows still owe the %s envelope, want none", owed, kind.event)
				}
				var effects, generation int
				var state string
				if err := pool.QueryRow(ctx, `select
					(select count(*) from applied_deliveries where delivery_id = $1 and effect = 'github_authority'),
					(select generation from github_repository_generations where repository = 'acme/widgets'),
					(select state from github_connections where github_user_id = $2)`, envelope.SourceEventID, user).Scan(&effects, &generation, &state); err != nil {
					t.Fatal(err)
				}
				if effects != 1 || generation != kind.generation || state != kind.state {
					t.Fatalf("the replayed %s envelope left %d effects, generation %d and the user's connection %s, want 1, %d and %s",
						kind.event, effects, generation, state, kind.generation, kind.state)
				}
			})
		}
	}
}

// A revocation of a GitHub user's grant that was parked past the park age, and that the reconcile
// replays after the user linked their account again, leaves the new link: it was written after the
// park, so after GitHub revoked the grant. A connection of the same user written before the park is
// still ended with its reader proofs, so the replay did apply the revocation.
//
// Fails where a replayed revocation ends each connection of its user whatever the time the
// connection was written, and where it deletes the reader proofs of a connection it leaves.
func TestAParkedRevocationReplayedAfterTheUserLinkedAgainLeavesTheNewLink(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	revocation := parkARevocationThenLinkAgain(t, ctx, pool, "revoked-before-the-link")
	if _, err := NewReconcile(pool, nil, events.NewBroker(), NewAttributor()).replayOwedDeliveries(ctx, nil, time.Now(), false, nil); err != nil {
		t.Fatalf("replay the owed envelopes: %v", err)
	}
	if owed := owedRows(t, ctx, pool, revocation.SourceEventID); owed != 0 {
		t.Fatalf("after the replay %d rows still owe the revocation, want none", owed)
	}
	requireOnlyTheLinkAfterTheParkStands(t, ctx, pool, "the replay")
}

// A parked revocation that the intake delivers again, as JetStream does when the acknowledgement
// of the delivery that parked it did not reach the server, is applied with the time of the park,
// as the reconcile's replay applies it: the link the user completed after the park stands with its
// proof, and the connection written before the park is ended with its proofs. The delivery is
// acknowledged, and the reconcile then finds the revocation applied and deletes its row.
//
// Fails at c18c605a, where a delivery of the intake applies a revocation with no cut-off whether or
// not a row owes it, and so ends the link completed after the park.
func TestAParkedRevocationTheIntakeDeliversAgainAfterTheUserLinkedAgainLeavesTheNewLink(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	revocation := parkARevocationThenLinkAgain(t, ctx, pool, "revoked-and-delivered-again")
	client := intakeTestClient(t)
	startIntake(t, newIntake(tuningFor(t), client, pool, deliveryTestLeases(t, pool), noGitHubRequests(t), events.NewBroker(),
		loadedSettingsCache(t, ctx, pool), NewAttributor()))
	awaitBoundDurable(t, client)
	before := deliveryConsumerInfo(t, client).Delivered.Consumer
	if err := client.Publish(*revocation); err != nil {
		t.Fatal(err)
	}
	awaitAcknowledged(t, client)
	if delivered := deliveryConsumerInfo(t, client).Delivered.Consumer - before; delivered != 1 {
		t.Fatalf("the durable delivered the revocation %d times up to its acknowledgement, want 1: its first delivery applies it", delivered)
	}
	requireOnlyTheLinkAfterTheParkStands(t, ctx, pool, "the delivery after the park")
	if owed := owedRows(t, ctx, pool, revocation.SourceEventID); owed != 1 {
		t.Fatalf("after the delivery %d rows owe the revocation, want the row of the park, which the reconcile deletes", owed)
	}
	if _, err := NewReconcile(pool, nil, events.NewBroker(), NewAttributor()).replayOwedDeliveries(ctx, nil, time.Now(), false, nil); err != nil {
		t.Fatalf("replay the owed envelopes: %v", err)
	}
	if owed := owedRows(t, ctx, pool, revocation.SourceEventID); owed != 0 {
		t.Fatalf("after the replay %d rows still owe the revocation, want none", owed)
	}
	requireOnlyTheLinkAfterTheParkStands(t, ctx, pool, "the replay after the delivery")
}

const revokedUser, revokedIssuer = 42, "https://issuer.example"

// parkARevocationThenLinkAgain parks a revocation of the grant of a GitHub user with two
// connections written a minute before, "links-again" and "does-not-link-again". Then the user
// completes a new link of "links-again", and each connection gets a reader proof.
func parkARevocationThenLinkAgain(t *testing.T, ctx context.Context, pool *store.Pool, delivery string) *contracts.Envelope {
	t.Helper()
	if _, err := pool.Exec(ctx, `insert into github_connections (issuer, subject, state, github_user_id, github_login, access_token, updated_at)
		values ($1, 'links-again', 'connected', $2, 'octocat', 'gh1:linked-before', clock_timestamp() - interval '1 minute'),
		($1, 'does-not-link-again', 'connected', $2, 'octocat', 'gh1:linked-before', clock_timestamp() - interval '1 minute')`, revokedIssuer, revokedUser); err != nil {
		t.Fatal(err)
	}
	revocation := githubAuthorityEnvelope(t, "github_app_authorization", delivery, map[string]any{
		"action": "revoked", "sender": map[string]any{"id": float64(revokedUser), "login": "octocat", "type": "User"}})
	parkAuthorityEnvelope(t, ctx, pool, revocation)

	connections := store.NewGitHubConnections(pool, auth.SingleSigningKey("signing-key"))
	again := auth.Principal{Issuer: revokedIssuer, Subject: "links-again"}
	const nonce, person = "the-link-after-the-revocation", "octocat@example.com"
	if err := connections.StartLink(ctx, nonce, person, again, time.Hour); err != nil {
		t.Fatalf("start the link: %v", err)
	}
	claim, err := connections.ClaimLink(ctx, nonce, person, again, time.Hour)
	if err != nil {
		t.Fatalf("claim the link: %v", err)
	}
	if err := connections.CompleteLink(ctx, claim, githuboauth.User{ID: revokedUser, Login: "octocat"},
		githuboauth.Tokens{AccessToken: "relinked_access_not_a_secret"}, nil); err != nil {
		t.Fatalf("complete the link: %v", err)
	}
	if _, err := pool.Exec(ctx, `insert into github_reader_proofs
		(issuer, subject, github_user_id, connection_generation, token_generation, repository, repository_generation, granted, validated_at)
		select issuer, subject, github_user_id, connection_generation, token_generation, 'acme/widgets', 0, true, clock_timestamp()
		from github_connections`); err != nil {
		t.Fatal(err)
	}
	return revocation
}

// requireOnlyTheLinkAfterTheParkStands fails the test unless, after applied, the connection
// written before the park of parkARevocationThenLinkAgain is ended with no token and no proof, and
// the one linked again after the park is connected with its token and its proof.
func requireOnlyTheLinkAfterTheParkStands(t *testing.T, ctx context.Context, pool *store.Pool, applied string) {
	t.Helper()
	connection := func(subject string) (state string, token bool, proofs int) {
		t.Helper()
		if err := pool.QueryRow(ctx, `select state, access_token is not null,
			(select count(*) from github_reader_proofs p where p.issuer = c.issuer and p.subject = c.subject)
			from github_connections c where issuer = $1 and subject = $2`, revokedIssuer, subject).Scan(&state, &token, &proofs); err != nil {
			t.Fatal(err)
		}
		return state, token, proofs
	}
	if state, token, proofs := connection("does-not-link-again"); state != "reconnect_required" || token || proofs != 0 {
		t.Fatalf("after %s the connection written before the park is %s, holds a token %t and %d reader proofs, want reconnect_required with no token and no proof: the revocation was not applied",
			applied, state, token, proofs)
	}
	if state, token, proofs := connection("links-again"); state != "connected" || !token || proofs != 1 {
		t.Fatalf("after %s the connection linked again after the park is %s, holds a token %t and %d reader proofs, want connected with its token and its proof: the revocation ended a newer grant",
			applied, state, token, proofs)
	}
}

// A revocation the intake delivers, not one the reconcile replays, ends each connection of its
// user that is not unlinked and deletes the user's reader proofs, also those of a connection
// linked after the listener received the revocation. Only an envelope a row of a park owes
// leaves a connection, one linked after the park. The connection is written through the link
// completion (CompleteLink), so its link time is the time of the link, an hour after the
// envelope's IssuedAt.
//
// Fails at e2d631e0, where a revocation the intake delivers leaves each connection written after
// the envelope's IssuedAt, with its proofs, and where a revocation the intake delivers ends only
// the connections linked by the time the listener received it.
func TestARevocationTheIntakeDeliversEndsAConnectionWrittenAfterItWasReceived(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const user, issuer, subject = 42, "https://issuer.example", "octocat"
	revocation := githubAuthorityEnvelope(t, "github_app_authorization", "revoked-live", map[string]any{
		"action": "revoked", "sender": map[string]any{"id": float64(user), "login": "octocat", "type": "User"}})
	revocation.IssuedAt = time.Now().Add(-time.Hour).UnixMilli()
	connections := store.NewGitHubConnections(pool, auth.SingleSigningKey("signing-key"))
	linked := auth.Principal{Issuer: issuer, Subject: subject}
	const nonce, person = "the-link-after-the-receipt", "octocat@example.com"
	if err := connections.StartLink(ctx, nonce, person, linked, time.Hour); err != nil {
		t.Fatalf("start the link: %v", err)
	}
	claim, err := connections.ClaimLink(ctx, nonce, person, linked, time.Hour)
	if err != nil {
		t.Fatalf("claim the link: %v", err)
	}
	if err := connections.CompleteLink(ctx, claim, githuboauth.User{ID: user, Login: "octocat"},
		githuboauth.Tokens{AccessToken: "linked_after_the_receipt_not_a_secret"}, nil); err != nil {
		t.Fatalf("complete the link: %v", err)
	}
	if _, err := pool.Exec(ctx, `insert into github_reader_proofs
		(issuer, subject, github_user_id, connection_generation, token_generation, repository, repository_generation, granted, validated_at)
		select issuer, subject, github_user_id, connection_generation, token_generation, 'acme/widgets', 0, true, clock_timestamp()
		from github_connections`); err != nil {
		t.Fatal(err)
	}
	connection := func() (state string, token bool, proofs int) {
		t.Helper()
		if err := pool.QueryRow(ctx, `select state, access_token is not null,
			(select count(*) from github_reader_proofs p where p.issuer = c.issuer and p.subject = c.subject)
			from github_connections c where issuer = $1 and subject = $2`, issuer, subject).Scan(&state, &token, &proofs); err != nil {
			t.Fatal(err)
		}
		return state, token, proofs
	}
	if state, token, proofs := connection(); state != "connected" || !token || proofs != 1 {
		t.Fatalf("control: the link completed after the receipt is %s, holds a token %t and %d reader proofs, want connected with its token and its proof",
			state, token, proofs)
	}
	in := &Intake{pool: pool, events: events.NewBroker(), attributor: NewAttributor(), heldDurable: heldDurable{tuning: tuningFor(t)}}
	if handled, err := in.route(ctx, nil, revocation); handled || err != nil {
		t.Fatalf("route the revocation: handled=%t error=%v", handled, err)
	}
	if state, token, proofs := connection(); state != "reconnect_required" || token || proofs != 0 {
		t.Fatalf("the connection written after the revocation was received is %s, holds a token %t and %d reader proofs, want reconnect_required with no token and no proof",
			state, token, proofs)
	}
}

// A first delivery of a revocation while delivery_owed_envelopes cannot be read, and every table
// the revocation writes can, is applied on that delivery as one no row owes is: each connection of
// its user is ended with no token, its reader proofs are deleted, and the delivery is
// acknowledged. The failed read is logged at WARN. The read only says whether to spare a link
// completed after a park; a revocation it held back would leave a revoked user connected.
//
// Fails at eeaa7c3a, where a failed read of the row hands the revocation back without applying it:
// the connection stays connected with its token and its proof, and the durable delivers the
// revocation again.
func TestARevocationTheIntakeDeliversWhileItsOwedRowCannotBeReadIsAppliedAndAcknowledgedOnItsFirstDelivery(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const user, issuer, subject = 42, "https://issuer.example", "octocat"
	if _, err := pool.Exec(ctx, `insert into github_connections (issuer, subject, state, github_user_id, github_login, access_token, updated_at)
		values ($1, $2, 'connected', $3, 'octocat', 'gh1:linked-before-the-revocation', clock_timestamp())`, issuer, subject, user); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into github_reader_proofs
		(issuer, subject, github_user_id, connection_generation, token_generation, repository, repository_generation, granted, validated_at)
		select issuer, subject, github_user_id, connection_generation, token_generation, 'acme/widgets', 0, true, clock_timestamp()
		from github_connections`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `alter table delivery_owed_envelopes rename to delivery_owed_envelopes_away`); err != nil {
		t.Fatal(err)
	}
	logs := captureIntakeLogs(t)
	redeliverHeadWritesSoon(t)
	client := intakeTestClient(t)
	startIntake(t, newIntake(tuningFor(t), client, pool, deliveryTestLeases(t, pool), noGitHubRequests(t), events.NewBroker(),
		loadedSettingsCache(t, ctx, pool), NewAttributor()))
	awaitBoundDurable(t, client)
	before := deliveryConsumerInfo(t, client).Delivered.Consumer
	revocation := githubAuthorityEnvelope(t, "github_app_authorization", "revoked-while-the-owed-table-is-away", map[string]any{
		"action": "revoked", "sender": map[string]any{"id": float64(user), "login": "octocat", "type": "User"}})
	if err := client.Publish(*revocation); err != nil {
		t.Fatal(err)
	}
	last := streamLastSeq(t, client)
	info := deliveryConsumerInfo(t, client)
	waitFor(t, func() bool {
		info = deliveryConsumerInfo(t, client)
		return info.Delivered.Consumer > before+1 || (info.AckFloor.Stream >= last && info.NumAckPending == 0)
	}, func() string {
		return fmt.Sprintf("the durable neither acknowledged the revocation nor delivered it again: %+v", info)
	})
	if delivered := info.Delivered.Consumer - before; delivered != 1 || info.AckFloor.Stream < last {
		t.Fatalf("the durable delivered the revocation %d times and acknowledged through %d, want 1 delivery acknowledged through %d: a failed read of delivery_owed_envelopes handed it back",
			delivered, info.AckFloor.Stream, last)
	}
	var state string
	var token bool
	var proofs int
	if err := pool.QueryRow(ctx, `select state, access_token is not null,
		(select count(*) from github_reader_proofs p where p.issuer = c.issuer and p.subject = c.subject)
		from github_connections c where issuer = $1 and subject = $2`, issuer, subject).Scan(&state, &token, &proofs); err != nil {
		t.Fatal(err)
	}
	if state != "reconnect_required" || token || proofs != 0 {
		t.Fatalf("after the revocation's first delivery the connection is %s, holds a token %t and %d reader proofs, want reconnect_required with no token and no proof",
			state, token, proofs)
	}
	var warned []map[string]any
	for _, record := range logs() {
		if record["msg"] == "dispatch delivery: could not read whether a GitHub authority delivery was parked; applying it with no time of a park" &&
			record["delivery_guid"] == revocation.SourceEventID {
			warned = append(warned, record)
		}
	}
	if len(warned) != 1 || warned[0]["level"] != "WARN" || warned[0]["error"] == nil {
		t.Fatalf("logged %v for the failed read of the revocation's row, want one WARN line with the error", warned)
	}
}

// A first delivery of a revocation past the park age, while another session holds
// delivery_owed_envelopes locked through the delivery and every table the revocation writes can be
// written, is applied and acknowledged on that delivery: the read of the owed row gives up within
// its own bound, is logged at WARN, and the revocation is applied with what is left of the half
// budget a delivery past the park age gives it. Each connection of its user is ended with no token,
// its reader proofs are deleted, and no row is parked. The budget is shortened to 10 s, so the half
// budget is 5 s, and the park age to a nanosecond, so the first delivery is past it.
//
// Fails at ce210272, where the read of the owed row runs on the transaction's context with no
// bound of its own: it waits behind the lock for the whole half budget, so the authority
// transaction cannot begin on the expired context, and the park, written on what is left of the
// delivery's budget, waits behind the same lock until that ends too. The revocation is handed back
// and delivered again, and the connection stays connected.
func TestARevocationTheIntakeDeliversPastTheParkAgeWhileAnotherSessionLocksTheOwedTableIsAppliedAndAcknowledgedOnThatDelivery(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const user, issuer, subject = 42, "https://issuer.example", "octocat"
	if _, err := pool.Exec(ctx, `insert into github_connections (issuer, subject, state, github_user_id, github_login, access_token, updated_at)
		values ($1, $2, 'connected', $3, 'octocat', 'gh1:linked-before-the-revocation', clock_timestamp())`, issuer, subject, user); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into github_reader_proofs
		(issuer, subject, github_user_id, connection_generation, token_generation, repository, repository_generation, granted, validated_at)
		select issuer, subject, github_user_id, connection_generation, token_generation, 'acme/widgets', 0, true, clock_timestamp()
		from github_connections`); err != nil {
		t.Fatal(err)
	}
	logs := captureIntakeLogs(t)
	tuningFor(t).envelopeParkAge = time.Nanosecond
	redeliverHeadWritesSoon(t)
	tuningFor(t).messageTimeout = 10 * time.Second
	client := intakeTestClient(t)
	startIntake(t, newIntake(tuningFor(t), client, pool, deliveryTestLeases(t, pool), noGitHubRequests(t), events.NewBroker(),
		loadedSettingsCache(t, ctx, pool), NewAttributor()))
	awaitBoundDurable(t, client)
	before := deliveryConsumerInfo(t, client).Delivered.Consumer

	locker, lockerPID := oneConnectionPool(t, pool)
	locking, err := locker.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = locking.Rollback(context.Background()) })
	if _, err := locking.Exec(ctx, `lock table delivery_owed_envelopes in access exclusive mode`); err != nil {
		t.Fatalf("lock delivery_owed_envelopes: %v", err)
	}
	revocation := githubAuthorityEnvelope(t, "github_app_authorization", "revoked-while-the-owed-table-is-locked", map[string]any{
		"action": "revoked", "sender": map[string]any{"id": float64(user), "login": "octocat", "type": "User"}})
	if err := client.Publish(*revocation); err != nil {
		t.Fatal(err)
	}
	last := streamLastSeq(t, client)
	info := deliveryConsumerInfo(t, client)
	waitFor(t, func() bool {
		info = deliveryConsumerInfo(t, client)
		return info.Delivered.Consumer > before+1 || (info.AckFloor.Stream >= last && info.NumAckPending == 0)
	}, func() string {
		return fmt.Sprintf("the durable neither acknowledged the revocation nor delivered it again: %+v", info)
	})
	var locked bool
	if err := pool.QueryRow(ctx, `select exists (select 1 from pg_locks where relation = 'delivery_owed_envelopes'::regclass
		and mode = 'AccessExclusiveLock' and granted and pid = $1)`, lockerPID).Scan(&locked); err != nil || !locked {
		t.Fatalf("control: the other session holds its lock of delivery_owed_envelopes after the delivery: %t (%v), want true", locked, err)
	}
	if delivered := info.Delivered.Consumer - before; delivered != 1 || info.AckFloor.Stream < last {
		t.Fatalf("the durable delivered the revocation %d times and acknowledged through %d, want 1 delivery acknowledged through %d: a read of delivery_owed_envelopes that waited on its lock spent the delivery's budget",
			delivered, info.AckFloor.Stream, last)
	}
	var state string
	var token bool
	var proofs int
	if err := pool.QueryRow(ctx, `select state, access_token is not null,
		(select count(*) from github_reader_proofs p where p.issuer = c.issuer and p.subject = c.subject)
		from github_connections c where issuer = $1 and subject = $2`, issuer, subject).Scan(&state, &token, &proofs); err != nil {
		t.Fatal(err)
	}
	if state != "reconnect_required" || token || proofs != 0 {
		t.Fatalf("after the revocation's first delivery the connection is %s, holds a token %t and %d reader proofs, want reconnect_required with no token and no proof",
			state, token, proofs)
	}
	var warned []map[string]any
	for _, record := range logs() {
		if record["msg"] == "dispatch delivery: could not read whether a GitHub authority delivery was parked; applying it with no time of a park" &&
			record["delivery_guid"] == revocation.SourceEventID {
			warned = append(warned, record)
		}
	}
	if len(warned) != 1 || warned[0]["level"] != "WARN" || warned[0]["error"] == nil {
		t.Fatalf("logged %v for the read of the revocation's row that waited on the lock, want one WARN line with the error", warned)
	}
	if err := locking.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if owed := owedRows(t, ctx, pool, revocation.SourceEventID); owed != 0 {
		t.Fatalf("the revocation applied on its delivery left %d rows in delivery_owed_envelopes, want none", owed)
	}
}

// A GitHub authority event whose transaction fails is parked and acknowledged on its first delivery
// past the park age, with the owed table there from the start, and is not delivered again: each
// delivery before it hands the envelope back. The age passes the park age when the test moves the
// intake's clock (shiftIntakeClock), once the envelope has been handed back.
//
// Fails where the park comes on a delivery after the first one past the park age, or before the
// park age, and where the delivery that writes the envelope's row hands the envelope back for a
// later delivery to acknowledge.
func TestAGitHubAuthorityEventIsParkedAndAcknowledgedOnTheFirstDeliveryPastTheParkAge(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedAuthorityGeneration(t, ctx, pool)
	if _, err := pool.Exec(ctx, `alter table github_repository_generations rename to github_generations_away`); err != nil {
		t.Fatal(err)
	}
	logs := captureIntakeLogs(t)
	const parkAge = time.Hour
	tuningFor(t).envelopeParkAge = parkAge
	shift, _ := shiftIntakeClock(t)
	redeliverHeadWritesSoon(t)
	ackWaitPastTheRun(t)
	client := intakeTestClient(t)
	startIntake(t, newIntake(tuningFor(t), client, pool, deliveryTestLeases(t, pool), noGitHubRequests(t), events.NewBroker(),
		loadedSettingsCache(t, ctx, pool), NewAttributor()))
	awaitBoundDurable(t, client)
	before := deliveryConsumerInfo(t, client).Delivered.Consumer
	envelope := authorityTestEnvelope(t, "parked-past-the-park-age", "privatized")
	if err := client.Publish(*envelope); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return len(authorityRecords(logs(), envelope.SourceEventID, authorityHandedBack)) >= 1 },
		func() string { return fmt.Sprintf("the envelope was never handed back below the park age: %v", logs()) })
	if owed := owedRows(t, ctx, pool, envelope.SourceEventID); owed != 0 {
		t.Fatalf("the envelope was parked below the park age %s: %d rows owe it", parkAge, owed)
	}
	shift(parkAge)
	awaitAcknowledged(t, client)
	delivered := deliveryConsumerInfo(t, client).Delivered.Consumer - before
	handedBack := authorityRecords(logs(), envelope.SourceEventID, authorityHandedBack)
	if len(handedBack) == 0 || delivered != uint64(len(handedBack))+1 {
		t.Fatalf("the durable delivered the envelope %d times up to its acknowledgement and it was handed back %d times, want at least one hand-back and one delivery more, the one that parks it: %v",
			delivered, len(handedBack), logs())
	}
	parked := authorityRecords(logs(), envelope.SourceEventID, authorityParked)
	again := authorityRecords(logs(), envelope.SourceEventID, "dispatch delivery: a GitHub authority delivery was parked before; acknowledging it again")
	if len(parked) != 1 || len(again) != 0 {
		t.Fatalf("logged %d parks and %d acknowledgements of an envelope parked before, want 1 and 0: %v", len(parked), len(again), logs())
	}
	if deliveries, _ := parked[0]["deliveries"].(float64); deliveries != float64(delivered) {
		t.Fatalf("the park = %v, want it at delivery %d, the last", parked[0], delivered)
	}
	if age := loggedAge(t, parked[0]); age < parkAge {
		t.Fatalf("the envelope was parked at an age of %s, want at least the park age %s", age, parkAge)
	}
	if owed := owedRows(t, ctx, pool, envelope.SourceEventID); owed != 1 {
		t.Fatalf("%d rows owe the envelope, want the one the park wrote", owed)
	}
}

// A GitHub authority delivery whose envelope a delivery before already parked (its acknowledgement
// did not reach the server) is acknowledged again, and the park is neither logged at ERROR nor
// counted a second time.
//
// Fails where a park past the park age is counted whether or not it wrote the envelope's row.
func TestAGitHubAuthorityDeliveryParkedBeforeIsAcknowledgedAndNotCountedAgain(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedAuthorityGeneration(t, ctx, pool)
	if _, err := pool.Exec(ctx, `alter table github_repository_generations rename to github_generations_away`); err != nil {
		t.Fatal(err)
	}
	envelope := authorityTestEnvelope(t, "parked-before", "privatized")
	parkAuthorityEnvelope(t, ctx, pool, envelope)
	logs := captureIntakeLogs(t)
	tuningFor(t).envelopeParkAge = time.Nanosecond
	redeliverHeadWritesSoon(t)
	ackWaitPastTheRun(t)
	registry := metrics.New()
	WithMetrics(registry)(tuningFor(t))
	client := intakeTestClient(t)
	startIntake(t, newIntake(tuningFor(t), client, pool, deliveryTestLeases(t, pool), noGitHubRequests(t), events.NewBroker(),
		loadedSettingsCache(t, ctx, pool), NewAttributor()))
	awaitBoundDurable(t, client)
	if err := client.Publish(*envelope); err != nil {
		t.Fatal(err)
	}
	awaitAcknowledged(t, client)

	var again, parked int
	for _, record := range logs() {
		if record["delivery_guid"] != envelope.SourceEventID {
			continue
		}
		switch record["msg"] {
		case "dispatch delivery: a GitHub authority delivery was parked before; acknowledging it again":
			again++
		case "dispatch delivery: a GitHub authority delivery was parked past the cap":
			parked++
		}
	}
	if again != 1 || parked != 0 {
		t.Fatalf("logged %d acknowledgements of an envelope parked before and %d parks at ERROR, want 1 and 0: %v", again, parked, logs())
	}
	if got := registryValue(registry, "dispatch_delivery_envelopes_parked_total", `kind="repository"`); got != "" {
		t.Fatalf("the parked counter of kind repository reads %q, want no count: a delivery before wrote the envelope's row:\n%s",
			got, registry.Text("dispatch_delivery_envelopes_parked_total"))
	}
	if owed := owedRows(t, ctx, pool, envelope.SourceEventID); owed != 1 {
		t.Fatalf("%d rows owe the envelope, want the one written before", owed)
	}
}

func registryValue(registry *metrics.Registry, name string, labels ...string) string {
	for _, line := range strings.Split(string(registry.Text(name)), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 || !strings.HasPrefix(fields[0], name) {
			continue
		}
		matches := true
		for _, label := range labels {
			matches = matches && strings.Contains(fields[0], label)
		}
		if matches {
			return fields[1]
		}
	}
	return ""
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
	}
}
