package store

const (
	mergeBotWork    = "the merge bot and its pages"
	mergeWindowWork = "the merge window and its pages"
	ciWork          = "the intake of CI deliveries and the pages that show what CI answered"
	commitWork      = "the results of an issue, which ask GitHub for a commit and keep the answer"
	taskWork        = "the routes of an issue's tasks, its workflow's page and the server's passes over them"
	listWork        = "the lists of issues"
)

// rowSecurityClosed names each relation that holds rows of projects and on which the role of a request has no right, with
// what reads and writes it as the tables' owner. No policy judges such a read, so it asks itself what its reader sees.
var rowSecurityClosed = map[string]string{
	"branch_commits":                         commitWork,
	"ci_check_map_heads":                     "the import of a repository's map of checks, and what reads the map",
	"ci_check_maps":                          "the import of a repository's map of checks, and what reads the map",
	"ci_check_runs":                          ciWork,
	"ci_check_suites":                        ciWork,
	"ci_commit_statuses":                     ciWork,
	"ci_merged_head_runs":                    "the intake of CI deliveries",
	"ci_repair_needs":                        "the intake of CI deliveries",
	"ci_workflow_jobs":                       ciWork,
	"ci_workflow_runs":                       ciWork,
	"commit_holds":                           commitWork,
	"commit_pull_reads":                      commitWork,
	"delivery_rank_order_wakes":              "the order of delivery and what wakes its pass",
	"deploys":                                "the record of a deploy, the page of deploys and the check of a live deploy",
	"issue_close_requests":                   "the close of an issue",
	"issue_continuation_keys":                listWork,
	"issue_continuations":                    listWork,
	"issue_list_times":                       listWork,
	"merge_bot_build_journal":                mergeBotWork,
	"merge_bot_first_readiness":              mergeBotWork,
	"merge_bot_groups":                       mergeBotWork,
	"merge_bot_merges":                       mergeBotWork,
	"merge_bot_outcomes":                     mergeBotWork,
	"merge_bot_pull_request_claims":          mergeBotWork,
	"merge_bot_queue_reads":                  mergeBotWork,
	"merge_bot_run_causes":                   mergeBotWork,
	"merge_bot_staging_cancels":              mergeBotWork,
	"merge_bot_staging_left":                 mergeBotWork,
	"merge_bot_staging_pushes":               mergeBotWork,
	"merge_bot_stagings":                     mergeBotWork,
	"merge_bot_target_report_chunks":         mergeBotWork,
	"merge_bot_tells":                        mergeBotWork,
	"merge_bot_tree_checks":                  mergeBotWork,
	"merge_window_code_owners":               mergeWindowWork,
	"merge_window_current_file_lists":        mergeWindowWork,
	"merge_window_events":                    mergeWindowWork,
	"merge_window_label_writes":              mergeWindowWork,
	"merge_window_merge_groups":              mergeWindowWork,
	"merge_window_repositories":              mergeWindowWork + ", and the default branch that closing an issue and its tasks read",
	"person_node_hours":                      "the people of the graph",
	"person_nodes":                           "the people of the graph",
	"project_repository_ids":                 "the reads of GitHub's repositories",
	"pull_request_event_window_checks":       mergeWindowWork,
	"pull_request_former_heads":              "the intake of GitHub's deliveries and the check states of an issue",
	"pull_request_link_reads":                mergeWindowWork,
	"pull_request_reviews":                   mergeWindowWork + ", and the timeline of an issue",
	"pull_request_serving_window_checks":     mergeWindowWork,
	"pull_request_window_check_first_reads":  mergeWindowWork,
	"pull_request_window_checks":             mergeWindowWork,
	"pull_request_window_facts":              mergeWindowWork + ", and the timeline of an issue",
	"pull_request_window_files":              mergeWindowWork,
	"repo_projects":                          "the intake of GitHub's deliveries and the page of a project's repositories",
	"repository_default_branch_read_retries": "the reads of GitHub's repositories",
	"repository_default_branches":            "the reads of GitHub's repositories",
	"workflow_launch_task_texts":             taskWork,
	"workflow_merge_inclusions":              taskWork,
	"workflow_people_waits":                  taskWork,
	"workflow_plan_cancellation_answers":     taskWork,
	"workflow_review_checks_owed":            taskWork,
	"workflow_run_report_acceptances":        taskWork,
	"workflow_run_report_refusals":           taskWork,
	"workflow_task_attempt_inputs":           taskWork,
	"workflow_task_attempt_keys":             taskWork,
	"workflow_task_attempt_keys_fill":        taskWork,
	"workflow_task_attempts":                 taskWork,
	"workflow_task_carried_heads":            taskWork,
	"workflow_task_ci_failures":              taskWork,
	"workflow_task_defects":                  taskWork,
	"workflow_task_failure_rounds":           taskWork,
	"workflow_task_github_readiness_owed":    taskWork,
	"workflow_task_import_continuations":     taskWork,
	"workflow_task_imports":                  taskWork,
	"workflow_task_pending_ci_failures":      taskWork,
	"workflow_task_pull_requests":            taskWork,
	"workflow_task_readiness_base_tips":      taskWork,
	"workflow_task_readiness_repositories":   taskWork,
	"workflow_task_return_refusals":          taskWork,
	"workflow_task_slots":                    taskWork,
	"workflow_task_take_requests":            taskWork,
	"workflow_task_waits":                    taskWork,
}

func init() {
	for name, use := range rowSecurityClosed {
		table := RowSecurityClasses[name]
		table.Closed = use
		RowSecurityClasses[name] = table
	}
}
