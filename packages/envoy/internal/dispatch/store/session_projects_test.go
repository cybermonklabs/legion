package store

import (
	"context"
	"testing"
)

// TestADeletedProjectTakesItsSessionRowsWithIt: session_projects names its project by key with no
// foreign key (so a session's write takes no lock on projects), and a project's delete sweeps the
// rows that name it instead, leaving every other project's rows as they were.
func TestADeletedProjectTakesItsSessionRowsWithIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	if _, err := store.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ('GONE', 'Gone', 'carol@example.com'), ('KEPT', 'Kept', 'carol@example.com')
	`); err != nil {
		t.Fatalf("seed projects: %v", err)
	}
	if _, err := store.Pool.Exec(ctx, `
		insert into session_projects (session_id, project_key) values ('ses_a', 'GONE'), ('ses_a', 'KEPT'), ('ses_b', 'GONE')
	`); err != nil {
		t.Fatalf("seed session_projects: %v", err)
	}
	if _, err := store.Pool.Exec(ctx, `delete from projects where key = 'GONE'`); err != nil {
		t.Fatalf("delete GONE: %v", err)
	}
	var gone, kept int
	if err := store.Pool.QueryRow(ctx, `
		select count(*) filter (where project_key = 'GONE'), count(*) filter (where project_key = 'KEPT') from session_projects
	`).Scan(&gone, &kept); err != nil {
		t.Fatalf("count session_projects: %v", err)
	}
	if gone != 0 || kept != 1 {
		t.Fatalf("after GONE's delete, session_projects holds %d rows of GONE and %d of KEPT, want 0 and 1", gone, kept)
	}
}

// sessionProjectsSessionCIndexVersion is 20261216121238_session_projects_session_c, the concurrent
// build of the index of each pair's session in byte order that the held session check for an open
// viewer reads.
const sessionProjectsSessionCIndexVersion = 20261216121238

// TestTheSessionCIndexBuildHoldsOffNoWriteOfSessionProjects holds the build of
// session_projects_session_c to what requireTheConcurrentBuildHoldsOffNoWrite holds of a concurrent
// build: it waits behind an open write of session_projects, as the events trigger's insert of a
// pair holds one to its event's commit, holding SHARE UPDATE EXCLUSIVE and nothing above it; a write
// of a pair beside it commits while it waits; and once the open write commits the index is valid
// and ready.
//
// Negative control: the same statement without `concurrently` and without the marker asks SHARE on
// session_projects behind the open write, and the test fails naming ShareLock (granted false).
func TestTheSessionCIndexBuildHoldsOffNoWriteOfSessionProjects(t *testing.T) {
	t.Parallel()
	requireTheConcurrentBuildHoldsOffNoWrite(t, concurrentBuild{
		version: sessionProjectsSessionCIndexVersion, index: "session_projects_session_c", table: "session_projects",
		seed: []string{
			`insert into projects (key, name, default_assignee) values ('SPSC', 'Session C index build', 'alice@d.example')`,
			`insert into session_projects (session_id, project_key) values ('ses_seeded', 'SPSC')`,
		},
		older:  []string{`insert into session_projects (session_id, project_key) values ('ses_older', 'SPSC')`},
		beside: `insert into session_projects (session_id, project_key) values ('ses_beside', 'SPSC')`,
	})
}
