package refs

func linkTargetID(table, alias string) string {
	if table == "refs" || table == "comment_block_refs" {
		return alias + `.to_id collate "C"`
	}
	return alias + `.to_id`
}

func linkFromNode(table, alias string) string {
	if table == "comment_block_refs" {
		return `('comment/' || ` + alias + `.comment_id::text || '#' || ` + alias + `.block_id)`
	}
	return alias + `.from_node`
}

func edgesInto(id string) string {
	return `g.to_id = ` + id + ` and ` + `g.to_id collate "C" = ` + id
}
