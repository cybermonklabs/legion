package store

var relationshipRelations = []string{
	"ask_block_refs", "backlink_count_epochs", "backlink_counts", "backlink_marks", "backlink_pending", "block_refs",
	"branch_commits", "ci_check_map_heads", "ci_check_maps", "ci_check_runs", "ci_check_suites", "ci_commit_statuses",
	"ci_merged_head_runs", "ci_receipt_uncovered", "ci_repair_needs", "ci_workflow_jobs", "ci_workflow_runs",
	"comment_block_refs", "commit_holds", "commit_pull_reads", "delivery_changes", "delivery_changes_pending",
	"delivery_pull_requests", "delivery_run_jobs", "delivery_run_warnings", "delivery_runs", "delivery_session_group_members",
	"delivery_session_groups", "delivery_settings", "deploys", "graph_edges", "graph_nodes", "graph_tuples", "issue_resolved",
	"merge_bot_build_journal", "merge_bot_first_readiness", "merge_bot_groups", "merge_bot_judgements", "merge_bot_marks", "merge_bot_merges", "merge_bot_outcome_claims",
	"merge_bot_outcomes", "merge_bot_pull_request_claims", "merge_bot_queue_reads", "merge_bot_run_causes",
	"merge_bot_staging_cancels", "merge_bot_staging_claims", "merge_bot_staging_left", "merge_bot_staging_prefixes",
	"merge_bot_staging_pushes", "merge_bot_stagings", "merge_bot_target_report_chunks", "merge_bot_tells", "merge_bot_tree_checks", "merge_bot_tree_claims",
	"merge_window_code_owners", "merge_window_current_file_lists", "merge_window_events", "merge_window_label_writes",
	"merge_window_merge_groups", "merge_window_passes", "merge_window_queues", "merge_window_repositories",
	"merge_window_stack_lending", "message_block_refs", "priority_members", "priority_nodes", "priority_tuples",
	"pull_request_deploys", "pull_request_event_window_checks", "pull_request_former_heads",
	"pull_request_heads", "pull_request_link_reads", "pull_request_reviews",
	"pull_request_serving_window_checks", "pull_request_texts", "pull_request_window_check_first_reads",
	"pull_request_window_checks", "pull_request_window_facts",
	"pull_request_window_files", "refs", "repo_projects", "workflow_nodes", "workflow_tuples",
}

const policyLater = "their rows store whose they are, and no policy asks for it yet"

// policyLaterRelations are the tables that policyLater keeps open. The migration that gives one its policy takes its line out.
var policyLaterRelations = []string{
	"ask_block_refs",
	"block_refs",
	"branch_commits",
	"ci_check_map_heads",
	"ci_check_maps",
	"ci_check_runs",
	"ci_check_suites",
	"ci_commit_statuses",
	"ci_merged_head_runs",
	"ci_workflow_jobs",
	"ci_workflow_runs",
	"comment_block_refs",
	"commit_holds",
	"commit_pull_reads",
	"delivery_changes",
	"delivery_pull_requests",
	"delivery_run_jobs",
	"delivery_run_warnings",
	"delivery_runs",
	"deploys",
	"issue_resolved",
	"merge_bot_merges",
	"merge_bot_outcomes",
	"merge_bot_pull_request_claims",
	"merge_bot_run_causes",
	"merge_bot_staging_cancels",
	"merge_bot_staging_left",
	"merge_bot_staging_pushes",
	"merge_bot_stagings",
	"merge_bot_tells",
	"merge_bot_tree_checks",
	"merge_window_code_owners",
	"merge_window_events",
	"merge_window_label_writes",
	"merge_window_merge_groups",
	"merge_window_repositories",
	"priority_nodes",
	"priority_tuples",
	"pull_request_event_window_checks",
	"pull_request_former_heads",
	"pull_request_link_reads",
	"pull_request_reviews",
	"pull_request_window_check_first_reads",
	"pull_request_window_checks",
	"pull_request_window_facts",
	"pull_request_window_files",
	"refs",
	"repo_projects",
	"workflow_nodes",
	"workflow_tuples",
}

func init() {
	for _, name := range relationshipRelations {
		if table, found := RowSecurityClasses[name]; found {
			table.Surface = "relationships"
			RowSecurityClasses[name] = table
		}
	}
	for _, name := range policyLaterRelations {
		table := RowSecurityClasses[name]
		table.ClosedLater = policyLater
		RowSecurityClasses[name] = table
	}
}
