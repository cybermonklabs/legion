package store

import (
	"testing"
)

func init() {
	registerRowSecurityKeyCases("relationships", issueListAndRunKeyCases)
}

const issueRowsStay = "No request changes an issue's project, so a row below an issue keeps the project it was written with."

func issueListAndRunKeyCases(*testing.T, *Store) []rowSecurityKeyCase {
	return []rowSecurityKeyCase{
		{
			Name:              "issue-lists",
			Tables:            []string{"issue_folds", "issue_last_event", "issues_never_appended"},
			MoveNotApplicable: issueRowsStay,
			Seed: func(t *testing.T, database *Store) {
				seedContentProjects(t, database)
				contentExec(t, database, `insert into issues (key, project_key, number, title, rank, created_by) values
					('KEYCASE-3', 'SEEDA', 3, 'read by its event', '00000000000000000003', '{"kind":"user","id":"carol"}'),
					('KEYCASE-4', 'SEEDB', 4, 'read by its event', '00000000000000000004', '{"kind":"user","id":"dave"}')`)
				appendListedIssueEvents(t, database, "KEYCASE-3", "KEYCASE-4")
			},
			WriteOld: func(t *testing.T, database *Store) {
				contentExec(t, database, `update issues set title = title || ' renamed'`)
				appendListedIssueEvents(t, database, "KEYCASE-1", "KEYCASE-2")
				contentExec(t, database, `insert into issues (key, project_key, number, title, rank, created_by) values
					('KEYCASE-5', 'SEEDA', 5, 'never appended', '00000000000000000005', '{"kind":"user","id":"carol"}'),
					('KEYCASE-6', 'SEEDB', 6, 'never appended', '00000000000000000006', '{"kind":"user","id":"dave"}')`)
			},
			Verify: func(t *testing.T, database *Store, phase string) {
				folds, appended, never := [2]string{"KEYCASE-1,KEYCASE-3", "KEYCASE-2,KEYCASE-4"}, [2]string{"KEYCASE-3", "KEYCASE-4"}, [2]string{"KEYCASE-1", "KEYCASE-2"}
				if phase == "old-write" {
					folds, appended, never = [2]string{"KEYCASE-1,KEYCASE-3,KEYCASE-5", "KEYCASE-2,KEYCASE-4,KEYCASE-6"}, folds, [2]string{"KEYCASE-5", "KEYCASE-6"}
				}
				requireIssuesKeyed(t, database, "issue_folds", "key", folds)
				requireIssuesKeyed(t, database, "issue_last_event", "key", appended)
				requireIssuesKeyed(t, database, "issues_never_appended", "key", never)
			},
		},
		{
			Name:              "workflow-run-launches-and-reports",
			Tables:            []string{"workflow_run_launches", "workflow_run_reports"},
			MoveNotApplicable: issueRowsStay,
			Seed: func(t *testing.T, database *Store) {
				seedContentProjects(t, database)
				contentExec(t, database, `insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id)
					select key, md5(key)::uuid, 1, 'task', 'implementer', 0, 1, 'worker', md5('binding ' || key)::uuid from issues`)
				contentExec(t, database, `insert into workflow_run_reports (issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks)
					select issue_key, run_id, launch, 'done', 'pass', repeat('a', 40), '{}' from workflow_run_launches`)
			},
			WriteOld: func(t *testing.T, database *Store) {
				contentExec(t, database, `update workflow_run_launches set retired = true`)
				contentExec(t, database, `update workflow_run_reports set state = 'returned', reason = 'a later run replaced it'`)
			},
			Verify: func(t *testing.T, database *Store, _ string) {
				for _, table := range []string{"workflow_run_launches", "workflow_run_reports"} {
					requireIssuesKeyed(t, database, table, "issue_key", [2]string{"KEYCASE-1", "KEYCASE-2"})
				}
			},
		},
		{
			Name:                  "workflow-run-seals",
			Tables:                []string{"workflow_run_launch_seals"},
			MoveNotApplicable:     issueRowsStay,
			WriteOldNotApplicable: "workflowstore.SealRunLaunch inserts a seal with ON CONFLICT DO NOTHING; no writer updates a stored seal.",
			Seed: func(t *testing.T, database *Store) {
				seedContentProjects(t, database)
				contentExec(t, database, `insert into workflow_run_launch_seals (issue_key, run_id, launch) select key, md5(key)::uuid, 1 from issues`)
			},
			Verify: func(t *testing.T, database *Store, _ string) {
				requireIssuesKeyed(t, database, "workflow_run_launch_seals", "issue_key", [2]string{"KEYCASE-1", "KEYCASE-2"})
			},
		},
		workflowStepKeyCase(),
	}
}

func appendListedIssueEvents(t *testing.T, database *Store, keys ...string) {
	t.Helper()
	contentExec(t, database, `insert into events (issue_key, seq, type, actor, payload, notify)
		select key, 1, 'issue.updated', '{"kind":"user","id":"carol"}', '{}', false from unnest($1::text[]) key`, keys)
	contentExec(t, database, `update issues set last_seq = 1 where key = any($1::text[])`, keys)
}

func requireIssuesKeyed(t *testing.T, database *Store, table, column string, want [2]string) {
	t.Helper()
	for index, project := range []string{"SEEDA", "SEEDB"} {
		var keyed string
		if err := database.Pool.QueryRow(t.Context(), "select coalesce(string_agg("+column+", ',' order by "+column+"), '') from public."+table+
			" where "+RowSecurityClasses[table].KeyColumn()+" = $1", project).Scan(&keyed); err != nil || keyed != want[index] {
			t.Errorf("the rows of %s with the key %s are of the issues %q (%v), want %q", table, project, keyed, err, want[index])
		}
	}
}

const (
	makeStep = `insert into workflow_nodes (kind, id, supertag, visibility, state, made_at, made_by, attributes, source_event)
		values ('step', $1, 'step', 'project', 'live', now(), '{"kind":"user","id":"carol"}',
			jsonb_build_object('task', $2::text, 'generation', 1, 'started_at', '2026-12-29T01:00:00Z'), 0)`
	placeStep = `insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		values ('step', $1, 'part_of', 'issue', $2, now(), '{"kind":"user","id":"carol"}', 0)`
	takeStepAway = `update workflow_tuples set asserted = false where from_kind = 'step' and from_id = $1 and kind = 'part_of' and asserted`
)

func storeStep(t *testing.T, database *Store, id, task, issue string) {
	t.Helper()
	contentExec(t, database, makeStep, id, task)
	contentExec(t, database, placeStep, id, issue)
}

func workflowStepKeyCase() rowSecurityKeyCase {
	return rowSecurityKeyCase{
		Name:   "workflow-steps",
		Tables: []string{"workflow_step_order"},
		Seed: func(t *testing.T, database *Store) {
			seedContentProjects(t, database)
			storeStep(t, database, "keycase-a", "a", "KEYCASE-1")
			storeStep(t, database, "keycase-b", "b", "KEYCASE-2")
		},
		Move: func(t *testing.T, database *Store) {
			contentExec(t, database, takeStepAway, "keycase-a")
			contentExec(t, database, placeStep, "keycase-a", "KEYCASE-2")
		},
		WriteOld: func(t *testing.T, database *Store) {
			contentExec(t, database, `update workflow_nodes set attributes = attributes || '{"started_at":"2026-12-29T00:00:00Z"}' where kind = 'step'`)
			storeStep(t, database, "keycase-a-again", "a", "KEYCASE-1")
			storeStep(t, database, "keycase-b-again", "b", "KEYCASE-2")
		},
		Verify: func(t *testing.T, database *Store, phase string) {
			issues := [2]string{"KEYCASE-1", "KEYCASE-2"}
			switch phase {
			case "moved":
				issues = [2]string{"", "KEYCASE-2,KEYCASE-2"}
			case "old-write":
				issues = [2]string{"KEYCASE-1,KEYCASE-1", "KEYCASE-2,KEYCASE-2"}
			}
			requireIssuesKeyed(t, database, "workflow_step_order", "issue", issues)
		},
	}
}
