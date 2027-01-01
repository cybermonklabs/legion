package routes

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/roles"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/peoplestore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func conflictFirst(t *testing.T, database *store.Store, table string, times int) (written func() int64) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `
		create sequence if not exists attempted_writes;
		alter sequence attempted_writes restart;
		create or replace function conflict_first() returns trigger language plpgsql as $$
		begin
			if nextval('attempted_writes') <= `+strconv.Itoa(times)+` then raise exception using errcode = '40001'; end if;
			return new;
		end $$;
		create or replace trigger conflict_first before insert or update on `+table+` for each row execute function conflict_first()`); err != nil {
		t.Fatal(err)
	}
	return func() int64 {
		t.Helper()
		var writes int64
		if err := database.Pool.QueryRow(t.Context(), `select last_value from attempted_writes`).Scan(&writes); err != nil {
			t.Fatal(err)
		}
		return writes
	}
}

func TestAGitHubLinkThatConflictsRunsAgainAndSpendsItsCodeOnce(t *testing.T) {
	t.Parallel()
	rig := newLinkCompletionRig(t, &linkGitHub{})
	written := conflictFirst(t, rig.database, "github_pending_links", 1)
	flow := rig.startAt(t, linkOrigin, rig.cookies)
	if writes := written(); writes != 2 {
		t.Fatalf("the start wrote its flow %d times, want again after its conflict", writes)
	}
	written = conflictFirst(t, rig.database, "github_pending_links", 1)
	completed := rig.complete(linkOrigin, append([]*http.Cookie{flow.cookie}, rig.cookies...), "the-code", flow.state)
	if writes := written(); completed.Code != http.StatusOK || writes != 2 {
		t.Fatalf("the completion answered %d %s after %d takes of its flow, want 200 after 2", completed.Code, completed.Body.String(), writes)
	}
	if exchanges := rig.github.seen(http.MethodPost, "/login/oauth/access_token"); len(exchanges) != 1 {
		t.Fatalf("GitHub was asked to exchange the code %d times, want once", len(exchanges))
	}
}

func TestAGitHubLinkWhoseEveryAttemptConflictsEndsItsFlow(t *testing.T) {
	t.Parallel()
	rig := newLinkCompletionRig(t, &linkGitHub{})
	flow := rig.startAt(t, linkOrigin, rig.cookies)
	written := conflictFirst(t, rig.database, "github_pending_links", 3)
	completed := rig.complete(linkOrigin, append([]*http.Cookie{flow.cookie}, rig.cookies...), "the-code", flow.state)
	if writes, body := written(), completed.Body.String(); completed.Code != http.StatusServiceUnavailable || !strings.Contains(body, `"WRITE_CONFLICT"`) ||
		!strings.Contains(body, "stored nothing: start again in Settings") || writes != 3 {
		t.Fatalf("the completion answered %d %s after %d takes of its flow, want 503 WRITE_CONFLICT after 3, which says to start again in Settings",
			completed.Code, body, writes)
	}
	answer := completed.Result()
	ended := 0
	for _, cookie := range answer.Cookies() {
		if cookie.Name == githubLinkCookie && cookie.MaxAge < 0 {
			ended++
		}
	}
	if policy := answer.Header.Get("Referrer-Policy"); ended != 1 || policy != "no-referrer" {
		t.Fatalf("the completion deleted its flow cookie %d times with Referrer-Policy %q, want once and no-referrer", ended, policy)
	}
	if exchanges := rig.github.seen(http.MethodPost, "/login/oauth/access_token"); len(exchanges) != 0 {
		t.Fatalf("GitHub was asked to exchange the code %d times, want never", len(exchanges))
	}
}

func signOut(t *testing.T, database *store.Store, sessions *peoplestore.PgSessionStore, signedIn identity.Identity, cookies []*http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	ctx, err := BuildAppContext(withDocuments(t, AppContextOptions{
		SigningKey: testSigningKey,
		People:     newMemoryPeople(),
		Sessions:   sessions,
		Identity:   signedIn,
		ServerURL:  linkOrigin,
		Store:      database,
		Lifetime:   t.Context(),
	}))
	if err != nil {
		t.Fatalf("build context: %v", err)
	}
	handler, background := New(ctx, api.Register, roles.All)
	cleanupRouterBackground(t, background)
	request := httptest.NewRequest(http.MethodPost, linkOrigin+"/auth/logout", nil)
	request.Header.Set("Origin", linkOrigin)
	for _, cookie := range cookies {
		request.AddCookie(cookie)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func TestASignOutThatConflictsRunsAgain(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	sessions := peoplestore.NewPgSessionStore(database.Pool)
	generation, err := sessions.EnsureSession(t.Context(), linkEmail)
	if err != nil {
		t.Fatal(err)
	}
	written := conflictFirst(t, database, "user_sessions", 1)
	response := signOut(t, database, sessions, identity.CookieIdentity{SigningKey: testSigningKey, Sessions: sessions,
		Principals: linkPrincipals{email: linkEmail, run: linkRun, principal: linkPrincipal}}, signedInAt(t, generation))
	after, _, err := sessions.CurrentSessionGeneration(t.Context(), linkEmail)
	if response.Code != http.StatusOK || err != nil || after != generation+1 || written() < 2 {
		t.Fatalf("the sign-out answered %d %s and moved the sessions from %d to %d (%v), want 200 and one revocation",
			response.Code, response.Body.String(), generation, after, err)
	}
}

func TestASignOutThatOnlyItsFirstRunAcceptedNamesNoCaller(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	sessions := peoplestore.NewPgSessionStore(database.Pool)
	if _, err := sessions.EnsureSession(t.Context(), linkEmail); err != nil {
		t.Fatal(err)
	}
	written, reads := conflictFirst(t, database, "user_sessions", 1), 0
	response := signOut(t, database, sessions, signInStub(func(*http.Request) (string, error) {
		if reads++; reads > 1 {
			return "", identity.ErrNoIdentity
		}
		return linkEmail, nil
	}), nil)
	if named := response.Header().Values("Dispatch-Caller"); response.Code != http.StatusUnauthorized || len(named) != 0 || reads != 2 || written() != 1 {
		t.Fatalf("the sign-out answered %d %s and named %q after %d reads of the sign-in, want 401 and no caller after 2",
			response.Code, response.Body.String(), named, reads)
	}
}
