//go:build testhooks

package routes

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/connwait"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type refusable func(t *testing.T) (handler http.Handler, request func() *http.Request)

type pooledMemberships struct {
	*memoryPeopleStore
	pool *store.Pool
}

func (p pooledMemberships) Membership(ctx context.Context, email string) (auth.PersonMembership, bool, error) {
	if _, err := p.pool.Exec(ctx, `select 1`); err != nil {
		return auth.PersonMembership{}, false, fmt.Errorf("read the membership: %w", err)
	}
	return p.memoryPeopleStore.Membership(ctx, email)
}

func refusableCallback(change func(rig *signInRig, pool *store.Pool, options *AppContextOptions)) refusable {
	return func(t *testing.T) (http.Handler, func() *http.Request) {
		t.Helper()
		rig, pool := newDomainSignInRig(t), storetest.Open(t).Pool
		handler := rig.rebuilt(t, func(options *AppContextOptions) { change(rig, pool, options) })
		return handler, func() *http.Request { return callbackRequest(t, rig, googleClaims("subject-1")) }
	}
}

func refusableDevSignIn(stores func(pool *store.Pool) (auth.PeopleStore, auth.SessionStore)) refusable {
	return func(t *testing.T) (http.Handler, func() *http.Request) {
		t.Helper()
		people, sessions := stores(storetest.Open(t).Pool)
		return devSignInRouterOn(t, people, sessions), func() *http.Request {
			return devSignInRequest(t, devSignInOrigin+"/auth/_dev/signin?login=alice")
		}
	}
}

func refusableSignedIn(method, target string) refusable {
	return func(t *testing.T) (http.Handler, func() *http.Request) {
		t.Helper()
		database := storetest.Open(t)
		sessions := peoplestore.NewPgSessionStore(database.Pool)
		intake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusAccepted) }))
		t.Cleanup(intake.Close)
		handler := storeRouterWith(t, database, func(people *peoplestore.PgPeopleStore) identity.Identity {
			return identity.CookieIdentity{SigningKey: testSigningKey, Sessions: sessions, Principals: people}
		}, func(options *AppContextOptions) {
			options.Sessions = sessions
			options.RUM = rumFixtureConfig(t, intake)
		})
		people := peoplestore.NewPgPeopleStore(database.Pool, testSigningKey, nil)
		run, err := people.SignInPrincipal(t.Context(), linkEmail, "fixture-refresh-token", "Alice", linkPrincipal)
		if err != nil {
			t.Fatalf("sign in: %v", err)
		}
		generation, err := sessions.EnsureSession(t.Context(), linkEmail)
		if err != nil {
			t.Fatalf("open the session: %v", err)
		}
		session, binding := auth.IssuePrincipalSession(linkEmail, generation, run, testSigningKey, false)
		return handler, func() *http.Request {
			request := httptest.NewRequest(method, refusalOrigin+target, strings.NewReader("fixture"))
			request.Header.Set("Origin", refusalOrigin)
			for _, header := range []string{session, binding} {
				cookie, err := http.ParseSetCookie(header)
				if err != nil {
					t.Fatalf("read a sign-in cookie: %v", err)
				}
				request.AddCookie(cookie)
			}
			return request
		}
	}
}

func refusableLink(request func(t *testing.T, rig linkCompletionRig) *http.Request) refusable {
	return func(t *testing.T) (http.Handler, func() *http.Request) {
		t.Helper()
		rig := newLinkCompletionRigOn(t, &linkGitHub{}, nil, nil, func(ctx *AppContext) {
			sessions := peoplestore.NewPgSessionStore(ctx.Store.Pool)
			for range linkGeneration {
				if err := sessions.RevokeSessions(t.Context(), linkEmail); err != nil {
					t.Fatalf("bring the session to the cookies' generation: %v", err)
				}
			}
			ctx.Sessions = sessions
			ctx.Identity = identity.CookieIdentity{SigningKey: testSigningKey, Sessions: sessions,
				Principals: linkPrincipals{email: linkEmail, run: linkRun, principal: linkPrincipal}}
		})
		return rig.handler, func() *http.Request { return request(t, rig) }
	}
}

func startedLinkCompletion(t *testing.T, rig linkCompletionRig) *http.Request {
	t.Helper()
	flow := rig.startAt(t, linkOrigin, rig.cookies)
	form := url.Values{"code": {"the-code"}, "state": {flow.state}}.Encode()
	request := httptest.NewRequest(http.MethodPost, linkOrigin+githubLinkCompletePath, strings.NewReader(form))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Origin", linkOrigin)
	for _, cookie := range slices.Concat(rig.cookies, []*http.Cookie{flow.cookie}) {
		request.AddCookie(cookie)
	}
	return request
}

func refusableAsset(t *testing.T) (http.Handler, func() *http.Request) {
	t.Helper()
	pool := storetest.SingleConnection(t, storetest.Open(t)).Pool
	handler, _ := newTestRouterWith(t, func(options *AppContextOptions) {
		options.WebDistDir = t.TempDir()
		options.AssetStore = absentAssets{pool}
	})
	held, err := pool.Acquire(t.Context())
	if err != nil {
		t.Fatalf("hold the pool's one connection: %v", err)
	}
	t.Cleanup(held.Release)
	requests := 0
	return handler, func() *http.Request {
		if requests++; requests > 1 {
			held.Release()
		}
		return httptest.NewRequest(http.MethodGet, refusalOrigin+"/assets/gone.js", nil)
	}
}

//nolint:paralleltest // captureDebugLog replaces the default logger and accesslog output.
func TestARefusedWaitForAConnectionIsAnsweredToTryAgain(t *testing.T) {
	for _, row := range []struct {
		name    string
		waits   int
		answers int
		outside bool
		shared  bool
		again   string
		open    refusable
	}{
		{"the callback records the sign-in", 2, http.StatusFound, true, false, "/auth/start?next=%2F", refusableCallback(func(_ *signInRig, pool *store.Pool, options *AppContextOptions) {
			options.People = peoplestore.NewPgPeopleStore(pool, testSigningKey, nil)
		})},
		{"the callback ensures the session", 1, http.StatusFound, true, false, "/auth/start?next=%2F", refusableCallback(func(_ *signInRig, pool *store.Pool, options *AppContextOptions) {
			options.Sessions = peoplestore.NewPgSessionStore(pool)
		})},
		{"the callback reads the account it recorded", 1, http.StatusFound, true, false, "/auth/start?next=%2F", refusableCallback(func(rig *signInRig, pool *store.Pool, options *AppContextOptions) {
			options.People = pooledMemberships{rig.people, pool}
		})},
		{"the dev sign-in records the person", 1, http.StatusFound, false, false, "", refusableDevSignIn(func(pool *store.Pool) (auth.PeopleStore, auth.SessionStore) {
			return peoplestore.NewPgPeopleStore(pool, testSigningKey, nil), &memorySessionStore{generations: map[string]int64{}}
		})},
		{"the dev sign-in ensures the session", 1, http.StatusFound, false, false, "", refusableDevSignIn(func(pool *store.Pool) (auth.PeopleStore, auth.SessionStore) {
			return newMemoryPeople(), peoplestore.NewPgSessionStore(pool)
		})},
		{"logout", 2, http.StatusOK, false, false, "", refusableSignedIn(http.MethodPost, "/auth/logout")},
		{"whoami", 3, http.StatusOK, false, false, "", refusableSignedIn(http.MethodGet, "/auth/whoami")},
		{"the RUM forward", 2, http.StatusAccepted, false, false, "", refusableSignedIn(http.MethodPost, rumForwardPath+rumForwardTarget("/api/v2/rum"))},
		{"the GitHub proxy", 2, http.StatusServiceUnavailable, false, false, "", refusableSignedIn(http.MethodGet, "/api/github/rest/repos/acme/web/pulls/1")},
		{"a GitHub link starts", 2, http.StatusOK, false, false, githubLinkSettingsPage, refusableLink(func(_ *testing.T, rig linkCompletionRig) *http.Request {
			return linkStartRequest(linkOrigin, rig.cookies)
		})},
		{"a GitHub link completes", 2, http.StatusOK, false, false, "", refusableLink(startedLinkCompletion)},
		{"a retained asset", 1, http.StatusNotFound, false, true, "", refusableAsset},
	} {
		for _, accept := range []string{"", browserAccept} {
			page := accept != ""
			if page && row.again == "" {
				continue
			}
			t.Run(fmt.Sprintf("%s, page %t", row.name, page), func(t *testing.T) {
				handler, next := row.open(t)
				logged := captureDebugLog(t)
				for nth := 1; ; nth++ {
					request := next()
					request.Header.Set("Accept", accept)
					ctx, refused := connwait.RefuseWait(request.Context(), nth)
					mark := logged.Len()
					response := httptest.NewRecorder()
					handler.ServeHTTP(response, request.WithContext(ctx))
					written := logged.String()[mark:]
					if faults := linesHolding(written, " level=ERROR "); len(faults) != 0 {
						t.Errorf("wait %d refused: it wrote ERROR lines:\n%s", nth, strings.Join(faults, "\n"))
					}
					if !refused.Reached() {
						if nth <= row.waits || response.Code != row.answers {
							t.Fatalf("%d waits, then %d %s; want at least %d waits and %d", nth-1, response.Code, response.Body.String(), row.waits, row.answers)
						}
						return
					}
					want, says := apicode.DatabaseBusy, "Dispatch is overloaded and could not"
					if (nth == 1 || row.shared) && !row.outside {
						want, says = apicode.Overloaded, "Dispatch is overloaded, and nothing of this request ran."
					}
					what := fmt.Sprintf("wait %d refused", nth)
					requireRetrySoon(t, what, response, want)
					if page {
						requireRefusalPage(t, request.Host, response, want.Name(), says, row.again)
					} else {
						requireRefusalCode(t, what, response, want)
					}
					lines := accesslogtest.Lines(written)
					if len(lines) != 1 {
						t.Fatalf("wait %d refused: %d access-log lines, want one:\n%s", nth, len(lines), written)
					}
					carries(t, lines[0], "status="+strconv.Itoa(want.Status()), "code="+want.Name())
				}
			})
		}
	}
}

func requireRetrySoon(t *testing.T, what string, response *httptest.ResponseRecorder, want apicode.Code) {
	t.Helper()
	if response.Code != want.Status() {
		t.Fatalf("%s: answered %d %s, want %d %s", what, response.Code, response.Body.String(), want.Status(), want.Name())
	}
	if after := response.Header().Get("Retry-After"); !slices.Contains([]string{"1", "2", "3"}, after) {
		t.Errorf("%s: Retry-After %q, want 1 to 3 s", what, after)
	}
	if location := response.Header().Get("Location"); location != "" || sessionCookieOf(response) != nil {
		t.Errorf("%s: Location %q and session cookie %v, want neither", what, location, sessionCookieOf(response))
	}
}

func requireRefusalCode(t *testing.T, what string, response *httptest.ResponseRecorder, want apicode.Code) {
	t.Helper()
	if code := errorCodeOf(t, response); code != want.Name() {
		t.Errorf("%s: code %s, want %s", what, code, want.Name())
	}
}

func TestWhoamiIsRefusedWhereOnlyThePoolOfTheSafeHorizonIsBusy(t *testing.T) {
	t.Parallel()
	bounds := connwait.Bounds{First: 200 * time.Millisecond, Later: 400 * time.Millisecond}
	database := storetest.WithConnectionWaits(t, storetest.Open(t), bounds)
	handler := storeRouter(t, database)
	horizon, err := database.Pool.Horizon()
	if err != nil {
		t.Fatal(err)
	}
	release := storetest.HoldConnections(t, horizon, 0)
	const what = "whoami with no connection to read the horizon"
	response := serveWhoami(testwait.Context(t), handler)
	requireRetrySoon(t, what, response, apicode.DatabaseBusy)
	requireRefusalCode(t, what, response, apicode.DatabaseBusy)
	release()
	askWhoami(t, handler)
}
