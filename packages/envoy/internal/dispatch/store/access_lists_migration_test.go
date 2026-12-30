package store

import "testing"

const accessListsTableVersion = 20261230095000

var accessListsMigrationFiles = []migrationLockSpec{
	{"20261230095000_access_lists.up.sql", map[string][]string{}, []string{"access_lists", "access_list_changes"}},
	{"20261230095001_project_access_access_list_changes.up.sql", map[string][]string{"project_access": {"ShareRowExclusiveLock"}}, []string{"project_access"}},
	{"20261230095002_access_groups_access_list_changes.up.sql", map[string][]string{"access_groups": {"ShareRowExclusiveLock"}}, []string{"access_groups"}},
	{"20261230095003_access_group_members_access_list_changes.up.sql", map[string][]string{"access_group_members": {"ShareRowExclusiveLock"}}, []string{"access_group_members"}},
	{"20261230095004_projects_access_list_changes.up.sql", map[string][]string{"projects": {"ShareRowExclusiveLock"}}, []string{"projects"}},
}

func TestTheAccessListsMigrationsLockOneTableEach(t *testing.T) {
	t.Parallel()
	requireMigrationsTakeNoAccessExclusiveLock(t, accessListsTableVersion, accessListsMigrationFiles,
		[]string{"project_access", "access_groups", "access_group_members", "projects"})
}
