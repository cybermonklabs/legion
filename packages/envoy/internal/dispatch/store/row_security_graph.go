package store

import (
	"slices"
)

var graphRowSecurityRelations = []string{
	"ask_block_refs", "backlink_count_epochs", "backlink_counts", "backlink_marks", "backlink_pending",
	"block_refs", "comment_block_refs", "graph_edges", "graph_nodes", "graph_tuples", "issue_resolved",
	"message_block_refs", "priority_members", "priority_nodes", "priority_tuples", "refs", "workflow_nodes", "workflow_tuples",
}

func init() {
	activateGraphRowSecurity(RowSecurityClasses)
}

var projectOfAgent = rowOf("projects", `t.asserted and t.to_kind = 'session' and t.kind in ('answered_by', 'authored_by', 'decided_by', 'kept_by', 'removed_by')
		and t.who ->> 'id' = t.to_id and p.key = t.who ->> 'project'`)

var questionOfInteraction = RowSecurityParent{
	Table: "going_requests", On: "t.kind = 'interaction' and " + uuidNamed("id", "t.id"),
	Required: "t.kind = 'interaction' and t.attributes ->> 'source' = 'going_requests'", Late: true,
}

var (
	runOfInteraction  = lateRowOf("going_runs", "t.kind = 'interaction' and "+uuidNamed("id", "t.id"))
	nodeOfInteraction = rowOf("graph_nodes", "t.from_kind = 'interaction' and t.to_kind = 'value' and p.kind = t.from_kind and p.id = t.from_id")
)

func activateGraphRowSecurity(classes RowSecurityList) {
	for _, name := range graphRowSecurityRelations {
		table, found := classes[name]
		if !found {
			panic("graph relation has no canonical row-security class: " + name)
		}
		table.Unkeyed, table.Activated = false, true
		switch name {
		case "graph_nodes":
			table.Parents = append(slices.Clone(table.Parents), questionOfInteraction)
			table.Targets = append(slices.Clone(table.Targets), secondProjectOf(questionOfInteraction), secondProjectOf(runOfInteraction))
		case "graph_tuples":
			table.Targets = append(slices.Clone(table.Targets), projectOfAgent, secondProjectOf(nodeOfInteraction))
		}
		classes[name] = table
	}
}
