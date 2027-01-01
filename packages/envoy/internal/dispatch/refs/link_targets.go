package refs

func linkTargetID(table, alias string) string {
	if table == "refs" || table == "comment_block_refs" {
		return alias + `.to_id collate "C"`
	}
	return alias + `.to_id`
}

func edgesInto(id string) string {
	return `g.to_id = ` + id + ` and ` + `g.to_id collate "C" = ` + id
}
