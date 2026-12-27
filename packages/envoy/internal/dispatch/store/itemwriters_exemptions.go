package store

//itemwriters:exempt ["cursor_fill.go", "batch", "none, and none to take: its table is a boot fill's progress row (priority_members_fill, priority_members_fields_fill, priority_members_order_fill or issue_resolved_fill), no item row, and the batch's other writes are the fill's own statements (priority_members_recompute, issue_resolved_recompute, the fields fill's update of priority_members' rows and its last batch's delete of the rows whose issue is gone, or the order fill's update of priority_members' rows), which write priority_members or issue_resolved, no item row either"]
//itemwriters:exempt ["meaning_vectors_partitions.go", "attachMeaningVectorPartitionInTx", "none, and none to take: it moves vector rows from the default partition and queues repairs, not item rows"]
