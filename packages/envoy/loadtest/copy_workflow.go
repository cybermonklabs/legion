package main

const (
	copyKindWorkflowNodes  = "workflow_nodes"
	copyKindWorkflowTuples = "workflow_tuples"
)

func copyWorkflowReplicaWhere(kind, id string) string {
	return `exists (
		select 1 from workflow_tuples owner
		join loadtest_copy.issue_map issue on issue.old_key = owner.to_id and issue.r = $1
		where owner.from_kind = ` + kind + ` and owner.from_id = ` + id + `
		  and owner.kind = 'part_of' and owner.to_kind = 'issue' and owner.asserted)`
}
