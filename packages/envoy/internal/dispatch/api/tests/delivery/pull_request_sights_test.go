//go:build testhooks

package delivery_test

import (
	"fmt"
	"maps"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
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
	requireSightsIn(t, database, "Acme/Web", who, viewer, numbers, want)
}

func requireSightsIn(t *testing.T, database *store.Store, repository, who string, viewer model.Viewer, numbers []int, want map[int]core.PullRequestSight) {
	t.Helper()
	got, err := core.RepositoryPullRequestSights(t.Context(), database.Pool, viewer, repository, numbers)
	if err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(got, want) {
		t.Errorf("to %s the pull requests of %s are %+v, want %+v", who, repository, got, want)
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

// TestALinkThatIsStoredAsTypedIsFoundByTheSearch: a write leaves a link in a usual form as it is typed, and the search for its
// pull request finds each of these forms, so a link of VAULT's issue hides the pull request.
func TestALinkThatIsStoredAsTypedIsFoundByTheSearch(t *testing.T) {
	t.Parallel()
	database := newVaultAndHub(t)
	var numbers []int
	for i, form := range []string{
		"https://github.com/acme/web/pull/%d", "http://github.com/acme/web/issues/%d", "https://www.github.com/acme/web/pull/%d",
		"https://me@github.com/acme/web/pull/%d", "https://github.com:443/acme/web/pull/%d", "HTTPS://WWW.GitHub.com/Acme/Web/pull/%d/",
		"https://github.com/acme/web/pull/%d/files", "https://github.com/acme/web/pull/%d?w=1", "https://github.com/acme/web/issues/%d#issuecomment-4001",
		"https://github.com/acme/web.git/pull/%d", " https://github.com/acme/web/pull/%d and words",
	} {
		number := 201 + i
		typed := fmt.Sprintf(form, number)
		if stored := refs.StoredLink(typed); stored != typed {
			t.Errorf("%q is stored as %q, want it as it is typed", typed, stored)
		}
		apitest.SeedExec(t, database, "the link "+typed, `insert into issue_external_links (issue_key, url, kind) values ('VAULT-1', $1, 'url')`, typed)
		requireSights(t, database, "a viewer outside VAULT, by the link "+typed, outsideVault, []int{number}, map[int]core.PullRequestSight{number: {Hidden: true}})
		numbers = append(numbers, number)
	}
	apitest.SeedExec(t, database, "no link of VAULT's issue", `delete from issue_external_links`)
	requireSights(t, database, "a viewer outside VAULT, without the links", outsideVault, numbers, map[int]core.PullRequestSight{})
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

// TestAPullRequestIsJudgedUnderEveryNameOfItsRepository: acme/site was renamed to acme/web. A head or a link of VAULT's that
// is stored under the one name hides the pull request asked for by the other, in both directions, and one of HUB's holds it
// under its own name alone. acme/shop, which shares no id with them, decides nothing. With the function that gives the names
// answering the asked one alone, VAULT's pull requests show.
func TestAPullRequestIsJudgedUnderEveryNameOfItsRepository(t *testing.T) {
	t.Parallel()
	const headOfOld, linkOfOld, headOfNew, linkOfNew, hubOfOld, ofAnother, hubLinkOfNew = 1, 2, 3, 4, 5, 6, 7
	database := newVaultAndHub(t)
	apitest.SeedExec(t, database, "the rename", `insert into github_repository_observations
		(source, source_key, repository_id, repository, previous_repository, action, observed_at, last_observed_at)
		values ('github_delivery', 'renamed', 9, 'Acme/Web', 'Acme/Site', 'renamed', now(), now())`)
	apitest.SeedExec(t, database, "the stored heads", `insert into pull_request_heads (repo, number, head_sha, state, issue_key, title, head_ref)
		select h.repo, h.number, repeat(h.number::text, 40), 'open', h.issue, 'feat: a change', 'work' from (values
			('Acme/Site', 1, 'VAULT-1'), ('acme/web', 3, 'VAULT-1'), ('acme/site', 5, 'HUB-1'), ('acme/shop', 6, 'VAULT-1')) h(repo, number, issue)`)
	apitest.SeedExec(t, database, "the links", `insert into issue_external_links (issue_key, url, kind) values
		('VAULT-1', 'https://github.com/acme/site/pull/2', 'url'), ('VAULT-1', 'https://github.com/acme/web/pull/4/files', 'url'),
		('HUB-1', 'https://github.com/Acme/Web.git/pull/7', 'url')`)
	numbers := []int{headOfOld, linkOfOld, headOfNew, linkOfNew, hubOfOld, ofAnother, hubLinkOfNew}
	var asked []delivery.PullRequestKey
	together := map[delivery.PullRequestKey]core.PullRequestSight{}
	for repository, held := range map[string][]int{"Acme/Web": {headOfNew, linkOfNew, hubLinkOfNew}, "acme/site": {headOfOld, linkOfOld, hubOfOld}} {
		outside, inside := map[int]core.PullRequestSight{}, map[int]core.PullRequestSight{}
		for _, number := range []int{headOfOld, linkOfOld, headOfNew, linkOfNew, hubOfOld, hubLinkOfNew} {
			holds, ofHub := slices.Contains(held, number), number == hubOfOld || number == hubLinkOfNew
			outside[number], inside[number] = core.PullRequestSight{Hidden: !ofHub, Held: ofHub && holds}, core.PullRequestSight{Held: holds}
		}
		requireSightsIn(t, database, repository, "a viewer outside VAULT", outsideVault, numbers, outside)
		requireSightsIn(t, database, repository, "a viewer who sees both", insideVault, numbers, inside)
		for _, number := range numbers {
			pull := delivery.PullRequestKey{Repo: repository, Number: number}
			asked = append(asked, pull)
			if sight, known := outside[number]; known {
				together[pull] = sight
			}
		}
	}
	got, err := core.PullRequestSights(t.Context(), database.Pool, outsideVault, asked)
	if err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(got, together) {
		t.Errorf("asked for by both names at once the pull requests are %+v, want %+v", got, together)
	}

	apitest.SeedExec(t, database, "the control", `create or replace function public.pull_request_repository_names(p_repos text[])
		returns table (asked text, name text, present boolean) language sql stable as $$ select repo, repo, true from unnest(p_repos) repo $$`)
	requireSightsIn(t, database, "acme/web", "a viewer outside VAULT, by the asked name alone", outsideVault, numbers,
		map[int]core.PullRequestSight{headOfNew: {Hidden: true}, linkOfNew: {Hidden: true}, hubLinkOfNew: {Held: true}})
}

// TestAPullRequestOfAnotherRepositoryThatHadTheNameHoldsNothing: acme/old was renamed to acme/public, then another
// repository took the name acme/old and was renamed to acme/vault. The head and the link of HUB's are stored under acme/old,
// from the time of the first repository, and hold no pull request of acme/vault.
func TestAPullRequestOfAnotherRepositoryThatHadTheNameHoldsNothing(t *testing.T) {
	t.Parallel()
	const byHead, byLink = 7, 8
	database := newVaultAndHub(t)
	apitest.SeedExec(t, database, "the renames", `insert into github_repository_observations
		(source, source_key, repository_id, repository, previous_repository, action, observed_at, last_observed_at) values
		('github_delivery', 'first', 9, 'acme/public', 'acme/old', 'renamed', '2026-12-01', '2026-12-01'),
		('github_delivery', 'second', 12, 'acme/vault', 'acme/old', 'renamed', '2026-12-02', '2026-12-02')`)
	apitest.SeedExec(t, database, "the stored head of the first repository", `insert into pull_request_heads (repo, number, head_sha, state, issue_key, title, head_ref)
		values ('acme/old', 7, repeat('7', 40), 'merged', 'HUB-1', 'feat: a change', 'work')`)
	apitest.SeedExec(t, database, "the link of the first repository", `insert into issue_external_links (issue_key, url, kind)
		values ('HUB-1', 'https://github.com/acme/old/pull/8', 'url')`)
	requireSightsIn(t, database, "acme/vault", "a viewer outside VAULT", outsideVault, []int{byHead, byLink}, map[int]core.PullRequestSight{byHead: {}, byLink: {}})
	requireSightsIn(t, database, "acme/old", "a viewer outside VAULT", outsideVault, []int{byHead, byLink}, map[int]core.PullRequestSight{byHead: {Held: true}, byLink: {Held: true}})
}
