//go:build testhooks

package routes

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const answerAfterLimit = 10 * time.Second

type deadlineRecorder struct {
	*httptest.ResponseRecorder
	writeBy time.Time
}

func (r *deadlineRecorder) SetWriteDeadline(at time.Time) error {
	r.writeBy = at
	return nil
}

func (r *deadlineRecorder) SetReadDeadline(time.Time) error { return nil }

func TestEveryRootRouteButTheSocketsHasTheRunLimit(t *testing.T) {
	t.Parallel()
	arrived := time.Date(2026, time.December, 1, 0, 0, 0, 0, time.UTC)
	ctx := roleTestContext(t, false)
	ctx.apiDeps.RunLimitClock = clocktest.New(arrived)
	handler, background := New(ctx, api.Register, roles.All)
	cleanupRouterBackground(t, background)
	unlimited := map[string]bool{
		"GET /ws/live":                        true,
		"GET /ws/doc/x":                       true,
		"GET /api/v2/going-requests/x/stream": true,
	}
	asked := map[string]bool{"GET /api/v2/issues/X": true, "PATCH /api/v2/issues/X": true, "GET /api/v2/going-requests/x/stream": true}
	for _, row := range routing.All() {
		if row.Mux == routing.RouterMux {
			asked[orGet(row.Method)+" "+strings.ReplaceAll(row.Pattern, "{room}", "x")] = true
		}
	}
	for route := range unlimited {
		if !asked[route] {
			t.Errorf("%s is no route of the router", route)
		}
	}
	for route := range asked {
		method, path, _ := strings.Cut(route, " ")
		request := devSignInRequest(t, devSignInOrigin+path)
		request.Method = method
		answer := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
		handler.ServeHTTP(answer, request)
		var want time.Time
		if !unlimited[route] {
			want = arrived.Add(contracts.IdempotencyRunLimit)
			if method != http.MethodGet {
				want = want.Add(answerAfterLimit)
			}
		}
		if !answer.writeBy.Equal(want) {
			t.Errorf("%s (answered %d) has to be written by %v, want %v", route, answer.Code, answer.writeBy, want)
		}
	}
}

func orGet(method string) string {
	if method == "" {
		return http.MethodGet
	}
	return method
}

func TestAHeldRootHandlerEndsAtTheRunLimitAndALiveSocketGoesOn(t *testing.T) {
	t.Parallel()
	arrived := time.Date(2026, time.December, 1, 0, 0, 0, 0, time.UTC)
	runs := clocktest.New(arrived)
	database := storetest.Open(t)
	type heldWhoamiKey struct{}
	entered := make(chan context.Context, 1)
	served := storeAppContext(t, database, func(people *peoplestore.PgPeopleStore) identity.Identity {
		signedIn := identity.HeaderIdentity{People: people}
		return signInStub(func(request *http.Request) (string, error) {
			if request.Context().Value(heldWhoamiKey{}) == true {
				entered <- request.Context()
			}
			return signedIn.Login(request)
		})
	})
	served.apiDeps.RunLimitClock = runs
	handler := serveAppContext(t, served)
	server := httptest.NewServer(handler)
	t.Cleanup(func() { testwait.Returns(t, "the live socket's HTTP server to close", server.Close) })
	createProject(t, handler, "BEFORE")
	head := askWhoami(t, handler).EventHead
	conn, _, err := gws.DefaultDialer.DialContext(testwait.Context(t), "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/live?"+contracts.LiveSocketWebBuildParam+"=dev",
		http.Header{"X-Dispatch-User": {"alice@d.example"}})
	if err != nil {
		t.Fatalf("open the live socket: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	holder, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.WithoutCancel(t.Context())) })
	if _, err := holder.Exec(t.Context(), `lock table people in access exclusive mode`); err != nil {
		t.Fatalf("hold the people: %v", err)
	}
	request := context.WithValue(t.Context(), heldWhoamiKey{}, true)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- serveWhoami(request, handler) }()
	limit := arrived.Add(contracts.IdempotencyRunLimit)
	storetest.WaitForLockWaiters(t, holder, 1)
	held := testwait.Receive(t, "the held whoami to enter sign-in", entered)
	runs.Set(limit.Add(-time.Nanosecond))
	if err := held.Err(); err != nil {
		t.Fatalf("the held whoami's context ended before its run limit: %v", err)
	}
	select {
	case early := <-answered:
		t.Fatalf("the held whoami answered %d %s before its run limit", early.Code, early.Body)
	default:
	}
	runs.Set(limit)
	if err := held.Err(); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the held whoami's context at the run limit = %v, want context.DeadlineExceeded", err)
	}
	if answer := testwait.Receive(t, "the held whoami to end at the run limit", answered); answer.Code < http.StatusInternalServerError {
		t.Errorf("a whoami held past the run limit answered %d %s, want a server's error", answer.Code, answer.Body)
	}
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatalf("let the people go: %v", err)
	}

	createProject(t, handler, "AFTER")
	if err := conn.WriteJSON(map[string]any{
		"type": "subscribe", "sub": "events", "view": map[string]string{"kind": "events"}, "resume": map[string]string{"since": head},
	}); err != nil {
		t.Fatalf("subscribe to the event feed: %v", err)
	}
	if started := readFrame(t, conn, "the event feed's events_start"); started.Type != "events_start" {
		t.Fatalf("the socket's first frame = %s, want events_start", started.Data)
	}
	var frame core.LiveEventFrame
	delivered := readFrame(t, conn, "an event committed after the run limit")
	if err := json.Unmarshal(delivered.Data, &frame); err != nil || delivered.Type != "event" || !strings.Contains(string(frame.Event), `"AFTER"`) {
		t.Errorf("the socket's frame after the run limit = %s (%v), want AFTER's event", delivered.Data, err)
	}
}
