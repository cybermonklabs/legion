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

// seedEachTie stores a pull request for each tie to an issue, and answers their numbers and the sights of a viewer outside VAULT and
// of one who sees both projects.
func seedEachTie(t *testing.T, database *store.Store) (numbers []int, outside, inside map[int]core.PullRequestSight) {
	t.Helper()
	const byHead, byLink, byTitle, byBranch, byNothing, ofHub, linkedByHub, unknown = 1, 2, 3, 4, 5, 6, 7, 8
	apitest.SeedExec(t, database, "the stored heads", `insert into pull_request_heads (repo, number, head_sha, state, issue_key, title, head_ref)
		select $1, h.number, repeat(h.number::text, 40), 'open', h.issue, h.title, h.branch from (values
			(1, 'VAULT-1', 'feat: a change', 'work'),
			(3, 'HUB-1', 'fix: the wording of VAULT-1', 'work'),
			(4, 'HUB-1', 'feat: a change', 'legion/vault-1-export'),
			(5, null, 'feat: a change', 'work'),
			(6, 'HUB-1', 'feat: HUB-1 changes', 'legion/hub-1')) h(number, issue, title, branch)`, sightsRepo)
	apitest.SeedExec(t, database, "the links", `insert into issue_external_links (issue_key, url, kind) values
		('VAULT-1', 'https://github.com/acme/web/pull/2', 'url'), ('HUB-1', 'https://github.com/acme/web/pull/7/files', 'url')`)
	return []int{byHead, byLink, byTitle, byBranch, byNothing, ofHub, linkedByHub, unknown},
		map[int]core.PullRequestSight{
			byHead: {Hidden: true}, byLink: {Hidden: true}, byTitle: {Hidden: true, Held: true}, byBranch: {Hidden: true, Held: true},
			byNothing: {}, ofHub: {Held: true}, linkedByHub: {Held: true},
		}, map[int]core.PullRequestSight{
			byHead: {Held: true}, byLink: {Held: true}, byTitle: {Held: true}, byBranch: {Held: true},
			byNothing: {}, ofHub: {Held: true}, linkedByHub: {Held: true},
		}
}

// TestEachStoredTieToAnIssueDecidesWhoSeesAPullRequest: one tie to an issue of VAULT hides a pull request from
// a viewer who does not see VAULT, also beside a tie to an issue of HUB. The ties are the issue of the stored head, a link
// of an issue, and a key in the stored title or branch. A pull request that no issue has is not hidden, and one
// that no row names has no answer. Nothing is hidden from a viewer who sees both projects.
func TestEachStoredTieToAnIssueDecidesWhoSeesAPullRequest(t *testing.T) {
	t.Parallel()
	database := newVaultAndHub(t)
	numbers, outside, inside := seedEachTie(t, database)
	requireSights(t, database, "a viewer outside VAULT", outsideVault, numbers, outside)
	requireSights(t, database, "a viewer who sees both", insideVault, numbers, inside)
}

// TestATieThatOnlyTheDeliveryRecordHasDecidesNothing: a row of the delivery record that names an issue of VAULT,
// as its issue, in its title or as a key of its branch, hides no pull request and gives no answer on one without
// a stored head. A link of VAULT's issue hides each of them from a viewer who does not see VAULT.
func TestATieThatOnlyTheDeliveryRecordHasDecidesNothing(t *testing.T) {
	t.Parallel()
	const byIssue, byTitle, byBranch, withHead = 11, 12, 13, 14
	database := newVaultAndHub(t)
	apitest.SeedExec(t, database, "the rows of the delivery record", `insert into delivery_pull_requests (repo, number, title, url, author, merged_at, issue_key,
			attribution_title_keys, attribution_cited_issues, attribution_branch_keys, attribution_commit_keys)
		select $1, d.number, d.title, 'https://github.com/acme/web/pull/' || d.number, 'octocat', now(), d.issue, '{}', '{}', d.branch, '{}' from (values
			(11, 'VAULT-1', 'feat: a change', '{}'::text[]),
			(12, null, 'fix: the wording of VAULT-1', '{}'),
			(13, null, 'feat: a change', '{VAULT-1}'),
			(14, 'VAULT-1', 'feat: a change', '{}')) d(number, issue, title, branch)`, sightsRepo)
	apitest.SeedExec(t, database, "a stored head that names no issue", `insert into pull_request_heads (repo, number, head_sha, state, title, head_ref)
		values ($1, 14, repeat('e', 40), 'merged', 'feat: a change', 'work')`, sightsRepo)
	numbers := []int{byIssue, byTitle, byBranch, withHead}

	requireSights(t, database, "a viewer outside VAULT", outsideVault, numbers, map[int]core.PullRequestSight{withHead: {}})

	apitest.SeedExec(t, database, "the links of VAULT's issue", `insert into issue_external_links (issue_key, url, kind)
		select 'VAULT-1', 'https://github.com/acme/web/pull/' || number, 'url' from unnest($1::integer[]) number`, numbers)
	requireSights(t, database, "a viewer outside VAULT, once its issue links them", outsideVault, numbers, map[int]core.PullRequestSight{
		byIssue: {Hidden: true}, byTitle: {Hidden: true}, byBranch: {Hidden: true}, withHead: {Hidden: true},
	})
}
