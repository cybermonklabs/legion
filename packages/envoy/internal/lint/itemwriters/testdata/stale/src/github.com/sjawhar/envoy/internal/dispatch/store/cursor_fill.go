package store // want `^itemwriters: itemwriters\.CursorFillTables names priority_members_order_fill, and no CursorFill of internal/dispatch/store declares it: take it out of the list` `^itemwriters: internal/dispatch/store/meaning_vectors_partitions\.go attachMeaningVectorPartitionInTx is an entry of itemwriters\.ItemRowWriters that answers no writer`

// CursorFill is a boot fill over a progress table.
type CursorFill struct{ table string }

func (f *CursorFill) batch(exec func(string, ...any)) {
	exec(`update ` + f.table + ` set done = true`)
}

// The order fill is gone: three of the list's four tables have a fill, and the fourth is reported.
var (
	PriorityMembersFill       = CursorFill{table: "priority_members_fill"}
	PriorityMembersFieldsFill = CursorFill{table: "priority_members_fields_fill"}
	IssueResolvedFill         = CursorFill{table: "issue_resolved_fill"}
)
