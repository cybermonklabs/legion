package store

import (
	"slices"
	"strings"
)

var repositoryEventRegistry RowSecurityList

var issueListTables = []string{"issues_never_appended", "workflow_run_launch_seals", "workflow_run_launches", "workflow_run_reports"}

var serverWorkTables = []string{"ci_head_evidence", "ci_lane_covers", "ci_receipt_debts", "merge_window_base_force_pushes"}

// issueCopies repeat the project of an issue beside what a list of issues reads. Their columns are older than every stage,
// and the last stage has their stamps.
var issueCopies = []string{"issue_folds", "issue_last_event"}

// runReadProjects are the projects that the refusal of a run names, where its repository is the default of several. The
// words of other refusals can quote what a run's author wrote, so only the whole start of this sentence counts.
const runReadProjects = `string_to_array(substring(t.reason from '^[^ ]+, the repository GitHub names run [0-9]+ by, is the default repository of the projects ([^:]+):'), ', ')`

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
	reads := classes["spec_check_run_reads"]
	reads.NamedProjects = runReadProjects
	classes["spec_check_run_reads"] = reads
	for _, name := range issueCopies {
		table := classes[name]
		table.Placed, table.Parents = "", from{issueOf("key")}
		classes[name] = table
	}
	for _, name := range slices.Concat(issueListTables, serverWorkTables) {
		table := classes[name]
		table.Unkeyed, table.Activated = false, true
		classes[name] = table
	}
}
