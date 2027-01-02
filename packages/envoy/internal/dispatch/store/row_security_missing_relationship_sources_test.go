//go:build testhooks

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
	message := unstoredRowID(31)
	for _, item := range items {
		trial := add("message_block_refs", "target "+item.kind+" "+item.id,
			columnValues{"message_id": message, "block_id": "b1", "from_node": "message/" + message + "#b1", "kind": "mentions", "to_kind": item.kind, "to_id": item.id},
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
	lateHead := head("late", "KXB-1")
	for _, kind := range []string{"issue.deployed", "merge_window.stack_lending_changed"} {
		payload := columnValues{"repo": unstoredRepository, "number": unstoredPullRequestNumber, "lending": []columnValues{{"lower": unstoredPullRequestNumber, "lender": unstoredPullRequestNumber}}}
		add("events", kind, columnValues{"issue_key": "KXA-1", "seq": 5, "type": kind, "payload": payload}, lateHead, base).settleClaims = true
	}
	repository := func(table, name string, values columnValues, source tableRow, before ...tableRow) *unstoredSource {
		trial := add(table, name, with(columnValues{"repo": unstoredRepository}, values), source, append([]tableRow{base}, before...)...)
		trial.settleClaims = true
		return trial
	}
	for _, column := range []string{"lower_pr", "lender_pr"} {
		repository("merge_window_stack_lending", column, columnValues{column: unstoredPullRequestNumber, "lower_issue": "KXA-1", "lender_issue": "KXA-1"}, lateHead)
	}
	for _, column := range []string{"lower_issue", "lender_issue"} {
		values := columnValues{"lower_issue": "KXA-1", "lender_issue": "KXA-1"}
		values[column] = unstoredIssue
		repository("merge_window_stack_lending", column, values, tableRow{"issues", unstoredItems["issues"]}).reason =
			"the merge window reads both issues' ranks before storing their lending"
	}
	named := head("late", unstoredIssue)
	repository("pull_request_heads", "the issue named by its unsettled words", named.values, tableRow{"issues", unstoredItems["issues"]})
	repository("pull_request_items", "the issue named by its unsettled words", columnValues{"number": unstoredPullRequestNumber}, tableRow{"issues", unstoredItems["issues"]}, named)
	return rows
}
