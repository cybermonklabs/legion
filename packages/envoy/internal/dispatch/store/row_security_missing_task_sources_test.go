package store

var taskWorkflowKeyReasons = map[string]string{
	"workflow_task_carried_heads.issue_key": heldByKey,
	"workflow_task_pull_requests.issue_key": heldByKey,
}

func taskWorkflowUnstoredSources() []unstoredSource {
	pullRequest := tableRow{"pull_request_items", columnValues{
		"repo": "acme/widgets", "number": 9, "item_claim_issue_keys": []string{"KXB-1"}, "item_own_claimed": true,
		"item_claims_unread": false, "item_words_unread": false,
	}}
	return []unstoredSource{
		{
			name:   "workflow_plan_cancellation_answers: its plan",
			row:    tableRow{"workflow_plan_cancellation_answers", columnValues{"plan_id": "late"}},
			source: tableRow{"workflow_nodes", columnValues{"kind": "plan", "id": "late", "supertag": "plan", "state": "live", "visibility": "project", "made_by": agentOf("sb")}},
		},
		{
			name:   "workflow_task_carried_heads: its pull request",
			row:    tableRow{"workflow_task_carried_heads", columnValues{"issue_key": "KXA-1", "repository": "acme/widgets", "pull_request": 9}},
			source: pullRequest,
		},
		{
			name:   "workflow_task_pull_requests: its pull request",
			row:    tableRow{"workflow_task_pull_requests", columnValues{"issue_key": "KXA-1", "repo": "acme/widgets", "number": 9}},
			source: pullRequest,
		},
	}
}
