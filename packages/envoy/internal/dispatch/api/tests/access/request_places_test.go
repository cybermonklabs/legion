//go:build testhooks

package access_test

import (
	"context"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/connwait"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func asRequest(ctx context.Context, serve func(ctx context.Context)) {
	accesslog.HandlerOn("/test/places", http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { serve(r.Context()) }),
		nil, slog.New(slog.DiscardHandler), nil).ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, http.MethodGet, "/test/places", nil))
}

func holdAsRequests(t *testing.T, pool *store.Pool) (release func()) {
	t.Helper()
	var held []pgx.Tx
	release = sync.OnceFunc(func() {
		for _, tx := range held {
			_ = tx.Rollback(context.Background())
		}
	})
	testcleanup.Add(t, release)
	for range pool.Config().MaxConns {
		asRequest(testwait.Context(t), func(ctx context.Context) {
			tx, err := pool.Begin(store.WithViewer(ctx, store.Viewer{Person: "alice@example.com", Open: true}))
			if err != nil {
				t.Errorf("hold a connection as a request: %v", err)
				return
			}
			held = append(held, tx)
		})
	}
	return release
}

func requirePlaces(t *testing.T, what string, pool *store.Pool, taken int) {
	t.Helper()
	counted := false
	for _, stats := range pool.Stats() {
		counted = counted || stats.Name == "requests" && stats.Places != nil
		if stats.Places != nil && (stats.Places.Waiting != 0 || stats.Name == "requests" && stats.Places.Taken != taken || stats.Name != "requests" && stats.Places.Taken != 0) {
			t.Errorf("%s: the pool %s has %+v, want %d taken of requests, none of any other, and nobody in line", what, stats.Name, *stats.Places, taken)
		}
	}
	if !counted {
		t.Errorf("%s: the pool counts no places of requests", what)
	}
}

type requestTally struct {
	answered, refusedNew, refusedStarted atomic.Int64
}

func (c *requestTally) request(t *testing.T, ctx context.Context, serve func(ctx context.Context) error) {
	asRequest(ctx, func(ctx context.Context) {
		err := serve(ctx)
		refused, was := connwait.Refused(err)
		switch {
		case err == nil:
			c.answered.Add(1)
		case was && refused.Later:
			c.refusedStarted.Add(1)
		case was:
			c.refusedNew.Add(1)
		case ctx.Err() == nil:
			t.Errorf("a statement failed: %v", err)
		}
	})
}

func (c *requestTally) requireOnlyNewRefused(t *testing.T) {
	t.Helper()
	t.Logf("%d answered, %d refused before they started, %d after", c.answered.Load(), c.refusedNew.Load(), c.refusedStarted.Load())
	if c.answered.Load() == 0 || c.refusedNew.Load() == 0 {
		t.Error("control: the load did not fill the pool")
	}
	if c.refusedStarted.Load() != 0 {
		t.Errorf("%d requests were refused after they had started, want none", c.refusedStarted.Load())
	}
}

// TestAnOverloadRefusesNoRequestThatHasStarted sends far more requests at once than the pool has connections, each with
// several statements, and sends each refused one again.
func TestAnOverloadRefusesNoRequestThatHasStarted(t *testing.T) {
	t.Parallel()
	const clients, statements, each = 400, 5, `select pg_sleep(0.02)`
	bounds := connwait.Bounds{First: 300 * time.Millisecond, Later: time.Second}
	pool := storetest.WithConnectionWaits(t, storetest.Open(t), bounds).Pool
	ctx, stop := context.WithTimeout(testwait.Context(t), 3*time.Second)
	defer stop()
	var tally requestTally
	var running sync.WaitGroup
	for range clients {
		running.Go(func() {
			for ctx.Err() == nil {
				tally.request(t, ctx, func(ctx context.Context) error {
					for range statements {
						if _, err := pool.Exec(ctx, each); err != nil {
							return err
						}
					}
					return nil
				})
			}
		})
	}
	running.Wait()
	tally.requireOnlyNewRefused(t)
	requirePlaces(t, "after the load", pool, 0)
}

// TestABurstOfSignInsRefusesNoRequestThatHasStarted gives each request its first connection at the system pool and its reads
// at the request pool, whose sizes stand to each other as a server's do. A request that is let in has no place at the
// request pool before it comes there, and holds other new ones back until then. The reads take the database times
// of a day's search records in production, as 20 steps of their distribution.
func TestABurstOfSignInsRefusesNoRequestThatHasStarted(t *testing.T) {
	t.Parallel()
	const onSystem, onRequests = 19, 2
	reads := []time.Duration{6, 12, 20, 50, 74, 84, 94, 103, 114, 125, 135, 146, 157, 167, 179, 191, 208, 235, 285, 425}
	var wholeDay time.Duration
	for nth := range reads {
		reads[nth] *= time.Millisecond
		wholeDay += reads[nth]
	}
	shared := onSystem + store.LivePoolSize + store.IndexBuildConnections
	database := storetest.WithConnectionWaits(t, storetest.Open(t), connwait.DefaultBounds, store.WithPoolSizes(store.PoolSizes{Shared: &shared}))
	storetest.AskAsStepTwo(t, database)
	system := database.Pool
	requests, err := store.OpenRequestPool(testwait.Context(t), system, onRequests)
	if err != nil {
		t.Fatalf("open the request pool: %v", err)
	}
	testcleanup.Add(t, requests.Close)
	var tally requestTally
	var running sync.WaitGroup
	draws := rand.New(rand.NewPCG(7287, 0))
	send := func() {
		read := reads[draws.IntN(len(reads))]
		running.Go(func() {
			tally.request(t, testwait.Context(t), func(ctx context.Context) error {
				ctx = requests.GoesOnTo(store.WithViewer(ctx, store.Viewer{Person: "alice@example.com", Open: true}))
				_, err := system.Exec(ctx, `select pg_sleep(0.02)`)
				for _, part := range []float64{0.8, 0.1, 0.1} {
					if err == nil {
						_, err = requests.Exec(ctx, `select pg_sleep($1)`, read.Seconds()*part)
					}
				}
				return err
			})
		})
	}
	for range 3 * onSystem {
		send()
	}
	twiceTheLoad := time.NewTicker(wholeDay / time.Duration(len(reads)) / onRequests / 2)
	defer twiceTheLoad.Stop()
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end); <-twiceTheLoad.C {
		send()
	}
	running.Wait()
	tally.requireOnlyNewRefused(t)
	requirePlaces(t, "after the load, the system's pools", system, 0)
}

func TestANewRequestIsHeldBackByThePoolsThatItsRouteUses(t *testing.T) {
	t.Parallel()
	bounds := connwait.Bounds{First: 300 * time.Millisecond, Later: 10 * time.Second}
	database := storetest.WithConnectionWaits(t, storetest.Open(t), bounds)
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	var requests *store.Store
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Store: database,
		Register: testserver.BesideRequests(t, roles.Load, func(t testing.TB, system *store.Store) *store.Store {
			requests = storetest.RequestAsReleased(t, system)
			return requests
		}, apptest.RegisterModules)})
	handler, agent := rig.Handler, rig.AgentOf(t, apitest.BrokerTestPerson, "CORE")
	apitest.CreateInteractionIssue(t, handler, "CORE", "Held", "The spec.")
	const onRequestPool, onSystemPool, withoutStatement = "/api/v2/projects/CORE/labels", "/api/v2/issues/CORE-1", "/api/v2/me"
	read := func(path string) *httptest.ResponseRecorder {
		answer := httptest.NewRecorder()
		handler.ServeHTTP(answer, apitest.NewDispatchRequest(t, http.MethodGet, path, nil, "alice").WithContext(testwait.Context(t)))
		return answer
	}
	callers := map[string]func(path string) *httptest.ResponseRecorder{
		"a person": read,
		"an agent": func(path string) *httptest.ResponseRecorder { return agent(http.MethodGet, path, nil) },
	}
	requireDone := func(when, path string) {
		t.Helper()
		for caller, read := range callers {
			if answer := read(path); answer.Code != http.StatusOK {
				t.Errorf("%s, GET %s by %s: status=%d body=%s, want 200", when, path, caller, answer.Code, answer.Body)
			}
		}
	}
	requireRefused := func(when, path string) {
		t.Helper()
		for caller, read := range callers {
			began := time.Now()
			apitest.RequireTryAgain(t, when+", GET "+path+" by "+caller, read(path).Result(), apicode.Overloaded)
			if took := time.Since(began); took < bounds.First || took > bounds.Later/2 {
				t.Errorf("%s, GET %s by %s was refused after %s, want the first bound of %s", when, path, caller, took, bounds.First)
			}
		}
	}
	requireDone("while both pools are free", onRequestPool)
	requireDone("while both pools are free", onSystemPool)

	release := holdAsRequests(t, requests.Pool)
	requireRefused("while requests hold the request pool", onRequestPool)
	requireDone("while requests hold the request pool", onSystemPool)
	requireDone("while requests hold the request pool", withoutStatement)
	release()
	requireDone("once the request pool is free again", onRequestPool)

	release = holdAsRequests(t, database.Pool)
	requireRefused("while requests hold the system pool", onSystemPool)
	release()
	requireDone("once the system pool is free again", onSystemPool)
	requirePlaces(t, "at the end", database.Pool, 0)
}

// TestARequestLeavesNoPlaceBehind ends a request in each way that can keep a statement of its own from giving its connection
// back, and then asks the pool how many places are taken.
func TestARequestLeavesNoPlaceBehind(t *testing.T) {
	t.Parallel()
	pool := storetest.WithConnectionWaits(t, storetest.Open(t), connwait.DefaultBounds).Pool
	begin := func(t *testing.T, ctx context.Context) pgx.Tx {
		t.Helper()
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		return tx
	}
	for name, serve := range map[string]func(t *testing.T, ctx context.Context, leave context.CancelFunc){
		"a transaction that commits": func(t *testing.T, ctx context.Context, _ context.CancelFunc) {
			if err := begin(t, ctx).Commit(ctx); err != nil {
				t.Errorf("commit: %v", err)
			}
		},
		"a transaction that is rolled back after an error": func(t *testing.T, ctx context.Context, _ context.CancelFunc) {
			tx := begin(t, ctx)
			if _, err := tx.Exec(ctx, `select 1/0`); err == nil {
				t.Error("control: the statement did not fail")
			}
			if err := tx.Rollback(ctx); err != nil {
				t.Errorf("roll back: %v", err)
			}
		},
		"a handler that panics in a transaction": func(t *testing.T, ctx context.Context, _ context.CancelFunc) {
			tx := begin(t, ctx)
			defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
			panic(http.ErrAbortHandler)
		},
		"a client that leaves while its statement runs": func(t *testing.T, ctx context.Context, leave context.CancelFunc) {
			time.AfterFunc(20*time.Millisecond, leave)
			if _, err := pool.Exec(ctx, `select pg_sleep(30)`); err == nil {
				t.Error("control: the statement ended by itself")
			}
		},
		"a client that had left before its statement": func(t *testing.T, ctx context.Context, leave context.CancelFunc) {
			leave()
			if _, err := pool.Exec(ctx, `select 1`); err == nil {
				t.Error("control: the statement ran")
			}
		},
		"a connection that Postgres ends": func(t *testing.T, ctx context.Context, _ context.CancelFunc) {
			if _, err := pool.Exec(ctx, `select pg_terminate_backend(pg_backend_pid())`); err == nil {
				t.Error("control: the connection lived on")
			}
		},
		"rows that nobody reads to their end": func(t *testing.T, ctx context.Context, _ context.CancelFunc) {
			rows, err := pool.Query(ctx, `select generate_series(1, 100000)`)
			if err != nil {
				t.Fatalf("query: %v", err)
			}
			rows.Next()
			rows.Close()
		},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, leave := context.WithCancel(testwait.Context(t))
			defer leave()
			func() {
				defer func() { _ = recover() }()
				asRequest(ctx, func(ctx context.Context) { serve(t, ctx, leave) })
			}()
			testwait.Eventually(t, "the request's place to come back", func() bool {
				places := pool.Stats()[0].Places
				return places != nil && *places == connwait.PlaceCounts{Size: places.Size}
			})
		})
	}
}

// TestARequestThatHoldsNoConnectionHoldsNobodyBack lets one request have or wait for a connection at a time. A socket that
// stays open beside it, and the reads that one request sends the server itself, each need their own.
func TestARequestThatHoldsNoConnectionHoldsNobodyBack(t *testing.T) {
	t.Parallel()
	bounds := connwait.Bounds{First: 5 * time.Second, Later: 5 * time.Second}
	database := storetest.WithConnectionWaits(t, storetest.Open(t), bounds, store.WithRequestShare(0.01))
	handler, _, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: database, Register: apptest.RegisterModules})
	apitest.CreateReferenceAPIProject(t, handler, "CORE")
	reads := url.Values{}
	for _, title := range []string{"Lamp oil", "Harbour pilots", "Fog signal"} {
		issue := apitest.CreateIssue(t, handler, map[string]any{"project": "CORE", "title": title, "spec": "The spec."}, "alice")
		reads.Add("read", "/api/v2/issues/"+issue.Key)
	}
	server := httptest.NewServer(handler)
	testcleanup.Add(t, server.Close)

	socket, _, err := apitest.DialLive(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/live?web_build=dev", apitest.AsUser("alice"))
	if err != nil {
		t.Fatalf("open a live socket: %v", err)
	}
	defer func() { _ = socket.Close() }()

	path := "/api/v2/reference-reads?" + reads.Encode()
	answer := httptest.NewRecorder()
	handler.ServeHTTP(answer, apitest.NewDispatchRequest(t, http.MethodGet, path, nil, "alice").WithContext(testwait.Context(t)))
	if answer.Code != http.StatusOK {
		t.Fatalf("with one place and an open socket, GET %s: %d %s, want 200", path, answer.Code, answer.Body)
	}
	answered := apitest.DecodeBody[core.Page[graph.ReferenceRead]](t, answer).Items
	if len(answered) != len(reads["read"]) {
		t.Errorf("GET %s answers %d reads, want %d", path, len(answered), len(reads["read"]))
	}
	for _, read := range answered {
		if read.Status != http.StatusOK {
			t.Errorf("with one place and an open socket, the read of %s beside the others: %d %s, want 200", read.Read, read.Status, read.Body)
		}
	}
	for _, stats := range database.Pool.Stats() {
		if stats.Name == "requests" && (stats.Places == nil || stats.Places.Size != 1) {
			t.Errorf("control: the pool has %+v, want a limit of one place", stats.Places)
		}
	}
}
