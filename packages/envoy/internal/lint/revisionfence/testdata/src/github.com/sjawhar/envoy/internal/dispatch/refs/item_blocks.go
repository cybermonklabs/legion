package refs

// IndexOwedItemBlocks is the item block pass, a writer outside the fence, and the plant's
// revision tests: a read of document_block_versions, a call of the fence and of the pass that runs
// it.
func IndexOwedItemBlocks(query func(string, ...any), b BlockIndexing) {
	// A comment that names document_block_versions and queueStand( is no revision test.
	query("select owed_at from comment_block_state where comment_id = $1")                 // allowed: another table
	query("select version from document_block_versions where artifact_id = $1")            // want `^revisionfence: IndexOwedItemBlocks carries a revision test \("document_block_versions"\): the item block pass is a writer outside the revision fence, which compares no revision it does not own$`
	b.queueStand(query)                                                                    // want `^revisionfence: IndexOwedItemBlocks carries a revision test \(a call of queueStand\): the item block pass is a writer outside the revision fence`
	IndexBlocks(query)                                                                     // want `^revisionfence: IndexOwedItemBlocks carries a revision test \(a call of IndexBlocks\)`
	query("select body from comments where id = $1 /* not document_block_versions_old */") // allowed: a name that only starts like the row's
}

// IndexBlocks is the document block pass, which runs the fence.
func IndexBlocks(query func(string, ...any)) {
	query("select version from document_block_versions where artifact_id = $1") // allowed: a revision test in the fence's own pass
}
