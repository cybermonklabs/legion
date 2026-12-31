package store

import "testing"

const accessListsTableVersion = 20261231010300

var accessListsMigrationFiles = []migrationLockSpec{
	{"20261231010300_access_lists.up.sql", map[string][]string{}, nil},
	{"20261231010301_project_access_access_list_changes.up.sql", map[string][]string{"project_access": {"ShareRowExclusiveLock"}}, []string{"project_access"}},
	{"20261231010302_access_groups_access_list_changes.up.sql", map[string][]string{"access_groups": {"ShareRowExclusiveLock"}}, []string{"access_groups"}},
	{"20261231010303_access_group_members_access_list_changes.up.sql", map[string][]string{"access_group_members": {"ShareRowExclusiveLock"}}, []string{"access_group_members"}},
	{"20261231010304_projects_access_list_changes.up.sql", map[string][]string{"projects": {"ShareRowExclusiveLock"}}, []string{"projects"}},
}

func TestTheAccessListsMigrationsLockOneTableEach(t *testing.T) {
	t.Parallel()
	requireMigrationsTakeNoAccessExclusiveLock(t, accessListsTableVersion, accessListsMigrationFiles,
		[]string{"project_access", "access_groups", "access_group_members", "projects"})
}
