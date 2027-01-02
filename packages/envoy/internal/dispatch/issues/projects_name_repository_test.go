package issues

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestProjectsNameRepositoryAnswersForTheProjectsTheViewerSeesAlone(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee, default_repo) values
			('VAULT', 'Vault', 'alice@example.com', 'acme/widgets'),
			('DEPOT', 'Depot', 'alice@example.com', null),
			('OTHER', 'Other', 'alice@example.com', 'acme/other')`,
		`insert into issues (key, number, project_key, rank, title, created_by, repo)
			values ('DEPOT-1', 1, 'DEPOT', 'a', 'One', '{}', 'acme/widgets')`,
	} {
		if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("seed the projects and their issue: %v", err)
		}
	}
	for _, row := range []struct {
		name            string
		sees            []string
		want, byDefault bool
	}{
		{"no project", nil, false, false},
		{"a project that names another repository", []string{"OTHER"}, false, false},
		{"the project whose default repository it is", []string{"OTHER", "VAULT"}, true, true},
		{"the project whose issue names it", []string{"DEPOT"}, true, false},
		{"every project", []string{"DEPOT", "OTHER", "VAULT"}, true, true},
	} {
		if named, err := ProjectsNameRepository(t.Context(), database.Pool, row.sees, "acme/widgets"); err != nil || named != row.want {
			t.Errorf("a viewer of %s: named %t, %v; want %t", row.name, named, err, row.want)
		}
		if isDefault, err := ProjectsDefaultToRepository(t.Context(), database.Pool, row.sees, "acme/widgets"); err != nil || isDefault != row.byDefault {
			t.Errorf("a viewer of %s: a default repository %t, %v; want %t", row.name, isDefault, err, row.byDefault)
		}
	}
	if named, err := ProjectsNameRepository(t.Context(), database.Pool, []string{"DEPOT", "OTHER", "VAULT"}, "acme/none"); err != nil || named {
		t.Errorf("a repository no project names: named %t, %v; want false", named, err)
	}
}
