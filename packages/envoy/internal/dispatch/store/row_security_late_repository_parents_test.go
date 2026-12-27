package store

// judgedRepositoryEdges judges the edges of the rows about a GitHub repository as judgedEdges does those of the content.
var judgedRepositoryEdges = []judgedEdge{
	{
		children: []string{
			"branch_commits", "ci_check_map_heads", "ci_check_maps", "ci_check_runs", "ci_check_suites", "ci_commit_statuses",
			"ci_merged_head_runs", "ci_workflow_jobs", "ci_workflow_runs", "commit_holds", "commit_pull_reads", "delivery_changes",
			"delivery_runs", "deploys", "events", "merge_bot_groups", "merge_bot_merges", "merge_bot_outcomes",
			"merge_bot_pull_request_claims", "merge_bot_queue_reads", "merge_bot_run_causes", "merge_bot_staging_cancels",
			"merge_bot_staging_left", "merge_bot_staging_pushes", "merge_bot_stagings", "merge_bot_tells", "merge_bot_tree_checks",
			"merge_window_events", "merge_window_label_writes", "merge_window_merge_groups", "merge_window_stack_lending",
			"pull_request_attribution_moves", "pull_request_event_window_checks", "pull_request_former_heads", "pull_request_link_reads",
			"pull_request_reads_owed", "pull_request_reviews", "pull_request_window_checks", "pull_request_window_facts",
			"pull_request_window_files",
		},
		parents: []string{"delivery_pull_requests", "pull_request_heads"},
		why:     "the insert of a head or a delivery row owes a settlement of its claims, and that update gives it its first whole keys and passes them on",
	},
	{
		children: []string{"pull_request_item_heads"},
		parents:  []string{"pull_request_items"},
		why:      "the function that keeps the items stores an item before its heads",
	},
	{
		children: []string{"delivery_pull_requests", "pull_request_heads", "pull_request_items"},
		parents:  []string{"issues"},
		on:       "t.item_claim_issue_keys",
		why:      "a claim names an issue that exists, and the insert of an issue settles the claims of each pull request that names it again",
	},
	{
		children: []string{"merge_bot_staging_left", "merge_window_stack_lending", "pull_request_attribution_moves"},
		parents:  []string{"issues"},
		why:      "the merge window and the attribution name only an issue that they have read",
	},
	{
		children: []string{"delivery_changes"},
		parents:  []string{"delivery_runs", "issues", "projects"},
		why:      "a trigger logs the change after the run or the issue that the change names",
	},
	{
		children: []string{"delivery_run_warnings"},
		parents:  []string{"delivery_runs"},
		why:      "the reconciliation warns of a run that it has read",
	},
	{
		children: []string{"outbox_role_undelivered_notes", "priority_members"},
		parents:  []string{"issues"},
		why:      "a note is about an event of its issue, and a member of a priority is counted from the row of its issue",
	},
}
