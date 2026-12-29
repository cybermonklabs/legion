package store

// judgedRepositoryEdges judges the edges of the rows about a GitHub repository as judgedEdges does those of the content.
var judgedRepositoryEdges = []judgedEdge{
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
		children: []string{"deploys"},
		parents:  []string{"delivery_runs"},
		why:      "the server makes the deploy of a run from the stored run",
	},
	{
		children: []string{"delivery_run_warnings"},
		parents:  []string{"delivery_runs"},
		why:      "the reconciliation warns of a run that it has read",
	},
	{
		children: []string{"issues_never_appended"},
		parents:  []string{"issues"},
		why:      "a trigger on issues writes the row in the transaction that writes the issue",
	},
	{
		children: []string{"workflow_run_reports"},
		parents:  []string{"issues"},
		why:      "the launch that the report belongs to names the same issue by a foreign key",
	},
	{
		children: []string{"workflow_run_report_refusals", "workflow_task_attempt_inputs", "workflow_task_attempts",
			"workflow_task_ci_failures", "workflow_task_defects", "workflow_task_import_continuations",
			"workflow_task_take_requests", "workflow_task_waits"},
		parents: []string{"issues"},
		why:     "composite foreign keys through the task slot, attempt or launch hold the same issue",
	},
	{
		children: []string{"workflow_plan_cancellation_answers"},
		parents:  []string{"workflow_nodes"},
		why:      "the generated plan_kind is always plan, and the composite foreign key holds that plan and plan_id",
	},
	{
		children: []string{"priority_members"},
		parents:  []string{"issues"},
		why:      "a member of a priority is counted from the row of its issue",
	},
}
