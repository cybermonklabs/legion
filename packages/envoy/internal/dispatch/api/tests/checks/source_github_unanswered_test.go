//go:build testhooks

package checks_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
)

func TestASourceWriteThatGitHubDidNotAnswerSaysSo(t *testing.T) {
	t.Parallel()
	canary := apitest.PlantedCanary()
	for _, read := range []struct{ name, method, path string }{
		{"the repository's installation", http.MethodGet, "/repos/legion/arch/installation"},
		{"the installation's token", http.MethodPost, "/app/installations/77/access_tokens"},
		{"the repository", http.MethodGet, "/repos/legion/arch"},
		{"the branch", http.MethodGet, "/repos/legion/arch/git/ref/heads/main"},
	} {
		for _, failure := range []struct {
			name    string
			limited bool
			answer  http.HandlerFunc
		}{
			{"a 503", false, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusServiceUnavailable)
				fmt.Fprintf(w, `{"message":%q}`, canary)
			}},
			{"a rate limit", true, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("X-RateLimit-Remaining", "0")
				w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))
				w.WriteHeader(http.StatusForbidden)
				fmt.Fprintf(w, `{"message":"API rate limit exceeded for %s."}`, canary)
			}},
			{"a 408", false, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusRequestTimeout)
				fmt.Fprintf(w, `{"message":%q}`, canary)
			}},
			{"an answer past the client's limit", false, func(w http.ResponseWriter, r *http.Request) {
				status, limit := granted(r)
				w.WriteHeader(status)
				fmt.Fprintf(w, `{"message":"%s%s"}`, canary, strings.Repeat(" ", limit))
			}},
			{"an answer cut short", false, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Length", "4096")
				status, _ := granted(r)
				w.WriteHeader(status)
				fmt.Fprintf(w, `{"message":%q`, canary)
			}},
			{"a 404 past the client's limit", false, func(w http.ResponseWriter, r *http.Request) {
				_, limit := granted(r)
				w.WriteHeader(http.StatusNotFound)
				fmt.Fprintf(w, `{"message":"%s%s"}`, canary, strings.Repeat(" ", limit))
			}},
			{"a 404 cut short", false, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Length", "4096")
				w.WriteHeader(http.StatusNotFound)
				fmt.Fprintf(w, `{"message":%q`, canary)
			}},
			{"a closed connection", false, func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }},
		} {
			t.Run(read.name+" met "+failure.name, func(t *testing.T) {
				t.Parallel()
				var rig failingRead
				for _, path := range []string{
					"/api/v2/projects/CORE/architecture-sources/legion/arch", "/api/v2/projects/CORE/spec-sources/legion/arch",
					"/api/v1/projects/CORE/architecture-sources/legion/arch", "/api/v1/projects/CORE/spec-sources/legion/arch",
					"/api/v2/projects/CORE/sources/legion/arch",
				} {
					if rig.handler == nil || failure.limited {
						rig = serveFailingRead(t, read.method, read.path, failure.answer)
					}
					rig.met.Store(false)
					var body any = map[string]string{"branch": "main"}
					if strings.Contains(path, "/sources/") {
						body = map[string]any{"architecture": body, "spec": body}
					}
					refused := apitest.DispatchRequest(t, rig.handler, http.MethodPut, path, body, "alice")
					if !rig.met.Load() {
						t.Errorf("PUT %s did not ask GitHub for %s", path, read.name)
					}
					if strings.HasPrefix(path, "/api/v1/") {
						if code := apitest.RefusalCode(refused.Body.Bytes()); refused.Code != http.StatusInternalServerError || code != "INTERNAL" || refused.Header().Get("Retry-After") != "" {
							t.Errorf("PUT %s: %d %s with Retry-After %q, want 500 INTERNAL with none", path, refused.Code, refused.Body, refused.Header().Get("Retry-After"))
						}
					} else {
						problem := apitest.DecodeBody[dispatchwire.Problem](t, refused)
						if refused.Code != http.StatusBadGateway || problem.Code != "GITHUB_UNREADABLE" || refused.Header().Get("Content-Type") != apirefusal.ProblemContentType {
							t.Errorf("PUT %s: %d %s as %s, want the problem 502 GITHUB_UNREADABLE", path, refused.Code, refused.Body, refused.Header().Get("Content-Type"))
						}
						if want := "GitHub did not answer the check that Dispatch can read branch main of legion/arch. Nothing was saved"; problem.Detail != want {
							t.Errorf("PUT %s says %q, want %q", path, problem.Detail, want)
						}
						if wait, _ := strconv.Atoi(refused.Header().Get("Retry-After")); failure.limited != (wait > 0) {
							t.Errorf("PUT %s answers Retry-After %q after %s", path, refused.Header().Get("Retry-After"), failure.name)
						}
					}
					if said := refused.Body.String(); strings.Contains(said, canary) || strings.Contains(said, "127.0.0.1") {
						t.Errorf("the answer of PUT %s holds words of GitHub's failure: %s", path, said)
					}
					if stored := apitest.CountRows(t, rig.database, `select (select count(*) from architecture_sources) + (select count(*) from spec_sources)`); stored != 0 {
						t.Errorf("PUT %s was refused and %d sources are saved, want none", path, stored)
					}
				}
			})
		}
	}
}

type failingRead struct {
	handler  http.Handler
	database *store.Store
	met      *atomic.Bool
}

func serveFailingRead(t *testing.T, method, path string, failure http.HandlerFunc) failingRead {
	t.Helper()
	fake := apitest.TwoSourceFake()
	answer, met := fake.Handler(t), new(atomic.Bool)
	options := testserver.ArchitectureAppOptions(t, fake)
	options.GithubAPIBase = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if r.Method == method && r.URL.Path == path {
			met.Store(true)
			failure(w, r)
			return
		}
		answer.ServeHTTP(w, r)
	}})
	handler, database, _ := testserver.NewTestServer(t, options)
	apitest.CreateTestProject(t, handler, "CORE")
	return failingRead{handler, database, met}
}

func granted(r *http.Request) (status, limit int) {
	if r.Method == http.MethodPost {
		return http.StatusCreated, 16 << 20
	}
	return http.StatusOK, 1 << 20
}

func TestASourceWriteWhoseCallerLeftBlamesNoGitHub(t *testing.T) {
	t.Parallel()
	for name, status := range map[string]int{"before an answer": 0, "while a 404 arrives": http.StatusNotFound} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx, leave := context.WithCancel(t.Context())
			defer leave()
			fake := apitest.TwoSourceFake()
			options := testserver.ArchitectureAppOptions(t, fake)
			options.GithubAPIBase = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
				if status == 0 {
					leave()
				} else {
					w.Header().Set("Content-Length", "4096")
					w.WriteHeader(status)
					fmt.Fprint(w, `{"message":`)
					w.(http.Flusher).Flush()
				}
				<-r.Context().Done()
			}})
			handler, _, _ := testserver.NewTestServer(t, options)
			apitest.CreateTestProject(t, handler, "CORE")
			var arrived atomic.Int64
			observed := githubapp.WithRequestObserver(ctx, func(answer githubapp.RequestAnswer) {
				arrived.Store(int64(answer.Answer))
				leave()
			})
			request := apitest.NewDispatchRequest(t, http.MethodPut, "/api/v2/projects/CORE/architecture-sources/legion/arch", map[string]string{"branch": "main"}, "alice")
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request.WithContext(observed))
			if ctx.Err() == nil || arrived.Load() != int64(status) {
				t.Fatalf("GitHub's answer began with status %d and the caller's context ended with %v, want %d and a caller who left", arrived.Load(), ctx.Err(), status)
			}
			if code := apitest.RefusalCode(response.Body.Bytes()); code == "GITHUB_UNREADABLE" {
				t.Errorf("a write that its own caller left answers %d %s, want no word of GitHub", response.Code, response.Body)
			}
		})
	}
}
