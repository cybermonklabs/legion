package refs // want `^revisionfence: BlockIndexing\.queueStand queues no statement that writes a revision into document_block_versions, so no pass is fenced: it queues RevisionFenceStatement, the revision fence's statement, which asserts a revision only where the pass won the fence$`

// RevisionFenceStatement is the revision fence's statement, which nothing queues.
var RevisionFenceStatement = `insert into document_block_versions (artifact_id, version) values ($1, $2)`
