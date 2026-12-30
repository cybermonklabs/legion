package githubapi

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/githubtest"
)

func TestAReadThatFailsWithNoAnswerIsServedFromTheKeptAnswer(t *testing.T) {
	for _, tc := range []struct {
		name string
		fail http.HandlerFunc
	}{
		{"a timeout", func(_ http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-time.After(30 * time.Second):
			}
		}},
		{"a dropped connection", func(w http.ResponseWriter, _ *http.Request) {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				panic(http.ErrAbortHandler)
			}
			_ = conn.Close()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, fake := newProxyRig(t, githubapp.WithRequestTimeout(500*time.Millisecond))
			now := time.Now()
			cache := clockedCache(&now)
			var failing atomic.Bool
			var status atomic.Int32
			status.Store(http.StatusOK)
			fake.read = func(w http.ResponseWriter, r *http.Request) {
				if failing.Load() {
					tc.fail(w, r)
					return
				}
				if answer := int(status.Load()); answer != http.StatusOK {
					w.WriteHeader(answer)
					_, _ = fmt.Fprintf(w, `{"message":%q}`, http.StatusText(answer))
					return
				}
				w.Header().Set("ETag", keptETag)
				answering(keptPull)(w, r)
			}
			read := func(path string) *httptest.ResponseRecorder { return cacheRequest(client, cache, path) }

			failing.Store(true)
			failed := captureProxyLog(t)
			got := read("repos/acme/web/pulls/8")
			wantProxyError(t, got, http.StatusBadGateway, "GITHUB_UPSTREAM")
			if _, message := errorBody(t, got); !strings.Contains(message, "failed") {
				t.Errorf("error %q with no kept answer, want words that say the read failed", message)
			}
			if warnings := failed.Lines("level=WARN"); strings.Count(warnings, "\n") != 1 ||
				!strings.Contains(warnings, `msg="dispatch: GitHub proxy read failed"`) ||
				!strings.Contains(warnings, "path=/repos/acme/web/pulls/8") || !strings.Contains(warnings, "error_types=") {
				t.Errorf("WARN lines %q with no kept answer, want one read-failed line with the path and the read's error types", warnings)
			}

			failing.Store(false)
			wantKeptPull(t, read(upstreamPull), "")
			now = now.Add(30 * time.Second)
			failing.Store(true)
			logged := captureProxyLog(t)
			wantKeptPull(t, read(upstreamPull), "30")
			warnings := logged.Lines("level=WARN")
			if strings.Count(warnings, "\n") != 1 || !strings.Contains(warnings, `msg="dispatch: GitHub proxy served a kept answer"`) ||
				!strings.Contains(warnings, "age_seconds=30") || !strings.Contains(warnings, "error_types=") {
				t.Errorf("WARN lines %q, want one kept-answer line with age_seconds=30 that names the read's error types", warnings)
			}

			failing.Store(false)
			status.Store(http.StatusInternalServerError)
			now = now.Add(10 * time.Second)
			wantKeptPull(t, read(upstreamPull), "40")
		})
	}
}

func TestProxyHandlesTruncatedGitHubRefusals(t *testing.T) {
	for _, tc := range []struct {
		name           string
		upstreamStatus int
		warm           bool
		wantStatus     int
		wantCode       string
		wantRetryAfter string
	}{
		{"429_cold_cache", http.StatusTooManyRequests, false, http.StatusServiceUnavailable, "GITHUB_RATE_LIMITED", "7200"},
		{"429_warm_cache", http.StatusTooManyRequests, true, http.StatusOK, "", ""},
		{"404_cold_cache", http.StatusNotFound, false, http.StatusBadGateway, "GITHUB_UPSTREAM", ""},
		{"404_warm_cache", http.StatusNotFound, true, http.StatusBadGateway, "GITHUB_UPSTREAM", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, fake := newProxyRig(t)
			now := time.Now()
			cache := clockedCache(&now)
			var cut atomic.Bool
			cut.Store(!tc.warm)
			fake.read = func(w http.ResponseWriter, r *http.Request) {
				if !cut.Load() {
					w.Header().Set("ETag", keptETag)
					answering(keptPull)(w, r)
					return
				}
				w.Header().Set("Retry-After", "7200")
				w.Header().Set("Content-Length", "100")
				w.WriteHeader(tc.upstreamStatus)
				fmt.Fprint(w, `{"message":"cut`)
				w.(http.Flusher).Flush()
				panic(http.ErrAbortHandler)
			}
			if tc.warm {
				wantKeptPull(t, cacheRequest(client, cache, upstreamPull), "")
				now = now.Add(40 * time.Second)
				cut.Store(true)
			}

			before := len(fake.seen())
			got := cacheRequest(client, cache, upstreamPull)
			wantRequest := "GET /" + upstreamPull + " Bearer ghs_installation_11"
			if reads := fake.seen()[before:]; len(reads) != 1 || reads[0] != wantRequest {
				t.Errorf("proxy read made %d upstream repository HTTP requests %q, want exactly one %q", len(reads), reads, wantRequest)
			}
			if got.Code != tc.wantStatus {
				t.Errorf("proxy HTTP status = %d, want %d", got.Code, tc.wantStatus)
			} else if tc.wantStatus == http.StatusOK {
				wantKeptPull(t, got, "40")
			} else {
				wantProxyError(t, got, tc.wantStatus, tc.wantCode)
			}
			if retryAfter := got.Header().Get("Retry-After"); retryAfter != tc.wantRetryAfter {
				t.Errorf("proxy Retry-After = %q, want %q", retryAfter, tc.wantRetryAfter)
			}
		})
	}
}

func TestASuspendedInstallationIsA404GitHubAppNotInstalledAndRemembered(t *testing.T) {
	var lookups atomic.Int32
	base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/repos/acme/frozen/installation" {
			lookups.Add(1)
			_, _ = fmt.Fprint(w, `{"id":12,"app_slug":"envoy","permissions":{"pull_requests":"read","checks":"read"},"suspended_at":"2026-12-01T00:00:00Z"}`)
			return
		}
		t.Errorf("unexpected GitHub request %s %s", r.Method, r.URL.Path)
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
	}})
	_, pemText := githubtest.Key(t)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.proxy", PEM: pemText}, base)
	if err != nil {
		t.Fatalf("githubapp.New: %v", err)
	}
	now := time.Now()
	cache := clockedCache(&now)
	read := func() *httptest.ResponseRecorder {
		t.Helper()
		got := cacheRequest(client, cache, "repos/acme/frozen/pulls/1")
		wantProxyError(t, got, http.StatusNotFound, "GITHUB_APP_NOT_INSTALLED")
		return got
	}
	if _, message := errorBody(t, read()); !strings.Contains(message, "suspended") {
		t.Errorf("error %q, want words that say the installation is suspended", message)
	}
	now = now.Add(proxyAbsentWindow / 2)
	read()
	if got := lookups.Load(); got != 1 {
		t.Errorf("two reads inside the window made %d installation lookups, want 1", got)
	}
	now = now.Add(proxyAbsentWindow / 2)
	read()
	if got := lookups.Load(); got != 2 {
		t.Errorf("the read after the window made %d installation lookups in all, want 2", got)
	}
}
