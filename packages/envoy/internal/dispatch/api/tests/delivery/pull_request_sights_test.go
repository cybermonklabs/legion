//go:build testhooks

package delivery_test

import (
	"maps"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const sightsRepo = "acme/web"

var (
	outsideVault = model.Viewer{Person: "outside@d.example", Open: true, AnyPrivate: true, Sees: []string{"HUB"}}
	insideVault  = model.Viewer{Person: "listed@d.example", Open: true, AnyPrivate: true, Sees: []string{"HUB", "VAULT"}}
)

func newVaultAndHub(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	apitest.SeedExec(t, database, "the projects", `insert into projects (key, name, default_assignee, owner, visibility) values
		('VAULT', 'Vault', 'alice', 'alice', 'private'), ('HUB', 'Hub', 'alice', 'alice', 'public')`)
	apitest.SeedExec(t, database, "their issues", `insert into issues (key, project_key, number, title, status, created_by, rank) values
		('VAULT-1', 'VAULT', 1, 'A title', 'todo', '{"kind":"user","id":"alice"}', 'Z1'),
		('HUB-1', 'HUB', 1, 'A title', 'todo', '{"kind":"user","id":"alice"}', 'Z1')`)
	return database
}

func requireSights(t *testing.T, database *store.Store, who string, viewer model.Viewer, numbers []int, want map[int]core.PullRequestSight) {
	t.Helper()
	got, err := core.RepositoryPullRequestSights(t.Context(), database.Pool, viewer, "Acme/Web", numbers)
	if err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(got, want) {
		t.Errorf("to %s the pull requests are %+v, want %+v", who, got, want)
	}
}

// TestEachStoredTieToAnIssueDecidesWhoSeesAPullRequest: one tie to an issue of VAULT hides a pull request from
// a viewer who does not see VAULT, also beside a tie to an issue of HUB. The ties are the issue of the stored head, a link
// of an issue, and a key in the stored title or branch. A pull request that no issue has is not hidden, and one
// that no row names has no answer. Nothing is hidden from a viewer who sees both projects.
func TestEachStoredTieToAnIssueDecidesWhoSeesAPullRequest(t *testing.T) {
	t.Parallel()
	const byHead, byLink, byTitle, byBranch, byNothing, ofHub, linkedByHub, unknown = 1, 2, 3, 4, 5, 6, 7, 8
	database := newVaultAndHub(t)
	apitest.SeedExec(t, database, "the stored heads", `insert into pull_request_heads (repo, number, head_sha, state, issue_key, title, head_ref)
		select $1, h.number, repeat(h.number::text, 40), 'open', h.issue, h.title, h.branch from (values
			(1, 'VAULT-1', 'feat: a change', 'work'),
			(3, 'HUB-1', 'fix: the wording of VAULT-1', 'work'),
			(4, 'HUB-1', 'feat: a change', 'legion/vault-1-export'),
			(5, null, 'feat: a change', 'work'),
			(6, 'HUB-1', 'feat: HUB-1 changes', 'legion/hub-1')) h(number, issue, title, branch)`, sightsRepo)
	apitest.SeedExec(t, database, "the links", `insert into issue_external_links (issue_key, url, kind) values
		('VAULT-1', 'https://github.com/acme/web/pull/2', 'url'), ('HUB-1', 'https://github.com/acme/web/pull/7/files', 'url')`)
	numbers := []int{byHead, byLink, byTitle, byBranch, byNothing, ofHub, linkedByHub, unknown}

	requireSights(t, database, "a viewer outside VAULT", outsideVault, numbers, map[int]core.PullRequestSight{
		byHead: {Hidden: true}, byLink: {Hidden: true}, byTitle: {Hidden: true, Held: true}, byBranch: {Hidden: true, Held: true},
		byNothing: {}, ofHub: {Held: true}, linkedByHub: {Held: true},
	})
	requireSights(t, database, "a viewer who sees both", insideVault, numbers, map[int]core.PullRequestSight{
		byHead: {Held: true}, byLink: {Held: true}, byTitle: {Held: true}, byBranch: {Held: true},
		byNothing: {}, ofHub: {Held: true}, linkedByHub: {Held: true},
	})
}
