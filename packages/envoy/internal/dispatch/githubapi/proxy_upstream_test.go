package githubapi

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/githubrate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/githubtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const (
	upstreamPull = "repos/acme/web/pulls/7"
	keptPull     = `{"title":"Kept pull request"}`
	keptETag     = `"pull-7"`
)

func proxyReadSequence(t *testing.T, statuses ...int) (func() *httptest.ResponseRecorder, *time.Time) {
	t.Helper()
	return proxyReadSequenceLimitedBy(t, func(w http.ResponseWriter) { githubtest.WriteSecondaryLimit(w, "47") }, statuses...)
}

// proxyReadSequenceLimitedBy scripts GitHub's repo read, independently of installation and token
// calls, and answers each 403 with limit. The private cache's clock measures age without sleeping
// or moving the client's token clock.
func proxyReadSequenceLimitedBy(t *testing.T, limit func(http.ResponseWriter), statuses ...int) (func() *httptest.ResponseRecorder, *time.Time) {
	t.Helper()
	client, fake := newProxyRig(t)
	now := time.Now()
	cache := clockedCache(&now)
	var calls atomic.Int32
	fake.read = func(w http.ResponseWriter, r *http.Request) {
		index := int(calls.Add(1)) - 1
		if index >= len(statuses) {
			t.Errorf("unexpected GitHub read %d", index+1)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		switch status := statuses[index]; status {
		case http.StatusOK:
			w.Header().Set("ETag", keptETag)
			answering(keptPull)(w, r)
		case http.StatusNotModified:
			if got := r.Header.Get("If-None-Match"); got != keptETag {
				t.Errorf("If-None-Match = %q, want %q", got, keptETag)
			}
			w.WriteHeader(status)
		case http.StatusForbidden:
			limit(w)
		default:
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = fmt.Fprintf(w, `{"message":%q}`, http.StatusText(status))
		}
	}
	return func() *httptest.ResponseRecorder { return cacheRequest(client, cache, upstreamPull) }, &now
}

func wantProxyError(t *testing.T, got *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if got.Code != status || errorCode(t, got) != code || got.Header().Get("Age") != "" {
		t.Errorf("status %d body %s Age %q, want %d %s without Age", got.Code, got.Body.String(), got.Header().Get("Age"), status, code)
	}
}

func wantKeptPull(t *testing.T, got *httptest.ResponseRecorder, age string) {
	t.Helper()
	if got.Code != http.StatusOK || got.Body.String() != keptPull || got.Header().Get("Age") != age || got.Header().Get("Content-Type") != "application/json; charset=utf-8" {
		t.Errorf("status %d body %s headers %v, want original 200 JSON answer with Age %q", got.Code, got.Body.String(), got.Header(), age)
	}
}

func TestARepositoryWithNoInstallationIsA404GitHubAppNotInstalled(t *testing.T) {
	client, _ := newProxyRig(t)
	got := cacheRequest(client, newResponseCache(), "repos/acme/elsewhere/pulls/7")
	wantProxyError(t, got, http.StatusNotFound, "GITHUB_APP_NOT_INSTALLED")
}

func TestAnAppWithNoKeyIsStillA503GitHubTokenUnavailable(t *testing.T) {
	wantProxyError(t, cacheRequest(nil, newResponseCache(), upstreamPull), http.StatusServiceUnavailable, "GITHUB_TOKEN_UNAVAILABLE")
}

func TestGitHubsOwn404ForAMissingPullRequestPassesThroughWithNoNotInstalledCode(t *testing.T) {
	read, _ := proxyReadSequence(t, http.StatusNotFound)
	got := read()
	if got.Code != http.StatusNotFound || got.Body.String() != `{"message":"Not Found"}` || got.Header().Get("Content-Type") != "application/json" {
		t.Errorf("status %d body %s headers %v, want GitHub's own 404 unchanged", got.Code, got.Body.String(), got.Header())
	}
}

func TestAGitHub5xxIsServedFromTheKeptAnswerWithItsAge(t *testing.T) {
	read, now := proxyReadSequence(t, http.StatusOK, http.StatusNotModified, http.StatusBadGateway, http.StatusGatewayTimeout)
	wantKeptPull(t, read(), "")
	*now = now.Add(9 * time.Minute)
	wantKeptPull(t, read(), "")
	*now = now.Add(95*time.Second + 500*time.Millisecond)
	wantKeptPull(t, read(), "95") // Since the 304, not since the original 200.
	*now = now.Add(20 * time.Second)
	wantKeptPull(t, read(), "115") // The first 5xx neither removed nor revalidated the answer.
}

// titleReader hides what GitHub answers with its title, and nothing else.
type titleReader string

func (titleReader) Number(context.Context, string, int) (Sight, error) { return Seen, nil }

func (titleReader) Commit(context.Context, string, string) (Sight, error) { return Seen, nil }

func (hidden titleReader) Titled(_ context.Context, title, _ string) (Sight, error) {
	if title == string(hidden) {
		return Hidden, nil
	}
	return Seen, nil
}

// TestTheAgeIsThatOfTheAnswerSent: GitHub fails to answer a pull request that the proxy keeps. Read as
// itself, it is sent with its age. Read as an issue that GitHub does answer, that answer is sent and has
// no age. Hidden from the caller by the title that the kept answer alone gives, it is GitHub's 404 on both
// paths, whose headers do not tell that it is kept.
func TestTheAgeIsThatOfTheAnswerSent(t *testing.T) {
	client, fake := newProxyRig(t)
	now, down := time.Now(), false
	cache := clockedCache(&now)
	fake.read = func(w http.ResponseWriter, r *http.Request) {
		if asPull := strings.Contains(r.URL.Path, "/pulls/"); down && asPull {
			w.WriteHeader(http.StatusBadGateway)
		} else if asPull {
			answering(keptPull)(w, r)
		} else {
			answering(`{"title":"Kept issue","repository_url":"https://api.github.com/repos/acme/web","pull_request":{}}`)(w, r)
		}
	}
	read := func(path string, reader Reader) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		proxyREST(response, httptest.NewRequest(http.MethodGet, Prefix+path, nil), client, nil, reader, cache)
		return response
	}
	for _, path := range []string{upstreamPull, "repos/acme/web/issues/7"} {
		if got := read(path, titleReader("")); got.Code != http.StatusOK || got.Header().Get("Age") != "" {
			t.Fatalf("%s while GitHub answers: %d %s, Age %q", path, got.Code, got.Body, got.Header().Get("Age"))
		}
	}
	now, down = now.Add(95*time.Second), true
	for _, tc := range []struct {
		path   string
		reader titleReader
		status int
		age    string
	}{
		{upstreamPull, "", http.StatusOK, "95"},
		{"repos/acme/web/issues/7", "", http.StatusOK, ""},
		{upstreamPull, "Kept pull request", http.StatusNotFound, ""},
		{"repos/acme/web/issues/7", "Kept pull request", http.StatusNotFound, ""},
	} {
		if got := read(tc.path, tc.reader); got.Code != tc.status || got.Header().Get("Age") != tc.age {
			t.Errorf("%s with %q hidden while GitHub fails: %d %s, Age %q; want %d, Age %q", tc.path, string(tc.reader), got.Code, got.Body, got.Header().Get("Age"), tc.status, tc.age)
		}
	}
}

func TestAWorkflowRunsAnswerStaledByChangedChecksIsNotServedOnGitHub5xx(t *testing.T) {
	client, fake := newProxyRig(t)
	now := time.Now()
	cache := clockedCache(&now)
	checks := "repos/acme/web/commits/" + headSHA + "/check-runs"
	runs := "repos/acme/web/actions/runs?head_sha=" + headSHA
	const oldRuns = `{"total_count":1,"workflow_runs":[{"check_suite_id":1,"event":"push","path":".github/workflows/ci.yml"}]}`
	const runsETag = `"runs"`
	var checksReads, runsReads atomic.Int32
	fake.read = func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/" + checks:
			id := checksReads.Add(1)
			answering(fmt.Sprintf(`{"check_runs":[{"id":%d,"name":"build","status":"in_progress","check_suite":{"id":%d}}]}`, id, id))(w, r)
		case "/repos/acme/web/actions/runs":
			switch runsReads.Add(1) {
			case 1:
				w.Header().Set("ETag", runsETag)
				answering(oldRuns)(w, r)
			case 2:
				w.WriteHeader(http.StatusServiceUnavailable)
			default:
				if got := r.Header.Get("If-None-Match"); got != runsETag {
					t.Errorf("If-None-Match = %q, want %q", got, runsETag)
				}
				w.WriteHeader(http.StatusNotModified)
			}
		default:
			githubtest.Unexpected(t, w, r)
		}
	}
	readChecks := func() {
		t.Helper()
		if got := cacheRequest(client, cache, checks); got.Code != http.StatusOK {
			t.Fatalf("check runs: status %d body %s, want 200", got.Code, got.Body.String())
		}
	}
	wantRuns := func() {
		t.Helper()
		if got := cacheRequest(client, cache, runs); got.Code != http.StatusOK || strings.TrimSpace(got.Body.String()) != oldRuns || got.Header().Get("Age") != "" {
			t.Fatalf("workflow runs: status %d body %s Age %q, want validated runs", got.Code, got.Body.String(), got.Header().Get("Age"))
		}
	}
	readChecks()
	now = now.Add(10 * time.Second)
	wantRuns()
	now = now.Add(5 * time.Second)
	readChecks()
	wantProxyError(t, cacheRequest(client, cache, runs), http.StatusBadGateway, "GITHUB_UPSTREAM")
	wantRuns() // The 503 does not remove the validator. GitHub can still confirm the runs with a 304.
}

func TestARateLimitIsServedFromTheKeptAnswer(t *testing.T) {
	read, now := proxyReadSequence(t, http.StatusOK, http.StatusForbidden, http.StatusNotModified)
	wantKeptPull(t, read(), "")
	*now = now.Add(40 * time.Second)
	got := read()
	wantKeptPull(t, got, "40")
	if retry := got.Header().Get("Retry-After"); retry != "" {
		t.Errorf("Retry-After on a kept answer = %q, want none", retry)
	}
	*now = now.Add(time.Minute)
	wantKeptPull(t, read(), "") // The rate limit did not remove the validator.
}

// A read that a hold another process recorded in github_rate_limits covers never reaches GitHub,
// and it is served the kept answer as a rate limit GitHub answers is; with no kept answer it stays
// a 503 whose Retry-After is what the hold has left.
func TestAHoldRecordedInGitHubRateLimitsIsServedFromTheKeptAnswer(t *testing.T) {
	database := storetest.Open(t)
	client, fake := newProxyRig(t, githubapp.WithLimits(ratelimit.New(database.Pool)))
	now := time.Now()
	cache := clockedCache(&now)
	var reads atomic.Int32
	fake.read = func(w http.ResponseWriter, r *http.Request) {
		reads.Add(1)
		w.Header().Set("ETag", keptETag)
		answering(keptPull)(w, r)
	}
	wantKeptPull(t, cacheRequest(client, cache, upstreamPull), "")

	// The hold's end is staged state for the database's clock, which judges it, not a wait: longer
	// than any go test -timeout, so it still holds at each later read however slow the run is.
	const heldFor = 24 * time.Hour
	ctx := testwait.Context(t)
	scope := githubapp.InstallationScope(11)
	if _, err := ratelimit.New(storetest.SecondProcess(t, database).Pool).Record(ctx, scope, heldFor, githubrate.CausePrimaryLimit); err != nil {
		t.Fatalf("record a hold under %s: %v", scope, err)
	}
	now = now.Add(40 * time.Second)
	logged := captureProxyLog(t)
	kept := cacheRequest(client, cache, upstreamPull)
	wantKeptPull(t, kept, "40")
	if retry := kept.Header().Get("Retry-After"); retry != "" {
		t.Errorf("Retry-After on a kept answer = %q, want none", retry)
	}
	if n := reads.Load(); n != 1 {
		t.Errorf("GitHub reads %d, want 1: a held read sends nothing", n)
	}
	warnings := logged.Lines("level=WARN")
	if strings.Count(warnings, "\n") != 1 || !strings.Contains(warnings, "dispatch: GitHub proxy served a kept answer") || !strings.Contains(warnings, "rate_limit_held=true") || !strings.Contains(warnings, "age_seconds=40") {
		t.Errorf("WARN lines %q, want one kept-answer line naming the held limit and an age of 40 s", warnings)
	}

	left := func() float64 {
		t.Helper()
		var seconds float64
		if err := database.Pool.QueryRow(ctx, `select extract(epoch from until - clock_timestamp()) from github_rate_limits where scope = $1`, scope).Scan(&seconds); err != nil {
			t.Fatalf("read what the hold under %s has left: %v", scope, err)
		}
		return seconds
	}
	before := left()
	none := cacheRequest(client, cache, "repos/acme/web/pulls/8")
	after := left()
	wantProxyError(t, none, http.StatusServiceUnavailable, "GITHUB_RATE_LIMITED")
	retry, err := strconv.Atoi(none.Header().Get("Retry-After"))
	if low, high := int(math.Ceil(after)), int(math.Ceil(before)); err != nil || retry < low || retry > high {
		t.Errorf("Retry-After %q on a held read with no kept answer, want whole seconds from %d to %d, what the hold had left around the read", none.Header().Get("Retry-After"), low, high)
	}
	if n := reads.Load(); n != 1 {
		t.Errorf("GitHub reads %d after the read with no kept answer, want 1: a held read sends nothing", n)
	}
}

func TestAKeptAnswerOlderThanTenMinutesIsNotServed(t *testing.T) {
	read, now := proxyReadSequence(t, http.StatusOK, http.StatusBadGateway, http.StatusGatewayTimeout, http.StatusForbidden, http.StatusNotModified)
	wantKeptPull(t, read(), "")
	*now = now.Add(10 * time.Minute)
	wantKeptPull(t, read(), "600")
	*now = now.Add(time.Nanosecond)
	wantProxyError(t, read(), http.StatusBadGateway, "GITHUB_UPSTREAM")
	wantProxyError(t, read(), http.StatusServiceUnavailable, "GITHUB_RATE_LIMITED")
	wantKeptPull(t, read(), "") // Too old to serve on error, but not removed.
}

func TestAGitHub5xxWithNoKeptAnswerIsA502NamingGitHubsStatus(t *testing.T) {
	read, _ := proxyReadSequence(t, http.StatusGatewayTimeout)
	got := read()
	wantProxyError(t, got, http.StatusBadGateway, "GITHUB_UPSTREAM")
	if _, message := errorBody(t, got); message != "GitHub answered 504" {
		t.Errorf("error %q, want GitHub answered 504", message)
	}
}

func TestAGitHub5xxWhoseBodyExceedsTheBoundStillNamesItsStatus(t *testing.T) {
	for _, kept := range []bool{false, true} {
		t.Run(fmt.Sprintf("kept=%t", kept), func(t *testing.T) {
			client, fake := newProxyRig(t)
			now := time.Now()
			cache := clockedCache(&now)
			var calls atomic.Int32
			fake.read = func(w http.ResponseWriter, r *http.Request) {
				if kept && calls.Add(1) == 1 {
					answering(keptPull)(w, r)
					return
				}
				w.WriteHeader(http.StatusGatewayTimeout)
				_, _ = fmt.Fprint(w, strings.Repeat("x", proxyResponseLimit+1))
			}
			if kept {
				wantKeptPull(t, cacheRequest(client, cache, upstreamPull), "")
				now = now.Add(30 * time.Second)
			}
			logged := captureProxyLog(t)
			got := cacheRequest(client, cache, upstreamPull)
			warning := "dispatch: GitHub proxy read failed"
			if kept {
				wantKeptPull(t, got, "30")
				warning = "dispatch: GitHub proxy served a kept answer"
			} else {
				wantProxyError(t, got, http.StatusBadGateway, "GITHUB_UPSTREAM")
				if _, message := errorBody(t, got); message != "GitHub answered 504" {
					t.Errorf("error %q, want GitHub answered 504", message)
				}
			}
			warnings := logged.Lines("level=WARN")
			if strings.Count(warnings, "\n") != 1 || !strings.Contains(warnings, warning) || !strings.Contains(warnings, "status=504") {
				t.Errorf("WARN lines %q, want one %q with GitHub's 504", warnings, warning)
			}
		})
	}
}

func TestARateLimitWithNoKeptAnswerStaysA503WithRetryAfter(t *testing.T) {
	read, _ := proxyReadSequence(t, http.StatusForbidden)
	got := read()
	wantProxyError(t, got, http.StatusServiceUnavailable, "GITHUB_RATE_LIMITED")
	if retry := got.Header().Get("Retry-After"); retry != "47" {
		t.Errorf("Retry-After = %q, want 47", retry)
	}
}

func TestARefusalStillRemovesTheKeptAnswer(t *testing.T) {
	read, now := proxyReadSequence(t, http.StatusOK, http.StatusNotFound, http.StatusGatewayTimeout)
	wantKeptPull(t, read(), "")
	*now = now.Add(30 * time.Second)
	if got := read(); got.Code != http.StatusNotFound {
		t.Errorf("status %d body %s, want GitHub's 404", got.Code, got.Body.String())
	}
	wantProxyError(t, read(), http.StatusBadGateway, "GITHUB_UPSTREAM")
}

func TestEach5xxAndEachKeptAnswerLogsOneWarn(t *testing.T) {
	for _, tc := range []struct {
		name       string
		status     int
		primeCache bool
		message    string
		fields     []string
	}{
		{"no app key", 0, false, "has no App key", nil},
		{"upstream 5xx", 504, false, "read failed", []string{"status=504"}},
		{"rate limit", 403, false, "answered a rate limit", []string{"rate_limit_wait_ms="}},
		{"kept after 5xx", 504, true, "served a kept answer", []string{"status=504", "age_seconds=30"}},
		{"kept after rate limit", 403, true, "served a kept answer", []string{"rate_limit_wait_ms=", "age_seconds=30"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var read func() *httptest.ResponseRecorder
			switch {
			case tc.status == 0:
				read = func() *httptest.ResponseRecorder { return cacheRequest(nil, newResponseCache(), upstreamPull) }
			case tc.primeCache:
				var now *time.Time
				read, now = proxyReadSequence(t, http.StatusOK, tc.status)
				wantKeptPull(t, read(), "")
				*now = now.Add(30 * time.Second)
			default:
				read, _ = proxyReadSequence(t, tc.status)
			}
			logged := captureProxyLog(t)
			read()
			warnings := logged.Lines("level=WARN")
			if strings.Count(warnings, "\n") != 1 || !strings.Contains(warnings, `msg="dispatch: GitHub proxy `+tc.message+`"`) || !strings.Contains(warnings, "path=/"+upstreamPull) {
				t.Errorf("WARN lines %q, want one %q with the path", warnings, tc.message)
			}
			for _, field := range tc.fields {
				if !strings.Contains(warnings, field) {
					t.Errorf("WARN lines %q, want %q", warnings, field)
				}
			}
		})
	}
}

// TestEveryKindOfPathIsJudgedByItsAnswerOrSaysWhyNot: a pull request or an issue that only its own title
// or branch ties to a hidden project is known as such once GitHub has answered, so its kind of path judges
// the answer too. A kind whose first judgement is enough stands here with the reason, and a new kind
// without the second one is refused until it does.
func TestEveryKindOfPathIsJudgedByItsAnswerOrSaysWhyNot(t *testing.T) {
	t.Parallel()
	judgedBeforeTheRead := map[int]string{
		checksGroup: "the commit is judged before the read, and the answer holds its check runs alone",
		runsGroup:   "the commit is judged before the read, and the answer holds its workflow runs alone",
	}
	names := readable.SubexpNames()
	for _, read := range kinds {
		why, listed := judgedBeforeTheRead[read.group]
		if judged := read.answeredSight != nil; judged == listed {
			t.Errorf("the kind of path %q judges GitHub's answer: %t, and its reason not to is %q", names[read.group], judged, why)
		}
		delete(judgedBeforeTheRead, read.group)
	}
	for group := range judgedBeforeTheRead {
		t.Errorf("a reason stands for %q, which no kind of path reads", names[group])
	}
}
