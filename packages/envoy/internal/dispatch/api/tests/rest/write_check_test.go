//go:build testhooks

package rest_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/usecases"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
)

type countedWriteIdentity struct {
	identity.Identity
	reads atomic.Int64
}

func (i *countedWriteIdentity) Login(r *http.Request) (string, error) {
	i.reads.Add(1)
	return i.Identity.Login(r)
}

func newCountedWriteServer(pair *testserver.CheckPair) (*api.ServerForTest, *clocktest.Fake, *countedWriteIdentity) {
	served := testserver.DirectServer((*api.ServerDepsForTest(pair.B.Served)))
	fake := clocktest.New(time.Now())
	api.ServerDepsForTest(served).Clock = fake
	counted := &countedWriteIdentity{Identity: api.ServerDepsForTest(served).Identity}
	api.ServerDepsForTest(served).Identity = counted
	return served, fake, counted
}

// TestTheFirstStoringTransactionUsesTheLastCredentialResolution catches an unconditional
// pre-write resolve, a request-start timestamp, a resolve while a transaction is open, and a
// resolve after one has committed.
func TestTheFirstStoringTransactionUsesTheLastCredentialResolution(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		bodyAge    time.Duration
		beforeOpen time.Duration
		wantReads  int64
	}{
		{name: "fast", wantReads: 1},
		{name: "exactly one second", beforeOpen: time.Second, wantReads: 1},
		{name: "stale", beforeOpen: time.Second + time.Nanosecond, wantReads: 2},
		{name: "fresh late-body answer", bodyAge: 3 * time.Second, beforeOpen: time.Second / 2, wantReads: 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			pair := testserver.NewCheckPair(t, 0)
			pair.CreateSpec(t)
			served, fake, counted := newCountedWriteServer(pair)
			request := httptest.NewRequest(http.MethodPost, "/api/v2/issues/TEST-1/comments", strings.NewReader(`{"body":"Store after admission."}`))
			request.Header = pair.Cookie.Clone()
			handler := api.ServerTrackWriteCredentialForTest(served, func(w http.ResponseWriter, r *http.Request) {
				r = api.ServerWithResolvedCallerForTest(served, r)
				write := api.ServerWithWriteCredentialCheckForTest(served, func(w http.ResponseWriter, r *http.Request) {
					fake.Advance(row.beforeOpen)
					var statements atomic.Int64
					ctx := context.WithValue(poolguard.WithTransactionTracking(r.Context()), apitest.StatementCounterHookKey{}, func(pgx.TraceQueryStartData) {
						statements.Add(1)
					})
					arms := fake.Arms()
					tx, err := api.ServerBeginForTest(served, ctx)
					if err != nil {
						t.Fatalf("begin the first storing transaction: %v", err)
					}
					defer tx.Rollback(ctx)
					fake.Advance(usecases.SignInCommitAgeForTest - row.beforeOpen)
					if _, err := tx.Exec(ctx, `update people set email = email where email = $1`, apitest.CheckPerson); err != nil {
						t.Fatalf("use the admitted transaction: %v", err)
					}
					if nested, err := api.ServerBeginForTest(served, ctx); !errors.Is(err, poolguard.ErrNestedAcquire) {
						if nested != nil {
							_ = nested.Rollback(ctx)
						}
						t.Errorf("a second transaction inside the open one answered %v, want the pool's refusal", err)
					}
					if err := tx.Commit(ctx); err != nil {
						t.Fatalf("commit the first storing transaction: %v", err)
					}
					if row.wantReads == 1 && (statements.Load() != 3 || fake.Arms() != arms) {
						t.Errorf("the fast write sent %d statements and armed %d timers, want BEGIN, its own write and COMMIT, and no timer", statements.Load(), fake.Arms()-arms)
					}
					later, err := api.ServerBeginForTest(served, ctx)
					if err != nil {
						t.Fatalf("begin later work admitted by the first write: %v", err)
					}
					defer later.Rollback(ctx)
					core.WriteJSON(w, http.StatusOK, true)
				})
				ask := api.ServerLateBodyAskForTest(served, r)
				fake.Advance(row.bodyAge)
				if err := ask(); err != nil {
					t.Fatalf("resolve the late body: %v", err)
				}
				write(w, r)
			})
			if response := apitest.ServedBy(handler, request); response.Code != http.StatusOK {
				t.Fatalf("the storing transaction: %d %s", response.Code, response.Body)
			}
			if got := counted.reads.Load(); got != row.wantReads {
				t.Errorf("resolved the credential %d times, want %d", got, row.wantReads)
			}
		})
	}
}

// TestACapabilityCheckResolvesAnOldCredentialOnce sends a comment beside the check, each through its
// own route, with the credential's one second spent before its handler runs. A shared write check that
// also ran before a read-only transaction resolves the capability check's caller a second time.
func TestACapabilityCheckResolvesAnOldCredentialOnce(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, route, target string
		body                map[string]any
		status              int
		wantReads           int64
	}{
		{name: "a capability check", route: "POST " + apitest.CapabilityChecksPath, target: apitest.CapabilityChecksPath, status: http.StatusOK, wantReads: 1,
			body: map[string]any{"command": "dispatch_issue_update", "targets": map[string]string{"issue": "TEST-1"}, "policy": map[string]any{"title": "Renamed after the wait"}}},
		{name: "a comment", route: "POST /api/v2/issues/{key}/comments", target: "/api/v2/issues/TEST-1/comments", status: http.StatusCreated, wantReads: 2,
			body: map[string]any{"body": "Stored after the wait."}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pair := testserver.NewCheckPair(t, 0)
			pair.CreateSpec(t)
			served, fake, counted := newCountedWriteServer(pair)
			routes := api.ServerRoutesForTest(served)
			at := slices.IndexFunc(routes, func(route core.ApiRouteForTest) bool { return route.Method+" "+route.Pattern == row.route })
			if at < 0 {
				t.Fatalf("the table holds no route %s", row.route)
			}
			route := routes[at]
			own := route.Handler
			route.Handler = func(w http.ResponseWriter, r *http.Request) {
				fake.Advance(time.Second + time.Nanosecond)
				own(w, r)
			}
			mux := http.NewServeMux()
			mux.Handle(row.route, api.ServerRouteHandlerForTest(served, route))
			request := apitest.NewDispatchRequest(t, http.MethodPost, row.target, row.body, "")
			request.Header = pair.Cookie.Clone()
			request.Header.Set("Content-Type", "application/json")
			if response := apitest.ServedBy(mux, request); response.Code != row.status {
				t.Fatalf("answered %d %s, want %d", response.Code, response.Body, row.status)
			}
			if got := counted.reads.Load(); got != row.wantReads {
				t.Errorf("resolved the credential %d times, want %d", got, row.wantReads)
			}
		})
	}
}

// TestAWriteThatStoresNothingLeavesItsCredentialCheckDue catches a check spent by a transaction
// that rolled back, never opened, only read, or whose commit failed: the credential can end before the retry.
func TestAWriteThatStoresNothingLeavesItsCredentialCheckDue(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		attempt func(*testing.T, context.Context, *api.ServerForTest)
	}{
		{name: "a rollback", attempt: func(t *testing.T, ctx context.Context, served *api.ServerForTest) {
			tx, err := api.ServerBeginForTest(served, ctx)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			if err := tx.Rollback(ctx); err != nil {
				t.Fatalf("roll back: %v", err)
			}
		}},
		{name: "a begin that fails", attempt: func(t *testing.T, ctx context.Context, served *api.ServerForTest) {
			ended, cancel := context.WithCancel(ctx)
			cancel()
			if tx, err := api.ServerBeginForTest(served, ended); !errors.Is(err, context.Canceled) {
				if tx != nil {
					_ = tx.Rollback(ctx)
				}
				t.Fatalf("begin under an ended context answered %v, want its cancellation", err)
			}
		}},
		{name: "a commit of a transaction that only read", attempt: func(t *testing.T, ctx context.Context, served *api.ServerForTest) {
			tx, err := api.ServerBeginForTest(served, ctx)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			defer tx.Rollback(ctx)
			if err := tx.QueryRow(ctx, `select 1`).Scan(new(int)); err != nil {
				t.Fatalf("read: %v", err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatalf("commit the transaction that only read: %v", err)
			}
		}},
		{name: "a commit that fails", attempt: func(t *testing.T, ctx context.Context, served *api.ServerForTest) {
			tx, err := api.ServerBeginForTest(served, ctx)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			defer tx.Rollback(ctx)
			if _, err := tx.Exec(ctx, `select 1 / 0`); err == nil {
				t.Fatal("the statement that fails the transaction succeeded")
			}
			if err := tx.Commit(ctx); !errors.Is(err, pgx.ErrTxCommitRollback) {
				t.Fatalf("commit the failed transaction answered %v, want %v", err, pgx.ErrTxCommitRollback)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pair := testserver.NewCheckPair(t, 0)
			served, fake, counted := newCountedWriteServer(pair)
			request := httptest.NewRequest(http.MethodPost, "/", nil)
			request.Header = pair.Cookie.Clone()
			handler := api.ServerTrackWriteCredentialForTest(served, func(w http.ResponseWriter, r *http.Request) {
				api.ServerWithWriteCredentialCheckForTest(served, func(w http.ResponseWriter, r *http.Request) {
					row.attempt(t, r.Context(), served)
					if got := counted.reads.Load(); got != 1 {
						t.Fatalf("the fresh credential was resolved %d times by the first attempt, want once", got)
					}
					fake.Advance(apitest.RevokedWithin)
					retry, err := api.ServerBeginForTest(served, r.Context())
					if err != nil {
						t.Fatalf("begin the retry: %v", err)
					}
					defer retry.Rollback(r.Context())
					core.WriteJSON(w, http.StatusOK, true)
				})(w, api.ServerWithResolvedCallerForTest(served, r))
			})
			if response := apitest.ServedBy(handler, request); response.Code != http.StatusOK {
				t.Fatalf("the retried write: %d %s", response.Code, response.Body)
			}
			if got := counted.reads.Load(); got != 2 {
				t.Errorf("resolved the credential %d times, want 2: the retry's was %s old", got, apitest.RevokedWithin)
			}
		})
	}
}

// TestAStoringTransactionWhoseBrokerIsUnavailableIsAnOutage catches treating an
// unavailable broker as revocation, or starting the transaction before the check.
//
// An outage ends no credential, so its late refusal still names the caller, with the cache policy
// that goes with the name, where the next request resolves nobody to name.
func TestAStoringTransactionWhoseBrokerIsUnavailableIsAnOutage(t *testing.T) {
	t.Parallel()
	const token = "a-token-before-its-write"
	fake := clocktest.New(time.Now())
	transport := &lateBroker{clock: fake}
	claim := apitest.NewHeldStatement(t, "insert into request_keys")
	claim.When = func(context.Context, *pgx.Conn) bool { return false }
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Clock: fake, Tracer: claim}, func(options *ciphertoken.Options) {
		options.Now, options.HTTP = fake.Now, &http.Client{Transport: transport}
	})
	caller := testserver.NewBrokerCaller(t)
	rig.Broker.Says(token, apitest.PersonScopedTokenAnswer(caller.Jkt))
	issue := testserver.SeedProject(t, rig, apitest.BrokerTestProject, "Before the transaction").Issue
	write := func() *http.Request {
		request := caller.Presenting(t, http.MethodPost, "/api/v2/issues/"+issue+"/comments", token, map[string]any{"body": "Not stored."})
		request.Header.Set(contracts.IdempotencyKeyHeader, "broker-unavailable-before-write")
		return request
	}
	before := apitest.CountRows(t, rig.Database, `select count(*) from comments`)
	var reached bool
	claim.When = func(context.Context, *pgx.Conn) bool {
		reached = true
		transport.down = true
		fake.StepWall(apitest.RevokedWithin)
		return false
	}
	response := rig.Serve(write())
	if !reached {
		t.Fatal("the request did not claim its key before its storing transaction")
	}
	if after := apitest.CountRows(t, rig.Database, `select count(*) from comments`); after != before {
		t.Errorf("the unavailable broker's request stored %d comments, want none", after-before)
	}
	requireAnsweredAsANewRequest(t, response, rig.Serve(write()), http.StatusServiceUnavailable, "BROKER_UNAVAILABLE")
	if response.Header().Get("Dispatch-Caller") == "" {
		t.Error("the outage's refusal names no caller, want the caller whose credential still lives")
	}
}

// TestTheSharedWriteCheckAdmitsBothDeliveryWriters catches bypassing either
// delivery entry point: a refusal must precede every storing statement, or undo the settings' own.
func TestTheSharedWriteCheckAdmitsBothDeliveryWriters(t *testing.T) {
	t.Parallel()
	pair := testserver.NewCheckPair(t, 0)
	refused := errors.New("refused before storage")
	ctx := store.WithBeforeWrite(t.Context(), func(context.Context) (func(), error) { return nil, refused }, nil)
	if _, err := delivery.PutSettings(ctx, pair.Database.Pool, delivery.DeliverySettings{}, model.Actor{Kind: "system", ID: "test"}); !errors.Is(err, refused) {
		t.Errorf("delivery settings answered %v, want the common check's refusal", err)
	}
	atCommit := store.WithBeforeWrite(t.Context(), nil, func(context.Context, pgx.Tx) error { return refused })
	storable := delivery.DeliverySettings{ProductionJobNames: []string{"release"}}
	if _, err := delivery.PutSettings(atCommit, pair.Database.Pool, storable, model.Actor{Kind: "system", ID: "test"}); !errors.Is(err, refused) {
		t.Errorf("delivery settings answered %v at their commit, want the common check's refusal", err)
	}
	if stored := apitest.CountRows(t, pair.Database, `select count(*) from delivery_settings`); stored != 0 {
		t.Errorf("the refused delivery settings are stored %d times, want none", stored)
	}
	if _, _, err := delivery.RecordDeploy(ctx, pair.Database.Pool, api.ServerDepsForTest(pair.B.Served).Events, model.Deploy{}); !errors.Is(err, refused) {
		t.Errorf("deploy recording answered %v, want the common check's refusal", err)
	}
}

// TestTheSharedWriteCheckLeavesIndependentWorkAlone covers work without a request,
// an approved command change, detached work, and work after a request has ended.
func TestTheSharedWriteCheckLeavesIndependentWorkAlone(t *testing.T) {
	t.Parallel()
	pair := testserver.NewCheckPair(t, 0)
	served, fake, counted := newCountedWriteServer(pair)
	open := func(w http.ResponseWriter, r *http.Request) {
		t.Helper()
		tx, err := api.ServerBeginForTest(served, r.Context())
		if err != nil {
			t.Fatalf("begin independent work: %v", err)
		}
		defer tx.Rollback(r.Context())
		if err := tx.QueryRow(r.Context(), `select 1`).Scan(new(int)); err != nil {
			t.Fatalf("use independent work: %v", err)
		}
		core.WriteJSON(w, http.StatusOK, true)
	}
	request := httptest.NewRequest(http.MethodPost, "/", nil)
	if response := apitest.ServedBy(api.ServerWithWriteCredentialCheckForTest(served, open), request); response.Code != http.StatusOK {
		t.Fatalf("work without a request credential: %d %s", response.Code, response.Body)
	}
	for _, independent := range []struct {
		name   string
		before bool
		ctx    func(context.Context) context.Context
	}{
		{name: "approved command change", before: true, ctx: func(ctx context.Context) context.Context {
			ctx = store.WithBeforeWrite(ctx, func(context.Context) (func(), error) { return nil, errors.New("the outer request's check") }, nil)
			return context.WithValue(ctx, core.GoingMutationKeyForTest{}, &core.GoingRouteMutationForTest{})
		}},
		{name: "detached work", ctx: core.DetachedFromForTest},
	} {
		t.Run(independent.name, func(t *testing.T) {
			handler := api.ServerTrackWriteCredentialForTest(served, func(w http.ResponseWriter, r *http.Request) {
				fake.Advance(apitest.RevokedWithin)
				if independent.before {
					api.ServerWithWriteCredentialCheckForTest(served, open)(w, r.WithContext(independent.ctx(r.Context())))
					return
				}
				api.ServerWithWriteCredentialCheckForTest(served, func(w http.ResponseWriter, r *http.Request) {
					open(w, r.WithContext(independent.ctx(r.Context())))
				})(w, r)
			})
			if response := apitest.ServedBy(handler, request); response.Code != http.StatusOK {
				t.Fatalf("independent work: %d %s", response.Code, response.Body)
			}
		})
	}
	var ended context.Context
	handler := api.ServerTrackWriteCredentialForTest(served, api.ServerWithWriteCredentialCheckForTest(served, func(w http.ResponseWriter, r *http.Request) {
		ended = r.Context()
		core.WriteJSON(w, http.StatusOK, true)
	}))
	apitest.ServedBy(handler, request)
	fake.Advance(apitest.RevokedWithin)
	open(httptest.NewRecorder(), request.WithContext(ended))
	if got := counted.reads.Load(); got != 0 {
		t.Errorf("independent work resolved a request credential %d times, want none", got)
	}
}
