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
	sent := response.Result()
	var deletions []*http.Cookie
	for _, cookie := range sent.Cookies() {
		if cookie.Name == githubLinkCookie {
			deletions = append(deletions, cookie)
		}
	}
	if len(deletions) != 1 || deletions[0].MaxAge >= 0 || deletions[0].Path != githubLinkCookiePath {
		t.Errorf("the completion's flow cookies are %+v, want one deletion at %s", deletions, githubLinkCookiePath)
	}
	for header, want := range map[string]string{"Retry-After": "1", "Cache-Control": "no-store", "Referrer-Policy": "no-referrer"} {
		if got := sent.Header.Get(header); got != want {
			t.Errorf("%s is %q, want %s", header, got, want)
		}
	}
	if exchanges := rig.github.seen(http.MethodPost, "/login/oauth/access_token"); len(exchanges) != 0 {
		t.Errorf("codes exchanged: %d, want none", len(exchanges))
	}
}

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
