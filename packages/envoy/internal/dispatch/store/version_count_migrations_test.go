package store

import "testing"

const (
	versionCountTableVersion    = 20261203071000
	versionCountTriggersVersion = 20261203071001
)

var versionCountMigrationFiles = []migrationLockSpec{
	{"20261203071000_artifact_version_counts.up.sql", map[string][]string{"artifacts": {"ShareRowExclusiveLock"}}, []string{"artifacts"}},
	{"20261203071001_artifact_versions_version_count_triggers.up.sql", map[string][]string{"artifact_versions": {"ShareRowExclusiveLock"}}, []string{"artifact_versions"}},
}

func TestTheVersionCountMigrationsLockOneTableEach(t *testing.T) {
	t.Parallel()
	requireMigrationsTakeNoAccessExclusiveLock(t, versionCountTableVersion,
		versionCountMigrationFiles, []string{"artifacts", "artifact_versions"})
}

func TestTheVersionCountMigrationsApplyBesideWritesInBothLockOrders(t *testing.T) {
	t.Parallel()
	const (
		existingDocument = "7c0b8d2e-0001-4c6a-9a51-000000000001"
		newDocument      = "7c0b8d2e-0002-4c6a-9a51-000000000002"
		insertVersion    = `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1::uuid, 1, '# Lock order', '[]'::jsonb)`
	)
	requireMigrationsApplyBesideWritesInBothLockOrders(t, migrationLockOrder{
		projection: "artifact_version_counts",
		first:      versionCountTableVersion,
		last:       versionCountTriggersVersion,
		count:      len(versionCountMigrationFiles),
		tables:     [2]string{"artifacts", "artifact_versions"},
		setup: []lockOrderStatement{
			{"the project", `insert into projects (key, name, default_assignee) values ('VCLO', 'Lock order', 'alice@d.example')`, nil},
			{"the issues", `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('VCLO-1', 'VCLO', 1, 'Versions', '{"kind":"user","id":"alice"}', '00000001'),
		       ('VCLO-2', 'VCLO', 2, 'Documents', '{"kind":"user","id":"alice"}', '00000002')`, nil},
			{"the existing document", `
		insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ($1::uuid, 'VCLO-1', 'VCLO', 'existing-md', 'existing.md', 'doc', false, '{"kind":"user","id":"alice"}')`,
				[]any{existingDocument}},
		},
		held: lockOrderWrite{name: "version write",
			first:     lockOrderStatement{"version", insertVersion, []any{existingDocument}},
			second:    lockOrderStatement{"document row", `update artifacts set last_seq = last_seq + 1 where id = $1::uuid`, []any{existingDocument}},
			committed: `select exists (select from artifact_versions where artifact_id = '` + existingDocument + `'::uuid)`},
		other: lockOrderWrite{name: "document write",
			first: lockOrderStatement{"document", `
		insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ($1::uuid, 'VCLO-2', 'VCLO', 'new-md', 'new.md', 'doc', false, '{"kind":"user","id":"alice"}')`,
				[]any{newDocument}},
			second: lockOrderStatement{"first version", insertVersion, []any{newDocument}},
			committed: `select exists (select from artifacts where id = '` + newDocument + `'::uuid)` +
				` and exists (select from artifact_versions where artifact_id = '` + newDocument + `'::uuid)`},
	})
}
