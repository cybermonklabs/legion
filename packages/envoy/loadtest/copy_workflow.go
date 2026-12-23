package main

const (
	copyKindWorkflowNodes  = "workflow_nodes"
	copyKindWorkflowTuples = "workflow_tuples"
)

// Workflow state has no owner column or foreign key: its asserted part_of tuple is the link to
// the issue. The same predicate selects a node, every tuple in its history, and its text UUID for
// the replica map; a deployment-wide node with no such link stays once.
func copyWorkflowReplicaWhere(kind, id string) string {
	return `exists (
		select 1 from workflow_tuples owner
		join loadtest_copy.issue_map issue on issue.old_key = owner.to_id and issue.r = $1
		where owner.from_kind = ` + kind + ` and owner.from_id = ` + id + `
		  and owner.kind = 'part_of' and owner.to_kind = 'issue' and owner.asserted)`
}
