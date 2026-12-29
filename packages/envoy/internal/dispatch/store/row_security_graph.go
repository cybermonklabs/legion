package store

import (
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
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

func activateGraphRowSecurity(classes RowSecurityList) {
	for _, name := range graphRowSecurityRelations {
		table, found := classes[name]
		if !found {
			panic("graph relation has no canonical row-security class: " + name)
		}
		table.Unkeyed, table.Activated = false, true
		if name == "graph_tuples" {
			table.Targets = append(slices.Clone(table.Targets), projectOfAgent)
		}
		classes[name] = table
	}
}

var (
		Step: "graph_columns", First: "20261225192321", Other: "20261225192340", Wait: "3s",
		About:      "%s stores the projects and the owner of both its ends.",
		AboutOther: "These rows of the graph store the project of their issue.",
	}
	graphPolicies = tableStage{
		Step: "graph_policy", First: "20261225204601", Other: "20261225204640", Wait: "3s",
		About:      "A request reads a row of %s where it may read both its ends.",
		AboutOther: "A request reads a row of these tables where it may read what the row is about.",
	}
)

