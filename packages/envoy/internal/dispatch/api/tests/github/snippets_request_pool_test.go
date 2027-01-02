//go:build testhooks

package github_test

import (
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	githubrows "github.com/sjawhar/envoy/internal/dispatch/github/githubtest"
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

// TestASnippetAnswersByWhatItsCallerSeesAfterEachWait changes what bob sees while GitHub is asked for him: for a new token of his
// account, for the file, and for who may see the repository. The repository is public at GitHub, and the process holds the file
// in the first and the last case, so no other wait follows. In each state of row security, as a full member and as a limited
// one, bob loses the private project that names the repository. He then gets the answer of somebody who never saw it. Where he
// gets another project instead that names the repository too, he gets the lines.
func TestASnippetAnswersByWhatItsCallerSeesAfterEachWait(t *testing.T) {
	t.Parallel()
	const reader, never = snippetMember, "carol@example.com"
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
	testserver.SeedMember(t, rig.database, deps, reader, "full", "")
	rig.linkExpired(t, reader, 20)
	unlist := func(project string) {
		t.Helper()
		apitest.AccessWrite(t, rig.database, "take "+reader+" off "+project+"'s access list", func(tx pgx.Tx) error {
			_, _, err := access.RemovePrincipal(t.Context(), tx, deps.Events, project, access.PrincipalPerson, reader, model.Actor{Kind: "user", ID: "alice"})
			return err
		})
	}
	hold := func(path string) {
		t.Helper()
		answer, _ := testserver.SnippetAnswer(t, rig.response(t, 0, reader, apitest.SnippetCommit, path))
		requireLines(t, answer, apitest.SnippetCommit, 10, 12)
	}
	files := 0
	waits := []struct {
		name, held string
		prepare    func(path string)
	}{
		{"for a new token", "refresh", func(path string) {
			hold(path)
			githubrows.ExpireAccessToken(t, rig.database.Pool, "https://issuer.example", reader)
		}},
		{"for the file", "*", func(string) {}},
		{"for who may see the repository", "*", func(path string) {
			hold(path)
			apitest.SeedExec(t, rig.database, "an expired visibility", `update github_repository_visibility set validated_at = now() - interval '25 hours'`)
		}},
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
					testserver.SeedMember(t, rig.database, deps, reader, kind, "AUTH")
					wait.prepare(path)
					arrived, release := rig.github.Hold(wait.held)
					answered := rig.begin(t, 0, reader, apitest.SnippetCommit, path)
					testwait.Receive(t, "GitHub to be asked, "+what, arrived)
					unlist("AUTH")
					if next != "" {
						testserver.SeedMember(t, rig.database, deps, reader, kind, next)
					}
					release()
					got := testwait.Receive(t, "the answer, "+what, answered)
					if next != "" {
						answer, body := testserver.SnippetAnswer(t, got)
						if answer.Snippet == nil {
							t.Errorf("%s: %s, want the lines", what, body)
						}
						unlist(next)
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
