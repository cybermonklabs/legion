//go:build testhooks

package conversations_test

import (
	"context"
	"fmt"
	"math/rand/v2"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/attempts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func testerOutbox(t *testing.T, served *api.ServerForTest) *outbox.Outbox {
	t.Helper()
	deps := api.ServerDepsForTest(served)
	o := outbox.New(outbox.Deps{
		Store: deps.Store, Publisher: &apitest.RecordingOutboxPublisher{}, Broker: deps.Events, Listen: deps.Store.Pool.Listener,
		RoleClaims: apitest.ClaimedRole{}, Sessions: apitest.ClaimedRole{},
		Intents:     api.ServerBackgroundForTest(served).RelayIntent,
		Undelivered: api.ServerBackgroundForTest(served).Undelivered, SessionCopyForm: deps.SessionCopyForm,
	})
	if err := o.TesterHold(context.Background()); err != nil {
		t.Fatalf("take the publisher hold: %v", err)
	}
	return o
}

func testerState(t *testing.T, database *store.Store, intent model.DeliveryIntent) (state string) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `
		select concat_ws('|', 'intent', i.state, coalesce(i.last_error, '-'), i.attempt_count, 'next', i.next_attempt_at is not null,
			'settled', i.settled_at is not null, 'tried', i.first_tried_at is not null, i.comment_relay_first_tried_at is not null,
			'claimed', i.claimed_at is not null, 'attempt', d.state, coalesce(d.error, '-'), d.claimed_at is not null)
		from delivery_intents i join comment_deliveries d on d.comment_id = i.post_id and d.target = i.target and d.attempt = i.attempt
		where i.id = $1`, intent.ID).Scan(&state); err != nil {
		t.Fatalf("read the intent and its attempt: %v", err)
	}
	return state
}

func TestTesterEachWriteStillWritesAfterItsWait(t *testing.T) {
	listener := apitest.StoppedAndLive(t)
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.Url, Clock: clocktest.Held()})
	conversations.TesterFence = testerOutbox(t, served).TesterFence()
	intentOf := func(tried bool) model.DeliveryIntent {
		post := requireCreatedMessage(t, apitest.PostAgentMessage(t, handler, "s2", map[string]any{
			"body": "Can you pick up the deploy?", "delivery": "steer",
		}, "alice")).ID
		if tried {
			return triedIntent(t, database, post)
		}
		return testserver.IntentOfPost(t, database, post)
	}
	const withdraw = `update comment_deliveries set withdrawn_at = now() where comment_id = $1`
	for index := range conversations.IntentWritesForTest(served.Server, model.DeliveryIntent{}) {
		tried := conversations.IntentWritesForTest(served.Server, model.DeliveryIntent{})[index].Name != "the stamp of a try"
		alone, waited := intentOf(tried), intentOf(tried)
		write := conversations.IntentWritesForTest(served.Server, waited)[index]
		t.Run(write.Name, func(t *testing.T) {
			ctx := testwait.Context(t)
			before := testerState(t, database, waited)
			apitest.SeedExec(t, database, "a withdrawal", withdraw, alone.PostID)
			if err := conversations.IntentWritesForTest(served.Server, alone)[index].Run(ctx); err != nil {
				t.Fatalf("with nobody beside it: %v", err)
			}
			holder := beginHolding(t, database, holdAttemptSQL, waited.PostID, waited.Target, waited.Attempt)
			answered := make(chan error, 1)
			go func() { answered <- write.Run(ctx) }()
			requireQueued(t, holder, write.Name, answered)
			if _, err := database.Pool.Exec(ctx, `select 1 from duty_holds for update nowait`); err != nil {
				t.Errorf("it waits for the attempt and holds the right to send: %v", err)
			}
			if _, err := holder.Exec(ctx, withdraw, waited.PostID); err != nil {
				t.Fatal(err)
			}
			if err := holder.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, write.Name, answered); err != nil {
				t.Fatalf("after its wait: %v", err)
			}
			want, got := testerState(t, database, alone), testerState(t, database, waited)
			t.Logf("TESTER %s\n  before %s\n  after  %s", write.Name, before, got)
			if got != want {
				t.Errorf("after the wait %s, and with nobody beside it %s", got, want)
			}
			if got == before {
				t.Errorf("it wrote nothing: %s", got)
			}
		})
	}
}

func TestTesterARealStopBesideEveryWriteOfTheQueue(t *testing.T) { testerStops(t, false) }

func TestTesterARealStopBesideEveryWriteOnTwoDocuments(t *testing.T) { testerStops(t, true) }

func testerStops(t *testing.T, documents bool) {
	const rounds = 84
	listener := apitest.StoppedAndLive(t)
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.Url, Clock: clocktest.Held()})
	relay := testerOutbox(t, served)
	conversations.TesterFence = relay.TesterFence()
	first := apitest.CreateInteractionIssue(t, handler, "TEST", "A Stop beside the queue", "Spec").Key
	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues", map[string]string{"project": "TEST", "title": "Another", "spec": "Spec"}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create an issue: %d %s", response.Code, response.Body)
	}
	issues := []string{first, apitest.DecodeBody[struct {
		Key string `json:"key"`
	}](t, response).Key}
	if documents {
		for n, name := range []string{"Runbook", "Another runbook"} {
			issues[n] = testserver.CreateProjectDocument(t, handler, "TEST", name, "# Runbook\n\nStep one.\n").ID
		}
	}
	post := func(issue string) string {
		if documents {
			return requireCreatedMessage(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue+"/comments", map[string]any{
				"body": "Can you pick up the deploy?", "mentions": []map[string]string{{"target": "session:s2", "delivery": "steer"}},
			}, "alice")).ID
		}
		return requireCreatedMessage(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/messages", map[string]any{
			"body": "Can you pick up the deploy?", "delivery": "steer", "target": "session:s2",
		}, "alice")).ID
	}
	deadlocks := func() (count int64) {
		t.Helper()
		if err := database.Pool.QueryRow(context.Background(), `select deadlocks from pg_stat_database where datname = current_database()`).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	started := deadlocks()
	var faults []string
	waits, atRows, slowest := 0, 0, time.Duration(0)
	for round := range rounds {
		due, relayed, kept := []string{post(issues[0]), post(issues[1])}, []string{post(issues[0]), post(issues[1])}, []string{post(issues[0]), post(issues[1])}
		posts := append(append(append([]string{}, due...), relayed...), kept...)
		apitest.SeedExec(t, database, "the session of each attempt", `
			with held as (update comment_deliveries set session_id = 's2', claimed_at = now() where comment_id = any($1::uuid[]) returning 1)
			update delivery_intents set claimed_at = now() where post_id = any($1::uuid[])`, posts)
		apitest.SeedExec(t, database, "claims that are due", `
			with due as (update comment_deliveries set claimed_at = now() - interval '20 seconds' where comment_id = any($1::uuid[]) returning 1)
			update delivery_intents set claimed_at = now() - interval '20 seconds' where post_id = any($1::uuid[])`, due)
		role, envelope := fmt.Sprintf("kept-role-%d", round), fmt.Sprintf("kept-envelope-%d", round)
		apitest.SeedExec(t, database, "a copy of each kept post that reached the session", `
			with mention as (insert into comment_mentions (comment_id, target, delivery) select id, 'role:' || $2, 'steer' from unnest($1::uuid[]) id)
			insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, envelope_id, state)
			select id, 'role:' || $2, 1, 'steer', 's2', $3, 'sent' from unnest($1::uuid[]) id`, kept, role, envelope)
		end := attempts.KeptCopy{PostID: kept[1], Role: role, EnvelopeID: envelope}
		apitest.SeedExec(t, database, "an end recorded before", `insert into kept_delivery_expiries (envelope_id, role, post_kind, post_id) values ($1, $2, $3, $4)`,
			end.EnvelopeID, end.Role, listenerwire.DispatchPostComment, end.PostID)
		intents := []model.DeliveryIntent{triedIntent(t, database, relayed[0]), triedIntent(t, database, relayed[1])}

		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		gate, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		lock := `select 1 from comment_deliveries where comment_id = any($1::uuid[]) for update`
		if round%2 == 1 {
			lock = `select 1 from delivery_intents where post_id = any($1::uuid[]) for update`
		}
		if _, err := gate.Exec(ctx, lock, posts); err != nil {
			t.Fatal(err)
		}
		var running sync.WaitGroup
		var mu sync.Mutex
		run := func(what string, write func(context.Context) error) {
			running.Go(func() {
				time.Sleep(time.Duration(rand.IntN(25)) * time.Millisecond)
				began := time.Now()
				err := write(ctx)
				mu.Lock()
				defer mu.Unlock()
				slowest = max(slowest, time.Since(began))
				if err != nil {
					faults = append(faults, fmt.Sprintf("round %d, %s: %v", round, what, err))
				}
			})
		}
		pressed := append([]string{}, posts...)
		rand.Shuffle(len(pressed), func(i, j int) { pressed[i], pressed[j] = pressed[j], pressed[i] })
		run("the Stop", func(ctx context.Context) error { return stopSession(ctx, served, "s2", pressed...) })
		run("the renewal", relay.TesterRenew)
		run("the notice of a kept copy", func(ctx context.Context) error {
			return relay.TesterNotice(ctx, listenerwire.DispatchPost{Kind: listenerwire.DispatchPostComment, ID: kept[0]}, envelope, role)
		})
		run("the recorded end of a kept copy", func(ctx context.Context) error { return relay.TesterRecorded(ctx, end) })
		for n, intent := range intents {
			writes := conversations.IntentWritesForTest(served.Server, intent)
			write := writes[(round/2+3*n)%len(writes)]
			run(write.Name, write.Run)
		}
		time.Sleep(time.Duration(30+rand.IntN(30)) * time.Millisecond)
		if waiting, err := storetest.LockWaiters(ctx, gate); err == nil {
			waits += min(waiting, 1)
			atRows += waiting
		}
		if err := gate.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		running.Wait()
		cancel()
		var withdrawn, ended, renewed int
		if err := database.Pool.QueryRow(context.Background(), `
			select (select count(distinct comment_id) from comment_deliveries where comment_id = any($1::uuid[]) and session_id = 's2' and withdrawn_at is not null),
				(select count(*) from comment_deliveries where comment_id = any($2::uuid[]) and target = 'role:' || $3 and state = 'failed' and envelope_id is null and withdrawn_at is not null),
				(select count(*) from delivery_intents i join comment_deliveries d on d.comment_id = i.post_id and d.target = i.target and d.attempt = i.attempt
					where i.post_id = any($4::uuid[]) and i.claimed_at = d.claimed_at and i.claimed_at > now() - interval '19 seconds')`,
			posts, kept, role, due).Scan(&withdrawn, &ended, &renewed); err != nil {
			t.Fatal(err)
		}
		if withdrawn != 6 || ended != 2 || renewed != 2 {
			faults = append(faults, fmt.Sprintf("round %d: %d of 6 posts withdrawn, %d of 2 kept copies ended and withdrawn, %d of 2 claims renewed", round, withdrawn, ended, renewed))
		}
	}
	time.Sleep(2 * time.Second)
	ended := deadlocks() - started
	t.Logf("TESTER rounds=%d rounds_with_a_wait=%d waits_at_rows=%d slowest=%v deadlocks=%d faults=%d", rounds, waits, atRows, slowest, ended, len(faults))
	if ended != 0 {
		t.Errorf("PostgreSQL ended %d statements on a deadlock", ended)
	}
	if len(faults) != 0 {
		t.Errorf("%d faults, the first:\n%s", len(faults), strings.Join(faults[:min(len(faults), 8)], "\n"))
	}
}
