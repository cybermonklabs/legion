package routes

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func endedAsItsClientLeft(ctx context.Context, leave func()) error {
	leave()
	<-ctx.Done()
	return fmt.Errorf("run the statement: %w", ctx.Err())
}

type leavingRecord struct {
	*memoryPeopleStore
	leave func()
}

func (p leavingRecord) Record(ctx context.Context, _ string) error {
	return endedAsItsClientLeft(ctx, p.leave)
}

func (p leavingRecord) SignIn(ctx context.Context, _, _, _ string) error {
	return endedAsItsClientLeft(ctx, p.leave)
}

type leavingMembership struct {
	*memoryPeopleStore
	leave func()
}

func (p leavingMembership) Membership(ctx context.Context, _ string) (auth.PersonMembership, bool, error) {
	return auth.PersonMembership{}, false, endedAsItsClientLeft(ctx, p.leave)
}

type leavingSessions struct {
	*memorySessionStore
	leave func()
}

func (s leavingSessions) EnsureSession(ctx context.Context, _ string) (int64, error) {
	return 0, endedAsItsClientLeft(ctx, s.leave)
}

type leavingPrincipals struct {
	linkPrincipals
	leave func()
}

func (p leavingPrincipals) BoundPrincipal(ctx context.Context, _, _ string) (auth.Principal, bool, error) {
	return auth.Principal{}, false, endedAsItsClientLeft(ctx, p.leave)
}

func callbackRequest(t *testing.T, rig *signInRig, claims map[string]any) *http.Request {
	t.Helper()
	rig.issuer.SignInAs(claims)
	authURL, stateCookie := rig.start(t, "http://dispatch.test/auth/start")
	code, state := rig.issuer.Authorize(t, authURL.String())
	request := httptest.NewRequest(http.MethodGet, "http://dispatch.test/auth/callback?"+url.Values{"code": {code}, "state": {state}}.Encode(), nil)
	request.AddCookie(stateCookie)
	return request
}

func onceWaitedFor(t *testing.T, database *store.Store, lock string, then func()) {
	t.Helper()
	holder, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the transaction that holds %s: %v", lock, err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(t.Context(), "lock table "+lock); err != nil {
		t.Fatalf("hold %s: %v", lock, err)
	}
	go func() {
		defer then()
		testwait.Eventually(t, "the request to wait for "+lock, func() bool {
			var waits bool
			err := holder.QueryRow(context.Background(), `select exists (select from pg_locks
				where not granted and pg_backend_pid() = any(pg_blocking_pids(pid)))`).Scan(&waits)
			return err != nil || waits
		})
	}()
}

//nolint:paralleltest // captureDebugLog replaces the default logger and accesslog output.
func TestASignInOrALinkWhoseClientLeavesWritesNoErrorLine(t *testing.T) {
	for _, row := range []struct {
		name, route string
		answers     int
		open        func(t *testing.T, leave func()) (http.Handler, *http.Request)
	}{
		{"the callback records the sign-in", "/auth/callback", http.StatusInternalServerError, func(t *testing.T, leave func()) (http.Handler, *http.Request) {
			rig := newSignInRig(t, "")
			handler := rig.rebuilt(t, func(options *AppContextOptions) { options.People = leavingRecord{rig.people, leave} })
			return handler, callbackRequest(t, rig, personClaims(rigGroup))
		}},
		{"the callback ensures the session", "/auth/callback", http.StatusInternalServerError, func(t *testing.T, leave func()) (http.Handler, *http.Request) {
			rig := newSignInRig(t, "")
			handler := rig.rebuilt(t, func(options *AppContextOptions) { options.Sessions = leavingSessions{rig.sessions, leave} })
			return handler, callbackRequest(t, rig, personClaims(rigGroup))
		}},
		{"the callback reads the account it recorded", "/auth/callback", http.StatusInternalServerError, func(t *testing.T, leave func()) (http.Handler, *http.Request) {
			rig := newDomainSignInRig(t)
			handler := rig.rebuilt(t, func(options *AppContextOptions) { options.People = leavingMembership{rig.people, leave} })
			return handler, callbackRequest(t, rig, googleClaims("subject-1"))
		}},
		{"the dev sign-in records the person", "/auth/_dev/signin", http.StatusInternalServerError, func(t *testing.T, leave func()) (http.Handler, *http.Request) {
			sessions := &memorySessionStore{generations: map[string]int64{}}
			return devSignInRouterOn(t, leavingRecord{newMemoryPeople(), leave}, sessions), devSignInRequest(t, devSignInOrigin+"/auth/_dev/signin?login=alice")
		}},
		{"whoami reads the browser's sign-in", "/auth/whoami", http.StatusInternalServerError, func(t *testing.T, leave func()) (http.Handler, *http.Request) {
			handler, _ := newTestRouterWith(t, func(options *AppContextOptions) {
				options.Identity = identity.CookieIdentity{SigningKey: testSigningKey, Principals: leavingPrincipals{leave: leave},
					Sessions: &memorySessionStore{generations: map[string]int64{linkEmail: linkGeneration}}}
			})
			request := httptest.NewRequest(http.MethodGet, "http://dispatch.test/auth/whoami", nil)
			for _, cookie := range signedInAt(t, linkGeneration) {
				request.AddCookie(cookie)
			}
			return handler, request
		}},
		{"whoami reads the event log's head", "/auth/whoami", http.StatusServiceUnavailable, func(t *testing.T, leave func()) (http.Handler, *http.Request) {
			_, ctx := newTestRouter(t)
			leaving := *ctx
			leaving.eventHead = func(ctx context.Context) (int64, error) { return 0, endedAsItsClientLeft(ctx, leave) }
			handler, background := New(&leaving, api.Register, roles.All)
			cleanupRouterBackground(t, background)
			request := httptest.NewRequest(http.MethodGet, "http://dispatch.test/auth/whoami", nil)
			request.Header.Set(identity.UserHeader, signedInLogin)
			return handler, request
		}},
		{"a GitHub link starts", githubLinkStartPath, http.StatusInternalServerError, func(t *testing.T, leave func()) (http.Handler, *http.Request) {
			rig := newLinkCompletionRig(t, &linkGitHub{})
			onceWaitedFor(t, rig.database, "github_pending_links in exclusive mode", leave)
			return rig.handler, linkStartRequest(linkOrigin, rig.cookies)
		}},
		{"a GitHub link completes", githubLinkCompletePath, http.StatusInternalServerError, func(t *testing.T, leave func()) (http.Handler, *http.Request) {
			rig := newLinkCompletionRig(t, &linkGitHub{})
			flow := rig.startAt(t, linkOrigin, rig.cookies)
			onceWaitedFor(t, rig.database, "github_pending_links in exclusive mode", leave)
			form := url.Values{"code": {"the-code"}, "state": {flow.state}}.Encode()
			request := httptest.NewRequest(http.MethodPost, linkOrigin+githubLinkCompletePath, strings.NewReader(form))
			request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			request.Header.Set("Origin", linkOrigin)
			for _, cookie := range append(rig.cookies, flow.cookie) {
				request.AddCookie(cookie)
			}
			return rig.handler, request
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			client, leave := context.WithCancel(t.Context())
			defer leave()
			handler, request := row.open(t, leave)
			logged := captureDebugLog(t)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request.WithContext(client))
			requireClosedByItsClient(t, logged, row.route)
			if response.Code != row.answers {
				t.Errorf("answered %d %s, want %d", response.Code, response.Body.String(), row.answers)
			}
		})
	}
}

func requireClosedByItsClient(t *testing.T, logged *logBuffer, route string) {
	t.Helper()
	written := logged.String()
	lines := routeLinesIn(written, route)
	if len(lines) != 1 {
		t.Fatalf("the request wrote %d access-log lines under %s, want one:\n%s", len(lines), route, written)
	}
	carries(t, lines[0], "status=499")
	if faults := linesHolding(written, " level=ERROR "); len(faults) != 0 {
		t.Errorf("it wrote ERROR lines for a client that left:\n%s", strings.Join(faults, "\n"))
	}
	if closes := linesHolding(written, `level=DEBUG msg="dispatch: request closed by its client"`); len(closes) != 1 {
		t.Errorf("it wrote %d lines saying its client closed it, want one:\n%s", len(closes), written)
	}
}
