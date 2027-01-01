//go:build testhooks

package routes_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/platform"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/goroutinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const keyedBookkeepingKey = "held-bookkeeping"

func TestExpiredReportClaimCannotBindOrReleaseItsReplacement(t *testing.T) {
	t.Parallel()
	_, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	ctx := t.Context()
	const key = "recreated-report-key"
	seed := func(digest string, age time.Duration) core.RequestKeyClaimForTest {
		t.Helper()
		claim := *core.NewRequestKeyClaimForTest(core.RequestKeyClaimFieldsForTest{Login: "alice", Key: key, Attempt: 2})
		err := database.Pool.QueryRow(ctx, `
			insert into request_keys (login, idempotency_key, request_digest, method, path, attempt, created_at)
			values ($1, $2, $3, 'PUT', '/api/v2/issues/A-1/runs/1/reports', 2, now() - make_interval(secs => $4))
			returning created_at`, core.RequestKeyClaimLoginForTest(&claim), key, digest, age.Seconds()).Scan(&(*core.RequestKeyClaimCreatedAtForTest(&claim)))
		if err != nil {
			t.Fatalf("seed the report claim: %v", err)
		}
		return claim
	}
	original := seed("old report digest", 48*time.Hour)
	deleted, err := database.Pool.Exec(ctx, `
		delete from request_keys where login = $1 and idempotency_key = $2 and `+platform.RequestKeyExpiredForTest("$3")+`
	`, core.RequestKeyClaimLoginForTest(&original), key, (24 * time.Hour).Seconds())
	if err != nil || deleted.RowsAffected() != 1 {
		t.Fatalf("expire the original claim: %v (%v)", deleted, err)
	}
	replacement := seed("new report digest", 0)
	if core.RequestKeyClaimCreatedAtForTest(&original).Equal((*core.RequestKeyClaimCreatedAtForTest(&replacement))) {
		t.Fatal("the replacement has the original generation")
	}
	served := testserver.DirectServer(deps)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	stale := context.WithValue(ctx, core.RequestKeyClaimKeyForTest{}, original)
	if err := core.RecoveryHandleBindForTest((core.RecoveryHandle[core.RunReportRecoveryForTest]{}), stale, tx, core.RunReportRecoveryForTest{Receipt: "old"}); !errors.Is(err, core.ErrRequestKeyTakenOverForTest) {
		t.Fatalf("the expired claim bound the replacement key: %v", err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if api.ServerRenewRequestKeyForTest(served, original) {
		t.Fatal("the expired claim renewed the replacement key")
	}
	api.ServerReleaseRequestKeyForTest(served, ctx, original)
	if !api.ServerRenewRequestKeyForTest(served, replacement) {
		t.Fatal("the current claim could not renew after the expired claim released")
	}
}

func TestAKeyedRequestsEndWaitsForItsLeaseRenewal(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	fake := clocktest.New(apitest.FakeClockEpoch)
	served := testserver.DirectServer(core.Deps{Store: database, Clock: fake})
	claim := core.RequestKeyClaimFieldsForTest{Login: "alice", Key: keyedBookkeepingKey, Attempt: 1}
	var leased time.Time
	if err := database.Pool.QueryRow(ctx, `
		insert into request_keys (login, idempotency_key, request_digest, method, path, attempt, leased_at)
		values ('alice', $1, 'digest', 'POST', '/test/a/writes', 1, now() - interval '1 minute')
		returning created_at, leased_at`, keyedBookkeepingKey).Scan(&claim.CreatedAt, &leased); err != nil {
		t.Fatalf("seed the key: %v", err)
	}
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if _, err := holder.Exec(ctx, `select 1 from request_keys where login = 'alice' and idempotency_key = $1 for update`, keyedBookkeepingKey); err != nil {
		t.Fatalf("lock the key: %v", err)
	}

	stop := api.ServerRenewRequestKeyLeaseForTest(served, ctx, *core.NewRequestKeyClaimForTest(claim))
	fake.AwaitArmed(t, "the renewal's ticker", 1)
	fake.Advance(requestkit.KeyedLeaseRenewalForTest)
	storetest.WaitForLockWaiters(t, holder, 1)
	stopping, stopped := make(chan uint64, 1), make(chan struct{})
	go func() {
		defer close(stopped)
		stopping <- goroutinetest.ID()
		stop()
	}()
	id := testwait.Receive(t, "the request to end its renewals", stopping)
	testwait.Until(t, "the request's end to wait for the renewal in flight", func() (string, bool) {
		trace, live := goroutinetest.Trace(id)
		if !live {
			t.Fatal("the request ended while a renewal of its key's lease still waited to write")
		}
		return trace, strings.Contains(trace, "duty.(*Work).Wait")
	})
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release the key: %v", err)
	}
	testwait.Receive(t, "the request to end once its renewal had", stopped)
	var renewed time.Time
	if err := database.Pool.QueryRow(ctx, `select leased_at from request_keys where login = 'alice' and idempotency_key = $1`, keyedBookkeepingKey).Scan(&renewed); err != nil {
		t.Fatalf("read the key's lease: %v", err)
	}
	if !renewed.After(leased) {
		t.Fatalf("the key's lease is of %v once the request ended, want a renewal after %v", renewed, leased)
	}
}

type keyedBookkeepingEnd struct {
	claim    core.RequestKeyClaimForTest
	answered bool
}

type keyedBookkeepingOperation struct {
	name    string
	seed    func(t *testing.T, database *store.Store)
	hold    func(t *testing.T, holder pgx.Tx)
	call    func(served *api.ServerForTest, response *httptest.ResponseRecorder, request *http.Request) keyedBookkeepingEnd
	freed   func(t *testing.T, database *store.Store, end keyedBookkeepingEnd, response *httptest.ResponseRecorder)
	expired func(t *testing.T, end keyedBookkeepingEnd, response *httptest.ResponseRecorder)
}

func TestKeyedBookkeepingWaitsForItsRowsOnTheServerClock(t *testing.T) {
	t.Parallel()
	for _, operation := range keyedBookkeepingOperations() {
		t.Run(operation.name, func(t *testing.T) {
			t.Parallel()
			for _, outcome := range []string{"freed", "expired"} {
				t.Run(outcome, func(t *testing.T) {
					t.Parallel()
					runKeyedBookkeepingCase(t, operation.name+"/"+outcome, operation, outcome == "expired")
				})
			}
		})
	}
}

func runKeyedBookkeepingCase(t *testing.T, name string, operation keyedBookkeepingOperation, expire bool) {
	ctx := context.Background()
	fake := clocktest.New(apitest.FakeClockEpoch)
	deadline := apitest.FakeClockEpoch.Add(core.KeyedBookkeepingForTest)
	database := storetest.Open(t)
	callStore, pid := testserver.OneConnectionStore(t, core.Deps{Store: database})
	served := testserver.DirectServer(core.Deps{Store: callStore, Clock: fake})
	if operation.seed != nil {
		operation.seed(t, database)
	}
	before := requestKeyRow(t, database)
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("%s: begin the holder's transaction: %v", name, err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	operation.hold(t, holder)

	client, cancel := context.WithCancel(ctx)
	cancel()
	request := httptest.NewRequestWithContext(client, http.MethodPost, "/test/a/writes", nil)
	response := httptest.NewRecorder()
	finished := make(chan keyedBookkeepingEnd, 1)
	go func() { finished <- operation.call(served, response, request) }()
	if end, early := storetest.WaitForQueuedBehind(t, holder, pid, finished); early {
		t.Fatalf("%s returned before its backend queued behind the held key: answered=%t attempt=%d status=%d",
			name, end.answered, core.RequestKeyClaimAttemptForTest(&end.claim), response.Code)
	}
	waited := pid()
	if armed, arms := fake.Armed(), fake.Arms(); len(armed) != 1 || !armed[0].Equal(deadline) || arms != 1 {
		t.Fatalf("%s: want one bookkeeping deadline armed on the server clock, at %s after one arm; it holds %v after %d arm(s)",
			name, deadline.Format(time.RFC3339Nano), armed, arms)
	}

	if !expire {
		if err := holder.Rollback(ctx); err != nil {
			t.Fatalf("%s: release the held key: %v", name, err)
		}
		end := testwait.Receive(t, name+" to end once its key was released", finished)
		if armed, arms := fake.Armed(), fake.Arms(); len(armed) != 0 || arms != 1 {
			t.Errorf("%s: its bookkeeping deadline is still pending on the server clock after the call ended: it holds %v after %d arm(s)",
				name, armed, arms)
		}
		operation.freed(t, database, end, response)
		return
	}

	fake.Set(deadline)
	end := testwait.Receive(t, name+" to end once the server clock reached its bookkeeping deadline", finished)
	if operation.expired != nil {
		operation.expired(t, end, response)
	}
	requireRequestKeyRow(t, database, before, name+" ended at its deadline with its key still held")
	testwait.Until(t, fmt.Sprintf("backend %d of %s to leave the queue behind the held key", waited, name), func() (bool, bool) {
		queued, err := storetest.QueuedBehind(ctx, holder, waited)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return queued, !queued
	})
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("%s: release the held key: %v", name, err)
	}
	requireRequestKeyRow(t, database, before, name+" after the holder's rollback")
}

func keyedBookkeepingOperations() []keyedBookkeepingOperation {
	seededAt := time.Now().UTC().Truncate(time.Microsecond)
	seed := func(t *testing.T, database *store.Store) {
		t.Helper()
		if _, err := database.Pool.Exec(context.Background(), `
			insert into request_keys (login, idempotency_key, request_digest, method, path, created_at)
			values ('alice', $1, 'digest', 'POST', '/test/a/writes', $2)
		`, keyedBookkeepingKey, seededAt); err != nil {
			t.Fatalf("seed the key: %v", err)
		}
	}
	lockSeed := func(t *testing.T, holder pgx.Tx) {
		t.Helper()
		var held string
		if err := holder.QueryRow(context.Background(), `
			select idempotency_key from request_keys
			where login = 'alice' and idempotency_key = $1 for update
		`, keyedBookkeepingKey).Scan(&held); err != nil {
			t.Fatalf("lock the seeded key: %v", err)
		}
	}
	seeded := *core.NewRequestKeyClaimForTest(core.RequestKeyClaimFieldsForTest{Login: "alice", Key: keyedBookkeepingKey, Attempt: 1, CreatedAt: seededAt})
	return []keyedBookkeepingOperation{
		{
			name: "claim",
			hold: func(t *testing.T, holder pgx.Tx) {
				t.Helper()
				if _, err := holder.Exec(context.Background(), apitest.KeyedBookkeepingSeed, keyedBookkeepingKey); err != nil {
					t.Fatalf("hold the claim's key: %v", err)
				}
			},
			call: func(served *api.ServerForTest, response *httptest.ResponseRecorder, request *http.Request) keyedBookkeepingEnd {
				claim, answered := api.ServerClaimRequestKeyForTest(served, response, request, "alice", keyedBookkeepingKey, "digest", core.ApiRouteForTest{Sight: core.SightPathForTest}, core.KeyedRouteForTest{})
				return keyedBookkeepingEnd{claim: claim, answered: answered}
			},
			freed: func(t *testing.T, database *store.Store, end keyedBookkeepingEnd, response *httptest.ResponseRecorder) {
				t.Helper()
				if end.answered || core.RequestKeyClaimAttemptForTest(&end.claim) != 1 {
					t.Errorf("claim/freed: answered=%t attempt=%d status=%d body=%s, want the key claimed at attempt 1",
						end.answered, core.RequestKeyClaimAttemptForTest(&end.claim), response.Code, response.Body.String())
				}
				var digest string
				var attempt int
				var leased bool
				if err := database.Pool.QueryRow(context.Background(), `
					select request_digest, attempt, leased_at is not null from request_keys
					where login = 'alice' and idempotency_key = $1
				`, keyedBookkeepingKey).Scan(&digest, &attempt, &leased); err != nil {
					t.Fatalf("claim/freed: read the claimed key: %v", err)
				}
				if digest != "digest" || attempt != 1 || !leased {
					t.Errorf("claim/freed: the key holds digest=%q attempt=%d leased=%t, want digest, 1, true", digest, attempt, leased)
				}
			},
			// The failed insert is answered through refuseKeyed, which for a route with no refusal of
			expired: func(t *testing.T, end keyedBookkeepingEnd, response *httptest.ResponseRecorder) {
				t.Helper()
				if !end.answered || core.RequestKeyClaimAttemptForTest(&end.claim) != 0 || response.Code != http.StatusInternalServerError ||
					apitest.ResponseCode(t, response) != "INTERNAL" {
					t.Errorf("claim/expired: answered=%t attempt=%d status=%d body=%s, want the request answered 500 INTERNAL with no claim",
						end.answered, core.RequestKeyClaimAttemptForTest(&end.claim), response.Code, response.Body.String())
				}
			},
		},
		{
			name: "settlement",
			seed: seed,
			hold: lockSeed,
			call: func(served *api.ServerForTest, response *httptest.ResponseRecorder, request *http.Request) keyedBookkeepingEnd {
				answer := core.NewKeyedAnswerForTest(core.KeyedAnswerFieldsForTest{W: response})
				answer.Header().Set("Content-Type", "text/plain")
				answer.WriteHeader(http.StatusCreated)
				_, _ = answer.Write([]byte("kept answer"))
				api.ServerSettleRequestKeyForTest(served, request.Context(), request, seeded, answer, core.KeySettlementForTest{KeepsAnswer: true})
				return keyedBookkeepingEnd{}
			},
			freed: func(t *testing.T, database *store.Store, _ keyedBookkeepingEnd, _ *httptest.ResponseRecorder) {
				t.Helper()
				var status *int
				var contentType *string
				var body []byte
				var leased bool
				if err := database.Pool.QueryRow(context.Background(), `
					select status, headers->'Content-Type'->>0, response, leased_at is not null from request_keys
					where login = 'alice' and idempotency_key = $1
				`, keyedBookkeepingKey).Scan(&status, &contentType, &body, &leased); err != nil {
					t.Fatalf("settlement/freed: read the settled key: %v", err)
				}
				if status == nil || *status != http.StatusCreated || contentType == nil || *contentType != "text/plain" ||
					string(body) != "kept answer" || leased {
					t.Errorf("settlement/freed: the key holds status=%v Content-Type=%v response=%q leased=%t, want 201, text/plain, the kept answer and no lease",
						status, contentType, body, leased)
				}
			},
		},
		{
			name: "release",
			seed: seed,
			hold: lockSeed,
			call: func(served *api.ServerForTest, _ *httptest.ResponseRecorder, request *http.Request) keyedBookkeepingEnd {
				api.ServerReleaseRequestKeyForTest(served, request.Context(), seeded)
				return keyedBookkeepingEnd{}
			},
			freed: func(t *testing.T, database *store.Store, _ keyedBookkeepingEnd, _ *httptest.ResponseRecorder) {
				t.Helper()
				if row := requestKeyRow(t, database); row != "" {
					t.Errorf("release/freed: the key holds %s, want it deleted", row)
				}
			},
		},
	}
}

func requestKeyRow(t *testing.T, database *store.Store) string {
	t.Helper()
	var row string
	err := database.Pool.QueryRow(context.Background(), `
		select to_jsonb(k)::text from request_keys k where login = 'alice' and idempotency_key = $1
	`, keyedBookkeepingKey).Scan(&row)
	if errors.Is(err, pgx.ErrNoRows) {
		return ""
	}
	if err != nil {
		t.Fatalf("read the key's row: %v", err)
	}
	return row
}

func requireRequestKeyRow(t *testing.T, database *store.Store, before, when string) {
	t.Helper()
	if row := requestKeyRow(t, database); row != before {
		t.Errorf("%s: the key holds %q, want %q, as before the call", when, row, before)
	}
}
