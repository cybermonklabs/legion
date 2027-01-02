package refs

// LinkTargetID is the target of a row of a table of links as a read by target compares it: in the
// order of the index that holds the sources of the links into a node.
func LinkTargetID(table, alias string) string {
	if table == "refs" || table == "comment_block_refs" {
		return alias + `.to_id collate "C"`
	}
	return alias + `.to_id`
}

func itemBlockName(kind ItemKind, item, block string) string {
	return `'` + string(kind) + `/' || ` + item + `::text || '#' || ` + block
}

func linkFromNode(table, alias string) string {
	if table == "comment_block_refs" {
		return `(` + itemBlockName(ItemComment, alias+`.comment_id`, alias+`.block_id`) + `)`
	}
	return alias + `.from_node`
}

func edgesInto(kind, id string) string {
	ids := id
	if kind == ItemComment.BlockKind() {
		ids += `, ` + messageBlockSpelling(id)
	}
	return movedPostEnds("g", kind, id) + ` and g.to_id collate "C" in (` + ids + `)`
}
