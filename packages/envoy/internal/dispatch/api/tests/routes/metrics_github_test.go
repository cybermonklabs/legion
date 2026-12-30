//go:build testhooks

package routes_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func quotaAPI(path string) string {
	if strings.HasPrefix(path, "/api/v3/") {
		return "https://ghe.example/api/v3"
	}
	return ""
}

// The process's registry, with RegisterGitHubCalls run on it and the process's one Counter,
// serves on /metrics each call made through the Counter's transport: a read with a registered
// installation token, a call the App's JWT signs, a pair of GraphQL queries whose second raised
// GitHub's used count by 12, and a search, each under its installation, the budget GitHub named,
// its caller kind and its status class, with the time each took by budget and caller kind and the
// GraphQL points by installation and caller kind. No series names a repository, a path or a token.
// The top bucket of the time is the GitHub client's own bound on a call.
// If this test fails because it is brittle, delete it.
func TestMetricsServeEachGitHubCountByInstallationBudgetAndCaller(t *testing.T) {
	t.Parallel()
	registry, counter := metrics.New(), githubrate.NewCounter()
	dispatchapi.RegisterGitHubCalls(registry, counter)

	reset := strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10)
	var queries atomic.Int64
	github := githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		resource, used := githubrate.Core, 4213
		switch {
		case r.URL.Path == "/graphql":
			resource, used = githubrate.GraphQL, 100+12*int(queries.Add(1)-1)
		case strings.HasPrefix(r.URL.Path, "/search/"):
			resource, used = "search", 3
		}
		header := w.Header()
		header.Set("X-RateLimit-Resource", resource)
		header.Set("X-RateLimit-Used", strconv.Itoa(used))
		header.Set("X-RateLimit-Limit", "5000")
		header.Set("X-RateLimit-Reset", reset)
		_, _ = io.WriteString(w, `{}`)
	}})
	counter.Register("ghs_first", "101")
	client := &http.Client{Transport: counter.Transport("", nil)}
	get := func(ctx context.Context, method, path, authorization string) {
		t.Helper()
		request, err := http.NewRequestWithContext(ctx, method, github.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", authorization)
		response, err := client.Do(request)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		_, _ = io.Copy(io.Discard, response.Body)
		if err := response.Body.Close(); err != nil {
			t.Fatalf("%s %s: close the answer's body: %v", method, path, err)
		}
	}
	api := githubrate.WithCaller(context.Background(), "api")
	ciReconcile := githubrate.WithCaller(context.Background(), "ci_reconcile")
	get(api, http.MethodGet, "/repos/acme/widgets/pulls/1", "Bearer ghs_first")
	get(githubrate.WithApp(githubrate.WithCaller(context.Background(), "webhook_redelivery"), "4242"), http.MethodGet, "/app/hook/deliveries?per_page=100", "Bearer app-jwt")
	get(ciReconcile, http.MethodPost, "/graphql", "Bearer ghs_first")
	get(ciReconcile, http.MethodPost, "/graphql", "Bearer ghs_first")
	get(api, http.MethodGet, "/search/issues?q=repo%3Aacme%2Fwidgets", "Bearer ghs_first")

	scraped := httptest.NewRecorder()
	registry.Handler().ServeHTTP(scraped, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	text := scraped.Body.String()
	for _, want := range []string{
		`envoy_dispatch_github_requests_total{installation="101",resource="core",caller="api",status_class="2xx"} 1`,
		`envoy_dispatch_github_requests_total{installation="app-4242",resource="core",caller="webhook_redelivery",status_class="2xx"} 1`,
		`envoy_dispatch_github_requests_total{installation="101",resource="graphql",caller="ci_reconcile",status_class="2xx"} 2`,
		`envoy_dispatch_github_requests_total{installation="101",resource="search",caller="api",status_class="2xx"} 1`,
		`envoy_dispatch_github_request_seconds_count{resource="core",caller="api"} 1`,
		`envoy_dispatch_github_request_seconds_count{resource="core",caller="webhook_redelivery"} 1`,
		`envoy_dispatch_github_request_seconds_count{resource="graphql",caller="ci_reconcile"} 2`,
		`envoy_dispatch_github_request_seconds_count{resource="search",caller="api"} 1`,
		`envoy_dispatch_github_request_seconds_bucket{resource="graphql",caller="ci_reconcile",le="20"} 2`,
		`envoy_dispatch_github_graphql_points_total{installation="101",caller="ci_reconcile"} 12`,
	} {
		if !strings.Contains(text, want+"\n") {
			t.Errorf("/metrics holds no line %s:\n%s", want, text)
		}
	}
	if points := strings.Count(text, "\nenvoy_dispatch_github_graphql_points_total{"); points != 1 {
		t.Errorf("/metrics holds %d GraphQL points series, want the one GraphQL pair's:\n%s", points, text)
	}
	for _, private := range []string{"acme", "widgets", "ghs_first", "app-jwt", "/repos", "/graphql", "/search"} {
		if strings.Contains(text, private) {
			t.Errorf("/metrics names %q:\n%s", private, text)
		}
	}
}

func TestGitHubCallsCountOnlyChargedCalls(t *testing.T) {
	t.Parallel()
	registry, counter := metrics.New(), githubrate.NewCounter()
	dispatchapi.RegisterGitHubCalls(registry, counter)
	github := githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-RateLimit-Resource", githubrate.Core)
		if r.Header.Get("If-None-Match") != "" {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_, _ = io.WriteString(w, `{}`)
	}})
	refused := httptest.NewServer(http.NotFoundHandler())
	refused.Close()
	counter.Register("ghs_charged", "202")
	client := &http.Client{Transport: counter.Transport(github.URL, nil)}
	call := func(base, path, etag string) error {
		request, err := http.NewRequestWithContext(githubrate.WithCaller(context.Background(), "api"), http.MethodGet, base+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer ghs_charged")
		if etag != "" {
			request.Header.Set("If-None-Match", etag)
		}
		response, err := client.Do(request)
		if err != nil {
			return err
		}
		_, _ = io.Copy(io.Discard, response.Body)
		return response.Body.Close()
	}
	charged := func() (sum, errors int64) {
		t.Helper()
		scraped := httptest.NewRecorder()
		registry.Handler().ServeHTTP(scraped, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		for line := range strings.SplitSeq(scraped.Body.String(), "\n") {
			labels, value, ok := strings.Cut(strings.TrimPrefix(line, dispatchapi.GitHubRequestsMetricForTest+"{"), "} ")
			if !ok || !strings.HasPrefix(line, dispatchapi.GitHubRequestsMetricForTest+"{") || !strings.Contains(labels, `installation="202"`) {
				continue
			}
			n, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				t.Fatalf("%s: the count is no integer: %v", line, err)
			}
			if strings.Contains(labels, `status_class="error"`) {
				errors += n
			} else {
				sum += n
			}
		}
		return sum, errors
	}

	if err := call(github.URL, "/repos/acme/widgets/pulls/1", ""); err != nil {
		t.Fatal(err)
	}
	if sum, errors := charged(); sum != 1 || errors != 0 {
		t.Fatalf("after one charged call the installation's charged sum is %d and its error count %d, want 1 and 0", sum, errors)
	}
	if err := call(github.URL, "/repos/acme/widgets/pulls/1", `"etag-1"`); err != nil {
		t.Fatal(err)
	}
	if err := call(github.URL, "/rate_limit", ""); err != nil {
		t.Fatal(err)
	}
	if sum, errors := charged(); sum != 1 || errors != 0 {
		t.Errorf("a 304 and a GET /rate_limit moved the installation's charged sum to %d and its error count to %d, want 1 and 0", sum, errors)
	}
	if err := call(refused.URL, "/repos/acme/widgets/pulls/1", ""); err == nil {
		t.Fatal("a call to a closed listener got an answer")
	}
	if sum, errors := charged(); sum != 1 || errors != 1 {
		t.Errorf("a refused call left the installation's charged sum at %d and its error count at %d, want 1 and 1", sum, errors)
	}
}

// If this test fails because it is brittle, delete it.
func TestGitHubQuotaDispatchExport(t *testing.T) {
	t.Parallel()
	start := time.Now().Truncate(time.Second)
	now := start
	registry, counter := metrics.New(), githubrate.NewCounterWithClock(func() time.Time { return now })
	dispatchapi.RegisterGitHubCalls(registry, counter)
	counter.Register("fixture-first-token", "101")
	counter.Register("fixture-second-token", "202")
	counter.Register("fixture-invalid-token", "private-installation-label")
	reset, otherReset := start.Add(20*time.Minute), start.Add(30*time.Minute)

	send := func(status int, path, token, resource string, used, limit int, resets time.Time) {
		t.Helper()
		header := quotaFixtureHeaders(resource, used, limit, resets)
		client := counter.Transport(quotaAPI(path), quotaRoundTrip(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: status, Header: header, Body: &unreadQuotaBody{t}}, nil
		}))
		request := httptest.NewRequest(http.MethodGet, path, nil)
		request.Header.Set("Authorization", "Bearer "+token)
		if _, err := client.RoundTrip(request); err != nil {
			t.Fatal(err)
		}
	}
	send(200, "/repos/fixture/private", "fixture-first-token", "core", 90, 200, reset)
	now = start.Add(time.Second)
	send(200, "/repos/fixture/private", "fixture-first-token", "core", 82, 100, reset)
	now = start.Add(2 * time.Second)
	send(200, "/repos/fixture/private", "fixture-first-token", "core", 91, 200, reset)
	send(200, "/repos/fixture/private", "fixture-first-token", "core", 69, 100, otherReset)
	send(200, "/repos/fixture/private", "fixture-first-token", "core", 70, 100, otherReset)
	send(200, "/repos/fixture/private", "fixture-second-token", "core", 11, 20, reset)
	send(200, "/search/issues", "fixture-second-token", "search", 7, 10, reset)
	send(304, "/repos/fixture/private", "fixture-first-token", "core", 99, 100, reset)
	send(200, "/rate_limit", "fixture-first-token", "core", 100, 100, reset)
	send(200, "/api/v3/rate_limit", "fixture-first-token", "core", 100, 100, reset)
	send(200, "/repos/fixture/private", "fixture-first-token", "core", 0, 0, reset)
	send(200, "/repos/fixture/private", "fixture-invalid-token", "core", 99, 100, reset)
	send(200, "/repos/fixture/private", "fixture-first-token", "private-resource-label", 99, 100, reset)
	if own, _ := counter.Own("101"); len(own) != 1 || own["UNKNOWN"] != 4 {
		t.Errorf("core counts for requests without a caller = %v, want all four under UNKNOWN and no named caller", own)
	}

	first := `{installation="101",resource="core",source="response",window_slot="0"}`
	second := `{installation="101",resource="core",source="response",window_slot="1"}`
	other := `{installation="202",resource="core",source="response",window_slot="0"}`
	search := `{installation="202",resource="search",source="response",window_slot="0"}`
	now = reset.Add(time.Second)
	text := scrapeGitHubQuota(t, registry)
	for _, want := range []string{
		"# TYPE github_api_rate_limit_utilization_ratio gauge",
		"github_api_rate_limit_used" + first + " 82",
		"github_api_rate_limit_remaining" + first + " 18",
		"github_api_rate_limit_limit" + first + " 100",
		fmt.Sprintf("github_api_rate_limit_reset_timestamp_seconds%s %d", first, reset.Unix()),
		"github_api_rate_limit_utilization_ratio" + first + " 0.82",
		fmt.Sprintf("github_api_rate_limit_observed_timestamp_seconds%s %d", first, start.Add(time.Second).Unix()),
		fmt.Sprintf("github_api_rate_limit_latest_response_timestamp_seconds%s %d", first, start.Add(2*time.Second).Unix()),
		fmt.Sprintf("github_api_rate_limit_reset_timestamp_seconds%s %d", second, otherReset.Unix()),
		"github_api_rate_limit_utilization_ratio" + second + " 0.7",
		"github_api_rate_limit_utilization_ratio" + other + " 0.55",
		"github_api_rate_limit_utilization_ratio" + search + " 0.7",
	} {
		requireQuotaLine(t, text, want)
	}
	if got := strings.Count(text, "\ngithub_api_rate_limit_utilization_ratio{"); got != 4 {
		t.Errorf("got %d quota windows, want four:\n%s", got, text)
	}
	now = reset.Add(5 * time.Minute)
	text = scrapeGitHubQuota(t, registry)
	requireQuotaLine(t, text, "github_api_rate_limit_utilization_ratio"+second+" 0.7")
	if strings.Contains(text, "github_api_rate_limit_utilization_ratio"+first) {
		t.Errorf("expired window still exported:\n%s", text)
	}
}

// If this test fails because it is brittle, delete it.
func TestGitHubQuotaDispatchOverflow(t *testing.T) {
	t.Parallel()
	now := time.Now().Truncate(time.Second)
	registry, counter := metrics.New(), githubrate.NewCounterWithClock(func() time.Time { return now })
	dispatchapi.RegisterGitHubCalls(registry, counter)
	counter.Register("fixture-token", "101")
	firstReset := now.Add(20 * time.Minute)
	var header http.Header
	transport := counter.Transport("", quotaRoundTrip(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Header: header, Body: http.NoBody}, nil
	}))
	request := httptest.NewRequest(http.MethodGet, "/repos/fixture/private", nil)
	request.Header.Set("Authorization", "Bearer fixture-token")
	send := func(i int) {
		t.Helper()
		header = quotaFixtureHeaders("core", 70+i, 100, firstReset.Add(time.Duration(i)*time.Minute))
		if _, err := transport.RoundTrip(request); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 9 {
		send(i)
	}
	first := `{installation="101",resource="core",source="response",window_slot="0"}`
	text := scrapeGitHubQuota(t, registry)
	requireQuotaLine(t, text, "github_api_rate_limit_used"+first+" 70")
	requireQuotaLine(t, text, `github_api_rate_limit_window_overflow{installation="101",resource="core",source="response"} 1`)
	if got := strings.Count(text, "\ngithub_api_rate_limit_used{"); got != 8 {
		t.Errorf("overflow exported %d windows, want eight undisturbed slots:\n%s", got, text)
	}
	now = firstReset.Add(5 * time.Minute)
	send(8)
	requireQuotaLine(t, scrapeGitHubQuota(t, registry), "github_api_rate_limit_used"+first+" 78")
}

// If this test fails because it is brittle, delete it.
func TestGitHubQuotaDispatchIdleAnswersDoNotOccupyWindows(t *testing.T) {
	t.Parallel()
	start := time.Now().Truncate(time.Second)
	now := start
	registry, counter := metrics.New(), githubrate.NewCounterWithClock(func() time.Time { return now })
	dispatchapi.RegisterGitHubCalls(registry, counter)
	counter.Register("fixture-token", "101")
	var header http.Header
	transport := counter.Transport("", quotaRoundTrip(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Header: header, Body: http.NoBody}, nil
	}))
	request := httptest.NewRequest(http.MethodGet, "/repos/fixture/private", nil)
	request.Header.Set("Authorization", "Bearer fixture-token")
	send := func(used int, reset time.Time) {
		t.Helper()
		header = quotaFixtureHeaders("core", used, 100, reset)
		if _, err := transport.RoundTrip(request); err != nil {
			t.Fatal(err)
		}
	}

	firstReset := start.Add(time.Hour)
	send(10, firstReset)
	for elapsed := 4 * time.Minute; elapsed < time.Hour; elapsed += 4 * time.Minute {
		now = start.Add(elapsed)
		send(0, now.Add(time.Hour-time.Second))
	}
	secondReset := now.Add(time.Hour)
	send(75, secondReset)

	text := scrapeGitHubQuota(t, registry)
	first := `{installation="101",resource="core",source="response",window_slot="0"}`
	second := `{installation="101",resource="core",source="response",window_slot="1"}`
	requireQuotaLine(t, text, fmt.Sprintf("github_api_rate_limit_reset_timestamp_seconds%s %d", first, firstReset.Unix()))
	requireQuotaLine(t, text, fmt.Sprintf("github_api_rate_limit_reset_timestamp_seconds%s %d", second, secondReset.Unix()))
	requireQuotaLine(t, text, "github_api_rate_limit_used"+second+" 75")
	requireQuotaLine(t, text, "github_api_rate_limit_remaining"+second+" 25")
	requireQuotaLine(t, text, "github_api_rate_limit_limit"+second+" 100")
	if got := strings.Count(text, "\ngithub_api_rate_limit_used{"); got != 2 {
		t.Errorf("idle replies consumed window slots: got %d budget windows, want two", got)
	}
	if strings.Contains(text, "\ngithub_api_rate_limit_window_overflow{") {
		t.Error("idle replies caused quota observation overflow")
	}
}

// If this test fails because it is brittle, delete it.
func TestGitHubQuotaDispatchAtomicScrape(t *testing.T) {
	t.Parallel()
	now := time.Now().Truncate(time.Second)
	reset := now.Add(time.Minute)
	var scraping bool
	registry := metrics.New()
	counter := githubrate.NewCounterWithClock(func() time.Time {
		at := now
		if scraping {
			now = reset.Add(5 * time.Minute)
		}
		return at
	})
	dispatchapi.RegisterGitHubCalls(registry, counter)
	counter.Register("fixture-token", "101")
	transport := counter.Transport("", quotaRoundTrip(func(*http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK, Header: quotaFixtureHeaders("core", 82, 100, reset), Body: http.NoBody,
		}, nil
	}))
	request := httptest.NewRequest(http.MethodGet, "/repos/fixture/private", nil)
	request.Header.Set("Authorization", "Bearer fixture-token")
	if _, err := transport.RoundTrip(request); err != nil {
		t.Fatal(err)
	}
	now, scraping = reset.Add(5*time.Minute-time.Second), true
	text := scrapeGitHubQuota(t, registry)
	labels := `{installation="101",resource="core",source="response",window_slot="0"}`
	for _, family := range []string{"used", "remaining", "limit", "reset_timestamp_seconds",
		"utilization_ratio", "observed_timestamp_seconds", "latest_response_timestamp_seconds"} {
		if !strings.Contains(text, "\ngithub_api_rate_limit_"+family+labels+" ") {
			t.Errorf("one scrape dropped %s from the tuple:\n%s", family, text)
		}
	}
	if text := scrapeGitHubQuota(t, registry); strings.Contains(text, "\ngithub_api_rate_limit_used{") {
		t.Errorf("the next scrape retained the expired window:\n%s", text)
	}
}

// If this test fails because it is brittle, delete it.
//
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // changes the process-wide default logger.
func TestGitHubQuotaDispatchRefusals(t *testing.T) {
	var log bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&log, nil)))
	testcleanup.Add(t, func() { slog.SetDefault(previous) })
	now := time.Now().Truncate(time.Second)
	registry, counter := metrics.New(), githubrate.NewCounterWithClock(func() time.Time { return now })
	dispatchapi.RegisterGitHubCalls(registry, counter)
	counter.Register("fixture-token-first", "101")
	counter.Register("fixture-token-second", "202")
	const privateBody = `{"message":"Resource not accessible by integration: private-body-marker"}`
	var calls int
	for _, row := range []struct {
		status     int
		token      string
		path       string
		body       string
		requestID  string
		hasHeaders bool
		used       int
	}{
		{403, "fixture-token-first", "/repos/fixture/private", privateBody, "", true, 10},
		{403, "fixture-token-first", "/repos/fixture/private", `{"message":"API rate limit exceeded"}`, "ABCD:1234:ABCD:1234", true, 100},
		{429, "fixture-token-second", "/api/v3/rate_limit", "", "private-request-id", false, 0},
		{403, "unregistered-token", "/repos/fixture/private", `{"message":"You have exceeded a secondary rate limit"}`, "", false, 0},
	} {
		now = now.Add(time.Second)
		header := make(http.Header)
		if row.hasHeaders {
			header = quotaFixtureHeaders("core", row.used, 100, now.Add(time.Hour))
		}
		header.Set("X-GitHub-Request-Id", row.requestID)
		client := counter.Transport(quotaAPI(row.path), quotaRoundTrip(func(*http.Request) (*http.Response, error) {
			calls++
			if row.status == http.StatusTooManyRequests {
				return &http.Response{StatusCode: row.status, Header: header, Body: &unreadQuotaBody{t}}, nil
			}
			return &http.Response{StatusCode: row.status, Header: header, Body: io.NopCloser(strings.NewReader(row.body))}, nil
		}))
		request := httptest.NewRequestWithContext(githubrate.WithCaller(t.Context(), core.GitHubCaller), http.MethodGet, row.path, nil)
		request.Header.Set("Authorization", "Bearer "+row.token)
		response, err := client.RoundTrip(request)
		if err != nil {
			t.Fatal(err)
		}
		if row.status == http.StatusTooManyRequests {
			_ = response.Body.Close()
			continue
		}
		body, err := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if err != nil || string(body) != row.body {
			t.Fatalf("caller got %q, %v; want its original answer", body, err)
		}
	}
	failure := counter.Transport("", quotaRoundTrip(func(*http.Request) (*http.Response, error) {
		calls++
		return nil, io.ErrUnexpectedEOF
	}))
	request := httptest.NewRequestWithContext(githubrate.WithCaller(t.Context(), core.GitHubCaller), http.MethodGet, "/repos/fixture/private", nil)
	request.Header.Set("Authorization", "Bearer fixture-token-first")
	if _, err := failure.RoundTrip(request); err != io.ErrUnexpectedEOF {
		t.Errorf("transport failure = %v, want %v", err, io.ErrUnexpectedEOF)
	}
	if calls != 5 {
		t.Errorf("got %d upstream attempts, want five", calls)
	}
	if !counter.SecondaryUntil("101").IsZero() || counter.SecondaryUntil("202") != now.Add(59*time.Second) {
		t.Error("observation changed the legacy secondary holds")
	}
	text := scrapeGitHubQuota(t, registry)
	for _, want := range []string{
		fmt.Sprintf(`github_api_rate_limit_last_refusal_timestamp_seconds{installation="101",resource="core",source="response",class="primary"} %d`, now.Add(-2*time.Second).Unix()),
		// The 429 names neither X-RateLimit-Remaining: 0 nor Retry-After, and its body is never read,
		// so the refusal rule leaves it unclassified; the refusal of a token no installation registered
		// is counted under installation="unknown".
		fmt.Sprintf(`github_api_rate_limit_last_refusal_timestamp_seconds{installation="202",resource="unknown",source="response",class="unclassified"} %d`, now.Add(-time.Second).Unix()),
		fmt.Sprintf(`github_api_rate_limit_last_refusal_timestamp_seconds{installation="unknown",resource="unknown",source="response",class="secondary"} %d`, now.Unix()),
	} {
		requireQuotaLine(t, text, want)
	}
	if got := strings.Count(text, "\ngithub_api_rate_limit_last_refusal_timestamp_seconds{"); got != 3 {
		t.Errorf("got %d refusal series, want three:\n%s", got, text)
	}
	freshRegistry := metrics.New()
	dispatchapi.RegisterGitHubCalls(freshRegistry, githubrate.NewCounter())
	if text := scrapeGitHubQuota(t, freshRegistry); strings.Contains(text, "\ngithub_api_rate_limit_last_refusal_timestamp_seconds{") {
		t.Errorf("a new process reported an invented refusal timestamp:\n%s", text)
	}
	var events []map[string]any
	for line := range strings.SplitSeq(strings.TrimSpace(log.String()), "\n") {
		if line == "" {
			continue
		}
		var event map[string]any
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatal(err)
		}
		if event["msg"] == "github_quota_refusal" {
			events = append(events, event)
		}
	}
	if len(events) != 3 {
		t.Fatalf("got %d quota refusal events, want three:\n%s", len(events), &log)
	}
	if events[0]["request_id"] != "ABCD:1234:ABCD:1234" || events[1]["request_id"] != nil || events[2]["installation"] != "unknown" {
		t.Errorf("unexpected request and installation identifiers: %v", events)
	}
	for _, event := range events {
		for field := range event {
			switch field {
			case "time", "level", "msg", "installation", "resource", "class", "observed_timestamp_seconds", "request_id":
			default:
				t.Errorf("unexpected quota event field %q", field)
			}
		}
	}
	for _, private := range []string{"fixture-token", "private-body-marker", "private-request-id", "/repos/fixture", "unregistered-token"} {
		if strings.Contains(text, private) || strings.Contains(log.String(), private) {
			t.Errorf("quota telemetry contains %q", private)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestGitHubQuotaRefusalAcrossRegistrationExpiry(t *testing.T) {
	t.Parallel()
	now := time.Now().Truncate(time.Second)
	registry, counter := metrics.New(), githubrate.NewCounterWithClock(func() time.Time { return now })
	dispatchapi.RegisterGitHubCalls(registry, counter)
	const token = "fixture-expiring-token"
	counter.Register(token, "101")

	now = now.Add(2 * time.Hour)
	arrived := now
	message := strings.NewReader(`{"message":"You have exceeded a secondary rate limit"}`)
	transport := counter.Transport("", quotaRoundTrip(func(*http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusForbidden,
			Header:     quotaFixtureHeaders("core", 25, 100, arrived.Add(time.Hour)),
			Body: io.NopCloser(quotaReadFunc(func(p []byte) (int, error) {
				now = arrived.Add(time.Second)
				return message.Read(p)
			})),
		}, nil
	}))
	request := httptest.NewRequest(http.MethodGet, "/repos/fixture/private", nil)
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := transport.RoundTrip(request)
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()

	if got, want := counter.SecondaryUntil("101"), arrived.Add(time.Minute); !got.Equal(want) {
		t.Errorf("secondary hold ends at %v, want %v (based on the live registration before reading)", got, want)
	}
	if own, _ := counter.Own("101"); len(own) != 0 {
		t.Errorf("legacy counter attributed the reply to the expired registration: %v", own)
	}
	text := scrapeGitHubQuota(t, registry)
	requireQuotaLine(t, text,
		fmt.Sprintf(`github_api_rate_limit_last_refusal_timestamp_seconds{installation="101",resource="core",source="response",class="secondary"} %d`, arrived.Unix()))
	requireQuotaLine(t, text, `github_api_rate_limit_used{installation="101",resource="core",source="response",window_slot="0"} 25`)
	if strings.Count(text, "\ngithub_api_rate_limit_last_refusal_timestamp_seconds{") != 1 {
		t.Errorf("want exactly one refusal, attributed to the installation live at header arrival:\n%s", text)
	}
}

// If this test fails because it is brittle, delete it.
func TestGitHubQuotaCapturesRESTRegistrationBeforeBuffering(t *testing.T) {
	t.Parallel()
	now := time.Now().Truncate(time.Second)
	registry, counter := metrics.New(), githubrate.NewCounterWithClock(func() time.Time { return now })
	dispatchapi.RegisterGitHubCalls(registry, counter)
	const token = "fixture-expiring-token"
	counter.Register(token, "101")
	now = now.Add(2 * time.Hour)
	arrived := now
	message := strings.NewReader(`{"message":"You have exceeded a secondary rate limit"}`)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.fixture", PEM: apitest.FixtureAppPEM(t)}, "https://example.invalid",
		githubapp.WithRateCounter(counter),
		githubapp.WithHTTPClient(&http.Client{Transport: quotaRoundTrip(func(*http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusForbidden,
				Header:     quotaFixtureHeaders("core", 25, 100, arrived.Add(time.Hour)),
				Body: io.NopCloser(quotaReadFunc(func(p []byte) (int, error) {
					now = arrived.Add(time.Second)
					return message.Read(p)
				})),
			}, nil
		})}))
	if err != nil {
		t.Fatal(err)
	}
	if _, status, _, err := client.ReadPastHold(t.Context(), token, "/repos/fixture/private"); err != nil || status != http.StatusForbidden {
		t.Fatalf("read status = %d, error = %v; want an upstream 403", status, err)
	}
	if got := counter.SecondaryUntil("101"); !got.IsZero() {
		t.Errorf("legacy hold used a registration expired before REST buffering ended: %v", got)
	}
	requireQuotaLine(t, scrapeGitHubQuota(t, registry),
		fmt.Sprintf(`github_api_rate_limit_last_refusal_timestamp_seconds{installation="101",resource="core",source="response",class="secondary"} %d`, arrived.Unix()))
}

func TestGitHubQuotaDispatchKeepsOnlyHeaderEvidenceOnInterruptedREST(t *testing.T) {
	// Not parallel: changes the process-wide default logger.
	var log bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&log, nil)))
	testcleanup.Add(t, func() { slog.SetDefault(previous) })
	for _, row := range []struct {
		name      string
		remaining int
		used      int
		class     string
	}{
		// A 403 is a refusal unless its body is one of GitHub's non-rate messages; this body stops
		// short, so the headers alone class it, and they name no limit: unclassified.
		{"body prefix alone", 75, 25, "unclassified"},
		{"independently exhausted budget", 0, 100, "primary"},
	} {
		t.Run(row.name, func(t *testing.T) {
			log.Reset()
			now := time.Now().Truncate(time.Second)
			registry, counter := metrics.New(), githubrate.NewCounterWithClock(func() time.Time { return now })
			dispatchapi.RegisterGitHubCalls(registry, counter)
			const token = "fixture-rest-token"
			counter.Register(token, "101")
			client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.fixture", PEM: apitest.FixtureAppPEM(t)}, "https://example.invalid",
				githubapp.WithRateCounter(counter),
				githubapp.WithHTTPClient(&http.Client{Transport: quotaRoundTrip(func(*http.Request) (*http.Response, error) {
					header := quotaFixtureHeaders("core", row.used, 100, now.Add(time.Hour))
					body := io.MultiReader(strings.NewReader(`{"message":"You have exceeded a secondary rate limit."}`), quotaReadFunc(func([]byte) (int, error) {
						return 0, io.ErrUnexpectedEOF
					}))
					return &http.Response{StatusCode: http.StatusForbidden, Header: header, Body: io.NopCloser(body)}, nil
				})}))
			if err != nil {
				t.Fatal(err)
			}
			if _, _, _, err := client.ReadPastHold(t.Context(), token, "/repos/fixture/private"); err == nil {
				t.Fatal("interrupted read lost its error")
			}
			text := scrapeGitHubQuota(t, registry)
			requireQuotaLine(t, text, fmt.Sprintf(`github_api_rate_limit_remaining{installation="101",resource="core",source="response",window_slot="0"} %d`, row.remaining))
			refusals := strings.Count(text, "\ngithub_api_rate_limit_last_refusal_timestamp_seconds{")
			requireQuotaLine(t, text, fmt.Sprintf(`github_api_rate_limit_last_refusal_timestamp_seconds{installation="101",resource="core",source="response",class="%s"} %d`, row.class, now.Unix()))
			if refusals != 1 {
				t.Errorf("expected exactly one %s refusal, got %d", row.class, refusals)
			}
			var gaps int
			for line := range strings.SplitSeq(strings.TrimSpace(log.String()), "\n") {
				var event map[string]any
				if json.Unmarshal([]byte(line), &event) != nil || event["msg"] != "github_quota_inspection_gap" {
					continue
				}
				gaps++
				if event["installation"] != "101" || event["resource"] != "core" || event["status"] != float64(403) ||
					event["observed_timestamp_seconds"] != float64(now.Unix()) {
					t.Errorf("gap did not preserve the response identity: %v", event)
				}
			}
			if gaps != 1 {
				t.Errorf("got %d quota inspection gaps, want one", gaps)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestGitHubQuotaDispatchGraphQL(t *testing.T) {
	t.Parallel()
	now := time.Now().Truncate(time.Second)
	registry, counter := metrics.New(), githubrate.NewCounterWithClock(func() time.Time { return now })
	dispatchapi.RegisterGitHubCalls(registry, counter)
	counter.Register("fixture-graphql-token", "101")
	limits := &quotaTestHold{}
	const (
		lastPoint = `{"data":{"t":"RATE_LIMITED"},"errors":[{"type":"NOT_FOUND","message":"not found"}]}`
		refusal   = `{"data":null,"errors":[{"type":"RATE_LIMITED","message":"API rate limit exceeded"}]}`
		secondary = `{"errors":[{"message":"You have exceeded a secondary rate limit"}]}`
		plain     = `{"data":{"viewer":{"login":"fixture"}}}`
	)
	var calls int
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.fixture", PEM: apitest.FixtureAppPEM(t)}, "https://example.invalid",
		githubapp.WithRateCounter(counter), githubapp.WithLimits(limits),
		githubapp.WithHTTPClient(&http.Client{Transport: quotaRoundTrip(func(*http.Request) (*http.Response, error) {
			calls++
			var body string
			header := quotaFixtureHeaders("graphql", 100, 100, now.Add(time.Hour))
			switch calls {
			case 1:
				body = lastPoint
			case 2:
				body = refusal
			case 3:
				// Budget left, so the rule reads the class from the message; with
				// X-RateLimit-Remaining: 0 it would be primary.
				body = secondary
				header = quotaFixtureHeaders("graphql", 25, 100, now.Add(time.Hour))
			case 4:
				body = plain
				header = quotaFixtureHeaders("graphql", 25, 100, now.Add(time.Hour))
				header.Set("Retry-After", "30")
			default:
				return nil, fmt.Errorf("unexpected upstream query %d", calls)
			}
			return &http.Response{StatusCode: http.StatusOK,
				Header: header,
				Body:   io.NopCloser(strings.NewReader(body))}, nil
		})}))
	if err != nil {
		t.Fatal(err)
	}
	send := func(wantBody string, wantHeld bool) {
		t.Helper()
		body, _, _, err := client.GraphQL(t.Context(), "fixture-graphql-token", "query { viewer { login } }", nil)
		limited, ok := githubapp.AsRateLimit(err)
		if !ok || limited.Held != wantHeld || string(body) != wantBody {
			t.Fatalf("GraphQL body = %q, error = %v; want %q, rate-limit error with Held=%v", body, err, wantBody, wantHeld)
		}
	}
	send(lastPoint, false)
	if text := scrapeGitHubQuota(t, registry); strings.Contains(text, "\ngithub_api_rate_limit_last_refusal_timestamp_seconds{") {
		t.Errorf("a delivered last point is not a refusal:\n%s", text)
	}
	*limits = quotaTestHold{}
	now = now.Add(time.Second)
	send(refusal, false)
	refusedAt := now
	now = now.Add(time.Second)
	send("", true)
	if calls != 2 {
		t.Errorf("got %d upstream queries, want two, with the third stopped by the local hold", calls)
	}
	requireQuotaLine(t, scrapeGitHubQuota(t, registry),
		fmt.Sprintf(`github_api_rate_limit_last_refusal_timestamp_seconds{installation="101",resource="graphql",source="response",class="primary"} %d`, refusedAt.Unix()))
	*limits = quotaTestHold{}
	send(secondary, false)
	secondaryAt := now
	requireQuotaLine(t, scrapeGitHubQuota(t, registry),
		fmt.Sprintf(`github_api_rate_limit_last_refusal_timestamp_seconds{installation="101",resource="graphql",source="response",class="secondary"} %d`, now.Unix()))
	*limits = quotaTestHold{}
	now = now.Add(time.Second)
	send(plain, false)
	if limits.wait != 30*time.Second {
		t.Errorf("successful Retry-After recorded a wait of %v, want 30s", limits.wait)
	}
	text := scrapeGitHubQuota(t, registry)
	requireQuotaLine(t, text,
		fmt.Sprintf(`github_api_rate_limit_last_refusal_timestamp_seconds{installation="101",resource="graphql",source="response",class="secondary"} %d`, secondaryAt.Unix()))
	requireQuotaLine(t, text,
		fmt.Sprintf(`github_api_rate_limit_last_refusal_timestamp_seconds{installation="101",resource="graphql",source="response",class="primary"} %d`, refusedAt.Unix()))
}

// If this test fails because it is brittle, delete it.
func TestGitHubQuotaDispatchGraphQLWithoutPacing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, body, class string
		status            int
		retry             bool
		interrupted       bool
	}{
		{"envelope", `{"errors":[{"type":"RATE_LIMITED"}]}`, "unclassified", http.StatusOK, false, false},
		{"forbidden-typed-envelope", `{"data":null,"errors":[{"type":"RATE_LIMITED","message":"API rate limit exceeded for installation"}]}`, "primary", http.StatusForbidden, false, false},
		{"forbidden-rest-message", `{"message":"You have exceeded a secondary rate limit."}`, "secondary", http.StatusForbidden, false, false},
		{"forbidden-duplicate-envelopes", `{"errors":[],"errors":[{"type":"RATE_LIMITED"}]}`, "unclassified", http.StatusForbidden, false, false},
		{"forbidden-interrupted-envelope", `{"errors":[{"type":"RATE_LIMITED"}]}`, "unclassified", http.StatusForbidden, false, true},
		{"successful-retry-after", `{"data":{"viewer":{"login":"fixture"}}}`, "", http.StatusOK, true, false},
		{"permission-quoting-secondary-limit", `{"errors":[{"type":"FORBIDDEN","message":"Resource not accessible by integration for 'secondary rate limit'."}]}`, "", http.StatusOK, false, false},
		{"duplicate-error-arrays", `{"errors":[],"errors":[{"type":"RATE_LIMITED"}]}`, "", http.StatusOK, false, false},
		{"interrupted-typed-envelope", `{"errors":[{"type":"RATE_LIMITED"}]}`, "", http.StatusOK, false, true},
		{"refused-with-retry-after", `{"data":null,"errors":[{"type":"RATE_LIMITED"}]}`, "secondary", http.StatusOK, true, false},
		{"interrupted-refusal", `{"data":null}`, "unclassified", http.StatusTooManyRequests, false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			now := time.Now().Truncate(time.Second)
			registry, counter := metrics.New(), githubrate.NewCounterWithClock(func() time.Time { return now })
			dispatchapi.RegisterGitHubCalls(registry, counter)
			const token = "fixture-graphql-token"
			counter.Register(token, "101")
			client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.fixture", PEM: apitest.FixtureAppPEM(t)}, "https://example.invalid",
				githubapp.WithRateCounter(counter),
				githubapp.WithHTTPClient(&http.Client{Transport: quotaRoundTrip(func(*http.Request) (*http.Response, error) {
					header := quotaFixtureHeaders("graphql", 25, 100, now.Add(time.Hour))
					if row.retry {
						header.Set("Retry-After", "30")
					}
					var body io.Reader = strings.NewReader(row.body)
					if row.interrupted {
						body = io.MultiReader(body, quotaReadFunc(func([]byte) (int, error) {
							return 0, io.ErrUnexpectedEOF
						}))
					}
					return &http.Response{StatusCode: row.status, Header: header, Body: io.NopCloser(body)}, nil
				})}))
			if err != nil {
				t.Fatal(err)
			}
			body, status, _, err := client.GraphQL(t.Context(), token, "query { viewer { login } }", nil)
			if (err != nil) != row.interrupted || status != row.status || string(body) != row.body {
				t.Fatalf("body = %q, status = %d, error = %v; want body %q, status %d, interrupted %v",
					body, status, err, row.body, row.status, row.interrupted)
			}
			text := scrapeGitHubQuota(t, registry)
			if row.class == "" {
				if strings.Contains(text, "\ngithub_api_rate_limit_last_refusal_timestamp_seconds{") {
					t.Errorf("%s produced a refusal:\n%s", row.name, text)
				}
				return
			}
			requireQuotaLine(t, text,
				fmt.Sprintf(`github_api_rate_limit_last_refusal_timestamp_seconds{installation="101",resource="graphql",source="response",class="%s"} %d`, row.class, now.Unix()))
		})
	}
}

type quotaRoundTrip func(*http.Request) (*http.Response, error)

func (f quotaRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type quotaReadFunc func([]byte) (int, error)

func (f quotaReadFunc) Read(p []byte) (int, error) { return f(p) }

type unreadQuotaBody struct{ t *testing.T }

func (b *unreadQuotaBody) Read([]byte) (int, error) {
	b.t.Error("quota observation read a response that needs only headers")
	return 0, io.EOF
}

func (*unreadQuotaBody) Close() error { return nil }

func quotaFixtureHeaders(resource string, used, limit int, reset time.Time) http.Header {
	header := make(http.Header, 5)
	header.Set("X-RateLimit-Resource", resource)
	header.Set("X-RateLimit-Used", strconv.Itoa(used))
	header.Set("X-RateLimit-Remaining", strconv.Itoa(limit-used))
	header.Set("X-RateLimit-Limit", strconv.Itoa(limit))
	header.Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
	return header
}

func scrapeGitHubQuota(t *testing.T, registry *metrics.Registry) string {
	t.Helper()
	response := httptest.NewRecorder()
	registry.Handler().ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("/metrics status = %d", response.Code)
	}
	var quota strings.Builder
	for line := range strings.SplitSeq(response.Body.String(), "\n") {
		if strings.HasPrefix(line, "github_api_rate_limit_") || strings.HasPrefix(line, "# TYPE github_api_rate_limit_") {
			quota.WriteString(line)
			quota.WriteByte('\n')
		}
	}
	return quota.String()
}

func requireQuotaLine(t *testing.T, text, want string) {
	t.Helper()
	if !strings.Contains("\n"+text, "\n"+want+"\n") {
		t.Errorf("/metrics has no line %s:\n%s", want, text)
	}
}

type quotaTestHold struct {
	scope string
	wait  time.Duration
}

func (h *quotaTestHold) Wait(_ context.Context, scope string) (time.Duration, time.Time, error) {
	if h.scope == scope {
		return h.wait, time.Time{}, nil
	}
	return 0, time.Time{}, nil
}

func (h *quotaTestHold) SharedWait(ctx context.Context, scope string) (time.Duration, time.Time, error) {
	return h.Wait(ctx, scope)
}

func (h *quotaTestHold) Record(_ context.Context, scope string, wait time.Duration, _ ratelimit.Cause) (ratelimit.Limit, error) {
	h.scope, h.wait = scope, wait
	return ratelimit.Limit{}, nil
}

func (h *quotaTestHold) RecordRESTPrimary(ctx context.Context, scope string, wait time.Duration, cause ratelimit.Cause) (ratelimit.Limit, error) {
	return h.Record(ctx, scope, wait, cause)
}

func (*quotaTestHold) Strike(context.Context, string, time.Duration, ratelimit.Cause) (ratelimit.Limit, error) {
	panic("fixture only answers primary refusals")
}

func TestAHistoryCallIsCountedUnderItsOwnCaller(t *testing.T) {
	t.Parallel()
	counter := githubrate.NewCounter()
	var mu sync.Mutex
	recorded := map[string]int{}
	counter.SetRecorder(func(call githubrate.Call) {
		mu.Lock()
		defer mu.Unlock()
		recorded[call.Caller]++
	})
	const head = "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1"
	reset := strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10)
	var served, listed atomic.Int64
	mux := http.NewServeMux()
	answer := func(pattern string, body func() string) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			served.Add(1)
			header := w.Header()
			header.Set("X-RateLimit-Resource", githubrate.Core)
			header.Set("X-RateLimit-Used", "1")
			header.Set("X-RateLimit-Limit", "5000")
			header.Set("X-RateLimit-Reset", reset)
			if r.Method == http.MethodPost {
				w.WriteHeader(http.StatusCreated)
			}
			_, _ = io.WriteString(w, body())
		})
	}
	answer("GET /repos/acme/widgets/installation", func() string {
		return `{"id":77,"app_slug":"dispatch-test","permissions":{"contents":"read","pull_requests":"read"}}`
	})
	answer("POST /app/installations/77/access_tokens", func() string {
		return fmt.Sprintf(`{"token":"ghs_history","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
	})
	answer("GET /repos/acme/widgets/commits/"+head+"/pulls", func() string {
		repoID, pullID := apitest.TestPullIDs("acme/widgets", 7)
		return fmt.Sprintf(`[{"id":%d,"number":7,"title":"Tidy the build","body":"","html_url":"https://github.com/acme/widgets/pull/7","state":"open",
			"updated_at":"2026-11-05T07:15:08Z","head":{"ref":"tidy","sha":%q,"repo":{"id":%d,"full_name":"acme/widgets"}},
			"base":{"ref":"main","repo":{"id":%d,"full_name":"acme/widgets"}}}]`, pullID, head, repoID, repoID)
	})
	answer("GET /repos/acme/widgets/pulls/7/commits", func() string {
		listed.Add(1)
		return `[{"sha":"` + head + `","commit":{"message":"Tidy the build"}}]`
	})
	github := githubtest.Serve(t, githubtest.Spec{Handle: mux.ServeHTTP})
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.history", PEM: apitest.FixtureAppPEM(t)}, github.URL, githubapp.WithRateCounter(counter))
	if err != nil {
		t.Fatal(err)
	}
	pool := storetest.Open(t).Pool
	ctx := githubrate.WithCaller(t.Context(), "api")
	if written, atHead, err := delivery.NewAttributor().ReadThroughCommitPulls(ctx, pool, client, nil, "acme/widgets", head, time.Now()); err != nil || written != 1 || !atHead {
		t.Fatalf("the read wrote %d heads, at head %t: %v; want pull request 7 at the commit", written, atHead, err)
	}
	var complete bool
	if err := pool.QueryRow(ctx, `select attribution_complete from pull_request_heads where repo = 'acme/widgets' and number = 7`).Scan(&complete); err != nil || !complete {
		t.Fatalf("pull request 7's stored attribution is complete = %t, error = %v; want complete", complete, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if listed.Load() != 1 || recorded["commit_history"] != 1 {
		t.Errorf("the counter counted %d calls under commit_history, and GitHub served %d pages of the commit list; want one of each", recorded["commit_history"], listed.Load())
	}
	total := 0
	for _, calls := range recorded {
		total += calls
	}
	if want := int(served.Load()) - 1; recorded["api"] != want || total != int(served.Load()) {
		t.Errorf("the counter counted %v of the %d calls GitHub served; want the commit list's under commit_history and the other %d under api", recorded, served.Load(), want)
	}
}
