//go:build testhooks

package delivery_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const (
	namedForwardBase = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	namedForwardFrom = "1111111111111111111111111111111111111111"
	namedForwardTo   = "2222222222222222222222222222222222222222"
)

type namedRepositoriesRig struct {
	database                 *store.Store
	installed, absent        http.Handler
	githubAsked, workerAsked atomic.Int32
}

func newNamedRepositoriesRig(t *testing.T) *namedRepositoriesRig {
	t.Helper()
	rig := &namedRepositoriesRig{database: storetest.Open(t)}
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rig.workerAsked.Add(1)
		var asked conflicts.ForwardMergeRequest
		if err := json.NewDecoder(r.Body).Decode(&asked); err != nil || len(asked.Pairs) != 1 {
			t.Errorf("the conflict worker was asked %+v (%v), want one pair", asked, err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(conflicts.ForwardMergeResponse{Answers: []conflicts.ForwardMergeAnswer{{
			Pair: asked.Pairs[0], ForwardMergeOnly: true, ConflictMerges: []string{},
		}}})
	}))
	testcleanup.Add(t, worker.Close)
	serving := testserver.TestServerOptions{Store: rig.database, ConflictWorker: conflicts.NewClient(worker.URL, nil),
		App: &auth.AppConfig{ClientID: "Iv1.test", PEM: apitest.FixtureAppPEM(t)}}
	installed, absent := serving, serving
	installed.GithubAPIBase = githubtest.Server(t, githubtest.Spec{Record: func(*http.Request) { rig.githubAsked.Add(1) }, Handle: numberedRepositories().ServeHTTP})
	absent.GithubAPIBase = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Not Found"}`)
	}})
	rig.installed, _, _ = testserver.NewTestServer(t, installed)
	rig.absent, _, _ = testserver.NewTestServer(t, absent)
	return rig
}

func numberedRepositories() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/acme/{name}/installation", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-test","permissions":{"contents":"read","metadata":"read"}}`)
	})
	mux.HandleFunc("POST /app/installations/77/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		var asked struct {
			RepositoryIDs []int `json:"repository_ids"`
		}
		_ = json.NewDecoder(r.Body).Decode(&asked)
		answer := map[string]any{"token": "ghs_read", "expires_at": time.Now().Add(apitest.PastTheRun).UTC().Format(time.RFC3339),
			"permissions": map[string]string{"contents": "read", "metadata": "read"}}
		if len(asked.RepositoryIDs) == 1 {
			answer["repository_selection"] = "selected"
			answer["repositories"] = []any{map[string]any{"id": asked.RepositoryIDs[0], "full_name": fmt.Sprintf("acme/named-%d", asked.RepositoryIDs[0])}}
		}
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(answer)
	})
	mux.HandleFunc("GET /repos/acme/{name}", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"id":%s,"full_name":"acme/%s"}`, strings.TrimPrefix(r.PathValue("name"), "named-"), r.PathValue("name"))
	})
	mux.HandleFunc("GET /repos/acme/{name}/git/ref/heads/main", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"ref":"refs/heads/main","object":{"sha":%q}}`, namedForwardBase)
	})
	return mux
}

// A repository that only projects hidden from the caller name, by whatever live link, answers a forward-merge read as one that
// the App is not installed on, before and after a reader who sees the project was answered, and the read asks neither GitHub nor
// the conflict worker. The asked name and the last known one decide, and another name only where nobody uses either, and then it
// can only hide. A project that the caller sees and that names the repository too opens it, and so does no project at all.
func TestTheForwardMergeReadAnswersForARepositoryOfHiddenProjectsAloneAsWithoutTheApp(t *testing.T) {
	t.Parallel()
	const actor = `'{"kind":"user","id":"alice"}'`
	rig := newNamedRepositoriesRig(t)
	for index, test := range []struct {
		named, insert string
		hidden        bool
	}{
		{"as the private project's default", `update projects set default_repo = 'REPOSITORY' where key = 'PROJECT'`, true},
		{"by a link of the private project's issue", `insert into issue_external_links (issue_key, url, kind) values ('PROJECT-1', 'https://github.com/REPOSITORY/pull/8', 'url')`, true},
		{"by the private project under the name that it has now", `update projects set default_repo = 'REPOSITORY-now' where key = 'PROJECT';
			insert into github_repository_observations (source, source_key, repository_id, repository, previous_repository, action, observed_at, last_observed_at)
			values ('github_delivery', 'PROJECT', 9, 'REPOSITORY-now', 'REPOSITORY', 'renamed', now(), now())`, true},
		{"by a public project too", `update projects set default_repo = 'REPOSITORY' where key = 'PROJECT';
			insert into projects (key, name, default_assignee, owner) values ('OPENPROJECT', 'Open', 'alice', 'alice');
			insert into spec_sources (project_key, repo, branch, created_by) values ('OPENPROJECT', 'REPOSITORY', 'main', ` + actor + `)`, false},
		{"by the private project, and by a public one under a name that another repository had before", `update projects set default_repo = 'REPOSITORY' where key = 'PROJECT';
			insert into projects (key, name, default_assignee, owner, default_repo) values ('OPENPROJECT', 'Open', 'alice', 'alice', 'REPOSITORY-then');
			insert into github_repository_observations (source, source_key, repository_id, repository, previous_repository, action, observed_at, last_observed_at) values
				('github_delivery', 'PROJECT-first', 801, 'REPOSITORY-moved', 'REPOSITORY-then', 'renamed', now() - interval '2 hours', now() - interval '2 hours'),
				('github_delivery', 'PROJECT-second', 802, 'REPOSITORY', 'REPOSITORY-then', 'renamed', now(), now())`, true},
		{"by the private project under the name that it had before alone", `update projects set default_repo = 'REPOSITORY-then' where key = 'PROJECT';
			insert into github_repository_observations (source, source_key, repository_id, repository, previous_repository, action, observed_at, last_observed_at)
			values ('github_delivery', 'PROJECT', 803, 'REPOSITORY', 'REPOSITORY-then', 'renamed', now(), now())`, true},
		{"by a public project, and by the private one under another name, where the last name is unknown", `update projects set default_repo = 'REPOSITORY-other' where key = 'PROJECT';
			insert into projects (key, name, default_assignee, owner, default_repo) values ('OPENPROJECT', 'Open', 'alice', 'alice', 'REPOSITORY');
			insert into github_repository_observations (source, source_key, repository_id, queried_repository, visibility, observed_at, last_observed_at) values
				('repository_authority_rest', 'PROJECT-asked', 804, 'REPOSITORY', 'PUBLIC', now(), now()), ('repository_authority_rest', 'PROJECT-other', 804, 'REPOSITORY-other', 'PUBLIC', now(), now())`, false},
		{"by the private project alone under another name, where the last name is unknown", `update projects set default_repo = 'REPOSITORY-other' where key = 'PROJECT';
			insert into github_repository_observations (source, source_key, repository_id, queried_repository, visibility, observed_at, last_observed_at) values
				('repository_authority_rest', 'PROJECT-asked', 805, 'REPOSITORY', 'PUBLIC', now(), now()), ('repository_authority_rest', 'PROJECT-other', 805, 'REPOSITORY-other', 'PUBLIC', now(), now())`, true},
		{"by nobody", `select 1`, false},
	} {
		t.Run(test.named, func(t *testing.T) {
			project, repository := fmt.Sprintf("HIDE%c", 'A'+index), fmt.Sprintf("acme/named-%d", index+1)
			filled := strings.NewReplacer("PROJECT", project, "REPOSITORY", repository)
			apitest.SeedExec(t, rig.database, "a private project with one issue", filled.Replace(`
				insert into projects (key, name, default_assignee, owner, visibility) values ('PROJECT', 'Hidden', 'alice', 'alice', 'private');
				insert into issues (key, project_key, number, title, status, created_by, rank) values ('PROJECT-1', 'PROJECT', 1, 'An issue', 'todo', `+actor+`, 'U1')`))
			apitest.SeedExec(t, rig.database, "the repository named "+test.named, filled.Replace(test.insert))
			target := forwardMergePath("acme", strings.TrimPrefix(repository, "acme/"), "main", namedForwardFrom, namedForwardTo)
			readBy := map[string]func(handler http.Handler) *httptest.ResponseRecorder{
				"carol, whom the project does not list": func(handler http.Handler) *httptest.ResponseRecorder {
					return apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "carol")
				},
				"the shared agent token": func(handler http.Handler) *httptest.ResponseRecorder {
					return apitest.AgentRequest(t, handler, http.MethodGet, target, nil, "agent-token")
				},
			}
			requireRead := func(reader string, got *httptest.ResponseRecorder) {
				t.Helper()
				if got.Code != http.StatusOK {
					t.Errorf("%s is answered %d %s, want 200", reader, got.Code, got.Body)
				} else if answer := apitest.DecodeStrict[delivery.ForwardMergesResponseForTest](t, got); !answer.Read || answer.Base != namedForwardBase || answer.Reason != "" {
					t.Errorf("%s is answered %+v, want the conflict worker's verdict", reader, answer)
				}
			}
			outsiders := func(when string) {
				t.Helper()
				for reader, read := range readBy {
					if !test.hidden {
						requireRead(reader+" "+when, read(rig.installed))
						continue
					}
					github, worker := rig.githubAsked.Load(), rig.workerAsked.Load()
					got := read(rig.installed)
					if asked, sent := rig.githubAsked.Load()-github, rig.workerAsked.Load()-worker; asked != 0 || sent != 0 {
						t.Errorf("for %s %s, GitHub was asked %d times and the conflict worker %d, want neither", reader, when, asked, sent)
					}
					without := apitest.DispatchRequest(t, rig.absent, http.MethodGet, target, nil, "alice")
					if !strings.Contains(without.Body.String(), "the GitHub App is not installed on "+repository) {
						t.Fatalf("without the App, the owner is answered %d %s, want its absence named", without.Code, without.Body)
					}
					if difference := apitest.AnswerDifference(got, without, nil, nil); difference != "" {
						t.Errorf("%s %s is not answered as without the App: %s", reader, when, difference)
					}
				}
			}
			outsiders("before the owner's read")
			requireRead("the owner", apitest.DispatchRequest(t, rig.installed, http.MethodGet, target, nil, "alice"))
			outsiders("after the owner's read")
		})
	}
}
