package refs

// BlockIndexing is one document's block-index pass.
type BlockIndexing struct {
	artifactID string
	version    int
}

// queueStand queues the fence's statement on the pass's write phase.
func (b BlockIndexing) queueStand(queue func(string, ...any)) {
	queue(RevisionFenceStatement, b.artifactID, b.version) // allowed: the fenced writer queues the fence's statement
}

// RevisionFenceStatement is the revision fence's statement.
var RevisionFenceStatement = `
	insert into document_block_versions (artifact_id, version, store_version) values ($1, $2, $2)
	on conflict (artifact_id) do update set version = excluded.version, store_version = excluded.store_version
	where document_block_versions.version is null or document_block_versions.version < excluded.version
	returning 1
` // allowed: the fence's own statement

// replayStand runs the fence's statement by its name.
func replayStand(queue func(string, ...any), id string) {
	queue(RevisionFenceStatement, id, 1) // allowed: the fence's statement, wherever it is named
}
