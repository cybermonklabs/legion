package store

import "maps"

const (
	unstoredRepository        = "acme/widgets"
	unstoredPullRequestNumber = 9
)

func unstoredRelationshipSources() []unstoredSource {
	var rows []unstoredSource
	with := func(values, more columnValues) columnValues {
		joined := maps.Clone(values)
		maps.Copy(joined, more)
		return joined
	}
	add := func(table, name string, values columnValues, source tableRow, before ...tableRow) *unstoredSource {
		rows = append(rows, unstoredSource{name: table + ": " + name, row: tableRow{table, values}, source: source, before: before})
		return &rows[len(rows)-1]
	}
	node := func(kind, id string) columnValues {
		return columnValues{"kind": kind, "id": id, "supertag": kind, "visibility": "project", "state": "live", "made_at": "2026-01-01T00:00:00Z", "made_by": personOf(), "source_event": 0}
	}
	items := []struct{ kind, id, table string }{
		{"issue", unstoredIssue, "issues"},
		{"artifact", unstoredID, "artifacts"},
		{"document", "KXB/late", "artifacts"},
		{"block", "KXB/late#b1", "artifacts"},
		{"comment", unstoredID, "comments"},
		{"comment_block", "comment/" + unstoredID + "#b1", "comments"},
		{"ask", unstoredID, "asks"},
		{"ask_block", "ask/" + unstoredID + "#b1", "asks"},
		{"message", unstoredID, "messages"},
		{"message_block", "message/" + unstoredID + "#b1", "messages"},
		{"result", unstoredID, "check_results"},
		{"component", "KXB/comp9", "components"},
		{"handoff", unstoredID, "handoffs"},
		{"project", "KXC", "projects"},
		{"session", unstoredAgent, "agent_sessions"},
		{"lens", unstoredID, "graph_nodes"},
	}
	for _, link := range []struct {
		table, column, prefix string
		id                    int
	}{
		{"ask_block_refs", "ask_id", "ask/", 21},
		{"comment_block_refs", "comment_id", "comment/", 11},
		{"message_block_refs", "message_id", "message/", 31},
	} {
		for _, item := range items {
			trial := add(link.table, "target "+item.kind+" "+item.id,
				columnValues{link.column: unstoredRowID(link.id), "block_id": "b1", "from_node": link.prefix + unstoredRowID(link.id) + "#b1", "kind": "mentions", "to_kind": item.kind, "to_id": item.id},
				tableRow{item.table, unstoredItems[item.table]})
			switch item.table {
			case "asks", "comments", "messages", "check_results", "handoffs":
				trial.reason = "the server draws the target's id when it stores that item; a block link cannot name it earlier"
			case "projects":
				trial.reason = "no block reference writer accepts a project as its target"
			case "graph_nodes":
				trial.reason = "the server draws a lens's UUID with its node, before a link can name that lens"
			}
		}
	}
	for _, item := range items {
		if item.table == "graph_nodes" {
			continue
		}
		trial := add("graph_nodes", "item "+item.kind+" "+item.id, node(item.kind, item.id), tableRow{item.table, unstoredItems[item.table]})
		switch item.kind {
		case "block", "comment_block", "ask_block", "message_block":
			trial.reason = "the block index reads the stored item before writing the nodes of its blocks"
		case "result", "component", "handoff", "project":
			trial.reason = "no production writer stores a graph node of this item kind"
		}
	}
	for _, role := range []string{"KXC.reviewer", "legion-kxc-controller", "legion-kxa-kxc-9-implementer"} {
		add("graph_nodes", "role "+role, node("role", role), tableRow{"projects", unstoredItems["projects"]})
	}
	add("graph_nodes", "the project in a document address", node("artifact", "KXC/late"), tableRow{"projects", unstoredItems["projects"]}).reason =
		"the server reads the document before writing its node, and a foreign key holds that document's project"
	for _, table := range []string{"going_requests", "going_runs"} {
		values := node("interaction", unstoredID)
		values["attributes"] = columnValues{"source": table}
		add("graph_nodes", "interaction "+table, values, tableRow{table, unstoredItems[table]})
	}
	priority := tableRow{"priority_nodes", node("priority", "late-priority")}
	add("priority_tuples", "source issue", columnValues{"from_kind": "issue", "from_id": unstoredIssue, "kind": "advances", "to_kind": "priority", "to_id": "late-priority"},
		tableRow{"issues", unstoredItems["issues"]}, priority).reason = "an advances writer reads its issue and priority before appending their tuple"
	add("priority_tuples", "source node", columnValues{"from_kind": "priority", "from_id": "late-priority", "kind": "title", "to_kind": "value", "to_id": "Words"}, priority)
	add("priority_tuples", "target issue", columnValues{"from_kind": "issue", "from_id": "KXA-1", "kind": "advances", "to_kind": "issue", "to_id": unstoredIssue},
		tableRow{"issues", unstoredItems["issues"]}).reason = "the priority writer reads the issue before appending a relation; its current advances target is a priority, not an issue"
	add("priority_tuples", "target node", columnValues{"from_kind": "issue", "from_id": "KXA-1", "kind": "advances", "to_kind": "priority", "to_id": "late-priority"}, priority).reason =
		"an advances writer reads the priority before appending its tuple"
	placement := add("workflow_nodes", "its issue placement", node("step", "late-step"), tableRow{"workflow_tuples", columnValues{
		"from_kind": "step", "from_id": "late-step", "kind": "part_of", "to_kind": "issue", "to_id": "KXB-1", "who": personOf(), "source_event": 0,
	}})
	placement.follows = true

	base := tableRow{"merge_window_repositories", columnValues{"repo": unstoredRepository, "default_branch": "main", "base_sha": "base", "required_checks": []string{}}}
	head := func(commit, issue string) tableRow {
		return tableRow{"pull_request_heads", columnValues{"repo": unstoredRepository, "number": unstoredPullRequestNumber, "head_sha": commit, "head_ref": "work", "base_ref": "main", "title": issue + " Words", "state": "open"}}
	}
	knownHead, lateHead := head("known", "KXB-1"), head("late", "KXB-1")
	repository := func(table, name string, values columnValues, source tableRow, before ...tableRow) *unstoredSource {
		trial := add(table, name, with(columnValues{"repo": unstoredRepository}, values), source, append([]tableRow{base}, before...)...)
		trial.settleClaims = true
		return trial
	}
	for _, table := range []string{
		"ci_merged_head_runs", "delivery_changes", "delivery_runs", "merge_bot_outcomes", "merge_bot_pull_request_claims", "merge_bot_staging_left", "merge_bot_tells",
		"merge_window_events", "merge_window_label_writes", "pull_request_attribution_moves", "pull_request_event_window_checks", "pull_request_former_heads",
		"pull_request_reads_owed", "pull_request_reviews", "pull_request_window_check_first_reads", "pull_request_window_checks", "pull_request_window_facts", "pull_request_window_files",
	} {
		values := columnValues{"number": unstoredPullRequestNumber}
		switch table {
		case "ci_merged_head_runs":
			values = columnValues{"pull_request": unstoredPullRequestNumber, "head_sha": "late", "check_key": "unit"}
		case "delivery_changes":
			values = columnValues{"kind": "pull_request", "ref": "9"}
		case "delivery_runs":
			values = columnValues{"run_id": 9, "pr_number": unstoredPullRequestNumber, "head_sha": "late", "event": "pull_request"}
		case "merge_bot_pull_request_claims":
			values["body_issue_key"] = ""
		case "merge_bot_staging_left":
			values["issue_key"] = "KXA-1"
		case "pull_request_attribution_moves":
			values["from_key"], values["to_key"] = "KXA-1", "KXA-1"
		}
		repository(table, "its pull request item", values, lateHead)
	}
	for table, column := range map[string]string{
		"branch_commits": "sha", "ci_check_map_heads": "commit_sha", "ci_check_maps": "commit_sha", "ci_check_runs": "head_sha",
		"ci_check_suites": "head_sha", "ci_commit_statuses": "head_sha", "ci_workflow_jobs": "head_sha", "ci_workflow_runs": "head_sha",
		"commit_pull_reads": "sha", "deploys": "commit_sha", "merge_bot_tree_checks": "head_sha",
	} {
		values := columnValues{column: "late"}
		if table == "branch_commits" {
			values["on_branch"], values["on_default_branch"] = false, false
		}
		if table == "ci_workflow_runs" {
			values["event"], values["on_default_branch"] = "pull_request", false
		}
		if table == "merge_bot_tree_checks" {
			values["number"], values["members"] = 0, []columnValues{}
		}
		repository(table, "its retained commit", values, lateHead)
	}
	for _, column := range []string{"commit_sha", "merge_sha"} {
		values := columnValues{"commit_sha": "other", "merge_sha": "other"}
		values[column] = "late"
		repository("commit_holds", column, values, lateHead)
	}
	repository("delivery_runs", "its retained commit without a number", columnValues{"run_id": 9, "head_sha": "late", "pr_number": nil, "event": "pull_request"}, lateHead)
	group := tableRow{"merge_window_merge_groups", columnValues{"repo": unstoredRepository, "head_sha": "built", "head_ref": "refs/heads/gh-readonly-queue/main/pr-9-base", "base_sha": "base"}}
	staging := tableRow{"merge_bot_stagings", columnValues{"repo": unstoredRepository, "id": unstoredID, "members": []columnValues{{"number": unstoredPullRequestNumber}}, "commits": []string{}, "sha": "built", "base_sha": "base"}}
	for _, table := range []string{"ci_check_runs", "ci_check_suites", "ci_commit_statuses", "ci_workflow_jobs", "ci_workflow_runs", "delivery_runs"} {
		for _, source := range []tableRow{group, staging} {
			values := columnValues{"head_sha": "built"}
			if table == "delivery_runs" {
				values["run_id"], values["pr_number"], values["event"] = 9, nil, "pull_request"
			}
			if table == "ci_workflow_runs" {
				values["event"], values["on_default_branch"] = "pull_request", false
			}
			repository(table, "its "+source.table, values, source, knownHead)
		}
	}
	for _, source := range []tableRow{group, staging} {
		repository("branch_commits", "its "+source.table, columnValues{"sha": "built", "on_branch": false, "on_default_branch": false}, source, knownHead)
		repository("commit_pull_reads", "its "+source.table, columnValues{"sha": "built"}, source, knownHead)
		for _, column := range []string{"commit_sha", "merge_sha"} {
			values := columnValues{"commit_sha": "other", "merge_sha": "other"}
			values[column] = "built"
			repository("commit_holds", column+" in its "+source.table, values, source, knownHead)
		}
	}
	run := tableRow{"delivery_runs", columnValues{"repo": unstoredRepository, "run_id": 9, "pr_number": unstoredPullRequestNumber, "head_sha": "built", "event": "pull_request"}}
	repository("delivery_changes", "its run", columnValues{"kind": "run", "ref": "9"}, run, knownHead).reason = "the run's after-row trigger logs its change after that run is stored"
	repository("delivery_changes", "its issue", columnValues{"repo": "KXB", "kind": "issue_facts", "ref": unstoredIssue}, tableRow{"issues", unstoredItems["issues"]})
	repository("delivery_changes", "its project", columnValues{"repo": "KXC", "kind": "issue_filings", "ref": "KXC-1"}, tableRow{"projects", unstoredItems["projects"]}).reason =
		"the filing trigger records the change in its existing project"
	for _, table := range []string{"delivery_run_jobs", "delivery_run_warnings"} {
		values := columnValues{"run_id": 9}
		if table == "delivery_run_warnings" {
			values["job_names"], values["apply_step"] = []string{"unit"}, "apply"
		}
		trial := repository(table, "its run", values, run, knownHead)
		if table == "delivery_run_jobs" {
			trial.reason = heldByKey
		} else {
			trial.reason = "the warning writer first reads the stored run and its jobs"
		}
	}
	repository("deploys", "the run that deployed its commit", columnValues{"source": "delivery_run", "run_id": 9, "commit_sha": "built"}, run, knownHead).reason =
		"the delivery-run deploy writer selects its source from the stored run"
	for _, kind := range []string{"deploy.written", "deploy.recorded"} {
		add("events", kind, columnValues{"issue_key": "KXA-1", "seq": 5, "type": kind, "payload": columnValues{"id": 999, "repo": unstoredRepository, "program": "late", "commit": "known"}},
			tableRow{"deploys", columnValues{"id": 999, "repo": unstoredRepository, "program": "late", "commit_sha": "known", "source": "route"}}, base, knownHead).settleClaims = true
	}
	for _, kind := range []string{"issue.deployed", "merge_window.stack_lending_changed"} {
		payload := columnValues{"repo": unstoredRepository, "number": unstoredPullRequestNumber, "lending": []columnValues{{"lower": unstoredPullRequestNumber, "lender": unstoredPullRequestNumber}}}
		add("events", kind, columnValues{"issue_key": "KXA-1", "seq": 5, "type": kind, "payload": payload}, lateHead, base).settleClaims = true
	}
	for _, table := range []string{"merge_bot_merges", "merge_bot_staging_cancels", "merge_bot_staging_pushes"} {
		repository(table, "its staging", columnValues{"staging": unstoredID}, staging, knownHead)
	}
	repository("merge_bot_merges", "its listed pull request", columnValues{"layers": []columnValues{{"number": unstoredPullRequestNumber}}}, lateHead)
	repository("merge_bot_run_causes", "its group", columnValues{"group_sha": "built", "named": []int{}}, group, knownHead)
	repository("merge_bot_run_causes", "its staging commit", columnValues{"group_sha": "built", "named": []int{}}, staging, knownHead)
	repository("merge_bot_run_causes", "its named pull request", columnValues{"group_sha": "other", "named": []int{unstoredPullRequestNumber}}, lateHead)
	repository("merge_bot_run_causes", "its retained group commit", columnValues{"group_sha": "late", "named": []int{}}, lateHead)
	ciRun := tableRow{"ci_workflow_runs", columnValues{"repo": unstoredRepository, "run_id": 9, "run_attempt": 1, "head_sha": "late", "event": "pull_request", "on_default_branch": false}}
	repository("merge_bot_run_causes", "its run's retained commit", columnValues{"run": 9, "group_sha": "other", "named": []int{}}, lateHead, ciRun)
	for _, table := range []string{"merge_bot_staging_cancels", "merge_bot_staging_pushes"} {
		repository(table, "its run's pull request", columnValues{"run": 9}, lateHead, run)
		repository(table, "its run's retained commit", columnValues{"run": 9}, lateHead, ciRun)
	}
	repository("merge_bot_stagings", "its listed pull request", columnValues{"members": []columnValues{{"number": unstoredPullRequestNumber}}, "commits": []string{}, "sha": "built"}, lateHead)
	repository("merge_bot_stagings", "its retained commit", columnValues{"members": []columnValues{}, "commits": []string{}, "sha": "late"}, lateHead)
	repository("merge_bot_tree_checks", "its member pull request", columnValues{"members": []columnValues{{"number": unstoredPullRequestNumber}}, "number": 0, "head_sha": "other"}, lateHead)
	repository("merge_bot_tree_checks", "its numbered pull request", columnValues{"members": []columnValues{}, "number": unstoredPullRequestNumber, "head_sha": "other"}, lateHead)
	repository("merge_window_merge_groups", "its queue branch's pull request", columnValues{"head_sha": "built", "head_ref": "refs/heads/gh-readonly-queue/main/pr-9-base", "base_sha": "base"}, lateHead)
	repository("merge_window_merge_groups", "its retained commit", columnValues{"head_sha": "late", "head_ref": "", "base_sha": "base"}, lateHead)
	repository("merge_window_merge_groups", "the group in front", columnValues{"head_sha": "behind", "head_ref": "", "base_sha": "built"}, group, knownHead)
	for _, column := range []string{"lower_pr", "lender_pr"} {
		repository("merge_window_stack_lending", column, columnValues{column: unstoredPullRequestNumber, "lower_issue": "KXA-1", "lender_issue": "KXA-1"}, lateHead)
	}
	for _, column := range []string{"lower_issue", "lender_issue"} {
		values := columnValues{"lower_issue": "KXA-1", "lender_issue": "KXA-1"}
		values[column] = unstoredIssue
		repository("merge_window_stack_lending", column, values, tableRow{"issues", unstoredItems["issues"]}).reason =
			"the merge window reads both issues' ranks before storing their lending"
	}
	for _, column := range []string{"from_key", "to_key"} {
		values := columnValues{"from_key": "KXA-1", "to_key": "KXA-1"}
		values[column] = unstoredIssue
		repository("pull_request_attribution_moves", column, values, tableRow{"issues", unstoredItems["issues"]}).reason =
			"no production writer stores a row in the retained attribution-moves table"
	}
	add("pull_request_item_heads", "its item", columnValues{"repo": unstoredRepository, "number": unstoredPullRequestNumber, "head_sha": "former", "head_ref": "", "read_via": ""}, lateHead, base).settleClaims = true
	rows[len(rows)-1].reason = "the item settlement stores the item before any of its retained heads"
	for _, table := range []string{"pull_request_heads", "delivery_pull_requests", "pull_request_items"} {
		values := columnValues{"repo": unstoredRepository, "number": unstoredPullRequestNumber}
		var before []tableRow
		switch table {
		case "pull_request_heads":
			values = head("late", unstoredIssue).values
		case "delivery_pull_requests":
			values["title"] = unstoredIssue + " Words"
		case "pull_request_items":
			before = append(before, head("late", unstoredIssue))
		}
		repository(table, "the issue named by its unsettled words", values, tableRow{"issues", unstoredItems["issues"]}, before...)
	}
	return rows
}
