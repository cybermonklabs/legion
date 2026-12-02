package store

import (
	"context"
	"testing"
)

// dropRepoProjectsVersion drops repo_projects, the repository mapping, and the migration after it,
// 20261202073947, drops events_repo_project, the index of the mapping's as-of shadow, which
// dispatch://INFRA-6783 removed (dispatch://INFRA-4411).
const dropRepoProjectsVersion = 20261202072223

// The two drops over rows as the release before them left them: ALPHA's default repository is also
// its mapping row's default, BETA has a mapping row and no default, and GAMMA's default is the new
// name of its mapping row's rename pair. Three stored settings.repo_project.updated events record
// the mapping's writes, one of them a delete, and a project.updated event stands beside them.
//
// After them, each project's default_repo and every column of every stored event are as they
// were, the table and the index are gone, and so are the table's primary key and its foreign key
// to projects. Before them, the table, the index and the two constraints are there, so their
// absence after them is the migrations' doing.
func TestTheDropOfTheMappingTableKeepsEveryDefaultRepositoryAndStoredEvent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, dropRepoProjectsVersion-1)
	if _, err := store.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee, default_repo) values
			('ALPHA', 'Alpha', 'alice', 'acme/alpha'),
			('BETA', 'Beta', 'alice', null),
			('GAMMA', 'Gamma', 'alice', 'cybermonklabs/gamma');
		insert into repo_projects (repo, project, created_by, is_default, renamed_to) values
			('acme/alpha', 'ALPHA', '{"kind":"user","id":"alice"}', true, null),
			('acme/beta', 'BETA', '{"kind":"user","id":"alice"}', false, null),
			('sjawhar/gamma', 'GAMMA', '{"kind":"user","id":"alice"}', false, 'cybermonklabs/gamma');
		insert into events (project_key, seq, type, actor, payload, notify, created_at) values
			('ALPHA', 1, 'settings.repo_project.updated', '{"kind":"user","id":"alice"}',
				'{"deleted":false,"mapping":{"repo":"acme/alpha","project":"ALPHA","is_default":true}}', false,
				'2026-10-16T17:43:39.069819Z'),
			('BETA', 1, 'settings.repo_project.updated', '{"kind":"user","id":"alice"}',
				'{"deleted":true,"mapping":{"repo":"acme/retired","project":"BETA"}}', false,
				'2026-10-20T09:00:00Z'),
			('GAMMA', 1, 'settings.repo_project.updated', '{"kind":"user","id":"alice"}',
				'{"deleted":false,"mapping":{"repo":"sjawhar/gamma","project":"GAMMA","renamed_to":"cybermonklabs/gamma"}}', false,
				'2026-11-05T12:00:00Z'),
			('GAMMA', 2, 'project.updated', '{"kind":"user","id":"alice"}',
				'{"key":"GAMMA","name":"Gamma","default_repo":"cybermonklabs/gamma"}', false,
				'2026-11-20T00:00:00Z');
	`); err != nil {
		t.Fatalf("seed as the release before %d wrote: %v", dropRepoProjectsVersion, err)
	}

	for _, relation := range []string{"repo_projects", "events_repo_project"} {
		if !relationExists(t, store, relation) {
			t.Fatalf("to_regclass('%s') is null at %d, want what %d drops to exist before it runs", relation, dropRepoProjectsVersion-1, dropRepoProjectsVersion)
		}
	}
	for _, constraint := range []string{"repo_projects_pkey", "repo_projects_project_fkey"} {
		if !constraintExists(t, store, constraint) {
			t.Fatalf("%s is absent at %d, want the constraint %d drops to exist before it runs", constraint, dropRepoProjectsVersion-1, dropRepoProjectsVersion)
		}
	}
	const defaultRepos = `select string_agg(key || '=' || coalesce(default_repo, 'none'), ' ' order by key) from projects`
	const storedEvents = `select jsonb_agg(to_jsonb(e) order by e.id)::text from events e`
	const wantDefaults = "ALPHA=acme/alpha BETA=none GAMMA=cybermonklabs/gamma"
	defaults := readText(t, store, defaultRepos)
	if defaults != wantDefaults {
		t.Fatalf("the defaults at %d = %s, want %s", dropRepoProjectsVersion-1, defaults, wantDefaults)
	}
	events := readText(t, store, storedEvents)
	const wantTypes = "settings.repo_project.updated settings.repo_project.updated settings.repo_project.updated project.updated"
	if got := readText(t, store, `select string_agg(type, ' ' order by id) from events`); got != wantTypes {
		t.Fatalf("the stored events at %d are of the types %s, want %s", dropRepoProjectsVersion-1, got, wantTypes)
	}

	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate to the head: %v", err)
	}

	if got := readText(t, store, defaultRepos); got != defaults {
		t.Errorf("the defaults after %d = %s, want the %s they were", dropRepoProjectsVersion, got, defaults)
	}
	if got := readText(t, store, storedEvents); got != events {
		t.Errorf("the events after %d:\n%s\nwant them as they were:\n%s", dropRepoProjectsVersion, got, events)
	}
	for _, relation := range []string{"repo_projects", "events_repo_project"} {
		if relationExists(t, store, relation) {
			t.Errorf("to_regclass('%s') is not null after %d, want it dropped", relation, dropRepoProjectsVersion)
		}
	}
	for _, constraint := range []string{"repo_projects_pkey", "repo_projects_project_fkey"} {
		if constraintExists(t, store, constraint) {
			t.Errorf("%s is still in pg_constraint after %d, want it dropped with its table", constraint, dropRepoProjectsVersion)
		}
	}
}

// relationExists says whether to_regclass finds a relation, a table or an index, of name.
func relationExists(t *testing.T, store *Store, name string) bool {
	t.Helper()
	var exists bool
	if err := store.Pool.QueryRow(context.Background(), `select to_regclass($1) is not null`, name).Scan(&exists); err != nil {
		t.Fatalf("read to_regclass('%s'): %v", name, err)
	}
	return exists
}

// readText answers query's one text value.
func readText(t *testing.T, store *Store, query string) string {
	t.Helper()
	var value *string
	if err := store.Pool.QueryRow(context.Background(), query).Scan(&value); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	if value == nil {
		return "null"
	}
	return *value
}
