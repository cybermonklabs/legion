//go:build testhooks

package rest_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/platform"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func getDashboardBuildsAs(t *testing.T, handler http.Handler, credential string) (int, platform.DashboardBuildsForTest, string) {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, "/api/v1/dashboard/builds", nil)
	switch credential {
	case "cookie":
		request.Header.Set("X-Dispatch-User", "alice")
	case "bearer":
		request.Header.Set("Authorization", "Bearer agent-token")
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	var body platform.DashboardBuildsForTest
	var raw struct {
		Live json.RawMessage `json:"live"`
	}
	if response.Code == http.StatusOK {
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode %s: %v", response.Body.String(), err)
		}
		if err := json.Unmarshal(response.Body.Bytes(), &raw); err != nil {
			t.Fatalf("decode %s: %v", response.Body.String(), err)
		}
	}
	return response.Code, body, string(raw.Live)
}

func TestDashboardBuildsNamesTheEntryChunksOfTheLiveProcesses(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{DashboardEntry: "/assets/index-a.js"})
	apitest.PublishBuild(t, database, "build-a", "/assets/index-a.js")
	apitest.PublishBuild(t, database, "build-b", "/assets/index-b.js")
	apitest.PublishBuild(t, database, "build-old", "/assets/index-old.js")
	apitest.PublishBuild(t, database, "build-no-entry", "")
	b := apitest.RegisterProcess(t, database, "build-b", 0)
	apitest.RegisterProcess(t, database, "build-a", 0)
	apitest.RegisterProcess(t, database, "build-a", 1)
	apitest.RegisterProcess(t, database, "build-old", processes.LiveWindow.Seconds()+60)
	apitest.RegisterProcess(t, database, "build-never-published", 0)
	apitest.RegisterProcess(t, database, "build-no-entry", 0)
	apitest.RegisterProcess(t, database, "", 0)

	for _, credential := range []string{"cookie", "bearer"} {
		code, body, _ := getDashboardBuildsAs(t, handler, credential)
		if want := []string{"/assets/index-a.js", "/assets/index-b.js"}; code != http.StatusOK || body.Serving != "/assets/index-a.js" || !slices.Equal(body.Live, want) {
			t.Fatalf("as %s: %d %+v, want 200 serving /assets/index-a.js and live %q", credential, code, body, want)
		}
	}

	if _, err := database.Pool.Exec(context.Background(), `
		update server_processes set heartbeat_at = now() - make_interval(secs => $2) where instance = $1::uuid`,
		b, processes.LiveWindow.Seconds()+1); err != nil {
		t.Fatal(err)
	}
	if code, body, _ := getDashboardBuildsAs(t, handler, "cookie"); code != http.StatusOK || !slices.Equal(body.Live, []string{"/assets/index-a.js"}) {
		t.Fatalf("after B aged out: %d %+v, want live [/assets/index-a.js]", code, body)
	}
}

func TestDashboardBuildsWithNothingLive(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	apitest.PublishBuild(t, database, "build-a", "/assets/index-a.js")
	if code, body, live := getDashboardBuildsAs(t, handler, "cookie"); code != http.StatusOK || body.Serving != "" || live != "[]" {
		t.Fatalf("nothing live: %d %+v (live %s), want 200 with serving \"\" and live []", code, body, live)
	}
	if code, _, _ := getDashboardBuildsAs(t, handler, "anonymous"); code != http.StatusUnauthorized {
		t.Fatalf("anonymous: %d, want 401", code)
	}
}

func TestRetiredPageRefusesBeforeClaimingAWriteKey(t *testing.T) {
	t.Parallel()
	const (
		oldEntry = "/assets/index-old.js"
		newEntry = "/assets/index-new.js"
		key      = "retired-page-write"
	)
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{DashboardEntry: newEntry})
	apitest.OneSettledBuild(t, database)
	apitest.Served(t, database, "build-old", 3*time.Hour, 12*time.Minute)
	apitest.FirstStartedAgo(t, database, "build-new", 12*time.Minute)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Retired tab's Search issue", "before")
	path := "/api/v1/issues/" + issue.Key + "/messages"

	write := func(build, text, sendKey string) *httptest.ResponseRecorder {
		t.Helper()
		request := apitest.NewDispatchRequest(t, http.MethodPost, path, map[string]string{"body": text}, "alice")
		if build != "" {
			request.Header.Set(contracts.DispatchWebBuildHeader, build)
		}
		request.Header.Set(contracts.IdempotencyKeyHeader, `"`+sendKey+`"`)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	refused := write(oldEntry, "BUILD", key)
	if refused.Code != http.StatusGone || apitest.RefusalCode(refused.Body.Bytes()) != "BUILD_RETIRED" {
		t.Fatalf("old page: got %d %s, want 410 BUILD_RETIRED", refused.Code, refused.Body.String())
	}
	if refused.Header().Get("Cache-Control") != "no-store" || refused.Header().Get(contracts.IdempotencyKeyHeader) != "" {
		t.Fatalf("old page: unexpected response headers %v", refused.Header())
	}
	if rows := apitest.CountRows(t, database, `select count(*) from request_keys where idempotency_key = $1`, key); rows != 0 {
		t.Fatalf("old page: stored %d request keys, want 0", rows)
	}
	if response := write(newEntry, "BUILD", key); response.Code != http.StatusCreated {
		t.Fatalf("live page with original key: got %d %s, want 201", response.Code, response.Body.String())
	}
	if response := write("", "CLI", "headerless-write"); response.Code != http.StatusCreated {
		t.Fatalf("headerless client: got %d %s, want 201", response.Code, response.Body.String())
	}
	apitest.RegisterProcess(t, database, "build-old", 0)
	if response := write(oldEntry, "ROLL", "rolling-write"); response.Code != http.StatusCreated {
		t.Fatalf("old page during roll: got %d %s, want 201", response.Code, response.Body.String())
	}
}

func TestPublishingAssetsDoesNotReopenWritesFromARetiredPage(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{DashboardEntry: "/assets/index-new.js"})
	apitest.OneSettledBuild(t, database)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Search after publication", "before")
	path := "/api/v1/issues/" + issue.Key + "/messages"
	const key = "publish-does-not-reopen"
	write := func() *httptest.ResponseRecorder {
		request := apitest.NewDispatchRequest(t, http.MethodPost, path, map[string]string{"body": "Published assets"}, "alice")
		request.Header.Set(contracts.DispatchWebBuildHeader, "/assets/index-old.js")
		request.Header.Set(contracts.IdempotencyKeyHeader, `"`+key+`"`)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	if response := write(); response.Code != http.StatusGone {
		t.Fatalf("old page before asset publication: got %d %s, want 410", response.Code, response.Body.String())
	}
	// The registry write in dashboard.Publish has this effect, independently of storing its asset files.
	if _, err := database.Pool.Exec(t.Context(), `
		insert into dashboard_builds (build, entry, owner_lock_protocol) values ($1, $2, $3)
		on conflict (build) do update set last_started_at = now()`,
		"build-old", "/assets/index-old.js", store.OwnerLockProtocol,
	); err != nil {
		t.Fatalf("republish old assets: %v", err)
	}
	if response := write(); response.Code != http.StatusGone || apitest.RefusalCode(response.Body.Bytes()) != "BUILD_RETIRED" {
		t.Fatalf("old page after asset publication: got %d %s, want 410 BUILD_RETIRED", response.Code, response.Body.String())
	}
	if rows := apitest.CountRows(t, database, `select count(*) from request_keys where idempotency_key = $1`, key); rows != 0 {
		t.Fatalf("asset publication let the retired page claim %d keys, want 0", rows)
	}
}

func TestAWriteFromAnotherPageBuildWaitsWhenItsRegistryVerdictIsUnavailable(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{DashboardEntry: "/assets/index-new.js"})
	apitest.OneSettledBuild(t, database)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Search with no registry verdict", "before")
	path := "/api/v1/issues/" + issue.Key + "/messages"
	const key = "unknown-page-build"
	write := func(build string) *httptest.ResponseRecorder {
		request := apitest.NewDispatchRequest(t, http.MethodPost, path, map[string]string{"body": "Missing registry verdict"}, "alice")
		if build != "" {
			request.Header.Set(contracts.DispatchWebBuildHeader, build)
		}
		request.Header.Set(contracts.IdempotencyKeyHeader, `"`+key+`"`)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	if _, err := database.Pool.Exec(t.Context(), `update server_processes set heartbeat_at = now() - interval '1 hour'`); err != nil {
		t.Fatal(err)
	}
	const oldEntry = "/assets/index-old.js"
	expectUnavailable := func(state string) {
		t.Helper()
		response := write(oldEntry)
		if response.Code != http.StatusServiceUnavailable || apitest.RefusalCode(response.Body.Bytes()) != "DATABASE_UNAVAILABLE" ||
			response.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("old page with %s: got %d %s, want an uncacheable 503 DATABASE_UNAVAILABLE", state, response.Code, response.Body.String())
		}
	}
	expectUnavailable("no live registration")
	apitest.RegisterProcess(t, database, "build-new", 0)
	if _, err := database.Pool.Exec(t.Context(), `update dashboard_builds set entry = '' where build = 'build-new'`); err != nil {
		t.Fatal(err)
	}
	expectUnavailable("a live registration without an entry")
	if _, err := database.Pool.Exec(t.Context(), `alter table dashboard_builds rename to disconnected_dashboard_builds`); err != nil {
		t.Fatal(err)
	}
	expectUnavailable("a failed registry query")
	if rows := apitest.CountRows(t, database, `select count(*) from request_keys where idempotency_key = $1`, key); rows != 0 {
		t.Errorf("missing verdict claimed %d keys, want 0", rows)
	}
	if response := write(""); response.Code != http.StatusCreated {
		t.Fatalf("headerless client while only the registry query is broken: got %d %s, want 201", response.Code, response.Body.String())
	}
}

func TestIssueMessageUsesMeasuredBuildRetirement(t *testing.T) {
	t.Parallel()
	const entry = "/assets/index-new.js"
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{DashboardEntry: entry})
	apitest.OneSettledBuild(t, database)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Untagged issue send", "before")
	path := "/api/v1/issues/" + issue.Key + "/messages"
	body := map[string]string{"body": "Please review this."}
	cookie := &http.Cookie{Name: "dsession", Value: "test-session"}
	write := func(t *testing.T, key string, decorate func(*http.Request)) *httptest.ResponseRecorder {
		t.Helper()
		request := apitest.NewDispatchRequest(t, http.MethodPost, path, body, "alice")
		request.Header.Set(contracts.IdempotencyKeyHeader, `"`+key+`"`)
		decorate(request)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	for _, browser := range []struct {
		name     string
		decorate func(*http.Request)
	}{
		{"cookie", func(r *http.Request) { r.AddCookie(cookie) }},
		{"iap", func(r *http.Request) { r.Header.Set(identity.IAPAssertionHeader, "test-assertion") }},
		{"same-origin-header-identity", func(r *http.Request) { r.Header.Set("Origin", "https://example.com") }},
		{"fetch-metadata-header-identity", func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "same-origin") }},
		{"malformed-build", func(r *http.Request) {
			r.AddCookie(cookie)
			r.Header.Set(contracts.DispatchWebBuildHeader, "/assets/index.js")
		}},
		{"malformed-build-with-composer-marker", func(r *http.Request) {
			r.AddCookie(cookie)
			r.Header.Set(contracts.DispatchWebBuildHeader, "/assets/index.js")
			r.Header.Set(contracts.DispatchMessageSourceHeader, contracts.DispatchIssueComposerMessageSource)
		}},
		{"multiple-build-names", func(r *http.Request) {
			r.AddCookie(cookie)
			r.Header.Add(contracts.DispatchWebBuildHeader, entry)
			r.Header.Add(contracts.DispatchWebBuildHeader, "/assets/index-old.js")
		}},
		{"empty-build-with-composer-marker", func(r *http.Request) {
			r.AddCookie(cookie)
			r.Header.Set(contracts.DispatchWebBuildHeader, "")
			r.Header.Set(contracts.DispatchMessageSourceHeader, contracts.DispatchIssueComposerMessageSource)
		}},
		{"comma-joined-build-with-composer-marker", func(r *http.Request) {
			r.AddCookie(cookie)
			r.Header.Set(contracts.DispatchWebBuildHeader, entry+", bogus.js")
			r.Header.Set(contracts.DispatchMessageSourceHeader, contracts.DispatchIssueComposerMessageSource)
		}},
		{"repeated-build-with-composer-marker", func(r *http.Request) {
			r.AddCookie(cookie)
			r.Header.Add(contracts.DispatchWebBuildHeader, entry)
			r.Header.Add(contracts.DispatchWebBuildHeader, entry)
			r.Header.Set(contracts.DispatchMessageSourceHeader, contracts.DispatchIssueComposerMessageSource)
		}},
	} {
		t.Run(browser.name, func(t *testing.T) {
			key := "untagged-" + browser.name
			response := write(t, key, browser.decorate)
			if response.Code != http.StatusCreated || apitest.Replayed(response) {
				t.Fatalf("browser without one usable build name: got %d %s, want a fresh 201", response.Code, response.Body.String())
			}
			if rows := apitest.CountRows(t, database, `select count(*) from request_keys where idempotency_key = $1`, key); rows != 1 {
				t.Fatalf("admitted browser claimed %d keys, want 1", rows)
			}
		})
	}
	cli := apitest.NewDispatchRequest(t, http.MethodPost, path, map[string]any{
		"actor": apitest.SessionActor(), "body": body["body"],
	}, "")
	cli.Header.Set(contracts.IdempotencyKeyHeader, `"untagged-cli-message"`)
	cli.Header.Set("Authorization", "Bearer agent-token")
	cli.Header.Set("Origin", "https://example.com")
	cli.Header.Set("Sec-Fetch-Site", "same-origin")
	cli.AddCookie(cookie)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, cli)
	if response.Code != http.StatusCreated {
		t.Fatalf("untagged command-line bearer with browser signals: got %d %s, want 201", response.Code, response.Body.String())
	}
	author := apitest.DecodeBody[model.Message](t, response).Author
	if author.Kind != "session" || author.ID != "session-0123456789abcdef" {
		t.Fatalf("command-line bearer wrote as %+v, want the session actor", author)
	}
	marked := write(t, "untagged-marked-composer", func(r *http.Request) {
		r.AddCookie(cookie)
		r.Header.Set(contracts.DispatchMessageSourceHeader, contracts.DispatchIssueComposerMessageSource)
	})
	if marked.Code != http.StatusCreated {
		t.Fatalf("explicitly marked message without an entry tag: got %d %s, want 201", marked.Code, marked.Body.String())
	}
	allowPredecessor := func(t *testing.T, key string) {
		t.Helper()
		response := write(t, key, func(r *http.Request) {
			r.AddCookie(cookie)
			r.Header.Set(contracts.DispatchWebBuildHeader, "/assets/index-old.js")
		})
		if response.Code != http.StatusCreated || apitest.Replayed(response) {
			t.Fatalf("predecessor during the grace interval: got %d %s, want a fresh 201", response.Code, response.Body.String())
		}
	}
	refusePredecessor := func(t *testing.T, key string) {
		t.Helper()
		refusal := write(t, key, func(r *http.Request) {
			r.AddCookie(cookie)
			r.Header.Set(contracts.DispatchWebBuildHeader, "/assets/index-old.js")
		})
		if refusal.Code != http.StatusGone || apitest.RefusalCode(refusal.Body.Bytes()) != "BUILD_RETIRED" ||
			refusal.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("predecessor browser: got %d %s, want an uncacheable 410 BUILD_RETIRED", refusal.Code, refusal.Body.String())
		}
		if rows := apitest.CountRows(t, database, `select count(*) from request_keys where idempotency_key = $1`, key); rows != 0 {
			t.Fatalf("predecessor browser claimed %d keys, want 0", rows)
		}
		after := write(t, key, func(r *http.Request) {
			r.AddCookie(cookie)
			r.Header.Set(contracts.DispatchWebBuildHeader, entry)
		})
		if after.Code != http.StatusCreated || apitest.Replayed(after) {
			t.Fatalf("same key and current build: got %d %s, want a fresh 201", after.Code, after.Body.String())
		}
	}
	requireLiveBuilds := func(t *testing.T, want ...string) {
		t.Helper()
		status, builds, _ := getDashboardBuildsAs(t, handler, "cookie")
		if status != http.StatusOK || builds.Serving != entry || !slices.Equal(builds.Live, want) {
			t.Fatalf("deployment: got %d %+v, want 200 serving %q and live %q", status, builds, entry, want)
		}
	}
	apitest.RegisterProcess(t, database, "build-new", 0)
	apitest.FirstStartedAgo(t, database, "build-new", 9*time.Minute)
	t.Run("nine_minutes", func(t *testing.T) {
		requireLiveBuilds(t, entry)
		allowPredecessor(t, "tagged-browser-in-grace")
	})
	apitest.FirstStartedAgo(t, database, "build-new", 11*time.Minute)
	t.Run("eleven_minutes", func(t *testing.T) {
		requireLiveBuilds(t, entry)
		refusePredecessor(t, "tagged-browser-after-grace")
	})
	apitest.RegisterProcess(t, database, "build-old", 0)
	t.Run("two_builds_live", func(t *testing.T) {
		requireLiveBuilds(t, entry, "/assets/index-old.js")
		allowPredecessor(t, "tagged-browser-in-roll")
	})
}
