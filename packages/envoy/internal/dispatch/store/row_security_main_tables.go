package store

import "slices"

// repositoryEventRegistry is the registry that the stage of the copied events installs, before the stage of the issue
// lists and the workflow runs, 20261227153100, which has the stamps of the tables of issueListTables.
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

func configureMainTables(classes RowSecurityList) {
	reads := classes["spec_check_run_reads"]
	reads.NamedProjects = runReadProjects
	classes["spec_check_run_reads"] = reads
	for _, name := range slices.Concat(issueListTables, serverWorkTables) {
		table := classes[name]
		table.Unkeyed, table.Activated = false, true
		classes[name] = table
	}
}

