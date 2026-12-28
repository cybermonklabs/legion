package refs

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

// Each link is OTH-1's and names a repository of its own, so no other row can answer for it: OTH's
// reader reads the repository, and WID's finds it named by a project hidden from them.
func TestAnIssuesLinkNamesItsRepositoryByAnyAddressOfAPullRequestOrIssue(t *testing.T) {
	t.Parallel()
	database := newProjectRepositoriesGround(t, `
		insert into issues (key, project_key, number, title, status, created_by, rank)
		values ('OTH-1', 'OTH', 1, 'Links', 'todo', '{"kind":"user","id":"alice"}', '00000001')`)
	for index, link := range []struct {
		url   string
		names bool
	}{
		{"https://github.com/REPO/pull/7", true},
		{"https://github.com/REPO/issues/7", true},
		{"HTTPS://GitHub.com/REPO/pull/7", true},
		{"http://github.com/REPO/pull/7", true},
		{"https://www.github.com/REPO/pull/7", true},
		{"https://github.com:443/REPO/pull/7", true},
		{"https://someone@github.com/REPO/pull/7", true},
		{"https://github.com/REPO.git/pull/7", true},
		{"https://github.com/REPO/pull/7/", true},
		{"https://github.com/REPO/pull/7/files", true},
		{"https://github.com/REPO/pull/7?w=1", true},
		{"https://github.com/REPO/issues/7#issuecomment-1", true},
		{" https://github.com/REPO/pull/7 ", true},
		{"https://github.com/REPO", true},
		{"https://github.com/REPO/pull/7x", true},
		{"https://github.com/REPO/tree/main", true},
		{"https://github.com/REPO-two/pull/7", false},
		{"https://github.com/another/REPO/pull/7", false},
		{"https://evilgithub.com/REPO/pull/7", false},
		{"https://github.com.evil.test/REPO/pull/7", false},
		{"https://github.com@evil.test/REPO/pull/7", false},
		{"https://example.test/?to=https://github.com/REPO/pull/7", false},
	} {
		repository := fmt.Sprintf("acme/linked-%d", index)
		url := strings.ReplaceAll(link.url, "REPO", repository)
		if _, err := database.Pool.Exec(context.Background(), `insert into issue_external_links (issue_key, url, kind) values ('OTH-1', $1, 'url')`, url); err != nil {
			t.Fatalf("link %q: %v", url, err)
		}
		for reader, want := range map[string]RepositoryUse{
			"OTH": {Used: link.names, Readable: link.names},
			"WID": {Used: link.names},
		} {
			got, err := ReadRepositoryUse(context.Background(), database.Pool, repository, []string{reader})
			if err != nil {
				t.Fatalf("read who names %s: %v", repository, err)
			}
			if got != want {
				t.Errorf("with %q linked, a reader of %s alone reads %+v of %s, want %+v", url, reader, got, repository, want)
			}
		}
	}
}

func TestRepositoryNamesPagesTheAdmissionPopulation(t *testing.T) {
	t.Parallel()
	database := newProjectRepositoriesGround(t, `
		update projects set default_repo = null;
		insert into issues (key, project_key, number, title, status, created_by, rank)
		values ('OTH-1', 'OTH', 1, 'Links', 'todo', '{"kind":"user","id":"alice"}', '00000001');
		insert into issue_external_links (issue_key, url, kind) values
			('OTH-1', 'https://GitHub.com/ACME/A.git/tree/main', 'url'),
			('OTH-1', 'https://github.com/acme/a/commit/abc', 'url'),
			('OTH-1', 'https://github.com/acme/b', 'url'),
			('OTH-1', 'https://github.com.evil.test/acme/no', 'url'),
			('OTH-1', 'https://github.com/acme/d/pull/7/files', 'url')`)
	for _, page := range []struct {
		after string
		limit int
		want  string
	}{
		{"", 2, "acme/a,acme/b"},
		{"acme/b", 2, "acme/d"},
		{"acme/d", 2, ""},
	} {
		got, err := RepositoryNames(t.Context(), database.Pool, page.after, page.limit)
		if err != nil || strings.Join(got, ",") != page.want {
			t.Errorf("page after %q = %q, %v, want %q", page.after, got, err, page.want)
		}
	}
	for _, page := range []struct {
		after string
		limit int
	}{{"", 0}, {"", RepositoryNamesPageLimit + 1}, {"Acme/A", 2}, {"not a repository", 2}} {
		if _, err := RepositoryNames(t.Context(), database.Pool, page.after, page.limit); err == nil {
			t.Errorf("page after %q with limit %d was accepted", page.after, page.limit)
		}
	}
}
