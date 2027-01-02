//go:build testhooks

package github_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	dispatchgithub "github.com/sjawhar/envoy/internal/dispatch/github"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestSnippetsAnswerTheSameInEachStateOfRowSecurity reads the lines of a file in a repository that a private project names, at
// each of the three addresses. In each state of row security the project's members get the lines and everybody else gets none.
// With the project hidden from the role of requests, its members get none either, because the handler asks in that role whether
// a project that the caller sees names the repository.
func TestSnippetsAnswerTheSameInEachStateOfRowSecurity(t *testing.T) {
	t.Parallel()
	const owner, outsider, listed, unlisted = "alice", "erin@example.com", "carol@example.com", "dave@example.com"
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	rig := testserver.SnippetRigOn(t, testserver.TestServerOptions{
		Register: testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, apptest.RegisterModules),
	})
	rig.PrivateProjectNaming(t, "VAULT", apitest.SnippetRepository)
	for person, project := range map[string]string{outsider: "", listed: "VAULT", unlisted: ""} {
		testserver.SeedMember(t, rig.Database, rig.Deps, person, "full", project)
	}
	ofRepository := apitest.SnippetTarget(apitest.SnippetRepository, apitest.SnippetCommit, "main.go", 10, 12)
	addresses := []string{
		ofRepository, strings.Replace(ofRepository, "/api/v2", "/api/v1", 1),
		apitest.SnippetsTarget(apitest.SnippetRepository, apitest.SnippetCommit, "main.go", 10, 12),
	}
	read := func(when, target, person string, shown bool) {
		t.Helper()
		answer, body := testserver.SnippetAnswer(t, apitest.DispatchRequest(t, rig.Handler, http.MethodGet, target, nil, person))
		if shown {
			requireLines(t, answer, apitest.SnippetCommit, 10, 12)
			return
		}
		requireNoSnippet(t, when+", "+person+" at "+target, answer, body)
	}
	limit := func() {
		testserver.SeedMember(t, rig.Database, rig.Deps, listed, "restricted", "VAULT")
		testserver.SeedMember(t, rig.Database, rig.Deps, unlisted, "restricted", "")
	}
	testserver.InEachRowSecurityState(t, rig.Database, &roles, limit, func(state testserver.RowSecurityState) {
		for _, target := range addresses {
			state.RequireRole(t, target, func() {
				for person, shown := range map[string]bool{owner: true, listed: true, outsider: false, unlisted: false} {
					read("while "+state.Name, target, person, shown)
				}
			})
		}
	})
	storetest.HideFromRequests(t, rig.Database, "projects", `key = 'VAULT'`)
	for _, target := range addresses {
		read("with the project hidden from the role of requests", target, owner, false)
	}
}

// TestASnippetAnswersByWhatItsCallerSeesAfterEachWait changes what a member sees while GitHub is asked for them: for a new token
// of their account, which GitHub gives or refuses, for the file, also where they join the read of a member who stays, and for who
// may see the repository. The repository is public at GitHub, and the process holds the file in each case but the two for the
// file, so no other wait follows. In each state of row security, as a full member and as a limited one, they lose the private
// project that names the repository. They then get the answer of somebody who never saw it. Where they get another project instead
// that names the repository too, they get the lines.
func TestASnippetAnswersByWhatItsCallerSeesAfterEachWait(t *testing.T) {
	t.Parallel()
	const linked, joining, staying, never = snippetMember, "erin@example.com", "frank@example.com", "carol@example.com"
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	rig := newSnippetAuthorityRigOn(t, "PUBLIC", [2]testserver.TestServerOptions{
		{Register: testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, apptest.RegisterModules)},
	})
	deps := rig.servers[0].Deps
	apitest.SeedExec(t, rig.database, "a second project that names the repository",
		`insert into projects (key, name, owner, default_assignee, default_repo) values ('NEXT', 'Next', 'alice', 'alice', $1)`, apitest.SnippetRepository)
	for _, project := range []string{"AUTH", "NEXT"} {
		testserver.MakeProjectPrivate(t, rig.database, deps, project)
	}
	testserver.SeedMember(t, rig.database, deps, never, "full", "")
	testserver.SeedMember(t, rig.database, deps, staying, "full", "AUTH")
	unlist := func(person, project string) {
		t.Helper()
		apitest.AccessWrite(t, rig.database, "take "+person+" off "+project+"'s access list", func(tx pgx.Tx) error {
			_, _, err := access.RemovePrincipal(t.Context(), tx, deps.Events, project, access.PrincipalPerson, person, model.Actor{Kind: "user", ID: "alice"})
			return err
		})
	}
	hold := func(path string) {
		t.Helper()
		answer, _ := testserver.SnippetAnswer(t, rig.response(t, 0, linked, apitest.SnippetCommit, path))
		requireLines(t, answer, apitest.SnippetCommit, 10, 12)
	}
	expire := func(refused bool) func(path string) {
		return func(path string) {
			hold(path)
			rig.linkExpired(t, linked, 20)
			rig.github.mu.Lock()
			defer rig.github.mu.Unlock()
			rig.github.refreshRefused = refused
		}
	}
	files := 0
	waits := []struct {
		name, held, reader string
		prepare            func(path string)
	}{
		{"for a new token", "refresh", linked, expire(false)},
		{"for the file", "*", linked, func(string) {}},
		{"for the file that another member asked for", "*", joining, func(string) {}},
		{"for who may see the repository", "*", linked, func(path string) {
			hold(path)
			apitest.SeedExec(t, rig.database, "an expired visibility", `update github_repository_visibility set validated_at = now() - interval '25 hours'`)
		}},
		{"for a new token that GitHub refuses", "refresh", linked, expire(true)},
	}
	limit := func() { testserver.SeedMember(t, rig.database, deps, "dave@example.com", "restricted", "") }
	testserver.InEachRowSecurityState(t, rig.database, &roles, limit, func(state testserver.RowSecurityState) {
		kinds := []string{"full"}
		if state.Policies {
			kinds = append(kinds, "restricted")
		}
		for _, kind := range kinds {
			for _, wait := range waits {
				for _, next := range []string{"", "NEXT"} {
					files++
					path := fmt.Sprintf("file%d.go", files)
					what := fmt.Sprintf("while %s, a %s member who loses the project during the wait %s and gets %q", state.Name, kind, wait.name, next)
					testserver.SeedMember(t, rig.database, deps, wait.reader, kind, "AUTH")
					wait.prepare(path)
					arrived, release := rig.github.Hold(wait.held)
					asking := wait.reader
					if asking == joining {
						asking = staying
					}
					answered := rig.begin(t, 0, asking, apitest.SnippetCommit, path)
					testwait.Receive(t, "GitHub to be asked, "+what, arrived)
					var stayed <-chan *httptest.ResponseRecorder
					if wait.reader == joining {
						var joiner uint64
						stayed = answered
						answered, joiner = rig.beginOn(t, 0, joining, apitest.SnippetCommit, path)
						apitest.AwaitParked(t, "the member who joins, "+what, joiner, "select", "(*GitHubSnippetFiles).Shared", func() string {
							if len(stayed) > 0 || len(answered) > 0 {
								return "a request was answered while GitHub held the file"
							}
							return ""
						})
					}
					unlist(wait.reader, "AUTH")
					if next != "" {
						testserver.SeedMember(t, rig.database, deps, wait.reader, kind, next)
					}
					release()
					got := testwait.Receive(t, "the answer, "+what, answered)
					if stayed != nil {
						answer, _ := testserver.SnippetAnswer(t, testwait.Receive(t, "the answer of the member who stays, "+what, stayed))
						requireLines(t, answer, apitest.SnippetCommit, 10, 12)
					}
					if next != "" {
						answer, body := testserver.SnippetAnswer(t, got)
						if answer.Snippet == nil {
							t.Errorf("%s: %s, want the lines", what, body)
						}
						unlist(wait.reader, next)
						continue
					}
					want := rig.response(t, 0, never, apitest.SnippetCommit, path)
					if got.Code != want.Code || got.Body.String() != want.Body.String() {
						t.Errorf("%s: %d %s, want the answer of somebody who never saw it: %d %s", what, got.Code, got.Body, want.Code, want.Body)
					}
				}
			}
		}
	})
}

// TestASnippetReadWaitsOnlyWhereGitHubIsAsked reads a file in two processes while GitHub holds its answer: the first asks for it,
// and the second waits for the first one's answer. Both waited. Afterwards the process's memory and the database hold the file,
// and no reader of either waits.
func TestASnippetReadWaitsOnlyWhereGitHubIsAsked(t *testing.T) {
	t.Parallel()
	rig := newSnippetAuthorityRig(t, "PUBLIC")
	authority, err := dispatchgithub.Authority(t.Context(), rig.database.Pool, apitest.SnippetRepository, dispatchgithub.Reader{})
	if err != nil {
		t.Fatalf("read the repository's authority: %v", err)
	}
	owner, name, _ := strings.Cut(apitest.SnippetRepository, "/")
	read := func(process int, path string) string {
		served, blob := rig.servers[process], apitest.SnippetCommit+"/"+path
		file, waited, err := api.ServerGithubSnippetsForTest(served).Read(t.Context(), served.Deps.GitHub, rig.database.Pool, dispatchgithub.Reader{}, githubapp.Credential{},
			authority.Generation, owner, name, blob, strings.Split(blob, "/"))
		return fmt.Sprintf("lines %t, waited %t, error %v", file.Content != "", waited, err)
	}
	want := func(what, got string, waited bool) {
		t.Helper()
		if want := fmt.Sprintf("lines true, waited %t, error <nil>", waited); got != want {
			t.Errorf("%s: %s; want %s", what, got, want)
		}
	}
	losing := make(chan struct{}, 1)
	(*core.GitHubSnippetFilesLostForTest(api.ServerGithubSnippetsForTest(rig.servers[1]))) = func(string) {
		select {
		case losing <- struct{}{}:
		default:
		}
	}
	arrived, release := rig.github.Hold("*")
	defer release()
	first, second := make(chan string, 1), make(chan string, 1)
	go func() { first <- read(0, "main.go") }()
	testwait.Receive(t, "the first process to ask GitHub", arrived)
	go func() { second <- read(1, "main.go") }()
	testwait.Receive(t, "the second process to wait for the first one", losing)
	release()
	want("the process that asked GitHub", testwait.Receive(t, "the first process's file", first), true)
	want("the process that waited for it", testwait.Receive(t, "the second process's file", second), true)
	want("the memory of the process that asked", read(0, "main.go"), false)
	want("GitHub, for another file", read(0, "other.go"), true)
	want("the database, for a process that never asked", read(1, "other.go"), false)
}
