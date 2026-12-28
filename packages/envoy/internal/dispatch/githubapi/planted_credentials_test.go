package githubapi

import (
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

//nolint:paralleltest // captureProxyLog swaps the default logger (logtest.SetDefault).
func TestATokenMintFailureAnswersAFixedMessage(t *testing.T) {
	const canary = "ghs_PLANTED00canary0123456789abcdef"
	const path = Prefix + "repos/acme/web/pulls/711"
	client, fake := newProxyRig(t)
	var messageFromGitHub atomic.Pointer[string]
	var mints atomic.Int32
	fake.mint = func(w http.ResponseWriter, _ *http.Request) {
		mints.Add(1)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprintf(w, `{"message":%q,"documentation_url":"https://docs.github.com/rest","status":"401"}`, *messageFromGitHub.Load())
	}
	errorType := regexp.MustCompile(`\*(errors|fmt|githubapp)\.[[:alnum:]_]+`)
	caller := regexp.MustCompile(`proxy\.go:[1-9][0-9]*`)
	var firstMessage string
	for i, upstream := range []string{"bad credentials from the token endpoint: " + canary, "token endpoint rejected another credential"} {
		t.Run(fmt.Sprintf("answer %d", i+1), func(t *testing.T) {
			messageFromGitHub.Store(&upstream)
			before := mints.Load()
			logged := captureProxyLog(t)
			response := proxy(client, http.MethodGet, path)
			if mints.Load() == before {
				t.Fatal("Dispatch did not attempt to mint a GitHub token")
			}
			code, message := errorBody(t, response)
			if response.Code != http.StatusBadGateway || code != "GITHUB_UPSTREAM" {
				t.Errorf("token mint refusal = %d %s, want 502 GITHUB_UPSTREAM", response.Code, response.Body)
			}
			if message == "" || strings.Contains(response.Body.String(), canary) || strings.Contains(message, upstream) {
				t.Errorf("token mint refusal did not replace the upstream message: %q", message)
			}
			if i == 0 {
				firstMessage = message
			} else if message != firstMessage {
				t.Errorf("changing only GitHub's message changed the refusal: %q, then %q", firstMessage, message)
			}
			if logs := logged.String(); strings.Contains(logs, canary) || strings.Contains(logs, upstream) {
				t.Errorf("token mint refusal logged GitHub's message: %s", logs)
			}
			line := logged.Lines("could not mint an installation token")
			if !strings.Contains(line, "repository=acme/web") ||
				!errorType.MatchString(line) ||
				!caller.MatchString(line) {
				t.Errorf("token mint log = %q, want repository, Go error type and caller file:line", line)
			}
		})
	}
}

//nolint:paralleltest // captureProxyLog swaps the default logger (logtest.SetDefault).
func TestAKeptAnswerServedPastARateLimitLogsNoneOfGitHubsBody(t *testing.T) {
	const canary = "ghs_PLANTED00canary0123456789abcdef"
	const words = "You have exceeded a secondary rate limit with the token " + canary
	client, fake := newProxyRig(t)
	now := time.Now()
	cache := clockedCache(&now)
	var limited atomic.Bool
	fake.read = func(w http.ResponseWriter, r *http.Request) {
		if !limited.Load() {
			w.Header().Set("ETag", keptETag)
			answering(keptPull)(w, r)
			return
		}
		w.Header().Set("Retry-After", "47")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, fmt.Sprintf(`{"message":%q,"documentation_url":"https://docs.github.com/rest"}`, words))
	}
	wantKeptPull(t, cacheRequest(client, cache, upstreamPull), "")
	limited.Store(true)
	now = now.Add(30 * time.Second)
	logged := captureProxyLog(t)
	wantKeptPull(t, cacheRequest(client, cache, upstreamPull), "30")
	if line := logged.Lines("served a kept answer"); !strings.Contains(line, "rate_limit_wait_ms=47000") || !strings.Contains(line, "upstream_status=403") {
		t.Errorf("kept-answer log = %q, want the limit's status and wait", line)
	}
	if logs := logged.String(); strings.Contains(logs, canary) || strings.Contains(logs, "secondary rate limit with") {
		t.Errorf("a kept answer served past a rate limit logged GitHub's body: %s", logs)
	}
}
