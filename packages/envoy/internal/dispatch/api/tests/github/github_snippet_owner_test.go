//go:build testhooks

package github_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func snippetClock() time.Time { return time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC) }

func publicProjectNaming(t *testing.T, rig *testserver.SnippetRig, key, repository string) {
	t.Helper()
	if created := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": key, "name": key}, "alice"); created.Code != http.StatusCreated {
		t.Fatalf("create project %s: %d %s", key, created.Code, created.Body.String())
	}
	apitest.SeedExec(t, rig.Database, "the project's default repository", `update projects set default_repo = $2 where key = $1`, key, repository)
}

func closeSnippetTablesToRequests(t *testing.T, rig *testserver.SnippetRig) {
	t.Helper()
	for _, table := range []string{
		"github_connections", "duty_holds", "github_reader_proofs", "github_repository_generations",
		"github_repository_visibility", "github_snippet_files", "github_snippet_refs",
	} {
		apitest.SeedExec(t, rig.Database, "close "+table+" to requests", `alter table `+table+` enable row level security`)
	}
}

func processUnderRowSecurity(t *testing.T, rig *testserver.SnippetRig) (http.Handler, *api.ServerForTest) {
	t.Helper()
	deps := rig.Deps
	deps.Store = storetest.Request(t, rig.Database)
	served := testserver.DirectServer(deps)
	(*core.GitHubSnippetFilesNowForTest(api.ServerGithubSnippetsForTest(served))) = snippetClock
	mux := http.NewServeMux()
	for _, route := range api.ServerRoutesForTest(served) {
		if route.Pattern != "/api/v2/snippets" && !strings.HasSuffix(route.Pattern, "/repositories/{owner}/{repo}/snippet") {
			continue
		}
		handler := api.ServerRouteHandlerForTest(served, route)
		mux.HandleFunc(route.Method+" "+route.Pattern, func(w http.ResponseWriter, r *http.Request) {
			viewer, err := access.Resolve(r.Context(), rig.Database.Pool, model.BrowserActor(r.Header.Get("X-Dispatch-User")))
			if err != nil {
				t.Errorf("resolve the reader of %s: %v", r.URL.Path, err)
			}
			handler(w, r.WithContext(store.WithViewer(r.Context(), store.Viewer{Sees: viewer.Sees, Person: viewer.Person, Open: viewer.Open})))
		})
	}
	return mux, served
}

func TestASnippetOfAPrivateProjectsRepositoryReachesItsReadersAloneUnderRowSecurity(t *testing.T) {
	t.Parallel()
	for name, nameRepository := range map[string]func(*testing.T, *testserver.SnippetRig){
		"named by the project": func(t *testing.T, rig *testserver.SnippetRig) {
			rig.PrivateProjectNaming(t, "VAULT", apitest.SnippetRepository)
		},
		"named by an issue": func(t *testing.T, rig *testserver.SnippetRig) {
			rig.PrivateProjectNaming(t, "VAULT", "acme/unread")
			if created := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues", map[string]any{
				"project": "VAULT", "title": "Widgets", "repo": apitest.SnippetRepository, "force": true,
			}, "alice"); created.Code != http.StatusCreated {
				t.Fatalf("create an issue naming %s: %d %s", apitest.SnippetRepository, created.Code, created.Body.String())
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const openRepository = "acme/open"
			rig := newSnippetRig(t)
			nameRepository(t, rig)
			publicProjectNaming(t, rig, "OPEN", openRepository)
			rig.Github.Files[openRepository+"@"+apitest.SnippetCommit+":main.go"] = apitest.SnippetLines(30)
			limited := []string{"carol", "dave"}
			apitest.SeedExec(t, rig.Database, "two restricted members", `insert into people (email, member_kind) select unnest($1::text[]), 'restricted'`, limited)
			apitest.SeedExec(t, rig.Database, "carol on VAULT's access list", `insert into project_access (project_key, principal_kind, principal, added_by)
				values ('VAULT', 'person', 'carol', jsonb_build_object('kind', 'user', 'id', 'alice'))`)
			closeSnippetTablesToRequests(t, rig)
			first, _ := processUnderRowSecurity(t, rig)
			second, _ := processUnderRowSecurity(t, rig)

			read := func(process http.Handler, login, repository, ref string, shown bool) {
				t.Helper()
				ofRepository, atQuery := apitest.SnippetTarget(repository, ref, "main.go", 10, 12), apitest.SnippetsTarget(repository, ref, "main.go", 10, 12)
				for _, target := range []string{ofRepository, strings.Replace(ofRepository, "/api/v2", "/api/v1", 1), atQuery} {
					request := apitest.NewDispatchRequest(t, http.MethodGet, target, nil, login)
					request.Header.Set("If-None-Match", "*")
					response := httptest.NewRecorder()
					process.ServeHTTP(response, request)
					if target == atQuery && slices.Contains(limited, login) {
						apitest.WantAccess(t, login+"'s read of "+target, response, http.StatusForbidden, apicode.RestrictedMember)
						continue
					}
					answer, body := testserver.SnippetAnswer(t, response)
					if shown {
						requireLines(t, answer, rig.Github.CommitOf(repository, ref), 10, 12)
					} else {
						requireNoSnippet(t, login+"'s read of "+target, answer, body)
					}
					if tag := response.Header().Get("ETag"); tag != "" {
						t.Errorf("%s's read of %s carries the entity tag %s, want none", login, target, tag)
					}
					for _, header := range []string{contracts.GitHubSnippetRepositoryIDHeader, contracts.GitHubSnippetValidityMSHeader} {
						if named := response.Header().Get(header) != ""; named != shown {
							t.Errorf("%s's read of %s carries %s: %t, want %t", login, target, header, named, shown)
						}
					}
				}
			}
			for _, ref := range []string{apitest.SnippetCommit, "main"} {
				sent := rig.Github.Sent()
				read(first, "bob", apitest.SnippetRepository, ref, false)
				read(first, "dave", apitest.SnippetRepository, ref, false)
				requireQueries(t, rig.Github, sent, 0, "the reads of those who do not see VAULT at "+ref)
				for _, process := range []http.Handler{first, second} {
					read(process, "alice", apitest.SnippetRepository, ref, true)
					read(process, "carol", apitest.SnippetRepository, ref, true)
					read(process, "bob", apitest.SnippetRepository, ref, false)
					read(process, "dave", apitest.SnippetRepository, ref, false)
				}
				if queries := rig.Github.Queries(sent); queries != 1 {
					t.Errorf("every read at %s asked GitHub %q, want one GraphQL request", ref, rig.Github.Since(sent))
				}
			}
			read(first, "bob", openRepository, apitest.SnippetCommit, true)
			read(first, "carol", openRepository, apitest.SnippetCommit, false)
			read(first, "dave", openRepository, apitest.SnippetCommit, false)
		})
	}
}

func TestAFailedAndAHeldSnippetReadLeaveNoClaimUnderRowSecurity(t *testing.T) {
	t.Parallel()
	rig := newSnippetRig(t)
	rig.PrivateProjectNaming(t, "VAULT", apitest.SnippetRepository)
	closeSnippetTablesToRequests(t, rig)
	first, _ := processUnderRowSecurity(t, rig)
	second, waits := processUnderRowSecurity(t, rig)
	waiting := make(chan string, 1)
	(*core.GitHubSnippetFilesLostForTest(api.ServerGithubSnippetsForTest(waits))) = func(key string) {
		select {
		case waiting <- key:
		default:
		}
	}
	requireNoClaim := func(when string) {
		t.Helper()
		var claims int
		if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from duty_holds where name like 'github-read:%'`).Scan(&claims); err != nil || claims != 0 {
			t.Errorf("%s %d claims stand, %v, want none", when, claims, err)
		}
	}
	setFailing := func(failing bool) {
		rig.Github.Mu.Lock()
		defer rig.Github.Mu.Unlock()
		rig.Github.Failing = failing
	}

	setFailing(true)
	atCommit := apitest.SnippetTarget(apitest.SnippetRepository, apitest.SnippetCommit, "main.go", 1, 2)
	answer, body := testserver.SnippetAnswer(t, apitest.DispatchRequest(t, first, http.MethodGet, atCommit, nil, "alice"))
	requireNoSnippet(t, "a read that GitHub failed", answer, body)
	requireNoClaim("after the failed read")
	setFailing(false)
	sent := rig.Github.Sent()
	answer, _ = testserver.SnippetAnswer(t, apitest.DispatchRequest(t, second, http.MethodGet, atCommit, nil, "alice"))
	requireLines(t, answer, apitest.SnippetCommit, 1, 2)
	requireQueries(t, rig.Github, sent, 1, "the read after GitHub answered again")

	hold := make(chan struct{})
	release := sync.OnceFunc(func() { close(hold) })
	defer release()
	rig.Github.Mu.Lock()
	rig.Github.Hold = hold
	rig.Github.Mu.Unlock()
	sent = rig.Github.Sent()
	serve := func(ctx context.Context, process http.Handler) <-chan *httptest.ResponseRecorder {
		answered := make(chan *httptest.ResponseRecorder, 1)
		request := apitest.NewDispatchRequest(t, http.MethodGet, apitest.SnippetTarget(apitest.SnippetRepository, "feature/snippets", "main.go", 1, 2), nil, "alice").WithContext(ctx)
		go func() {
			response := httptest.NewRecorder()
			process.ServeHTTP(response, request)
			answered <- response
		}()
		return answered
	}
	ctx, giveUp := context.WithCancel(t.Context())
	defer giveUp()
	abandoned := serve(ctx, first)
	testwait.Eventually(t, "the first process to ask GitHub", func() bool { return rig.Github.Queries(sent) == 1 })
	waited := serve(t.Context(), second)
	testwait.Receive(t, "the second process to wait on the first one's claim", waiting)
	giveUp()
	answer, body = testserver.SnippetAnswer(t, testwait.Receive(t, "the answer of the reader that gave up", abandoned))
	requireNoSnippet(t, "a read whose reader gave up", answer, body)
	release()
	answer, _ = testserver.SnippetAnswer(t, testwait.Receive(t, "the answer that waited", waited))
	requireLines(t, answer, apitest.SnippetSlashHead, 1, 2)
	requireQueries(t, rig.Github, sent, 1, "two processes that read one branch")
	requireNoClaim("after the held read")
}

func TestSnippetsAnswerTheSameUnderRowSecurityWhereEveryProjectIsPublic(t *testing.T) {
	t.Parallel()
	type served struct {
		code                         int
		body, cache, tag, repository string
		timed                        bool
		asked                        int
	}
	answers := func(underRowSecurity bool) []served {
		rig := newSnippetRig(t)
		publicProjectNaming(t, rig, "OPEN", apitest.SnippetRepository)
		rig.Github.Oversize[apitest.SnippetRepository+"@"+apitest.SnippetCommit+":huge.go"] = true
		(*core.GitHubSnippetFilesNowForTest(api.ServerGithubSnippetsForTest(rig.Served))) = snippetClock
		handler := rig.Handler
		if underRowSecurity {
			closeSnippetTablesToRequests(t, rig)
			handler, _ = processUnderRowSecurity(t, rig)
		}
		var answers []served
		for _, target := range []string{
			apitest.SnippetTarget(apitest.SnippetRepository, apitest.SnippetCommit, "main.go", 10, 12),
			apitest.SnippetTarget(apitest.SnippetRepository, apitest.SnippetCommit, "main.go", 25, 31),
			apitest.SnippetTarget(apitest.SnippetRepository, apitest.SnippetCommit, "missing.go", 1, 2),
			apitest.SnippetTarget(apitest.SnippetRepository, apitest.SnippetCommit, "huge.go", 1, 2),
			apitest.SnippetTarget(apitest.SnippetRepository, "main", "main.go", 10, 12),
			apitest.SnippetTarget(apitest.SnippetRepository, apitest.SnippetBranchHead, "main.go", 10, 12),
			apitest.SnippetTarget(apitest.SnippetRepository, "feature/snippets", "main.go", 10, 12),
			apitest.SnippetTarget(apitest.SnippetRepository, "no-such-branch", "main.go", 10, 12),
			apitest.SnippetTarget("acme/unnamed", apitest.SnippetCommit, "main.go", 10, 12),
			apitest.SnippetTarget(apitest.SnippetRepository, apitest.SnippetCommit, "../main.go", 10, 12),
		} {
			for _, login := range []string{"alice", "bob"} {
				response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, login)
				answers = append(answers, served{
					code: response.Code, body: response.Body.String(), cache: response.Header().Get("Cache-Control"), tag: response.Header().Get("ETag"),
					repository: response.Header().Get(contracts.GitHubSnippetRepositoryIDHeader),
					timed:      response.Header().Get(contracts.GitHubSnippetValidityMSHeader) != "",
					asked:      rig.Github.Queries(0),
				})
			}
		}
		return answers
	}
	plain, held := answers(false), answers(true)
	if !strings.Contains(plain[0].body, `"line 10"`) || plain[0].asked != 1 {
		t.Fatalf("the first read answers %+v, want line 10 for one request to GitHub", plain[0])
	}
	if !slices.Equal(plain, held) {
		t.Errorf("under row security the reads answer\n%+v\nwant\n%+v", held, plain)
	}
}
