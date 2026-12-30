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
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func snippetClock() time.Time { return time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC) }

func (rig *snippetRig) publicProjectNaming(t *testing.T, key, repository string) {
	t.Helper()
	if created := apitest.DispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": key, "name": key}, "alice"); created.Code != http.StatusCreated {
		t.Fatalf("create project %s: %d %s", key, created.Code, created.Body.String())
	}
	apitest.SeedExec(t, rig.database, "the project's default repository", `update projects set default_repo = $2 where key = $1`, key, repository)
}

func (rig *snippetRig) closeSnippetTablesToRequests(t *testing.T) {
	t.Helper()
	for _, table := range []string{
		"github_connections", "github_read_claims", "github_reader_proofs", "github_repository_generations",
		"github_repository_visibility", "github_snippet_files", "github_snippet_refs",
	} {
		apitest.SeedExec(t, rig.database, "close "+table+" to requests", `alter table `+table+` enable row level security`)
	}
}

func (rig *snippetRig) processUnderRowSecurity(t *testing.T) (http.Handler, *api.ServerForTest) {
	t.Helper()
	deps := rig.deps
	deps.Store = storetest.Request(t, rig.database)
	served := testserver.DirectServer(deps)
	(*core.GitHubSnippetFilesNowForTest(api.ServerGithubSnippetsForTest(served))) = snippetClock
	mux := http.NewServeMux()
	for _, route := range api.ServerRoutesForTest(served) {
		if !strings.HasSuffix(route.Pattern, "/repositories/{owner}/{repo}/snippet") {
			continue
		}
		handler := api.ServerRouteHandlerForTest(served, route)
		mux.HandleFunc(route.Method+" "+route.Pattern, func(w http.ResponseWriter, r *http.Request) {
			viewer, err := access.Resolve(r.Context(), rig.database.Pool, model.BrowserActor(r.Header.Get("X-Dispatch-User")))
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
	for name, nameRepository := range map[string]func(*testing.T, *snippetRig){
		"named by the project": func(t *testing.T, rig *snippetRig) {
			rig.privateProjectNaming(t, "VAULT", snippetRepository)
		},
		"named by an issue": func(t *testing.T, rig *snippetRig) {
			rig.privateProjectNaming(t, "VAULT", "acme/unread")
			if created := apitest.DispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues", map[string]any{
				"project": "VAULT", "title": "Widgets", "repo": snippetRepository, "force": true,
			}, "alice"); created.Code != http.StatusCreated {
				t.Fatalf("create an issue naming %s: %d %s", snippetRepository, created.Code, created.Body.String())
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const openRepository = "acme/open"
			rig := newSnippetRig(t)
			nameRepository(t, rig)
			rig.publicProjectNaming(t, "OPEN", openRepository)
			rig.github.files[openRepository+"@"+snippetCommit+":main.go"] = snippetLines(30)
			apitest.SeedExec(t, rig.database, "two restricted members", `insert into people (email, member_kind) values ('carol', 'restricted'), ('dave', 'restricted')`)
			apitest.SeedExec(t, rig.database, "carol on VAULT's access list", `insert into project_access (project_key, principal_kind, principal, added_by)
				values ('VAULT', 'person', 'carol', jsonb_build_object('kind', 'user', 'id', 'alice'))`)
			rig.closeSnippetTablesToRequests(t)
			first, _ := rig.processUnderRowSecurity(t)
			second, _ := rig.processUnderRowSecurity(t)

			read := func(process http.Handler, login, repository, ref string, shown bool) {
				t.Helper()
				for _, version := range []string{"/api/v2", "/api/v1"} {
					target := strings.Replace(snippetTarget(repository, ref, "main.go", 10, 12), "/api/v2", version, 1)
					request := apitest.NewDispatchRequest(t, http.MethodGet, target, nil, login)
					request.Header.Set("If-None-Match", "*")
					response := httptest.NewRecorder()
					process.ServeHTTP(response, request)
					answer, body := snippetAnswer(t, response)
					if shown {
						requireLines(t, answer, rig.github.commitOf(repository, ref), 10, 12)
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
			for _, ref := range []string{snippetCommit, "main"} {
				sent := rig.github.Sent()
				read(first, "bob", snippetRepository, ref, false)
				read(first, "dave", snippetRepository, ref, false)
				requireQueries(t, rig.github, sent, 0, "the reads of those who do not see VAULT at "+ref)
				for _, process := range []http.Handler{first, second} {
					read(process, "alice", snippetRepository, ref, true)
					read(process, "carol", snippetRepository, ref, true)
					read(process, "bob", snippetRepository, ref, false)
					read(process, "dave", snippetRepository, ref, false)
				}
				if queries := rig.github.queries(sent); queries != 1 {
					t.Errorf("every read at %s asked GitHub %q, want one GraphQL request", ref, rig.github.Since(sent))
				}
			}
			read(first, "bob", openRepository, snippetCommit, true)
			read(first, "carol", openRepository, snippetCommit, false)
			read(first, "dave", openRepository, snippetCommit, false)
		})
	}
}

func TestAFailedAndAHeldSnippetReadLeaveNoClaimUnderRowSecurity(t *testing.T) {
	t.Parallel()
	rig := newSnippetRig(t)
	rig.privateProjectNaming(t, "VAULT", snippetRepository)
	rig.closeSnippetTablesToRequests(t)
	first, _ := rig.processUnderRowSecurity(t)
	second, waits := rig.processUnderRowSecurity(t)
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
		if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from github_read_claims`).Scan(&claims); err != nil || claims != 0 {
			t.Errorf("%s %d claims stand, %v, want none", when, claims, err)
		}
	}
	setFailing := func(failing bool) {
		rig.github.mu.Lock()
		defer rig.github.mu.Unlock()
		rig.github.failing = failing
	}

	setFailing(true)
	atCommit := snippetTarget(snippetRepository, snippetCommit, "main.go", 1, 2)
	answer, body := snippetAnswer(t, apitest.DispatchRequest(t, first, http.MethodGet, atCommit, nil, "alice"))
	requireNoSnippet(t, "a read that GitHub failed", answer, body)
	requireNoClaim("after the failed read")
	setFailing(false)
	sent := rig.github.Sent()
	answer, _ = snippetAnswer(t, apitest.DispatchRequest(t, second, http.MethodGet, atCommit, nil, "alice"))
	requireLines(t, answer, snippetCommit, 1, 2)
	requireQueries(t, rig.github, sent, 1, "the read after GitHub answered again")

	hold := make(chan struct{})
	release := sync.OnceFunc(func() { close(hold) })
	defer release()
	rig.github.mu.Lock()
	rig.github.hold = hold
	rig.github.mu.Unlock()
	sent = rig.github.Sent()
	serve := func(ctx context.Context, process http.Handler) <-chan *httptest.ResponseRecorder {
		answered := make(chan *httptest.ResponseRecorder, 1)
		request := apitest.NewDispatchRequest(t, http.MethodGet, snippetTarget(snippetRepository, "feature/snippets", "main.go", 1, 2), nil, "alice").WithContext(ctx)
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
	testwait.Eventually(t, "the first process to ask GitHub", func() bool { return rig.github.queries(sent) == 1 })
	waited := serve(t.Context(), second)
	testwait.Receive(t, "the second process to wait on the first one's claim", waiting)
	giveUp()
	answer, body = snippetAnswer(t, testwait.Receive(t, "the answer of the reader that gave up", abandoned))
	requireNoSnippet(t, "a read whose reader gave up", answer, body)
	release()
	answer, _ = snippetAnswer(t, testwait.Receive(t, "the answer that waited", waited))
	requireLines(t, answer, snippetSlashHead, 1, 2)
	requireQueries(t, rig.github, sent, 1, "two processes that read one branch")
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
		rig.publicProjectNaming(t, "OPEN", snippetRepository)
		rig.github.oversize[snippetRepository+"@"+snippetCommit+":huge.go"] = true
		(*core.GitHubSnippetFilesNowForTest(api.ServerGithubSnippetsForTest(rig.served))) = snippetClock
		handler := rig.handler
		if underRowSecurity {
			rig.closeSnippetTablesToRequests(t)
			handler, _ = rig.processUnderRowSecurity(t)
		}
		var answers []served
		for _, target := range []string{
			snippetTarget(snippetRepository, snippetCommit, "main.go", 10, 12),
			snippetTarget(snippetRepository, snippetCommit, "main.go", 25, 31),
			snippetTarget(snippetRepository, snippetCommit, "missing.go", 1, 2),
			snippetTarget(snippetRepository, snippetCommit, "huge.go", 1, 2),
			snippetTarget(snippetRepository, "main", "main.go", 10, 12),
			snippetTarget(snippetRepository, snippetBranchHead, "main.go", 10, 12),
			snippetTarget(snippetRepository, "feature/snippets", "main.go", 10, 12),
			snippetTarget(snippetRepository, "no-such-branch", "main.go", 10, 12),
			snippetTarget("acme/unnamed", snippetCommit, "main.go", 10, 12),
			snippetTarget(snippetRepository, snippetCommit, "../main.go", 10, 12),
		} {
			for _, login := range []string{"alice", "bob"} {
				response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, login)
				answers = append(answers, served{
					code: response.Code, body: response.Body.String(), cache: response.Header().Get("Cache-Control"), tag: response.Header().Get("ETag"),
					repository: response.Header().Get(contracts.GitHubSnippetRepositoryIDHeader),
					timed:      response.Header().Get(contracts.GitHubSnippetValidityMSHeader) != "",
					asked:      rig.github.queries(0),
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
