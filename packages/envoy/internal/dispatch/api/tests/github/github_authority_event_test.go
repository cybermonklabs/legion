//go:build testhooks

package github_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	wireevents "github.com/sjawhar/envoy/dispatchwire/events"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githuboauth"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func endSnippetAuthority(t *testing.T, rig *snippetAuthorityRig, change store.GitHubAuthorityChange, browser bool) {
	t.Helper()
	tx, err := rig.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if _, err := store.EndGitHubAuthority(t.Context(), tx, change); err != nil {
		t.Fatal(err)
	}
	if browser {
		_, err := events.NewBroker().Append(t.Context(), tx, model.Event{Type: wireevents.GitHubRepositoryInvalidatedEvent,
			Actor:   model.Actor{Kind: "system", ID: "github-events"},
			Payload: wireevents.GitHubRepositoryInvalidatedEventPayload{RepositoryIDs: []string{"3130"}}})
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func startSnippetAuthorityListener(t *testing.T, rig *snippetAuthorityRig, served *api.ServerForTest) (disconnect func(), reconnect func()) {
	compared := make(chan struct{}, 16)
	(*core.GitHubSnippetFilesComparedForTest(api.ServerGithubSnippetsForTest(served))) = func() {
		select {
		case compared <- struct{}{}:
		default:
		}
	}
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	connected := make(chan struct{}, 8)
	disconnected := make(chan struct{}, 8)
	gate := make(chan struct{})
	var once sync.Once
	var pid uint32
	attempt := 0
	hub := &pglisten.Hub{Owner: "GitHub authority event test", Dial: func(ctx context.Context) (*pgx.Conn, error) {
		attempt++
		if attempt > 1 {
			select {
			case <-gate:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		conn, err := rig.database.Pool.Listener(ctx)
		if err == nil {
			pid = conn.PgConn().PID()
		}
		return conn, err
	}}
	wake := hub.Wake(store.GitHubAuthorityChannel)
	hub.OnConnected(func() { connected <- struct{}{} })
	hub.OnDisconnected(func() { disconnected <- struct{}{} })
	hubDone, loopDone := make(chan struct{}), make(chan struct{})
	go func() { defer close(hubDone); hub.Run(ctx) }()
	go func() { defer close(loopDone); api.ServerRunGitHubSnippetEvictionsForTest(served, ctx, wake) }()
	testcleanup.Add(t, func() {
		cancel()
		testwait.Receive(t, "authority listener stopped", hubDone)
		testwait.Receive(t, "authority eviction loop stopped", loopDone)
	})
	testwait.Receive(t, "authority listener connected", connected)
	testwait.Receive(t, "initial generation comparison finished", compared)
	firstPID := pid
	return func() {
			if _, err := rig.database.Pool.Exec(t.Context(), `select pg_terminate_backend($1)`, firstPID); err != nil {
				t.Fatal(err)
			}
			testwait.Receive(t, "authority listener disconnected", disconnected)
		}, func() {
			once.Do(func() { close(gate) })
			testwait.Receive(t, "authority listener reconnected", connected)
		}
}

func warmSnippetAuthority(t *testing.T, rig *snippetAuthorityRig) {
	t.Helper()
	apitest.SeedExec(t, rig.database, "unrelated repository generation", `insert into github_repository_generations
		(repository,repository_id,generation) values ('acme/untouched',44,9)`)
	for process, served := range rig.servers {
		answer, _ := snippetAnswer(t, rig.response(t, process, "alice", "main", "main.go"))
		requireLines(t, answer, snippetBranchHead, 10, 12)
		cache := &(*api.ServerGithubSnippetsForTest(served))
		core.GitHubSnippetFilesMuForTest(cache).Lock()
		core.GitHubSnippetFilesFilesForTest(cache).Put("acme/untouched@commit:main.go", "unrelated bytes")
		core.GitHubSnippetFilesUndrawableForTest(cache).Put(snippetRepository+"@commit:missing.go", "")
		core.GitHubSnippetFilesGenerationsForTest(cache)["acme/untouched"] = 9
		core.GitHubSnippetFilesMuForTest(cache).Unlock()
	}
}

func awaitSnippetEviction(t *testing.T, served *api.ServerForTest) {
	t.Helper()
	testwait.Until(t, "targeted hot snippet eviction", func() (string, bool) {
		cache := &(*api.ServerGithubSnippetsForTest(served))
		core.GitHubSnippetFilesMuForTest(cache).Lock()
		defer core.GitHubSnippetFilesMuForTest(cache).Unlock()
		_, file := core.GitHubSnippetFilesFilesForTest(cache).Get(snippetRepository + "@" + snippetBranchHead + ":main.go")
		_, negative := core.GitHubSnippetFilesUndrawableForTest(cache).Get(snippetRepository + "@commit:missing.go")
		_, branch := core.GitHubSnippetFilesBranchesForTest(cache)[snippetRepository+"@main/main.go"]
		_, generation := core.GitHubSnippetFilesGenerationsForTest(cache)[snippetRepository]
		_, untouched := core.GitHubSnippetFilesFilesForTest(cache).Get("acme/untouched@commit:main.go")
		if !untouched || core.GitHubSnippetFilesGenerationsForTest(cache)["acme/untouched"] != 9 {
			t.Fatal("targeted invalidation removed an unrelated repository")
		}
		return fmt.Sprintf("file=%t negative=%t branch=%t generation=%t", file, negative, branch, generation), !file && !negative && !branch && !generation
	})
}

func TestGitHubAuthorityEventHintEvictsBothProcessesAndReachesBrowserRelay(t *testing.T) {
	t.Parallel()
	rig := newSnippetAuthorityRig(t, "PUBLIC")
	warmSnippetAuthority(t, rig)
	for _, served := range rig.servers {
		startSnippetAuthorityListener(t, rig, served)
	}
	subscription, err := core.EventStreamRelaySubscribeForTest((*api.ServerEventRelayForTest(rig.servers[1])), testwait.Context(t), 16)
	if err != nil {
		t.Fatal(err)
	}
	defer core.RelaySubscriptionCancelForTest(&subscription)()
	endSnippetAuthority(t, rig, store.GitHubAuthorityChange{RepositoryIDs: []int64{3130}}, true)
	for _, served := range rig.servers {
		awaitSnippetEviction(t, served)
	}
	for {
		notice := testwait.Receive(t, "browser relay repository invalidation", core.RelaySubscriptionEventsForTest(&subscription))
		if notice.Event.Type != wireevents.GitHubRepositoryInvalidatedEvent {
			continue
		}
		raw, err := json.Marshal(notice.Event.Payload)
		if err != nil {
			t.Fatal(err)
		}
		var payload wireevents.GitHubRepositoryInvalidatedEventPayload
		if err := json.Unmarshal(raw, &payload); err != nil || len(payload.RepositoryIDs) != 1 || payload.RepositoryIDs[0] != "3130" || notice.Event.Notify {
			t.Fatalf("relay payload=%s notify=%t error=%v", raw, notice.Event.Notify, err)
		}
		break
	}
}

func TestGitHubAuthorityEventMissedHintUsesDurableStateAndReconnectCatchup(t *testing.T) {
	t.Parallel()
	rig := newSnippetAuthorityRig(t, "PUBLIC")
	warmSnippetAuthority(t, rig)
	var reconnects []func()
	for _, served := range rig.servers {
		disconnect, reconnect := startSnippetAuthorityListener(t, rig, served)
		disconnect()
		reconnects = append(reconnects, reconnect)
	}
	rig.github.mu.Lock()
	rig.github.visibility = "PRIVATE"
	rig.github.mu.Unlock()
	endSnippetAuthority(t, rig, store.GitHubAuthorityChange{RepositoryIDs: []int64{3130}}, false)
	for process := range rig.servers {
		answer, body := snippetAnswer(t, rig.response(t, process, "alice", snippetBranchHead, "main.go"))
		requireNoSnippet(t, "durable invalidation with no notification listener", answer, body)
	}
	for _, reconnect := range reconnects {
		reconnect()
	}
	for _, served := range rig.servers {
		awaitSnippetEviction(t, served)
	}
}

func TestGitHubAuthorityEventHeldPublicAnswerCannotRestoreAuthority(t *testing.T) {
	t.Parallel()
	rig := newSnippetAuthorityRig(t, "PUBLIC")
	arrived, release := rig.github.Hold("*")
	defer release()
	responses := make(chan *httptest.ResponseRecorder, 1)
	request := apitest.NewDispatchRequest(t, http.MethodGet, snippetTarget(snippetRepository, snippetCommit, "main.go", 10, 12), nil, "alice")
	go func() {
		response := httptest.NewRecorder()
		rig.handlers[0].ServeHTTP(response, request)
		responses <- response
	}()
	testwait.Receive(t, "held PUBLIC provider answer", arrived)
	rig.github.mu.Lock()
	rig.github.visibility = "PRIVATE"
	rig.github.mu.Unlock()
	endSnippetAuthority(t, rig, store.GitHubAuthorityChange{RepositoryIDs: []int64{3130}}, false)
	release()
	answer, body := snippetAnswer(t, testwait.Receive(t, "held answer after event", responses))
	requireNoSnippet(t, "held PUBLIC answer invalidated by numeric repository id", answer, body)
	for process := range rig.servers {
		answer, body := snippetAnswer(t, rig.response(t, process, "alice", snippetCommit, "main.go"))
		requireNoSnippet(t, "source retained after the event", answer, body)
	}
}

func startSnippetRevocationIntake(t *testing.T, rig *snippetAuthorityRig, options ...delivery.IntakeOption) (*bus.Client, func()) {
	t.Helper()
	_, url := testnats.Start(t)
	publisher, err := bus.ConnectOwningStream([]string{url}, bus.WithName("snippet-revocation-publisher"))
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, publisher.Close)
	callers, err := rig.database.Pool.Leases()
	if err != nil {
		t.Fatal(err)
	}
	leases, err := delivery.ReserveIntakeLeases(callers)
	if err != nil {
		t.Fatal(err)
	}
	deps := api.ServerDepsForTest(rig.servers[0])
	ctx, cancel := context.WithCancel(t.Context())
	options = append(options, delivery.WithIntakeLimits(delivery.IntakeLimits{HeadWriteRedeliverAfter: 100 * time.Millisecond}))
	stop, err := delivery.StartIntakes(ctx, delivery.IntakeDeps{
		Connect: func(name string) (*bus.Client, error) { return bus.Connect([]string{url}, bus.WithName(name)) },
		Pool:    rig.database.Pool, Leases: leases, GitHub: deps.GitHub, Broker: deps.Events, Attributor: deps.Attributor,
	}, options...)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	stopIntake := sync.OnceFunc(func() {
		cancel()
		stop()
	})
	testcleanup.Add(t, stopIntake)
	testwait.Eventually(t, "the GitHub delivery intake to bind", func() bool {
		info, err := publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
		return err == nil && info.PushBound
	})
	return publisher, stopIntake
}

func snippetRevocationEnvelope(t *testing.T) contracts.Envelope {
	t.Helper()
	envelopes := contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{
		Event: "github_app_authorization", Delivery: "snippet-revocation", EventID: "snippet-event", TraceID: "snippet-trace",
		Body: map[string]any{"action": "revoked", "sender": map[string]any{"id": float64(10), "login": "alice", "type": "User"}},
	}, "@legion")
	if len(envelopes) != 1 {
		t.Fatalf("the revocation normalized to %d envelopes, want one", len(envelopes))
	}
	return envelopes[0]
}

func deliverSnippetRevocationDuringCutoffOutage(t *testing.T, rig *snippetAuthorityRig, envelope contracts.Envelope) (restore, awaitAck, expireDelivery func()) {
	t.Helper()
	publisher, stop := startSnippetRevocationIntake(t, rig)
	info, err := publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
	if err != nil {
		t.Fatal(err)
	}
	before := info.Delivered.Consumer
	apitest.SeedExec(t, rig.database, "isolate the owed table failure",
		`alter table delivery_owed_envelopes rename to delivery_owed_envelopes_unavailable`)
	item, err := publisher.PublishAckWithin(testwait.Context(t), envelope)
	if err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the intake to acknowledge the revocation or hand it back", func() bool {
		info, err := publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
		return err == nil && (info.AckFloor.Stream >= item.Sequence || info.Delivered.Consumer > before+1)
	})
	restore = func() {
		apitest.SeedExec(t, rig.database, "restore the owed table",
			`alter table delivery_owed_envelopes_unavailable rename to delivery_owed_envelopes`)
	}
	awaitAck = func() {
		testwait.Eventually(t, "the revocation to be acknowledged after the cutoff is readable", func() bool {
			info, err := publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
			return err == nil && info.AckFloor.Stream >= item.Sequence
		})
	}
	expireDelivery = func() {
		stop()
		if err := publisher.JS().DeleteMsg(bus.Stream, item.Sequence); err != nil {
			t.Fatalf("remove the raw delivery before recovery: %v", err)
		}
	}
	return restore, awaitAck, expireDelivery
}

func staleSnippetProof(t *testing.T, rig *snippetAuthorityRig, subject string) {
	t.Helper()
	tag, err := rig.database.Pool.Exec(t.Context(), `update github_reader_proofs
		set validated_at = clock_timestamp() - interval '2 hours' where subject = $1`, subject)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("age %s's single private proof: %d rows, error %v", subject, tag.RowsAffected(), err)
	}
}

func snippetUserGraphQL(rig *snippetAuthorityRig, subject string) int {
	rig.github.mu.Lock()
	defer rig.github.mu.Unlock()
	var total int
	for _, attempt := range rig.github.arrivals {
		if attempt.token == "ghu_"+subject {
			total++
		}
	}
	return total
}

func requireNoPrivateSnippetDuringCutoffOutage(t *testing.T, rig *snippetAuthorityRig, subject string) {
	t.Helper()
	before := snippetUserGraphQL(rig, subject)
	answer, body := snippetAnswer(t, rig.response(t, 1, subject, snippetCommit, "main.go"))
	if got := snippetUserGraphQL(rig, subject) - before; got != 0 {
		t.Errorf("the cached private snippet sent %d user-token GraphQL requests during the revocation cutoff outage, want zero", got)
	}
	requireNoSnippet(t, subject, answer, body)
}

func requireSnippetRevocationState(t *testing.T, rig *snippetAuthorityRig, subject, wantState string, wantToken bool, wantProofs int) {
	t.Helper()
	var state string
	var token bool
	var proofs int
	if err := rig.database.Pool.QueryRow(t.Context(), `select state, access_token is not null,
		(select count(*) from github_reader_proofs p where p.issuer = c.issuer and p.subject = c.subject)
		from github_connections c where c.subject = $1`, subject).Scan(&state, &token, &proofs); err != nil {
		t.Fatal(err)
	}
	if state != wantState || token != wantToken || proofs != wantProofs {
		t.Errorf("%s is %s with token=%t and %d proofs, want %s with token=%t and %d proofs", subject, state, token, proofs, wantState, wantToken, wantProofs)
	}
}

func TestPrivateSnippetSendsNoUserGraphQLDuringLiveRevocationCutoffOutage(t *testing.T) {
	t.Parallel()
	rig := newSnippetAuthorityRig(t, "PRIVATE")
	rig.Connect(t, "alice", 10)
	rig.Connect(t, "bob", 20)
	for _, subject := range []string{"alice", "bob"} {
		answer, _ := snippetAnswer(t, rig.response(t, 1, subject, snippetCommit, "main.go"))
		requireLines(t, answer, snippetCommit, 10, 12)
	}
	staleSnippetProof(t, rig, "alice")
	before := snippetUserGraphQL(rig, "alice")
	answer, _ := snippetAnswer(t, rig.response(t, 1, "alice", snippetCommit, "main.go"))
	requireLines(t, answer, snippetCommit, 10, 12)
	if got := snippetUserGraphQL(rig, "alice") - before; got != 1 {
		t.Fatalf("control: the cached private snippet with an expired proof sent %d user-token GraphQL requests, want one", got)
	}
	staleSnippetProof(t, rig, "alice")

	restore, acknowledged, _ := deliverSnippetRevocationDuringCutoffOutage(t, rig, snippetRevocationEnvelope(t))
	requireNoPrivateSnippetDuringCutoffOutage(t, rig, "alice")
	before = snippetUserGraphQL(rig, "bob")
	answer, _ = snippetAnswer(t, rig.response(t, 1, "bob", snippetCommit, "main.go"))
	requireLines(t, answer, snippetCommit, 10, 12)
	if got := snippetUserGraphQL(rig, "bob") - before; got != 0 {
		t.Errorf("the unrelated user's still-valid proof sent %d GraphQL requests, want zero", got)
	}
	restore()
	acknowledged()
	requireSnippetRevocationState(t, rig, "alice", "reconnect_required", false, 0)
}

func TestPrivateSnippetGatesAParkedRevocationWithoutEndingTheNewLink(t *testing.T) {
	t.Parallel()
	rig := newSnippetAuthorityRig(t, "PRIVATE")
	rig.Connect(t, "alice", 10)
	envelope := snippetRevocationEnvelope(t)
	if _, err := rig.database.Pool.Exec(t.Context(), `
		insert into delivery_owed_envelopes (delivery_guid, subject, payload, kind, action)
		values ($1, $2, $3, 'github_app_authorization', 'revoked')`, envelope.SourceEventID, envelope.Topic, envelope.Payload); err != nil {
		t.Fatal(err)
	}
	apitest.LinkGitHub(t, store.NewGitHubConnections(rig.database.Pool, apitest.TestSigningKey),
		"bob", auth.Principal{Issuer: "https://issuer.example", Subject: "bob"}, githuboauth.User{ID: 10, Login: "bob"},
		githuboauth.Tokens{AccessToken: "ghu_bob"})
	for _, subject := range []string{"alice", "bob"} {
		answer, _ := snippetAnswer(t, rig.response(t, 1, subject, snippetCommit, "main.go"))
		requireLines(t, answer, snippetCommit, 10, 12)
	}
	staleSnippetProof(t, rig, "bob")
	restore, acknowledged, _ := deliverSnippetRevocationDuringCutoffOutage(t, rig, envelope)
	requireSnippetRevocationState(t, rig, "bob", "connected", true, 1)
	requireNoPrivateSnippetDuringCutoffOutage(t, rig, "bob")
	restore()
	acknowledged()
	requireSnippetRevocationState(t, rig, "alice", "reconnect_required", false, 0)
	requireSnippetRevocationState(t, rig, "bob", "connected", true, 1)
	answer, _ := snippetAnswer(t, rig.response(t, 1, "bob", snippetCommit, "main.go"))
	requireLines(t, answer, snippetCommit, 10, 12)
}

func TestRevocationCutoffRecoversAfterItsRawDeliveryIsGone(t *testing.T) {
	t.Parallel()
	rig := newSnippetAuthorityRig(t, "PRIVATE")
	rig.Connect(t, "alice", 10)
	answer, _ := snippetAnswer(t, rig.response(t, 1, "alice", snippetCommit, "main.go"))
	requireLines(t, answer, snippetCommit, 10, 12)
	envelope := snippetRevocationEnvelope(t)
	restore, _, expire := deliverSnippetRevocationDuringCutoffOutage(t, rig, envelope)
	requireSnippetRevocationState(t, rig, "alice", "connected", true, 1)
	expire()
	restore()
	var parked bool
	if err := rig.database.Pool.QueryRow(t.Context(), `select exists (select from delivery_owed_envelopes where delivery_guid = $1)`,
		envelope.SourceEventID).Scan(&parked); err != nil || parked {
		t.Fatalf("control: raw delivery is gone and no owed envelope should exist, owed=%t error=%v", parked, err)
	}
	replaySnippetRevocation(t, rig)
	requireSnippetRevocationState(t, rig, "alice", "reconnect_required", false, 0)
	apitest.LinkGitHub(t, store.NewGitHubConnections(rig.database.Pool, apitest.TestSigningKey),
		"alice", auth.Principal{Issuer: "https://issuer.example", Subject: "alice"}, githuboauth.User{ID: 10, Login: "alice"},
		githuboauth.Tokens{AccessToken: "ghu_alice_new"})
	answer, _ = snippetAnswer(t, rig.response(t, 1, "alice", snippetCommit, "main.go"))
	requireLines(t, answer, snippetCommit, 10, 12)
}

func replaySnippetRevocation(t *testing.T, rig *snippetAuthorityRig) {
	t.Helper()

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	leases := storetest.Leases(t, rig.database.Pool)
	reconcile := delivery.NewReconcile(rig.database.Pool, nil, events.NewBroker(), delivery.NewAttributor()).FirstPassAtStart()
	go func() {
		defer close(done)
		reconcile.Run(ctx, leases)
	}()
	defer func() {
		cancel()
		testwait.Receive(t, "the authority replay to stop", done)
	}()
	testwait.Eventually(t, "the authority-only replay pass to complete", func() bool {
		var ran bool
		if err := rig.database.Pool.QueryRow(ctx, `select exists (select from duty_passes where lease = 'delivery-authority-replay')`).Scan(&ran); err != nil {
			t.Fatal(err)
		}
		return ran
	})
}

func parkSnippetRevocationAfterWriteFailure(t *testing.T, rig *snippetAuthorityRig) string {
	t.Helper()
	apitest.SeedExec(t, rig.database, "refuse the revocation update while the owed table is readable", `
		create function refuse_snippet_revocation() returns trigger language plpgsql as $$
		begin
			raise exception 'the fixture refuses the connection update';
		end $$;
		create trigger refuse_snippet_revocation before update on github_connections
			for each statement execute function refuse_snippet_revocation()`)

	envelope := snippetRevocationEnvelope(t)
	publisher, stop := startSnippetRevocationIntake(t, rig, delivery.WithTestAuthorityParkAge(time.Nanosecond))
	item, err := publisher.PublishAckWithin(testwait.Context(t), envelope)
	if err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the intake to acknowledge the revocation it parked", func() bool {
		info, err := publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
		return err == nil && info.AckFloor.Stream >= item.Sequence
	})
	var parked bool
	if err := rig.database.Pool.QueryRow(t.Context(), `select exists (select from delivery_owed_envelopes where delivery_guid = $1)`,
		envelope.SourceEventID).Scan(&parked); err != nil || !parked {
		t.Fatalf("control: the acknowledged delivery has an owed envelope=%t error=%v, want a committed park", parked, err)
	}
	defer apitest.SeedExec(t, rig.database, "restore the revocation update",
		`drop trigger refuse_snippet_revocation on github_connections`)
	stop()
	if err := publisher.JS().DeleteMsg(bus.Stream, item.Sequence); err != nil {
		t.Fatalf("remove the acknowledged delivery: %v", err)
	}
	return envelope.SourceEventID
}

func TestPrivateSnippetGatesAnAcknowledgedRevocationWhileTheOwedTableIsUnavailable(t *testing.T) {
	t.Parallel()
	rig := newSnippetAuthorityRig(t, "PRIVATE")
	rig.Connect(t, "alice", 10)
	answer, _ := snippetAnswer(t, rig.response(t, 1, "alice", snippetCommit, "main.go"))
	requireLines(t, answer, snippetCommit, 10, 12)
	staleSnippetProof(t, rig, "alice")
	guid := parkSnippetRevocationAfterWriteFailure(t, rig)
	requireSnippetRevocationState(t, rig, "alice", "connected", true, 1)
	apitest.SeedExec(t, rig.database, "make the owed table unreadable",
		`alter table delivery_owed_envelopes rename to delivery_owed_envelopes_unavailable`)

	before, totalBefore := snippetUserGraphQL(rig, "alice"), rig.github.totalRequests.Load()
	answer, body := snippetAnswer(t, rig.response(t, 1, "alice", snippetCommit, "main.go"))
	if got := snippetUserGraphQL(rig, "alice") - before; got != 0 {
		t.Errorf("the acknowledged parked revocation sent %d user-token GraphQL requests during the owed-table outage, want zero", got)
	}
	if got := rig.github.totalRequests.Load() - totalBefore; got != 0 {
		t.Errorf("the gated cached private snippet sent %d GitHub HTTP requests in total, want zero", got)
	}
	if answer.Snippet != nil {
		t.Errorf("the acknowledged parked revocation allowed private source: %s", body)
	}
	requireSnippetRevocationState(t, rig, "alice", "connected", true, 1)

	apitest.SeedExec(t, rig.database, "restore the owed table", `alter table delivery_owed_envelopes_unavailable rename to delivery_owed_envelopes`)
	restoredAt := time.Now()
	replaySnippetRevocation(t, rig)
	t.Logf("restoring the owed table through completion of the authority replay pass took %v", time.Since(restoredAt))
	requireSnippetRevocationState(t, rig, "alice", "reconnect_required", false, 0)
	var parked bool
	if err := rig.database.Pool.QueryRow(t.Context(), `select exists (select from delivery_owed_envelopes where delivery_guid = $1)`,
		guid).Scan(&parked); err != nil || parked {
		t.Fatalf("the recovered authority pass left an owed envelope=%t error=%v, want none", parked, err)
	}
}

func TestSnippetClaimRechecksPendingRevocationBeforeUsingTheUserToken(t *testing.T) {
	t.Parallel()
	rig := newSnippetAuthorityRig(t, "PRIVATE")
	rig.Connect(t, "alice", 10)
	answer, _ := snippetAnswer(t, rig.response(t, 1, "alice", snippetCommit, "main.go"))
	requireLines(t, answer, snippetCommit, 10, 12)

	ctx := t.Context()
	blocker, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = blocker.Rollback(context.Background()) }()
	const path = "waiting.go"
	claimKey := store.GitHubCacheKey("file " + snippetRepository + "@" + snippetCommit + ":" + path)
	if _, err := blocker.Exec(ctx, `insert into github_read_claims (read_key, repository, claimant, lease_until)
		values ($1, $2, gen_random_uuid(), clock_timestamp() + interval '1 minute')`, claimKey, snippetRepository); err != nil {
		t.Fatal(err)
	}
	var pid int32
	if err := blocker.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	before := snippetUserGraphQL(rig, "alice")
	responses := make(chan *httptest.ResponseRecorder, 1)
	go func() { responses <- rig.response(t, 1, "alice", snippetCommit, path) }()
	testwait.Eventually(t, "the request to block after choosing Alice's credential and before claiming the file read", func() bool {
		var blocked bool
		if err := rig.database.Pool.QueryRow(ctx, `select exists (
			select from pg_stat_activity where query like '%insert into github_read_claims%' and $1 = any(pg_blocking_pids(pid))
		)`, pid).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		return blocked
	})
	restore, acknowledged, _ := deliverSnippetRevocationDuringCutoffOutage(t, rig, snippetRevocationEnvelope(t))
	if err := blocker.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	response := testwait.Receive(t, "the request after its claim becomes available", responses)
	if got := snippetUserGraphQL(rig, "alice") - before; got != 0 {
		t.Errorf("the resumed claim sent %d user-token GraphQL requests after revocation, want zero", got)
	}
	answer, body := snippetAnswer(t, response)
	requireNoSnippet(t, "the claim resumed during the cutoff outage", answer, body)
	restore()
	acknowledged()
}

func TestPublicSnippetStillReadsDuringRevocationCutoffOutage(t *testing.T) {
	t.Parallel()
	rig := newSnippetAuthorityRig(t, "PUBLIC")
	rig.Connect(t, "alice", 10)
	answer, _ := snippetAnswer(t, rig.response(t, 1, "alice", snippetCommit, "main.go"))
	requireLines(t, answer, snippetCommit, 10, 12)

	restore, acknowledged, _ := deliverSnippetRevocationDuringCutoffOutage(t, rig, snippetRevocationEnvelope(t))
	before, user := rig.github.Count(), snippetUserGraphQL(rig, "alice")
	answer, _ = snippetAnswer(t, rig.response(t, 1, "alice", snippetCommit, "public.go"))
	requireLines(t, answer, snippetCommit, 10, 12)
	if total, user := rig.github.Count()-before, snippetUserGraphQL(rig, "alice")-user; total != 1 || user != 0 {
		t.Errorf("the uncached public file made %d GraphQL requests, %d with Alice's token, want one with the App token", total, user)
	}
	restore()
	acknowledged()
}

func TestPublicSnippetDefersColdAppReadForAParkedRevocation(t *testing.T) {
	t.Parallel()
	rig := newSnippetAuthorityRig(t, "PUBLIC")
	rig.Connect(t, "alice", 10)
	answer, _ := snippetAnswer(t, rig.response(t, 0, "alice", snippetCommit, "main.go"))
	requireLines(t, answer, snippetCommit, 10, 12)
	if lookups, mints := rig.github.installationLookups.Load(), rig.github.installationMints.Load(); lookups != 0 || mints != 0 {
		t.Fatalf("control: the linked read primed the App credential: %d lookups and %d mints", lookups, mints)
	}
	answer, _ = snippetAnswer(t, rig.response(t, 1, "bob", snippetCommit, "warm-app.go"))
	requireLines(t, answer, snippetCommit, 10, 12)

	parkSnippetRevocationAfterWriteFailure(t, rig)
	requireSnippetRevocationState(t, rig, "alice", "connected", true, 0)
	before := rig.github.totalRequests.Load()
	answer, body := snippetAnswer(t, rig.response(t, 0, "alice", snippetCommit, "cold.go"))
	if sent := rig.github.totalRequests.Load() - before; sent != 0 {
		t.Errorf("the cold App credential caused %d GitHub HTTP requests during the park, want zero", sent)
	}
	requireNoSnippet(t, "uncached public snippet with no cached App credential", answer, body)

	before = rig.github.totalRequests.Load()
	answer, _ = snippetAnswer(t, rig.response(t, 0, "alice", snippetCommit, "main.go"))
	requireLines(t, answer, snippetCommit, 10, 12)
	if sent := rig.github.totalRequests.Load() - before; sent != 0 {
		t.Errorf("the cached public snippet made %d GitHub HTTP requests, want zero", sent)
	}

	before, user := rig.github.totalRequests.Load(), snippetUserGraphQL(rig, "alice")
	answer, _ = snippetAnswer(t, rig.response(t, 1, "alice", snippetCommit, "warm.go"))
	requireLines(t, answer, snippetCommit, 10, 12)
	if sent, withUser := rig.github.totalRequests.Load()-before, snippetUserGraphQL(rig, "alice")-user; sent != 1 || withUser != 0 {
		t.Errorf("the cached App credential made %d GitHub HTTP requests, %d with Alice's token, want one App request", sent, withUser)
	}

	apitest.SeedExec(t, rig.database, "age the public visibility decision",
		`update github_repository_visibility set validated_at = now() - interval '25 hours'`)
	before = rig.github.totalRequests.Load()
	answer, body = snippetAnswer(t, rig.response(t, 1, "alice", snippetCommit, "main.go"))
	if sent := rig.github.totalRequests.Load() - before; sent != 0 {
		t.Errorf("the stale public decision made %d GitHub HTTP requests during the park, want zero", sent)
	}
	requireNoSnippet(t, "public snippet with a stale visibility decision", answer, body)

	replaySnippetRevocation(t, rig)
	requireSnippetRevocationState(t, rig, "alice", "reconnect_required", false, 0)
	before, user = rig.github.totalRequests.Load(), snippetUserGraphQL(rig, "alice")
	answer, _ = snippetAnswer(t, rig.response(t, 0, "alice", snippetCommit, "cold.go"))
	requireLines(t, answer, snippetCommit, 10, 12)
	if sent, withUser := rig.github.totalRequests.Load()-before, snippetUserGraphQL(rig, "alice")-user; sent != 3 || withUser != 0 {
		t.Errorf("the normal cold App fetch after settlement made %d GitHub HTTP requests, %d with Alice's token, want three App requests", sent, withUser)
	}
}

// TestMeasurePrivateSnippetDuringLiveRevocationCutoffOutage measures, for the replay floor's
// per-path table, the GitHub requests of a cached private snippet whose proof expired while a
// revocation of its user cannot read its cutoff (red-team finding 4).
func TestMeasurePrivateSnippetDuringLiveRevocationCutoffOutage(t *testing.T) {
	t.Parallel()
	rig := newSnippetAuthorityRig(t, "PRIVATE")
	rig.Connect(t, "alice", 10)
	answer, _ := snippetAnswer(t, rig.response(t, 1, "alice", snippetCommit, "main.go"))
	requireLines(t, answer, snippetCommit, 10, 12)
	staleSnippetProof(t, rig, "alice")
	restore, acknowledged, _ := deliverSnippetRevocationDuringCutoffOutage(t, rig, snippetRevocationEnvelope(t))
	total, graphQL, user := rig.github.totalRequests.Load(), rig.github.Count(), snippetUserGraphQL(rig, "alice")
	answer, _ = snippetAnswer(t, rig.response(t, 1, "alice", snippetCommit, "main.go"))
	t.Logf("measure: private snippet with an expired proof during a revocation cutoff outage made %d GitHub requests in total, %d GraphQL (%d with Alice's token); snippet served %t",
		rig.github.totalRequests.Load()-total, rig.github.Count()-graphQL, snippetUserGraphQL(rig, "alice")-user, answer.Snippet != nil)
	restore()
	acknowledged()
}

// TestColdPublicSnippetAddsNoReadsDuringAnOrdinaryRevocationWriteFailure measures, for the replay
// floor's per-path table, a cold public snippet after a revocation whose ordinary write failed and
// parked (main measures the same snippet while its revocation retries).
func TestColdPublicSnippetAddsNoReadsDuringAnOrdinaryRevocationWriteFailure(t *testing.T) {
	t.Parallel()
	rig := newSnippetAuthorityRig(t, "PUBLIC")
	rig.Connect(t, "alice", 10)
	answer, _ := snippetAnswer(t, rig.response(t, 0, "alice", snippetCommit, "main.go"))
	requireLines(t, answer, snippetCommit, 10, 12)
	apitest.SeedExec(t, rig.database, "refuse and count application of the revocation", `
		create sequence ordinary_revocation_attempts;
		create function refuse_public_snippet_revocation() returns trigger language plpgsql as $$
		begin
			perform nextval('ordinary_revocation_attempts');
			raise exception 'the fixture refuses the connection update';
		end $$;
		create trigger refuse_public_snippet_revocation before update on github_connections
			for each statement execute function refuse_public_snippet_revocation()`)

	envelope := snippetRevocationEnvelope(t)
	publisher, stop := startSnippetRevocationIntake(t, rig, delivery.WithTestAuthorityParkAge(time.Nanosecond))
	item, err := publisher.PublishAckWithin(testwait.Context(t), envelope)
	if err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the failed revocation to park and be acknowledged", func() bool {
		info, err := publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
		return err == nil && info.AckFloor.Stream >= item.Sequence
	})
	stop()
	if err := publisher.JS().DeleteMsg(bus.Stream, item.Sequence); err != nil {
		t.Fatalf("remove the revocation from the stream: %v", err)
	}
	apitest.SeedExec(t, rig.database, "make the owed table unreadable",
		`alter table delivery_owed_envelopes rename to delivery_owed_envelopes_unavailable`)

	lookups, mints := rig.github.installationLookups.Load(), rig.github.installationMints.Load()
	total, user := rig.github.Count(), snippetUserGraphQL(rig, "alice")
	allBefore := rig.github.totalRequests.Load()
	answer, body := snippetAnswer(t, rig.response(t, 1, "alice", snippetCommit, "cold.go"))
	t.Logf("measure: %s made %d GitHub requests in total; snippet served %t (%s)", t.Name(), rig.github.totalRequests.Load()-allBefore, answer.Snippet != nil, body)
	lookupCount, mintCount := rig.github.installationLookups.Load()-lookups, rig.github.installationMints.Load()-mints
	graphQLCount, userCount := rig.github.Count()-total, snippetUserGraphQL(rig, "alice")-user
	t.Logf("cold public snippet made %d lookups, %d mints and %d GraphQL requests (%d with Alice's token)",
		lookupCount, mintCount, graphQLCount, userCount)
}
