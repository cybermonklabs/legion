package store

// attachMovedCommentVectorPartitionInTx moves the moved posts' copies into a partition it names at
// run time.
func attachMovedCommentVectorPartitionInTx(exec func(string, ...any), child string) {
	exec(`insert into ` + child + ` select * from moved_comment_vectors_default`) // allowed: a writer itemwriters.ItemRowWriters names, of a table the rule cannot read
}
