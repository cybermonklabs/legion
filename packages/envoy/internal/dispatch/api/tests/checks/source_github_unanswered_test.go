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
			{"a closed connection", false, func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }},
		} {
			t.Run(read.name+" met "+failure.name, func(t *testing.T) {
				t.Parallel()
				fake := apitest.TwoSourceFake()
				answer := fake.Handler(t)
				var met atomic.Bool
				options := testserver.ArchitectureAppOptions(t, fake)
				options.GithubAPIBase = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
					if r.Method == read.method && r.URL.Path == read.path {
						met.Store(true)
						failure.answer(w, r)
						return
					}
					answer.ServeHTTP(w, r)
				}})
				handler, database, _ := testserver.NewTestServer(t, options)
				apitest.CreateTestProject(t, handler, "CORE")
				for _, sources := range []string{"architecture-sources", "spec-sources"} {
					path := "/projects/CORE/" + sources + "/legion/arch"
					refused := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2"+path, map[string]string{"branch": "main"}, "alice")
					problem := apitest.DecodeBody[dispatchwire.Problem](t, refused)
					if refused.Code != http.StatusBadGateway || problem.Code != "GITHUB_UNREADABLE" || refused.Header().Get("Content-Type") != apirefusal.ProblemContentType {
						t.Errorf("PUT /api/v2%s: %d %s as %s, want the problem 502 GITHUB_UNREADABLE", path, refused.Code, refused.Body, refused.Header().Get("Content-Type"))
					}
					if want := "GitHub did not answer the check that Dispatch can read branch main of legion/arch. Nothing was saved"; problem.Detail != want {
						t.Errorf("PUT /api/v2%s says %q, want %q", path, problem.Detail, want)
					}
					wait, _ := strconv.Atoi(refused.Header().Get("Retry-After"))
					if failure.limited != (wait > 0) {
						t.Errorf("PUT /api/v2%s answers Retry-After %q after %s", path, refused.Header().Get("Retry-After"), failure.name)
					}
					old := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1"+path, map[string]string{"branch": "main"}, "alice")
					if code := apitest.RefusalCode(old.Body.Bytes()); old.Code != http.StatusInternalServerError || code != "INTERNAL" || old.Header().Get("Retry-After") != "" {
						t.Errorf("PUT /api/v1%s: %d %s with Retry-After %q, want 500 INTERNAL with none", path, old.Code, old.Body, old.Header().Get("Retry-After"))
					}
					if said := refused.Body.String() + old.Body.String(); strings.Contains(said, canary) || strings.Contains(said, "127.0.0.1") {
						t.Errorf("an answer of PUT %s holds words of GitHub's failure: %s", path, said)
					}
				}
				if !met.Load() {
					t.Errorf("no write asked GitHub for %s", read.name)
				}
				if stored := apitest.CountRows(t, database, `select (select count(*) from architecture_sources) + (select count(*) from spec_sources)`); stored != 0 {
					t.Errorf("the refused writes saved %d sources, want none", stored)
				}
			})
		}
	}
}

// granted is GitHub's status for a read that it grants, a token being created, and the size in bytes
// past which Dispatch's client takes no more of that answer.
func granted(r *http.Request) (status, limit int) {
	if r.Method == http.MethodPost {
		return http.StatusCreated, 16 << 20
	}
	return http.StatusOK, 1 << 20
}

func TestASourceWriteWhoseCallerLeftBlamesNoGitHub(t *testing.T) {
	t.Parallel()
	ctx, leave := context.WithCancel(t.Context())
	defer leave()
	fake := apitest.TwoSourceFake()
	options := testserver.ArchitectureAppOptions(t, fake)
	options.GithubAPIBase = githubtest.Server(t, githubtest.Spec{Handle: func(_ http.ResponseWriter, r *http.Request) {
		leave()
		<-r.Context().Done()
	}})
	handler, _, _ := testserver.NewTestServer(t, options)
	apitest.CreateTestProject(t, handler, "CORE")
	request := apitest.NewDispatchRequest(t, http.MethodPut, "/api/v2/projects/CORE/architecture-sources/legion/arch", map[string]string{"branch": "main"}, "alice")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request.WithContext(ctx))
	if ctx.Err() == nil {
		t.Fatal("the write asked GitHub nothing, so its caller did not leave")
	}
	if code := apitest.RefusalCode(response.Body.Bytes()); code == "GITHUB_UNREADABLE" {
		t.Errorf("a write that its own caller left answers %d %s, want no word of GitHub", response.Code, response.Body)
	}
}
