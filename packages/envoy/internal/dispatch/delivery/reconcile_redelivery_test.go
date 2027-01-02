package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/redeliver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
)

func TestAMissedDeliveryIsStoredByTheRedeliverySweep(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	client := newFakeGitHub(t).newTestClient()
	natsClient := intakeTestClient(t)
	tuning := tuningFor(t)
	tuning.headWriteRedeliverAfter = 20 * time.Millisecond
	startIntake(t, newIntake(tuning, natsClient, pool, deliveryTestLeases(t, pool), client, events.NewBroker(), NewAttributor()))
	awaitBoundDurable(t, natsClient)

	const appID = "Iv1.cut-delivery"
	key, pemText := githubtest.Key(t)
	c := clocktest.New(time.Now().UTC().Truncate(time.Second))
	webhook := githubtest.NewWebhook(t, &key.PublicKey, appID, func(attempt githubtest.Attempt) int {
		var body map[string]any
		if err := json.Unmarshal(attempt.Payload, &body); err != nil {
			t.Errorf("decode redelivered %s: %v", attempt.GUID, err)
			return http.StatusBadRequest
		}
		for _, envelope := range contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{
			Event: attempt.Event, Body: body, Delivery: attempt.GUID, EventID: attempt.GUID,
		}, "@envoy") {
			if _, err := natsClient.PublishAckWithin(ctx, envelope); err != nil {
				t.Errorf("publish redelivered %s: %v", attempt.GUID, err)
				return http.StatusServiceUnavailable
			}
		}
		return http.StatusOK
	})
	webhook.SetClock(c.Now)
	hookClient, err := githubapp.New(&auth.AppConfig{ClientID: appID, PEM: pemText}, webhook.URL())
	if err != nil {
		t.Fatal(err)
	}
	sweep := redeliver.Sweeper{GitHub: hookClient, Clock: c, Logger: slog.Default(),
		Open: func(ctx context.Context) (envoybustest.KeyValue, error) {
			return redeliver.OpenState(ctx, natsClient.Conn, natsClient.JS(), 1)
		},
	}
	if _, err := sweep.Sweep(ctx, redeliver.Options{}); err != nil {
		t.Fatalf("establish the sweep cursor: %v", err)
	}
	c.Advance(time.Minute)
	webhook.Record(githubtest.Attempt{GUID: "missed-pr", Event: "pull_request", Payload: []byte(`{
		"action":"closed","number":42,"repository":{"full_name":"acme/widgets"},"pull_request":{
		"number":42,"state":"closed","merged":true,"merged_at":"2024-01-01T02:00:00Z","updated_at":"2024-01-01T02:00:00Z",
		"user":{"login":"octocat"},"head":{"sha":"cafef00d","repo":{"full_name":"acme/fork"}},"base":{"ref":"main"}}}`)},
		"closed", 7, http.StatusServiceUnavailable, c.Now())
	c.Advance(time.Minute)

	NewReconcile(pool, client, events.NewBroker(), NewAttributor()).runOnce(ctx)
	if mergeOf42Stored(t, ctx, pool) {
		t.Error("the missed merge is stored before the sweep redelivers it")
	}
	if _, err := sweep.Sweep(ctx, redeliver.Options{}); err != nil {
		t.Fatalf("redeliver the missed delivery: %v", err)
	}
	awaitAcknowledged(t, natsClient)
	if !mergeOf42Stored(t, ctx, pool) {
		t.Error("the merge is not stored after the sweep redelivered it")
	}
}

func TestAClosedEventThatALaterEventReopenedDoesNotCount(t *testing.T) {
	t.Parallel()
	for _, reopenFirst := range []bool{true, false} {
		name := "close arrives first"
		if reopenFirst {
			name = "reopen arrives first"
		}
		t.Run(name, func(t *testing.T) {
			pool, ctx := deliveryTestPool(t)
			issue := seedHeadIssue(t, ctx, pool, 42)
			natsClient := intakeTestClient(t)
			startIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), newFakeGitHub(t).newTestClient(), events.NewBroker(), NewAttributor()))
			awaitBoundDurable(t, natsClient)
			publish := func(payload map[string]string) {
				t.Helper()
				publishPullRequestEnvelope(t, natsClient, "acme", "widgets", 42, payload)
				awaitAcknowledged(t, natsClient)
			}
			first, second, third := sha("a"), sha("b"), sha("c")
			openedAt := time.Date(2024, 1, 1, 1, 0, 0, 0, time.UTC)
			closedAt, reopenedAt, pushedAt := openedAt.Add(time.Hour), openedAt.Add(2*time.Hour), openedAt.Add(3*time.Hour)
			publish(eventOf42(t, issue, opened(first, openedAt)))
			publish(eventOf42(t, issue, pushed(first, second, openedAt.Add(time.Minute))))
			closePR, reopenPR := eventOf42(t, issue, closedUnmerged(second, closedAt)), eventOf42(t, issue, reopened(second, reopenedAt))
			if reopenFirst {
				publish(reopenPR)
				publish(closePR)
			} else {
				publish(closePR)
				if row := lifetimeOf(t, ctx, pool, deliveryRepo, 42); row.state != "closed" {
					t.Errorf("after the close #42 is %s, want closed", row.state)
				}
				publish(reopenPR)
			}
			if row := lifetimeOf(t, ctx, pool, deliveryRepo, 42); row.state != "open" || row.head != second || !sameMoment(row.closedAt, &closedAt) || !sameMoment(row.openedAt, &reopenedAt) {
				t.Errorf("after the close and the reopen #42 is %s at %.4s, closed %v and opened %v; want open at %.4s, closed %v and opened %v",
					row.state, row.head, row.closedAt, row.openedAt, second, closedAt, reopenedAt)
			}
			publish(eventOf42(t, issue, pushed(second, third, pushedAt)))
			if row := lifetimeOf(t, ctx, pool, deliveryRepo, 42); row.state != "open" || row.head != third {
				t.Errorf("after a push to the reopened #42 it is %s at %.4s, want open at %.4s", row.state, row.head, third)
			}
			if got, want := formerHeadsOf(t, ctx, pool, deliveryRepo, 42), []string{formerAt(second, pushedAt)}; !slices.Equal(got, want) {
				t.Errorf("the reopened #42 keeps the former heads %v, want %v: %.4s is of the lifetime that the close ended", got, want, first)
			}
			publish(mergeEventOf42(t, issue, third, pushedAt.Add(time.Hour)))
			if !mergeOf42Stored(t, ctx, pool) {
				t.Error("the merge of the reopened #42 is not stored")
			}
			publish(reopenPR)
			if !mergeOf42Stored(t, ctx, pool) {
				t.Error("the late copy of the reopen retracted the later merge")
			}
			if moves := attributionEvents(t, ctx, pool, issue); len(moves) != 1 || moves[0].Payload.From != nil || moves[0].Payload.To == nil || *moves[0].Payload.To != issue {
				t.Errorf("%s carries the attribution events %+v, want the one of the opened event: no close, reopen or merge moves the pull request", issue, moves)
			}
		})
	}
}

func eventOf42(t *testing.T, issue string, event prEvent) map[string]string {
	t.Helper()
	return envelopePayload(t, (&formerHeadsRig{issue: issue}).webhook(deliveryRepo, 42, event))
}

func mergeEventOf42(t *testing.T, issue, head string, at time.Time) map[string]string {
	t.Helper()
	merged := at.Format(time.RFC3339)
	return envelopePayload(t, pullRequestWebhook(issue, "closed", 42, head, "main", sha("e"), merged, merged))
}

func TestAReopenSurvivesARefusedHeadWrite(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 42)
	client := intakeTestClient(t)
	tuning := tuningFor(t)
	tuning.headWriteMaxDeliveries = 1
	github := newFakeGitHub(t).newTestClient()
	startIntake(t, newIntake(tuning, client, pool, deliveryTestLeases(t, pool), github,
		events.NewBroker(), NewAttributor()))
	awaitBoundDurable(t, client)
	publish := func(event prEvent) {
		t.Helper()
		publishPullRequestEnvelope(t, client, "acme", "widgets", 42, eventOf42(t, issue, event))
		awaitAcknowledged(t, client)
	}
	wantState := func(when, state string, saved int) {
		t.Helper()
		if row, got := lifetimeOf(t, ctx, pool, deliveryRepo, 42), owedCount(t, ctx, pool); row.state != state || got != saved {
			t.Errorf("%s: #42 is %s with %d saved envelopes, want %s with %d", when, row.state, got, state, saved)
		}
	}
	first, second := sha("a"), sha("b")
	openedAt := time.Date(2024, 1, 1, 1, 0, 0, 0, time.UTC)
	publish(opened(first, openedAt))
	publish(closedUnmerged(first, openedAt.Add(time.Hour)))
	wantState("after the close", "closed", 0)
	allow := refuseHeadWrites(t, ctx, pool, 42)
	publish(reopened(first, openedAt.Add(2*time.Hour)))
	wantState("after the reopen whose head write is refused", "closed", 1)
	allow()
	NewReconcile(pool, github, events.NewBroker(), NewAttributor()).runOnce(ctx)
	wantState("after the replay", "open", 0)
	pushedAt := openedAt.Add(3 * time.Hour)
	publish(pushed(first, second, pushedAt))
	if row := lifetimeOf(t, ctx, pool, deliveryRepo, 42); row.state != "open" || row.head != second {
		t.Errorf("after a push to the reopened #42 it is %s at %.4s, want open at %.4s", row.state, row.head, second)
	}
	if got, want := formerHeadsOf(t, ctx, pool, deliveryRepo, 42), []string{formerAt(first, pushedAt)}; !slices.Equal(got, want) {
		t.Errorf("the reopened #42 keeps the former heads %v, want %v", got, want)
	}
}

// refuseHeadWrites refuses each write of the head of acme/widgets#number with an error that a later
// write can pass, so that the event is kept and not given up, until allow is called.
func refuseHeadWrites(t *testing.T, ctx context.Context, pool *store.Pool, number int) (allow func()) {
	t.Helper()
	if _, err := pool.Exec(ctx, fmt.Sprintf(`alter table pull_request_heads add constraint refuse_head_writes check (number <> %d) not valid`, number)); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if _, err := pool.Exec(ctx, `alter table pull_request_heads drop constraint refuse_head_writes`); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAnExpiredOwedDeliveryLogsItsLastError(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	const lastError = "GET /repos/acme/widgets/pulls/42: 503 Service Unavailable"
	guid := testID(t)
	oweEnvelope(t, ctx, pool, guid, "notifications.github.acme.widgets.pr.42", `{"kind":"pr"}`, lastError)
	if _, err := pool.Exec(ctx, `update delivery_owed_envelopes set owed_since = now() - interval '29 days' where delivery_guid = $1`, guid); err != nil {
		t.Fatal(err)
	}
	var logs logtest.Buffer
	reconcile := NewReconcile(pool, nil, events.NewBroker(), NewAttributor())
	reconcile.log = slog.New(slog.NewTextHandler(&logs, nil))
	if err := reconcile.expireOwedDeliveries(ctx, time.Now().Add(-owedEnvelopeLifetime)); err != nil {
		t.Fatal(err)
	}
	line := logs.Lines("owed envelope expired")
	if saved := owedCount(t, ctx, pool); saved != 0 || !strings.Contains(line, fmt.Sprintf("last_error=%q", lastError)) {
		t.Errorf("%d saved envelopes and the expiry line %q; want none and the line to hold %q", saved, line, lastError)
	}
}

// No pass can read the commits of a repository that no installation covers, so a merge there is
// stored without them, at intake and on replay.
func TestAMergeOfARepositoryTheAppIsNotInstalledOnIsNotSaved(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedProjectRepository(t, ctx, pool, "OTHR", "Other", "other/repo")
	fake := newFakeGitHub(t)
	fake.answerInstallation("other/repo", http.StatusNotFound)
	natsClient := intakeTestClient(t)
	tuning := tuningFor(t)
	tuning.headWriteMaxDeliveries = 3
	tuning.headWriteRedeliverAfter = 20 * time.Millisecond
	startIntake(t, newIntake(tuning, natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(),
		events.NewBroker(), NewAttributor()))
	awaitBoundDurable(t, natsClient)
	merge := func(number int) map[string]string {
		return withTestIDs(map[string]string{
			"kind": "pr", "action": "closed", "repo": "other/repo", "number": fmt.Sprint(number), "author": "octocat",
			"state": "closed", "merged": "true", "merged_at": "2024-01-01T02:00:00Z", "updated_at": "2024-01-01T02:00:00Z",
			"head_repo": "other/repo", "head_sha": sha("b"), "base_ref": "main",
		}, "other/repo", number)
	}
	wantStored := func(by string, number int) {
		t.Helper()
		stored := count(t, ctx, pool, `select count(*) from pull_request_heads where repo = 'other/repo' and number = $1 and state = 'merged'`, number)
		if saved := owedCount(t, ctx, pool); saved != 0 || stored != 1 {
			t.Errorf("%s left %d saved merges of a repository the App is not installed on and stored the merge %d times, want none and once", by, saved, stored)
		}
	}
	publishPullRequestEnvelope(t, natsClient, "other", "repo", 7, merge(7))
	awaitAcknowledged(t, natsClient)
	wantStored("intake", 7)
	raw, err := json.Marshal(merge(8))
	if err != nil {
		t.Fatal(err)
	}
	oweEnvelope(t, ctx, pool, testID(t), "notifications.github.other.repo.pr.8", string(raw), "")
	NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor()).runOnce(ctx)
	wantStored("replay", 8)
}

const deployMergedAt = "2024-01-01T02:00:00Z"

func deployMergePayload(number int) map[string]string {
	return map[string]string{
		"kind": "pr", "action": "closed", "repo": "acme/widgets", "number": fmt.Sprint(number), "author": "octocat",
		"state": "closed", "merged": "true", "merged_at": deployMergedAt, "updated_at": deployMergedAt,
		"head_repo": "acme/fork", "head_sha": fmt.Sprintf("%040d", number), "base_ref": "main",
	}
}

func TestAMergeWhoseLastHeadWriteTimesOutSurvivesTheWindowRetryCap(t *testing.T) {
	t.Parallel()
	m := newWindowCapMerge(t)
	handBacks := m.deliverPastTheLastDeadline(t, nil)
	if saved := owedCount(t, m.ctx, m.pool); saved != 1 {
		t.Fatalf("after the last delivery's deadline: %d saved envelopes, want one", saved)
	}
	var lastError string
	if err := m.pool.QueryRow(m.ctx, `select last_error from delivery_owed_envelopes where delivery_guid = $1`, m.guid).Scan(&lastError); err != nil ||
		!strings.Contains(lastError, "store the head of acme/widgets#42") {
		t.Errorf("the retained envelope's error = %q, %v; want the head write's failure", lastError, err)
	}
	if heads := m.storedHeads(t); heads != 0 {
		t.Errorf("before replay: %d head rows, want none while the write is held", heads)
	}
	if err := m.held.Rollback(m.ctx); err != nil {
		t.Fatalf("release the head write: %v", err)
	}
	if handBacks != 1 {
		t.Errorf("before replay: %d hand-backs, want 1", handBacks)
	}
	m.replay(t)
}

func TestAMergeWhoseOwedWriteFailsAtTheWindowRetryCapIsHandedBack(t *testing.T) {
	t.Parallel()
	m := newWindowCapMerge(t)
	owedInserts := refuseFirstInsert(t, m.ctx, m.pool, "delivery_owed_envelopes")
	retentionHandedBack := make(chan struct{})
	handBacks := m.deliverPastTheLastDeadline(t, func(handBack int32) {
		if handBack != 2 {
			return
		}
		wantNoneSaved(t, m.ctx, m.pool, "before the retention-failure hand-back")
		if inserts, err := owedInserts(); err != nil || inserts != 1 {
			t.Errorf("before the retention-failure hand-back: %d owed writes, %v; want one refused write", inserts, err)
		}
		if err := m.held.Rollback(m.ctx); err != nil {
			t.Errorf("release the head write for redelivery: %v", err)
		}
		close(retentionHandedBack)
	})
	select {
	case <-retentionHandedBack:
	default:
		t.Fatal("the refused owed write was acknowledged without a hand-back")
	}
	if saved := owedCount(t, m.ctx, m.pool); saved != 0 {
		t.Errorf("after the redelivery: %d saved envelopes, want none: the redelivery stores the merge", saved)
	}
	if inserts, err := owedInserts(); err != nil || inserts != 1 {
		t.Errorf("after the redelivery: %d owed writes, %v; want the refused one alone", inserts, err)
	}
	if heads := m.storedHeads(t); handBacks != 2 || heads != 1 {
		t.Errorf("after the redelivery: %d hand-backs and %d head rows, want 2 and 1", handBacks, heads)
	}
}

func TestAMergeWhoseWindowWriteAloneFailsAtTheCapLogsNothingAfterThePark(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedWindowRepository(t, ctx, pool)
	refuseFirstInsert(t, ctx, pool, "pull_request_window_facts")
	logs := captureIntakeLogs(t)
	natsClient := intakeTestClient(t)
	tuning := tuningFor(t)
	tuning.headWriteMaxDeliveries = 1
	intake := newIntake(tuning, natsClient, pool, deliveryTestLeases(t, pool), newFakeGitHub(t).newTestClient(),
		events.NewBroker(), NewAttributor())
	intake.windowRepos = []string{"acme/widgets"}
	startIntake(t, intake)
	awaitBoundDurable(t, natsClient)
	publishPullRequestEnvelope(t, natsClient, "acme", "widgets", 42, deployMergePayload(42))
	awaitAcknowledged(t, natsClient)
	parks := messagesOf(logs(), windowParkedLine)
	if len(parks) != 1 || !strings.Contains(fmt.Sprint(parks[0]["error"]), "first pull_request_window_facts insert refused") {
		t.Fatalf("the window write refused at the cap was parked %d times: %v; want once, for the refused write", len(parks), parks)
	}
	if saved := owedCount(t, ctx, pool); !mergeOf42Stored(t, ctx, pool) || saved != 0 {
		t.Errorf("after the park: the merge's head row stored %t, %d saved envelopes; want stored and none saved", mergeOf42Stored(t, ctx, pool), saved)
	}
	if more := append(messagesOf(logs(), eventHandedBackLine), messagesOf(logs(), eventGivenUpLine)...); len(more) != 0 {
		t.Errorf("beside the park of a window write that alone failed, the intake logged %v; want nothing more", more)
	}
}

type windowCapMerge struct {
	ctx     context.Context
	pool    *store.Pool
	fake    *fakeGitHub
	nats    *envoybustest.Client
	tuning  *intakeTuning
	clock   *clocktest.Fake
	intake  *Intake
	held    pgx.Tx
	payload map[string]string
	head    string
	guid    string
}

func newWindowCapMerge(t *testing.T) *windowCapMerge {
	t.Helper()
	pool, ctx := deliveryTestPool(t)
	seedWindowRepository(t, ctx, pool)
	m := &windowCapMerge{ctx: ctx, pool: pool, fake: newFakeGitHub(t), payload: withTestIDs(deployMergePayload(42), deliveryRepo, 42), guid: testID(t)}
	m.payload["merge_commit_sha"] = sha("e")
	m.head = m.payload["head_sha"]
	refuseFirstInsert(t, ctx, pool, "pull_request_heads")
	held, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = held.Rollback(context.Background()) })
	m.held = held
	m.nats = intakeTestClient(t)
	m.tuning = tuningFor(t)
	m.tuning.headWriteMaxDeliveries = 2
	m.tuning.headWriteRedeliverAfter = 20 * time.Millisecond
	m.clock = clocktest.New(time.Now())
	m.intake = newIntake(m.tuning, m.nats, pool, deliveryTestLeases(t, pool), m.fake.newTestClient(),
		events.NewBroker(), NewAttributor())
	m.intake.clock = m.clock
	m.intake.windowRepos = []string{"acme/widgets"}
	startIntake(t, m.intake)
	awaitBoundDurable(t, m.nats)
	return m
}

func (m *windowCapMerge) deliverPastTheLastDeadline(t *testing.T, later func(handBack int32)) (handBacks int32) {
	t.Helper()
	observed := countHandBacks(t, m.ctx, m.pool, m.intake, func(handBack int32) {
		if handBack != 1 {
			if later != nil {
				later(handBack)
			}
			return
		}
		if claimed, err := effectClaimed(withDeliveryID(m.ctx, m.guid), m.pool, effectMergeWindow); err != nil || !claimed {
			t.Errorf("before the first hand-back: merge-window effect claimed %t, %v; want committed", claimed, err)
		}
		if err := lockHeadLinkReadOf(m.ctx, m.held, deliveryRepo, 42); err != nil {
			t.Errorf("hold the next delivery's head write: %v", err)
		}
	})
	publishDelivery(t, m.nats, contracts.GithubResourceSubject("acme", "widgets", "pr", "42"), m.guid, m.payload)
	waitFor(t, func() bool {
		return observed.Load() == 1 && advisoryWaiter(t, m.ctx, m.pool)
	}, func() string {
		return fmt.Sprintf("the last delivery did not wait on the head write: %d hand-backs; %s", observed.Load(), consumerState(m.nats))
	})
	m.clock.AwaitArmedAt(t, "the last delivery's message deadline", m.clock.Now().Add(m.tuning.messageTimeout))
	m.clock.Advance(m.tuning.messageTimeout)
	awaitAcknowledged(t, m.nats)
	return observed.Load()
}

func (m *windowCapMerge) replay(t *testing.T) {
	t.Helper()
	NewReconcile(m.pool, m.fake.newTestClient(), events.NewBroker(), NewAttributor()).runOnce(m.ctx)
	if saved := owedCount(t, m.ctx, m.pool); saved != 0 {
		t.Errorf("after replay: %d saved envelopes, want none", saved)
	}
	if heads := m.storedHeads(t); heads != 1 {
		t.Errorf("after replay: %d head rows of the merge, want one", heads)
	}
}

func (m *windowCapMerge) storedHeads(t *testing.T) int {
	t.Helper()
	return count(t, m.ctx, m.pool, `select count(*) from pull_request_heads where repo = $1 and number = 42 and state = 'merged' and head_sha = $2`, deliveryRepo, m.head)
}

func TestANewerSavedDeliveryIsReplayedAheadOfABatchThatKeepsFailing(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	refuseHeadWrites(t, ctx, pool, 43)
	refused, err := json.Marshal(deployMergePayload(43))
	if err != nil {
		t.Fatal(err)
	}
	for i := range owedDeliveryBatch {
		oweEnvelope(t, ctx, pool, fmt.Sprintf("%s-refused-%d", testID(t), i), "notifications.github.acme.widgets.pr.43", string(refused), "a refused write")
	}
	if _, err := pool.Exec(ctx, `update delivery_owed_envelopes set owed_since = now() - interval '1 day', next_attempt_at = now() - interval '1 minute'`); err != nil {
		t.Fatal(err)
	}
	newer := testID(t)
	oweEnvelope(t, ctx, pool, newer, "notifications.github.acme.widgets.pr.42", mergeOf42Payload, "")
	if _, err := pool.Exec(ctx, `update delivery_owed_envelopes set owed_since = now() - interval '2 minutes', next_attempt_at = now() - interval '2 minutes' where delivery_guid = $1`, newer); err != nil {
		t.Fatal(err)
	}
	NewReconcile(pool, newFakeGitHub(t).newTestClient(), events.NewBroker(), NewAttributor()).runOnce(ctx)
	if stored, saved := mergeOf42Stored(t, ctx, pool), owedCount(t, ctx, pool); !stored || saved != owedDeliveryBatch {
		t.Errorf("after the pass: the newer saved merge stored %t, %d saved envelopes; want stored, and the %d refused ones kept", stored, saved, owedDeliveryBatch)
	}
}

func TestAMergeWhosePayloadHoldsANulEscapeIsSavedAndReplayed(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	allow := refuseHeadWrites(t, ctx, pool, 42)
	fake := newFakeGitHub(t)
	natsClient := intakeTestClient(t)
	tuning := tuningFor(t)
	tuning.headWriteMaxDeliveries = 1
	startIntake(t, newIntake(tuning, natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(),
		events.NewBroker(), NewAttributor()))
	awaitBoundDurable(t, natsClient)
	publishGitHubEnvelope(t, natsClient, contracts.GithubResourceSubject("acme", "widgets", "pr", "42"),
		strings.Replace(mergeOf42Payload, `}`, `,"display_title":"a\u0000b"}`, 1))
	waitFor(t, func() bool { return owedCount(t, ctx, pool) == 1 }, func() string {
		return "the envelope whose payload holds a \\u0000 escape was not saved"
	})
	awaitAcknowledged(t, natsClient)
	allow()
	NewReconcile(pool, fake.newTestClient(), events.NewBroker(), NewAttributor()).runOnce(ctx)
	if stored, saved := mergeOf42Stored(t, ctx, pool), owedCount(t, ctx, pool); !stored || saved != 0 {
		t.Errorf("once the head write is allowed: merge stored %t, %d saved envelopes; want true and 0", stored, saved)
	}
}

func TestAnEnvelopeTheOwedTableRefusesIsAcknowledged(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	refuseHeadWrites(t, ctx, pool, 42)
	logs := captureIntakeLogs(t)
	natsClient := intakeTestClient(t)
	tuning := tuningFor(t)
	tuning.headWriteMaxDeliveries = 1
	tuning.headWriteRedeliverAfter = 20 * time.Millisecond
	startIntake(t, newIntake(tuning, natsClient, pool, deliveryTestLeases(t, pool), newFakeGitHub(t).newTestClient(),
		events.NewBroker(), NewAttributor()))
	awaitBoundDurable(t, natsClient)
	if err := natsClient.Publish(contracts.Envelope{
		EventID: testID(t), Source: "github", Topic: contracts.GithubResourceSubject("acme", "widgets", "pr", "42"), Payload: mergeOf42Payload,
		TraceID: "test-trace", IssuedAt: time.Now().UnixMilli(),
	}); err != nil {
		t.Fatal(err)
	}
	awaitAcknowledged(t, natsClient)
	if lost := messagesOf(logs(), eventGivenUpLine); len(lost) != 1 || lost[0]["level"] != "ERROR" || lost[0]["part"] != string(partPullRequest) {
		t.Errorf("the lines of what was given up are %v, want one ERROR of the pull request", lost)
	}
}

func TestASavedMergeWhoseHeadWriteKeepsFailingFailsNoPass(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	refuseHeadWrites(t, ctx, pool, 42)
	guid := testID(t)
	oweEnvelope(t, ctx, pool, guid, "notifications.github.acme.widgets.pr.42", mergeOf42Payload, "")
	reads := &readRecorder{}
	r := NewReconcile(pool, newFakeGitHub(t).newTestClient(), events.NewBroker(), NewAttributor()).RecordGitHubReads(reads.record)
	r.runOnce(ctx)
	if recorded := reads.take(); len(recorded) != 0 {
		t.Errorf("a saved merge whose head write is refused failed the pass: %+v", recorded)
	}
	r.runOnce(ctx)
	var attempts int64
	if err := pool.QueryRow(ctx, `select attempts from delivery_owed_envelopes where delivery_guid = $1`, guid).Scan(&attempts); err != nil || attempts != 1 {
		t.Errorf("after two passes the refused merge was replayed %d times, %v; want 1, the second pass waiting out its backoff", attempts, err)
	}
}

func mergeOf42Stored(t *testing.T, ctx context.Context, pool *store.Pool) bool {
	t.Helper()
	return count(t, ctx, pool, `select count(*) from pull_request_heads where repo = 'acme/widgets' and number = 42 and state = 'merged'`) != 0
}

func TestAMisdatedReopenHoldsOffNoLaterMerge(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 42)
	natsClient := intakeTestClient(t)
	startIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), newFakeGitHub(t).newTestClient(),
		events.NewBroker(), NewAttributor()))
	awaitBoundDurable(t, natsClient)
	publish := func(payload map[string]string) {
		t.Helper()
		publishPullRequestEnvelope(t, natsClient, "acme", "widgets", 42, payload)
		awaitAcknowledged(t, natsClient)
	}
	first, second, start := sha("a"), sha("b"), time.Now().UTC()
	publish(eventOf42(t, issue, opened(first, start.Add(-2*time.Minute))))
	publish(eventOf42(t, issue, closedUnmerged(first, start.Add(-time.Minute))))
	publish(eventOf42(t, issue, reopened(first, time.Date(2999, 1, 1, 0, 0, 0, 0, time.UTC))))
	pushedAt := time.Now().UTC().Add(30 * time.Second)
	publish(eventOf42(t, issue, pushed(first, second, pushedAt)))
	if row := lifetimeOf(t, ctx, pool, deliveryRepo, 42); row.state != "open" || row.head != second {
		t.Errorf("after a push that follows a reopen dated in the year 2999 #42 is %s at %.4s, want open at %.4s", row.state, row.head, second)
	}
	if got, want := formerHeadsOf(t, ctx, pool, deliveryRepo, 42), []string{formerAt(first, pushedAt)}; !slices.Equal(got, want) {
		t.Errorf("the reopened #42 keeps the former heads %v, want %v", got, want)
	}
	publish(mergeEventOf42(t, issue, second, pushedAt.Add(30*time.Second)))
	if !mergeOf42Stored(t, ctx, pool) {
		t.Error("a merge after a reopen dated in the year 2999 was not stored")
	}
}

// The listener received a misdated reopen before the close, so the pull request stays closed,
// however late Dispatch handles the reopen.
func TestAMisdatedReopenReceivedBeforeACloseDoesNotReopenIt(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 42)
	natsClient := intakeTestClient(t)
	startIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), newFakeGitHub(t).newTestClient(),
		events.NewBroker(), NewAttributor()))
	awaitBoundDurable(t, natsClient)
	head, start := sha("a"), time.Now().UTC().Truncate(time.Second)
	closedAt := start.Add(-time.Minute)
	for _, event := range []prEvent{opened(head, start.Add(-3*time.Minute)), closedUnmerged(head, closedAt)} {
		publishPullRequestEnvelope(t, natsClient, "acme", "widgets", 42, eventOf42(t, issue, event))
		awaitAcknowledged(t, natsClient)
	}
	reopen, err := json.Marshal(withTestIDs(eventOf42(t, issue, reopened(head, time.Date(2999, 1, 1, 0, 0, 0, 0, time.UTC))), deliveryRepo, 42))
	if err != nil {
		t.Fatal(err)
	}
	id := testID(t)
	if _, err := natsClient.PublishAckWithin(ctx, contracts.Envelope{
		EventID: id, Source: "github", SourceEventID: id, Payload: string(reopen), TraceID: "test-trace",
		Topic: contracts.GithubResourceSubject("acme", "widgets", "pr", "42"), IssuedAt: start.Add(-2 * time.Minute).UnixMilli(),
	}); err != nil {
		t.Fatal(err)
	}
	awaitAcknowledged(t, natsClient)
	if row := lifetimeOf(t, ctx, pool, deliveryRepo, 42); row.state != "closed" || !sameMoment(row.closedAt, &closedAt) {
		t.Errorf("after a reopen dated in the year 2999, received before the close, #42 is %s, closed %v; want closed %v", row.state, row.closedAt, closedAt)
	}
}

const (
	deployRun900Payload = `{"kind":"workflow","action":"completed","repo":"acme/widgets","path":".github/workflows/deploy.yml","run_id":"900","run_attempt":"1"}`
	mergeOf42Payload    = `{"kind":"pr","action":"closed","repo":"acme/widgets","number":"42","author":"octocat","state":"closed",` +
		`"merged":"true","merged_at":"2024-01-01T02:00:00Z","updated_at":"2024-01-01T02:00:00Z","head_repo":"acme/fork","head_sha":"cafef00d","base_ref":"main"}`
)

var deployRun900Subject = contracts.GithubWorkflowSubject("acme", "widgets", "deploy.yml", "completed")

func oweEnvelope(t *testing.T, ctx context.Context, pool *store.Pool, guid, subject, payload, lastError string) {
	t.Helper()
	if _, err := saveOwedEnvelope(ctx, pool, guid, subject, payload, lastError, time.Time{}); err != nil {
		t.Fatal(err)
	}
}

func owedCount(t *testing.T, ctx context.Context, pool *store.Pool) int {
	t.Helper()
	var saved int
	if err := pool.QueryRow(ctx, `select count(*) from delivery_owed_envelopes`).Scan(&saved); err != nil {
		t.Fatal(err)
	}
	return saved
}

func wantNoneSaved(t *testing.T, ctx context.Context, pool *store.Pool, when string) {
	t.Helper()
	var saved int
	if err := pool.QueryRow(ctx, `select count(*) from delivery_owed_envelopes`).Scan(&saved); err != nil || saved != 0 {
		t.Errorf("%s: %d saved envelopes, %v; want none", when, saved, err)
	}
}

func countHandBacks(t *testing.T, ctx context.Context, pool *store.Pool, intake *Intake, observe func(handBack int32)) *atomic.Int32 {
	t.Helper()
	var handBacks atomic.Int32
	hook := func() {
		handBack := handBacks.Add(1)
		if handBack == 1 {
			wantNoneSaved(t, ctx, pool, "before the first hand-back")
		}
		if observe != nil {
			observe(handBack)
		}
	}
	waitFor(t, func() bool { return subscribedDelivery(intake) != nil },
		func() string { return "the intake did not attach its delivery handler" })
	setBeforeHandBackPublish(t, subscribedDelivery(intake), &hook)
	return &handBacks
}

func refuseFirstInsert(t *testing.T, ctx context.Context, pool *store.Pool, table string) (inserts func() (int, error)) {
	t.Helper()
	if _, err := pool.Exec(ctx, fmt.Sprintf(`
		create sequence %[1]s_test_inserts;
		create function refuse_first_%[1]s_insert() returns trigger language plpgsql as $$
		begin
			if nextval('%[1]s_test_inserts') = 1 then
				raise exception 'first %[1]s insert refused';
			end if;
			return new;
		end;
		$$;
		create trigger refuse_first_%[1]s_insert before insert on %[1]s
			for each row execute function refuse_first_%[1]s_insert()`, table)); err != nil {
		t.Fatalf("refuse the first insert into %s: %v", table, err)
	}
	return func() (int, error) {
		var count int
		err := pool.QueryRow(ctx, fmt.Sprintf(`select case when is_called then last_value else 0 end from %s_test_inserts`, table)).Scan(&count)
		return count, err
	}
}
