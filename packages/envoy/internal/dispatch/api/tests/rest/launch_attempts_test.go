//go:build testhooks

package rest_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestALaunchRunsAgainOnlyWhenTheReadsItStartedEnded(t *testing.T) {
	t.Parallel()
	for _, launch := range []struct {
		name                       string
		lookup, joined, comparison bool
		attempts, status           int
	}{
		{name: "an installation lookup that it started", lookup: true, attempts: 1, status: http.StatusInternalServerError},
		{name: "an installation lookup that another caller started", lookup: true, joined: true, attempts: 2, status: http.StatusOK},
		{name: "a comparison without an answer", comparison: true, attempts: 1, status: http.StatusInternalServerError},
		{name: "reads that all ended", attempts: 2, status: http.StatusOK},
	} {
		t.Run(launch.name, func(t *testing.T) {
			t.Parallel()
			f := testserver.NewTaskWorkflowRig(t)
			h := mergewindowtest.NewHarness(t, f.Database)
			const repo, number, repositoryID = mergewindowtest.Repo, 73, mergewindowtest.RepositoryID
			release, started := make(chan struct{}), make(chan struct{}, 8)
			var holdsLookup, refusesMint atomic.Bool
			hold := func() {
				started <- struct{}{}
				<-release
			}
			f.Github.Answer(http.MethodGet, "/repos/"+repo+"/installation", func(w http.ResponseWriter, _ *http.Request) {
				if holdsLookup.Load() {
					hold()
				}
				fmt.Fprint(w, `{"id":77,"permissions":{"contents":"read","pull_requests":"read"}}`)
			})
			f.Github.Answer(http.MethodGet, "/repos/"+repo, func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprintf(w, `{"id":%d,"full_name":%q,"default_branch":"main"}`, repositoryID, repo)
			})
			f.Github.Answer(http.MethodPost, "/app/installations/77/access_tokens", func(w http.ResponseWriter, r *http.Request) {
				var requested struct {
					IDs []int64 `json:"repository_ids"`
				}
				if err := json.NewDecoder(r.Body).Decode(&requested); err != nil && !errors.Is(err, io.EOF) {
					t.Errorf("decode the mint: %v", err)
				}
				expires := time.Now().UTC().Add(time.Hour).Format(time.RFC3339)
				switch {
				case len(requested.IDs) == 0:
					w.WriteHeader(http.StatusCreated)
					fmt.Fprintf(w, `{"token":"ghs_review_installation","expires_at":%q}`, expires)
				case refusesMint.Load():
					w.WriteHeader(http.StatusUnprocessableEntity)
				default:
					w.WriteHeader(http.StatusCreated)
					fmt.Fprintf(w, `{"token":"ghs_review_contents","expires_at":%q,"permissions":{"contents":"read","metadata":"read"},"repository_selection":"selected","repositories":[{"id":%d,"full_name":%q}]}`,
						expires, repositoryID, repo)
				}
			})
			testserver.SetDefaultRepository(t, f.Handler, core.LegionProjectOfForTest(f.Issue.Key), repo)
			work := h.Origin.Clone(t)
			base := h.Origin.SHA("main")
			head := h.Origin.Commit(t, work, base, "Pull to review", map[string]string{"review.txt": "review\n"})
			h.Open(number, f.Issue.Key, head, "review-evidence", "main")
			apitest.VerifyFixturePullRepository(t, f.Database, repo, number)
			h.Exec(`update pull_request_heads set base_sha=$3, base_sha_head=head_sha, base_sha_ref=base_ref, base_sha_event_at=event_at
				where repo=$1 and number=$2`, repo, number, base)
			f.SetPlan(t, map[string]any{"id": "review", "role": "reviewer", "repository": repo, "pull_request": number})
			team := uuid.NewString()
			attempt := f.Take(t, "review", team)
			readiness := f.LaunchRevision(t, attempt)
			f.Github.Answer(http.MethodGet, fmt.Sprintf("/repos/%s/pulls/%d", repo, number), func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprintf(w, `{"id":%d,"number":%d,"base":{"sha":%q,"repo":{"id":%d,"full_name":%q}},"head":{"sha":%q,"repo":{"id":%d,"full_name":%q}}}`,
					mergewindowtest.PullRequestID(number), number, base, repositoryID, repo, head, repositoryID, repo)
			})
			worker := conflicts.NewHandler(t.TempDir(), h.Origin.URL(), 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if launch.comparison {
					hold()
					return
				}
				worker.ServeHTTP(w, r)
			}))
			defer server.Close()
			defer close(release)
			api.ServerDepsForTest(f.Served).ConflictWorker = conflicts.NewClient(server.URL, server.Client())

			owner, name, _ := strings.Cut(repo, "/")
			refusesMint.Store(true)
			if _, _, err := api.ServerDepsForTest(f.Served).GitHub.RepositoryContentsAccess(t.Context(), owner, name); err == nil {
				t.Fatal("the refused mint gave a token, so the installation stays known and nothing looks it up again")
			}
			refusesMint.Store(false)
			holdsLookup.Store(launch.lookup)
			if launch.joined {
				go func() {
					_, _, _ = api.ServerDepsForTest(f.Served).GitHub.RepositoryContentsAccess(t.Context(), owner, name)
				}()
				testwait.Receive(t, "the other caller's installation lookup", started)
			}
			path := "/runs/" + attempt + "/launches/1"
			attempts := testserver.RefuseCommits(f.Served, http.MethodPut+" /api/v2/issues/"+f.Issue.Key+path, 1)
			response := f.Call(t, http.MethodPut, path+apitest.DurableReportBind, f.Daemon, report.Binding{TeamRun: team, BindingID: uuid.NewString(),
				ReadinessRevision: readiness, Repository: repo, Revision: head, PullRequest: number})

			if (launch.lookup || launch.comparison) && !launch.joined {
				testwait.Receive(t, "the read that the launch left running", started)
			}
			if ran := attempts(); response.Code != launch.status || len(ran) != launch.attempts || ran[0].CaseID == "" {
				t.Errorf("the launch answered %d %s after the attempts %+v, want %d after %d", response.Code, response.Body.String(), ran, launch.status, launch.attempts)
			}
			bound := int64(0)
			if launch.status == http.StatusOK {
				bound = 1
			}
			if rows := apitest.CountRows(t, f.Database, `select count(*) from workflow_run_launches where issue_key = $1 and run_id = $2`, f.Issue.Key, attempt); rows != bound {
				t.Errorf("the launch left %d bindings, want %d", rows, bound)
			}
		})
	}
}
