package api

// intentClaimMirrorSQL builds the relay's re-take of the attempt table its caller names beside the
// delivery intent's row: a table the rule cannot read.
func intentClaimMirrorSQL(table, where string) string {
	return `update ` + table + ` set claimed_at = now() where ` + where // allowed: a writer itemwriters.ItemRowWriters names, of a table the rule cannot read
}
