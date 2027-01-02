//go:build testhooks

package store

import (
	"slices"
	"strings"
	"testing"
)

const (
	dropMergedHeadRunsVersion = 20270102030100
	dropOldNameViewsVersion   = 20270102030300
	dropOldNameViewsFile      = "20270102030300_drop_task_text_and_report_answer_views.up.sql"
	stopAttemptKeysVersion    = 20270102030400
	stopAttemptKeysFile       = "20270102030400_stop_workflow_task_attempt_keys.up.sql"
	dropAttemptKeysVersion    = 20270102030500
	dropAttemptKeysFile       = "20270102030500_drop_workflow_task_attempt_keys.up.sql"
	emptyReportTextsVersion   = 20270102030600
)

func TestNoServerOwesTheIndexOfADroppedTable(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openMigratedTestStore(t, migrationBefore(t, dropMergedHeadRunsVersion))
	execFixture(t, ctx, db, "declare the two builds", `insert into index_build_declarations (version, schema, table_name, index_name, owed_since) values
		(20261227152200, 'public', 'ci_merged_head_runs', 'ci_merged_head_runs_pull_request', now()),
		(20261227152201, 'public', 'branch_commits', 'branch_commits_not_built', now()) on conflict do nothing`)
	owed := func() []string {
		t.Helper()
		declared, err := db.DeclaredIndexes(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, index := range declared {
			if index.Table == "ci_merged_head_runs" || index.Index == "branch_commits_not_built" {
				names = append(names, index.Index)
			}
		}
		return names
	}
	execFixture(t, ctx, db, "drop the index alone", `drop index ci_merged_head_runs_pull_request`)
	if got, want := owed(), []string{"ci_merged_head_runs_pull_request", "branch_commits_not_built"}; !slices.Equal(got, want) {
		t.Fatalf("control: with neither index built, the servers owe %v, want %v", got, want)
	}
	migrateThrough(t, db, dropMergedHeadRunsVersion)
	if got, want := owed(), []string{"branch_commits_not_built"}; !slices.Equal(got, want) {
		t.Errorf("once the table is gone, the servers owe %v, want %v", got, want)
	}
}

const seedTwoAttempts = `
	insert into workflow_task_slots (issue_key, task_key, task_id) values ('MOVE-1', 'build', 'build');
	insert into workflow_task_attempts (issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task) values
		('MOVE-1', '00000000-0000-4000-8000-0000000000b1', 'build', 'build', gen_random_uuid(), 'MOVE', 'plan', 1, '{}'),
		('MOVE-1', '00000000-0000-4000-8000-0000000000b2', 'build', 'build', gen_random_uuid(), 'MOVE', 'plan', 1, '{}');
	update workflow_task_attempt_keys_fill set done = true;`

func TestTheKeysOfTheAttemptsGoOnlyWhileTheyEqualTheAttempts(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openMigratedTestStore(t, migrationBefore(t, stopAttemptKeysVersion))
	execScript(t, ctx, db, "seed the issue", seedTaskTextStarts)
	execScript(t, ctx, db, "seed two attempts", seedTwoAttempts)
	stop := readMigrationText(t, stopAttemptKeysFile)
	for what, row := range map[string]struct {
		change string
		stops  bool
	}{
		"equal keys":                             {`select`, false},
		"another task":                           {`update workflow_task_attempt_keys set task_id = 'other' where id = '00000000-0000-4000-8000-0000000000b1'`, true},
		"another start":                          {`update workflow_task_attempt_keys set started_at = started_at + interval '1 microsecond' where id = '00000000-0000-4000-8000-0000000000b2'`, true},
		"an attempt without keys, fill done":     {`delete from workflow_task_attempt_keys where id = '00000000-0000-4000-8000-0000000000b1'`, true},
		"an attempt without keys, fill not done": {`update workflow_task_attempt_keys_fill set done = false; delete from workflow_task_attempt_keys where id = '00000000-0000-4000-8000-0000000000b1'`, false},
		"another task, fill not done":            {`update workflow_task_attempt_keys_fill set done = false; update workflow_task_attempt_keys set task_id = 'other' where id = '00000000-0000-4000-8000-0000000000b1'`, true},
	} {
		err := runScript(ctx, db, "begin;"+row.change+";"+stop+";rollback;")
		if row.stops && (err == nil || !strings.Contains(err.Error(), "workflow_task_attempt_keys differs")) || !row.stops && err != nil {
			t.Errorf("%s: the migration answered %v, want it to refuse: %t", what, err, row.stops)
		}
	}

	for _, step := range []struct {
		version            int
		added, moved, gone string
		want               string
	}{
		{stopAttemptKeysVersion, "b3", "b2", "b1", "b2 next, b3 plan"},
		{dropAttemptKeysVersion, "b4", "b3", "b2", "b3 next, b4 plan"},
	} {
		migrateThrough(t, db, step.version)
		const id = "00000000-0000-4000-8000-0000000000"
		execScript(t, ctx, db, "write an attempt in each way", `
			insert into workflow_task_attempts (issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task)
				values ('MOVE-1', '`+id+step.added+`', 'build', 'build', gen_random_uuid(), 'MOVE', 'plan', 1, '{}');
			update workflow_task_attempts set plan_id = 'next' where id = '`+id+step.moved+`';
			delete from workflow_task_attempts where id = '`+id+step.gone+`';`)
		if got := readOneText(t, db, `select string_agg(right(id::text, 2) || ' ' || plan_id, ', ' order by id) from workflow_task_attempts`); got != step.want {
			t.Errorf("after migration %d the attempts are %q, want %q", step.version, got, step.want)
		}
	}
}

func TestAReportGivesUpOnlyTheTextThatItsHandoffHolds(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openMigratedTestStore(t, migrationBefore(t, emptyReportTextsVersion))
	execScript(t, ctx, db, "seed the issue", seedTaskTextStarts)
	execScript(t, ctx, db, "seed a report for each place of its text", `
		insert into handoffs (id, issue_key, phase, version, body, author) values
			('00000000-0000-4000-8000-0000000000c1', 'MOVE-1', 'implement', 1, 'The text.', '{"kind":"user","id":"alice"}'),
			('00000000-0000-4000-8000-0000000000c2', 'MOVE-1', 'implement', 2, 'The text.', '{"kind":"user","id":"alice"}');
		insert into workflow_run_reports (issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks, state, after_receipt, handoff_id, historical_body) values
			('MOVE-1', '00000000-0000-4000-8000-000000000002', 1, 'same', 'pass', '', '{}', 'historical', null, '00000000-0000-4000-8000-0000000000c1', 'The text.'),
			('MOVE-1', '00000000-0000-4000-8000-000000000002', 1, 'other', 'pass', '', '{}', 'historical', '00000000-0000-4000-8000-0000000000a1', '00000000-0000-4000-8000-0000000000c2', 'Another text.'),
			('MOVE-1', '00000000-0000-4000-8000-000000000002', 1, 'alone', 'pass', '', '{}', 'historical', '00000000-0000-4000-8000-0000000000a2', null, 'The text.');`)
	const stored = `select string_agg(r.summary || ': ' || coalesce(r.historical_body, 'empty'), ', ' order by r.summary) from workflow_run_reports r where r.state = 'historical'`
	const read = `select string_agg(r.summary || ': ' || coalesce(h.body, r.historical_body, ''), ', ' order by r.summary)
		from workflow_run_reports r left join handoffs h on h.id = r.handoff_id where r.state = 'historical'`
	before := readOneText(t, db, read)
	migrateThrough(t, db, emptyReportTextsVersion)
	if got, want := readOneText(t, db, stored), "alone: The text., other: Another text., same: empty"; got != want {
		t.Errorf("the reports store %q, want %q", got, want)
	}
	if got := readOneText(t, db, read); got != before {
		t.Errorf("the reports read %q, want %q as before", got, before)
	}
}
