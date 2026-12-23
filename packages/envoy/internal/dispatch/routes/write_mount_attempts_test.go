package routes

import (
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/iotest"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// mountAttempts records the write attempts of the browser mount at path, and arms a serialization
// failure before the first write of each of its attempts that conflict names, as PostgreSQL
// answers one inside the mount's own store write (store.ConflictFault). Every other write passes.
type mountAttempts struct {
	path     string
	mu       sync.Mutex
	numbers  []int
	conflict func(number int) bool
}

func (m *mountAttempts) before(r *http.Request, number int) error {
	if r.URL.Path != m.path {
		return nil
	}
	m.mu.Lock()
	m.numbers = append(m.numbers, number)
	m.mu.Unlock()
	if !m.conflict(number) {
		return nil
	}
	return store.AttemptFrom(r.Context()).SetConflictFault(store.ConflictFault{
		SQLState: "40001", Place: store.BeforeFirstWrite, Transaction: 1,
	})
}

func (m *mountAttempts) ran() []int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.numbers)
}

// mountConflictRouter is a cookie-identity server at linkOrigin over a database of its own, whose
// sessions are the database's, binding linkPrincipal to linkEmail at linkRun, with GitHub
// linking configured and attempts recording every write mount's attempts; the sessions; and the
// cookies a verified sign-in left alice's browser.
func mountConflictRouter(t *testing.T, attempts *mountAttempts) (http.Handler, *peoplestore.PgSessionStore, []*http.Cookie) {
	t.Helper()
	database := storetest.Open(t)
	sessions := peoplestore.NewPgSessionStore(database.Pool)
	generation, err := sessions.EnsureSession(t.Context(), linkEmail)
	if err != nil {
		t.Fatalf("establish alice's session: %v", err)
	}
	ctx, err := BuildAppContext(withDocuments(t, AppContextOptions{
		SigningKey: testSigningKey,
		People:     newMemoryPeople(),
		Sessions:   sessions,
		Identity: identity.CookieIdentity{SigningKey: testSigningKey, Sessions: sessions,
			Principals: linkPrincipals{email: linkEmail, run: linkRun, principal: linkPrincipal}},
		ServerURL:        linkOrigin,
		GitHubLink:       linkSettings,
		Store:            database,
		Lifetime:         t.Context(),
		TestHooksEnabled: true,
	}))
	if err != nil {
		t.Fatalf("build context: %v", err)
	}
	ctx.apiDeps.BeforeWriteAttemptForTest = attempts.before
	handler, background := New(ctx)
	cleanupRouterBackground(t, background)
	return handler, sessions, signedInAt(t, generation)
}

// postAt answers a same-origin POST of target with body from handler, for a browser holding
// cookies.
func postAt(handler http.Handler, target string, body io.Reader, cookies []*http.Cookie) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPost, linkOrigin+target, body)
	request.Header.Set("Origin", linkOrigin)
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for _, cookie := range cookies {
		request.AddCookie(cookie)
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

// A browser mount that answers its own store failure hands a conflict PostgreSQL returned to its
// write attempt to the attempt (api.WriteMountFailure), so the mount runs again: a link start
// whose pending flow's write conflicts on its first attempt starts on its second, a link
// completion whose take of its flow conflicts takes it, exchanges the code once and links the
// account on its second, and a logout whose revoke of the sessions conflicts revokes them once, on
// its second. A conflict on every attempt is answered 503 WRITE_CONFLICT after the third, having
// revoked nothing.
func TestABrowserMountsOwnConflictRunsTheMountAgain(t *testing.T) {
	t.Parallel()
	once := func(number int) bool { return number == 1 }
	t.Run("a link start", func(t *testing.T) {
		t.Parallel()
		attempts := &mountAttempts{path: githubLinkStartPath, conflict: once}
		handler, _, cookies := mountConflictRouter(t, attempts)
		response := postAt(handler, githubLinkStartPath, nil, cookies)
		if response.Code != http.StatusSeeOther || flowCookieOf(response) == nil {
			t.Fatalf("the link start: %d %s, want 303 with a flow cookie", response.Code, response.Body.String())
		}
		if got := attempts.ran(); !slices.Equal(got, []int{1, 2}) {
			t.Fatalf("the link start ran attempts %v, want 1 and 2", got)
		}
	})
	t.Run("a link completion", func(t *testing.T) {
		t.Parallel()
		attempts := &mountAttempts{path: githubLinkCompletePath, conflict: once}
		rig := newLinkCompletionRigOn(t, &linkGitHub{}, nil, attempts.before)
		flow := rig.startAt(t, linkOrigin, rig.cookies)
		completed := rig.complete(linkOrigin, append([]*http.Cookie{flow.cookie}, rig.cookies...), "the-code", flow.state)
		if completed.Code != http.StatusOK {
			t.Fatalf("the completion: %d %s, want 200", completed.Code, completed.Body.String())
		}
		if got := attempts.ran(); !slices.Equal(got, []int{1, 2}) {
			t.Fatalf("the completion ran attempts %v, want 1 and 2", got)
		}
		if exchanges := rig.github.seen(http.MethodPost, "/login/oauth/access_token"); len(exchanges) != 1 {
			t.Fatalf("codes exchanged: %d, want 1", len(exchanges))
		}
		if linked, err := rig.connections.Get(t.Context(), linkPrincipal); err != nil || linked.State != "connected" {
			t.Fatalf("the connection the completion wrote: %+v, %v", linked, err)
		}
	})
	t.Run("a logout", func(t *testing.T) {
		t.Parallel()
		attempts := &mountAttempts{path: "/auth/logout", conflict: once}
		handler, sessions, cookies := mountConflictRouter(t, attempts)
		before, _, err := sessions.CurrentSessionGeneration(t.Context(), linkEmail)
		if err != nil {
			t.Fatal(err)
		}
		response := postAt(handler, "/auth/logout", nil, cookies)
		if response.Code != http.StatusOK {
			t.Fatalf("the logout: %d %s, want 200", response.Code, response.Body.String())
		}
		if got := attempts.ran(); !slices.Equal(got, []int{1, 2}) {
			t.Fatalf("the logout ran attempts %v, want 1 and 2", got)
		}
		if after, _, err := sessions.CurrentSessionGeneration(t.Context(), linkEmail); err != nil || after != before+1 {
			t.Fatalf("the session generation went from %d to %d (%v), want one revoke", before, after, err)
		}
	})
	t.Run("a conflict on every attempt", func(t *testing.T) {
		t.Parallel()
		attempts := &mountAttempts{path: "/auth/logout", conflict: func(int) bool { return true }}
		handler, sessions, cookies := mountConflictRouter(t, attempts)
		before, _, err := sessions.CurrentSessionGeneration(t.Context(), linkEmail)
		if err != nil {
			t.Fatal(err)
		}
		response := postAt(handler, "/auth/logout", nil, cookies)
		if code := errorCodeOf(t, response); response.Code != http.StatusServiceUnavailable || code != apicode.WriteConflict.Name() ||
			response.Header().Get("Retry-After") != "1" {
			t.Fatalf("the logout: %d %s, want 503 %s with Retry-After: 1", response.Code, response.Body.String(), apicode.WriteConflict.Name())
		}
		if got := attempts.ran(); !slices.Equal(got, []int{1, 2, 3}) {
			t.Fatalf("the logout ran attempts %v, want 1, 2 and 3", got)
		}
		if after, _, err := sessions.CurrentSessionGeneration(t.Context(), linkEmail); err != nil || after != before {
			t.Fatalf("the session generation went from %d to %d (%v), want no revoke", before, after, err)
		}
	})
}

// A link completion whose take of its flow conflicts on every attempt is the attempt runner's 503
// WRITE_CONFLICT with Retry-After: 1 after the third, having exchanged no code, and that answer
// still ends the flow in its browser, as every answer of the completion does: it deletes the flow
// cookie once, at the cookie's own path, and sends Cache-Control: no-store and Referrer-Policy:
// no-referrer, which the completion sets on the outer writer before its attempts
// (clearingGitHubLinkFlow). The relay page cannot send the code again, so a cookie left in place
// would keep the flow's PKCE verifier in the browser for nothing.
func TestACompletionWhoseEveryAttemptConflictsStillEndsItsFlow(t *testing.T) {
	t.Parallel()
	attempts := &mountAttempts{path: githubLinkCompletePath, conflict: func(int) bool { return true }}
	rig := newLinkCompletionRigOn(t, &linkGitHub{}, nil, attempts.before)
	flow := rig.startAt(t, linkOrigin, rig.cookies)
	response := rig.complete(linkOrigin, append([]*http.Cookie{flow.cookie}, rig.cookies...), "the-code", flow.state)
	if code := errorCodeOf(t, response); response.Code != http.StatusServiceUnavailable || code != apicode.WriteConflict.Name() {
		t.Fatalf("the completion: %d %s, want 503 %s", response.Code, response.Body.String(), apicode.WriteConflict.Name())
	}
	if got := attempts.ran(); !slices.Equal(got, []int{1, 2, 3}) {
		t.Fatalf("the completion ran attempts %v, want 1, 2 and 3", got)
	}
	var deletions []*http.Cookie
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == githubLinkCookie {
			deletions = append(deletions, cookie)
		}
	}
	if len(deletions) != 1 || deletions[0].MaxAge >= 0 || deletions[0].Path != githubLinkCookiePath {
		t.Errorf("the completion's flow cookies are %+v, want one deletion at %s", deletions, githubLinkCookiePath)
	}
	if got := response.Header().Get("Retry-After"); got != "1" {
		t.Errorf("Retry-After is %q, want 1", got)
	}
	if got := response.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control is %q, want no-store", got)
	}
	if got := response.Header().Get("Referrer-Policy"); got != "no-referrer" {
		t.Errorf("Referrer-Policy is %q, want no-referrer", got)
	}
	if exchanges := rig.github.seen(http.MethodPost, "/login/oauth/access_token"); len(exchanges) != 0 {
		t.Errorf("codes exchanged: %d, want none", len(exchanges))
	}
}

// A link completion whose form cannot be read, its body ending in a read error, is answered its
// own refusal, 400 GITHUB_LINK_PARAMS_INVALID for the form it could not read, with the headers the
// completion sets before its attempts (clearingGitHubLinkFlow): the flow cookie's deletion,
// Cache-Control: no-store and Referrer-Policy: no-referrer. The attempt runner keeps a mount's own
// refusal when the body cannot be replayed. The form names a code and a state, so a form read whole
// would be refused for its state instead.
func TestACompletionWhoseFormCannotBeReadKeepsItsRefusalAndHeaders(t *testing.T) {
	t.Parallel()
	rig := newLinkCompletionRig(t, &linkGitHub{})
	body := io.MultiReader(strings.NewReader("code=abc&state=xyz"), iotest.ErrReader(io.ErrUnexpectedEOF))
	response := postAt(rig.handler, githubLinkCompletePath, body, rig.cookies)
	if code := errorCodeOf(t, response); response.Code != http.StatusBadRequest || code != codeGitHubLinkParamsInvalid ||
		!strings.Contains(response.Body.String(), "could not be read") {
		t.Fatalf("the completion: %d %s, want 400 %s for a form that could not be read", response.Code, response.Body.String(), codeGitHubLinkParamsInvalid)
	}
	if cookie := flowCookieOf(response); cookie == nil || cookie.MaxAge >= 0 {
		t.Errorf("the completion's flow cookie is %+v, want its deletion", cookie)
	}
	if got := response.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control is %q, want no-store", got)
	}
	if got := response.Header().Get("Referrer-Policy"); got != "no-referrer" {
		t.Errorf("Referrer-Policy is %q, want no-referrer", got)
	}
}
