package store

import "testing"

// The two migrations of the kept version count, in the order a runner applies them: the table
// with the function of its triggers, then the triggers on artifact_versions.
const (
	versionCountTableVersion    = 20261203071000
	versionCountTriggersVersion = 20261203071001
)

// versionCountMigrationFiles are the two migrations of the kept version count, in the order a
// runner applies them: the table's migration takes SHARE ROW EXCLUSIVE on artifacts for its
// foreign key, and the triggers' SHARE ROW EXCLUSIVE on artifact_versions.
var versionCountMigrationFiles = []migrationLockSpec{
	{"20261203071000_artifact_version_counts.up.sql", map[string][]string{"artifacts": {"ShareRowExclusiveLock"}},
		"set and create table and create function", []string{"artifacts"}},
	{"20261203071001_artifact_versions_version_count_triggers.up.sql", map[string][]string{"artifact_versions": {"ShareRowExclusiveLock"}},
		"set and create trigger", []string{"artifact_versions"}},
}

// TestTheVersionCountMigrationsLockOneTableEach proves that each of the two migrations of the
// kept version count locks one existing table above ACCESS SHARE, and waits for no reader that
// holds both artifacts and artifact_versions, as every page's read of a document does: by reading
// pg_locks while such a reader holds the two tables, and by pgmigrate's own census under a 1-byte
// table limit (requireMigrationsTakeNoAccessExclusiveLock says how). It holds the modes above
// ACCESS SHARE on each existing table to the migration's exact set: SHARE ROW EXCLUSIVE on
// artifacts for 20261203071000, whose foreign key takes it, and SHARE ROW EXCLUSIVE on
// artifact_versions for 20261203071001, whose `create trigger` takes it.
//
// Negative control: an `alter table artifacts add column zz int;` added to 20261203071000 asks
// ACCESS EXCLUSIVE on artifacts, which the reader holds, and the test fails as soon as that
// request waits, printing "20261203071000_artifact_version_counts.up.sql waits for
// AccessExclusiveLock on relation artifacts, which it was not granted while the reader held
// ACCESS SHARE on [artifacts artifact_versions]", "20261203071000_artifact_version_counts.up.sql
// takes AccessExclusiveLock on artifacts, an existing table that long reads hold" and
// "20261203071000_artifact_version_counts.up.sql locked existing table artifacts with
// [AccessExclusiveLock ShareRowExclusiveLock], want [ShareRowExclusiveLock]".
func TestTheVersionCountMigrationsLockOneTableEach(t *testing.T) {
	t.Parallel()
	requireMigrationsTakeNoAccessExclusiveLock(t, versionCountTableVersion, versionCountTriggersVersion,
		versionCountMigrationFiles, []string{"artifacts", "artifact_versions"})
}

// TestTheVersionCountMigrationsApplyBesideWritesInBothLockOrders proves that the two migrations
// of the kept version count apply beside two writes that lock artifact_versions and artifacts in
// opposite orders, that neither write ever waits on a session that waits on it, and that no
// migration of the set locks both tables, as
// TestThePriorityMembersMigrationsApplyBesideWritesInBothLockOrders proves of priority_members'
// (requireMigrationsApplyBesideWritesInBothLockOrders says how). The two writes:
//
//   - a version write, which inserts a version of an existing document and then writes the
//     document's row, as the version's event append does (`update artifacts … where
//     artifacts.id = $2`, events/broker.go);
//   - a document write, which inserts a document and then its first version, as a new document
//     does (docs/new_document.go) and an issue's spec does (api/issue_create.go).
//
// The documents are of two issues, so the two writes share no row of a table their triggers
// write per issue.
//
// 20261203071000 takes SHARE ROW EXCLUSIVE on artifacts and 20261203071001 SHARE ROW EXCLUSIVE on
// artifact_versions, each in a migration of its own, so neither holds one of the two tables while
// it waits for the other: once the document write commits, 20261203071000 applies, and
// 20261203071001 waits only for the writers of artifact_versions.
//
// Negative control: one migration that creates the triggers on both tables, 20261203071001's two
// `create trigger` statements moved into 20261203071000, 20261203071001 removed with its census,
// and its entry removed from versionCountMigrationFiles. The two-table check fails it on every
// machine, since it reads the migration's statements and no timing, printing
// "20261203071000_artifact_version_counts.up.sql locks [artifact_versions artifacts]: a migration
// that holds the lock of one of artifacts and artifact_versions while it waits for the other
// waits on a writer that waits on it". The cycle read fails it only when the cycle forms before
// the migration's 500 ms lock_timeout ends its first attempt: the version write's update of its
// document waits behind the SHARE ROW EXCLUSIVE the migration holds on artifacts, and the
// migration waits behind the version write for SHARE ROW EXCLUSIVE on artifact_versions. The run
// that checked this control read the cycle too, printing "the version write (backend 35447) waits
// on backend 35449, which waits on it: a wait cycle between a write and a migration" (that run's
// backends), and the migration gave up its first attempt and applied on its second.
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
