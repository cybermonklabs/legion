//go:build testhooks

package going_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The model is given the number and the state of each pull request beside an issue, so its answer belongs to the projects
// of those pull requests too.
func TestAnIssueHitCarriesTheProjectsOfItsPullRequests(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	mustExecItemText(t, database.Pool, `insert into projects (key, name, default_assignee) values ('ITEM', 'Items', 'alice'), ('REPO', 'Repositories', 'alice'), ('OTHER', 'Others', 'alice')`)
	mustExecItemText(t, database.Pool, `insert into repo_projects (repo, project, created_by) values ('acme/hidden', 'REPO', '{"kind":"user","id":"alice"}'), ('acme/items', 'ITEM', '{"kind":"user","id":"alice"}')`)
	mustExecItemText(t, database.Pool, `
		insert into issues (key, project_key, number, title, created_by, rank)
		select key, split_part(key, '-', 1), split_part(key, '-', 2)::int, 'The heron count', '{"kind":"user","id":"alice"}', key
		from unnest(array['ITEM-1', 'ITEM-2', 'ITEM-3', 'ITEM-4', 'ITEM-5', 'ITEM-6', 'OTHER-1']) key`)
	mustExecItemText(t, database.Pool, `
		insert into pull_request_heads (repo, number, head_sha, state, issue_key, url)
		values ('Acme/Hidden', 12, 'aaaaaaaa', 'open', 'ITEM-1', ''), ('acme/hidden', 13, 'bbbbbbbb', 'open', null, ''),
		       ('acme/items', 14, 'cccccccc', 'open', 'OTHER-1', ''), ('acme/nobodys', 15, 'dddddddd', 'open', 'ITEM-4', ''),
		       ('acme/items', 16, 'eeeeeeee', 'open', 'ITEM-6', ''), ('acme/hidden', 16, 'ffffffff', 'open', 'ITEM-6', '')`)
	mustExecItemText(t, database.Pool, `
		insert into issue_external_links (issue_key, url, kind)
		values ('ITEM-2', 'https://github.com/acme/hidden/pull/13', 'url'), ('ITEM-3', 'https://github.com/acme/items/pull/14', 'url'),
		       ('ITEM-5', 'https://github.com/acme/hidden/pull/99', 'url')`)
	for _, hit := range []struct {
		name, issue, pulls string
		projects           []string
		deployment         bool
	}{
		{"a pull request of the issue in another project's repository", "ITEM-1", "#12 (open)", []string{"ITEM", "REPO"}, false},
		{"a linked pull request in another project's repository", "ITEM-2", "#13 (open)", []string{"ITEM", "REPO"}, false},
		{"a linked pull request of another project's issue", "ITEM-3", "#14 (open)", []string{"ITEM", "OTHER"}, false},
		{"a pull request in a repository of no project", "ITEM-4", "#15 (open)", []string{"ITEM"}, true},
		{"a link to a pull request that Dispatch does not know", "ITEM-5", "#99", []string{"ITEM"}, false},
		{"two pull requests of one number", "ITEM-6", "#16 (open)", []string{"ITEM", "REPO"}, false},
	} {
		t.Run(hit.name, func(t *testing.T) {
			texts, _, protection, err := api.GoingItemTextProtectedForTest(core.WithHeldViewer(t.Context(), goingTestViewer), database.Pool, goingTestViewer,
				[]going.Hit{{Kind: "issue", ID: hit.issue, Href: "/issues/" + hit.issue}}, 600)
			if err != nil {
				t.Fatal(err)
			}
			if got, want := texts["issue:"+hit.issue].Fields, "status: triage; assignee: none; open children: 0; claimed by: nobody; pull requests: "+hit.pulls; got != want {
				t.Errorf("the model reads %q, want %q", got, want)
			}
			projects := slices.Compact(slices.Sorted(slices.Values(protection.Projects)))
			if !slices.Equal(projects, hit.projects) {
				t.Errorf("the answer belongs to %v, want %v", projects, hit.projects)
			}
			required, parties := core.GoingCopyProtectionOwnersForTest(protection)
			if unfilled := core.GoingCopyProtectionUnfilledForTest(protection); required != hit.deployment || len(parties) != 0 || unfilled != 0 {
				t.Errorf("the answer needs an owner=%t of %v with %d sources unfilled, want %t of nobody with none", required, parties, unfilled, hit.deployment)
			}
		})
	}
}
