//go:build testhooks

package store

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

// TestATasksStatusEventsAreReadByTheRuleOfTheirEvents reads workflow_task_issue_lifecycle as a request. The control gives
// the view its owner's rights, with which the outsider reads the status changes of a hidden issue.
func TestATasksStatusEventsAreReadByTheRuleOfTheirEvents(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	seedContentProjects(t, database)
	changeRow(t, database, `insert into events (issue_key, seq, type, actor, payload, notify)
		select key, 1, 'issue.updated', '{"kind":"user","id":"carol"}', '{"changed":["status"],"status":"backlog"}', false from issues`)
	changeRow(t, database, `update projects set visibility = 'private', owner = 'carol' where key = 'SEEDB'`)
	require := func(when string, sees, want []string) {
		t.Helper()
		readAsTextSearcher(t, database, Viewer{Person: "dave", Sees: sees, Open: true}, func(tx pgx.Tx) {
			if got := readNames(t, tx, `select issue_key from workflow_task_issue_lifecycle where stops_work`); !slices.Equal(got, want) {
				t.Errorf("%s reads the status changes of %q, want %q", when, got, want)
			}
		})
	}
	require("a member of the private project", []string{"SEEDA", "SEEDB"}, []string{"KEYCASE-1", "KEYCASE-2"})
	require("a full member outside", []string{"SEEDA"}, []string{"KEYCASE-1"})
	changeRow(t, database, `alter view public.workflow_task_issue_lifecycle set (security_invoker = off)`)
	require("control: a full member outside, through a view with its owner's rights,", []string{"SEEDA"}, []string{"KEYCASE-1", "KEYCASE-2"})
}
