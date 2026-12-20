package refs // want `^revisionfence: item_blocks\.go holds no func IndexOwedItemBlocks`

// BlockIndexing is one document's block-index pass.
type BlockIndexing struct{ artifactID string }

// queueStand queues a statement that writes no revision.
func (b BlockIndexing) queueStand(queue func(string, ...any)) { // want `^revisionfence: BlockIndexing\.queueStand queues no statement that writes a revision into document_block_versions`
	queue(`update document_block_versions set windows_owed_at = now() where artifact_id = $1`, b.artifactID)
}
