package censustest

// ProjectedColumns returns fresh maps of the columns each projection holds in the store.
func ProjectedColumns() map[string]map[string]string {
	return map[string]map[string]string{
		"comments": {
			"id":           "the comment's node, as its address",
			"node_kind":    "the row's node",
			"node_address": "the row's node",
			"created_at":   "the comment's node, as its made_at, and its tuples, as their time",
			"author":       "the comment's authored_by tuple, and its node, as its made_by",
			"anchor":       "the comment's anchored_to tuple",
			"artifact_id":  "the comment's owned_by tuple",
			"issue_key":    "the comment's tuples, as the event that is their cause",
		},
		"document_blocks": {
			"node_kind":       "the row's node",
			"node_address":    "the row's node",
			"node_id":         "the block's node, as its address",
			"block_id":        "the block's node, as its address",
			"artifact_id":     "the block's node, as its address, and its in_document tuple",
			"parent_block_id": "the block's part_of tuple",
			"created_at":      "the block's in_document tuple, as its time",
			"changed_version": "the block's in_document, visibility and state tuples, as the event that is their cause",
		},
		"block_refs": {
			"node_kind":    "the row's node",
			"node_address": "the row's node",
			"artifact_id":  "the link's tuple, as the block it is out of",
			"block_id":     "the link's tuple, as the block it is out of",
			"from_node":    "the link's tuple, as the block it is out of",
			"kind":         "the link's tuple, as its kind",
			"to_kind":      "the link's tuple, as its far end",
			"to_id":        "the link's tuple, as its far end",
			"created_at":   "the link's tuple, as its time",
			"source_seq":   "the link's tuple, as its legacy_source_seq",
		},
	}
}
