package store

import (
	"testing"
	"time"
)

const (
	// beforeLaunchConfirmedAtVersion is a migration before the one that adds confirmed_at.
	beforeLaunchConfirmedAtVersion = 20270101231000
	launchConfirmedAtVersion       = 20270102020242
)

// A launch confirmed before 20270102020242 keeps a null time. A launch that the release before
// confirms names no confirmed_at, and takes the time of its insert from the column's default, so
// during a rolling release it does not count before the launches that the new release confirmed
// earlier (workflowstore branchPullPlaces).
func TestALaunchThatNamesNoConfirmationTimeTakesTheTimeOfItsInsert(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openMigratedTestStore(t, beforeLaunchConfirmedAtVersion)
	// Each launch is of its own attempt, whose id names its task, as a confirmation writes it.
	launch := func(what, run string) {
		execFixture(t, ctx, db, what, `
			insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id)
			values ('LCA-1', $1::uuid, 1, $1::uuid::text, 'task', 0, 1, $2, gen_random_uuid())`, run, "ses_"+run)
	}
	execFixture(t, ctx, db, "file the issue", `
		insert into projects (key, name, default_assignee) values ('LCA', 'Launch times', 'alice@example.com');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('LCA-1', 'LCA', 1, 'Launch times', '{"kind":"user","id":"alice"}', 'L1');`)
	const before, after = "00000000-0000-4000-8000-00000000c0a1", "00000000-0000-4000-8000-00000000c0a2"
	launch("confirm a launch before the column", before)
	if err := db.MigrateThrough(ctx, launchConfirmedAtVersion); err != nil {
		t.Fatalf("migrate through %d: %v", launchConfirmedAtVersion, err)
	}
	launch("confirm a launch as the release before does", after)
	for run, timed := range map[string]bool{before: false, after: true} {
		var at *time.Time
		if err := db.Pool.QueryRow(ctx, `select confirmed_at from workflow_run_launches where issue_key = 'LCA-1' and run_id = $1::uuid`,
			run).Scan(&at); err != nil {
			t.Fatalf("read the confirmed_at of launch %s: %v", run, err)
		}
		if (at != nil) != timed {
			t.Errorf("launch %s has confirmed_at %v, want a time: %v", run, at, timed)
		}
	}
}
