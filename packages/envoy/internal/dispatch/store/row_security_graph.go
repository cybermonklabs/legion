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

// projectOfAgent is the project of the credential with which the agent that a tuple names did what the tuple says. An answer
// hides such an agent from a reader who does not see that project (contracts.RedactDispatchActors), also where the agent's
// session itself is no secret. A retraction stays readable, or its reader takes the older statement for the current one.
var projectOfAgent = rowOf("projects", `t.asserted and t.to_kind = 'session' and t.kind in ('answered_by', 'authored_by', 'decided_by', 'kept_by', 'removed_by')
		and t.who ->> 'id' = t.to_id and p.key = t.who ->> 'project'`)

// questionOfInteraction is the question whose words the node of an interaction holds, so the node belongs where the question
// does. An older server stores the node first. A question is deleted after an hour, and no answer shows its node from then on.
// The node of a command-bar run holds no words, and no question has its id.
var questionOfInteraction = RowSecurityParent{
	Table: "going_requests", On: "t.kind = 'interaction' and " + uuidNamed("id", "t.id"),
	Required: "t.kind = 'interaction' and t.attributes ->> 'source' = 'going_requests'", Late: true,
}

// An answer can quote what it read. The server notes the projects of that on the question or the run, also after the answer has
// begun, so the node follows both, and each value of the node follows the node. A value's other keys are a copy, which would
// keep what the node held when the value was stored.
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
