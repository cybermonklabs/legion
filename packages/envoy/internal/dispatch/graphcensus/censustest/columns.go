package censustest

// ProjectedColumns is, for each table whose rows repeat what the graph states, the columns that do and
// what states each.
func ProjectedColumns() map[string]map[string]string {
	columns := ComparedColumns()
	columns["comments"] = map[string]string{
		"id":           "the comment's node, as its address",
		"node_kind":    "the row's node",
		"node_address": "the row's node",
		"created_at":   "the comment's node, as its made_at, and its tuples, as their time",
		"author":       "the comment's authored_by tuple, and its node, as its made_by",
		"anchor":       "the comment's anchored_to tuple",
		"artifact_id":  "the comment's owned_by tuple",
		"issue_key":    "the comment's tuples, as the event that is their cause",
	}
	return columns
}

// ComparedColumns is ProjectedColumns without comments: no census compares a comment's row with the graph.
func ComparedColumns() map[string]map[string]string {
	return map[string]map[string]string{
		"document_blocks": {
			"node_kind":       "the row's node",
			"node_address":    "the row's node",
			"node_id":         "the block's node, as its address",
			"block_id":        "the block's node, as its address",
			"artifact_id":     "the block's node, as its address, and its in_document tuple, or the address alone where its part_of tuple stands for that one",
			"parent_block_id": "the block's part_of tuple",
			"created_at":      "the block's in_document tuple, or the part_of tuple that stands for it, as its time",
			"changed_version": "the block's visibility tuple, and its in_document and state tuples or the part_of tuple that stands for them, as the event that is their cause",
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
