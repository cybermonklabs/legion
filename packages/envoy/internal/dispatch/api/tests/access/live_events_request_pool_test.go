//go:build testhooks

package access_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func besideRequests(t *testing.T, roles *storetest.RequestRoles, open func(testing.TB, *store.Store) *store.Store, register testserver.RegisterServer) testserver.RegisterServer {
	return func(mux api.RouteMux, lifetime context.Context, deps core.Deps) *api.ServerForTest {
		t.Helper()
		deps.Requests = open(t, deps.Store)
		return register(watchedRoutes{mux, roles}, lifetime, deps)
	}
}

type watchedRoutes struct {
	api.RouteMux
	roles *storetest.RequestRoles
}

func (routes watchedRoutes) Handle(pattern string, handler http.Handler) {
	routes.RouteMux.Handle(pattern, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.ServeHTTP(w, r.WithContext(routes.roles.Watch(r.Context(), pattern)))
	}))
}

func (routes watchedRoutes) HandleFunc(pattern string, handler func(http.ResponseWriter, *http.Request)) {
	routes.Handle(pattern, http.HandlerFunc(handler))
}

// TestAFullMembersPageIsTheSameBesideARequestPoolWhileRowSecurityIsOff replays one log to a full member from two servers, one
// of them with a request pool. The member's token lacks the person's scope, so the page asks the database about the direct
// message. Both send the same frames, with as many questions, and none of them on the request pool.
func TestAFullMembersPageIsTheSameBesideARequestPoolWhileRowSecurityIsOff(t *testing.T) {
	t.Parallel()
	const toAgent, last = "A message to an agent", "The last mark in the log"
	database := storetest.Open(t)
	serve := func(register testserver.RegisterServer) (*liveVisibilityWorld, *apitest.PoolStatements) {
		statements := &apitest.PoolStatements{}
		return &liveVisibilityWorld{LiveSocketRig: testserver.NewLiveSocketRig(t, testserver.TestServerOptions{
			Register: register, Store: apitest.TracePublicSocketStore(t, database, statements), LiveSocketPingClock: clocktest.Held(), LiveSocketClock: clocktest.Held(),
		}, nil)}, statements
	}
	alone, aloneSent := serve(apptest.RegisterModules)
	beside, besideSent := serve(besideRequests(t, &storetest.RequestRoles{}, storetest.RequestAsReleased, apptest.RegisterModules))
	testserver.CreatePlainIssue(t, alone.Handler, "ALPHA")
	apitest.SeedSession(t, database, liveAgentOfBoth, "ALPHA")
	alone.messageAgent(t, liveAgentOfBoth, toAgent)
	alone.comment(t, "ALPHA-1", last)
	token := apitest.MintPersonalToken(t, alone.Handler, "alice", "reads without the person scope", []string{}).Token

	page := func(world *liveVisibilityWorld, statements *apitest.PoolStatements) (frames string, questions, asRequests int) {
		t.Helper()
		testserver.SettleServed(t, world.Served)
		from := statements.Count()
		client := world.DialBuild(t, "dev", apitest.WithBearer(token))
		testserver.SubscribeEvents(t, client, "events", new(int64(0)))
		frames = string(accessCaseFeedThrough(t, client, "events", last, func(frame []byte) bool {
			return strings.Contains(string(frame), last)
		}))
		for _, statement := range statements.Since(from) {
			if strings.Contains(statement.Sql, "as asked(id, created_at)") {
				questions++
			}
			if strings.Contains(statement.Sql, "dispatch_role_for_build(") {
				asRequests++
			}
		}
		return frames, questions, asRequests
	}
	want, asked, _ := page(alone, aloneSent)
	if asked == 0 || !strings.Contains(want, toAgent) {
		t.Fatalf("the page asks the database %d times and brings %s, want a question and %q", asked, want, toAgent)
	}
	if got, questions, asRequests := page(beside, besideSent); got != want || questions != asked || asRequests != 0 {
		t.Errorf("beside a request pool the page asks %d times, %d of its statements on that pool, and brings\n%s\nwant %d, none, and\n%s", questions, asRequests, got, asked, want)
	}
}
