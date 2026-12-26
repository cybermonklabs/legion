package store

var graphRowSecurityRelations = []string{
	"ask_block_refs", "backlink_count_epochs", "backlink_counts", "backlink_marks", "backlink_pending",
	"block_refs", "comment_block_refs", "graph_edges", "graph_nodes", "graph_tuples", "issue_resolved",
	"message_block_refs", "priority_members", "priority_nodes", "priority_tuples", "refs", "workflow_nodes", "workflow_tuples",
}

func init() {
	activateGraphRowSecurity(RowSecurityClasses)
}

func activateGraphRowSecurity(classes RowSecurityList) {
	for _, name := range graphRowSecurityRelations {
		table, found := classes[name]
		if !found {
			panic("graph relation has no canonical row-security class: " + name)
		}
		table.Unkeyed, table.Activated = false, true
		classes[name] = table
	}
}

// RowSecurityGraphSQL renders the fixed graph, workflow, priority and backlink migration
// with other noncontent surfaces left at their initial activation state.
func RowSecurityGraphSQL() (string, error) {
	classes := contentSQLRegistry()
	activateGraphRowSecurity(classes)
	rendered, err := RowSecuritySQL(classes, graphRowSecurityRelations)
	if err != nil {
		return "", err
	}
	return "-- Graph, workflow, priority and backlink rows retain their endpoint protection.\n" + rendered, nil
}
