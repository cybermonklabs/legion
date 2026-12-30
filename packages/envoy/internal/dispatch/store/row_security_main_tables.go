package store

import (
	"slices"
	"strings"
)

var repositoryEventRegistry RowSecurityList

var issueListTables = []string{"issues_never_appended", "workflow_run_launch_seals", "workflow_run_launches", "workflow_run_reports"}

var serverWorkTables = []string{"ci_head_evidence", "ci_lane_covers", "ci_receipt_debts", "merge_window_base_force_pushes"}

func leaveToIssueListStage(classes RowSecurityList) {
	for _, name := range issueListTables {
		table := classes[name]
		table.Unkeyed, table.Activated = true, false
		classes[name] = table
	}
}

func (l RowSecurityList) withIssueListKeys() RowSecurityList {
	classes := cloneRowSecurityClasses(l)
	for _, name := range issueListTables {
		table := classes[name]
		table.Unkeyed, table.Activated = false, true
		classes[name] = table
	}
	return classes
}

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
