package store

import (
	"testing"

	"github.com/jackc/pgx/v5"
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
				requireIssuesSeen(t, database, "issue_folds", "key", folds)
				requireIssuesSeen(t, database, "issue_last_event", "key", appended)
				requireIssuesSeen(t, database, "issues_never_appended", "key", never)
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
					requireIssuesSeen(t, database, table, "issue_key", [2]string{"KEYCASE-1", "KEYCASE-2"})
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
				requireIssuesSeen(t, database, "workflow_run_launch_seals", "issue_key", [2]string{"KEYCASE-1", "KEYCASE-2"})
			},
		},
	}
}

func appendListedIssueEvents(t *testing.T, database *Store, keys ...string) {
	t.Helper()
	contentExec(t, database, `insert into events (issue_key, seq, type, actor, payload, notify)
		select key, 1, 'issue.updated', '{"kind":"user","id":"carol"}', '{}', false from unnest($1::text[]) key`, keys)
	contentExec(t, database, `update issues set last_seq = 1 where key = any($1::text[])`, keys)
}

// requireIssuesSeen reads table as a person of SEEDA and as a person of SEEDB, and wants the issues of that project alone.
func requireIssuesSeen(t *testing.T, database *Store, table, column string, want [2]string) {
	t.Helper()
	for index, project := range []string{"SEEDA", "SEEDB"} {
		var seen string
		if err := contentIssueRequest(t.Context(), database, project, func(tx pgx.Tx) error {
			return tx.QueryRow(t.Context(), "select coalesce(string_agg("+column+", ',' order by "+column+"), '') from public."+table).Scan(&seen)
		}); err != nil || seen != want[index] {
			t.Errorf("a person of %s sees the issues %q in %s (%v), want %q", project, seen, table, err, want[index])
		}
	}
}

func TestIssueListAndRunRowsShowNoHiddenIssue(t *testing.T) {
	t.Parallel()
	requireContentPolicyRows(t, openTestStore(t), map[string]bool{
		"issue_folds": true, "issue_last_event": true, "issues_never_appended": true,
		"workflow_run_launches": true, "workflow_run_launch_seals": true, "workflow_run_reports": true,
	})
}
