package refs

import (
	"strings"
	"testing"
)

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
