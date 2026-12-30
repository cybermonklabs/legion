package store

import (
	"testing"
)

const (
	legionFencesVersion       = 20261202165325
	legionFenceTriggerVersion = 20261208055908
)

// TestTheLegionFenceMigrationsTakeNoAccessExclusiveLockOnServerProcesses proves that applying the
// Legion fence's two migrations waits for no reader of server_processes, which Dispatch reads on
// every page, and takes no ACCESS EXCLUSIVE lock on it or on any other existing table
// (requireMigrationsTakeNoAccessExclusiveLock says how), a reader holding ACCESS SHARE on
// server_processes and projects beside each: 20261202165325 takes SHARE ROW EXCLUSIVE on projects
// alone, for the foreign key of legion_fences, and 20261208055908 SHARE ROW EXCLUSIVE on
// server_processes alone, for its trigger. Other migrations sort between the two, so each is held
// as a set of its own, on the store the migration before it left.
//
// Negative control: an `alter table public.server_processes add column zz int;` added to
// 20261202165325 asks ACCESS EXCLUSIVE on server_processes, which the reader holds, and the test
// fails naming server_processes and AccessExclusiveLock as soon as that request waits.
func TestTheLegionFenceMigrationsTakeNoAccessExclusiveLockOnServerProcesses(t *testing.T) {
	t.Parallel()
	readerHolds := []string{"server_processes", "projects"}
	requireMigrationsTakeNoAccessExclusiveLock(t, legionFencesVersion, []migrationLockSpec{
		{"20261202165325_legion_fences.up.sql", map[string][]string{"projects": {"ShareRowExclusiveLock"}}, []string{"projects"}},
	}, readerHolds)
	requireMigrationsTakeNoAccessExclusiveLock(t, legionFenceTriggerVersion, []migrationLockSpec{
		{"20261208055908_server_processes_legion_fence_trigger.up.sql", map[string][]string{"server_processes": {"ShareRowExclusiveLock"}}, []string{"server_processes"}},
	}, readerHolds)
}
