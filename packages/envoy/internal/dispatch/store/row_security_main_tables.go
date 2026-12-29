package store

import (
	"slices"
	"strings"
)

// repositoryEventRegistry is the registry that the stage of the copied events installs, before the stage of the issue
// lists and the workflow runs, 20261229080235, which has the stamps of the tables of issueListTables.
var repositoryEventRegistry RowSecurityList

var issueListTables = []string{"issues_never_appended", "workflow_run_launch_seals", "workflow_run_launches", "workflow_run_reports"}

var serverWorkTables = []string{"ci_head_evidence", "ci_lane_covers", "ci_receipt_debts", "merge_window_base_force_pushes"}

// leaveToIssueListStage keeps the tables of the issue lists and the workflow runs out of the registries of the stages
// below theirs, where their columns do not exist yet.
func leaveToIssueListStage(classes RowSecurityList) {
	for _, name := range issueListTables {
		table := classes[name]
		table.Unkeyed, table.Activated = true, false
		classes[name] = table
	}
}

// withIssueListKeys is l where the tables of issueListTables hold keys. The stamp of request_keys from the content stage reads
// those of workflow_run_reports before the stage of these tables has come, and one rendered without them would lose that source.
func (l RowSecurityList) withIssueListKeys() RowSecurityList {
	classes := cloneRowSecurityClasses(l)
	for _, name := range issueListTables {
		table := classes[name]
		table.Unkeyed, table.Activated = false, true
		classes[name] = table
	}
	return classes
}

// ofIssueListTable is whether object, a function or trigger under the name that drops it, is one of issueListTables' own.
func ofIssueListTable(object string) bool {
	return slices.ContainsFunc(issueListTables, func(name string) bool {
		return strings.HasPrefix(object, "function public."+name+"_row_security_") || strings.HasSuffix(object, " on public."+name)
	})
}

func configureMainTables(classes RowSecurityList) {
	for _, name := range slices.Concat(issueListTables, serverWorkTables) {
		table := classes[name]
		table.Unkeyed, table.Activated = false, true
		classes[name] = table
	}
}
