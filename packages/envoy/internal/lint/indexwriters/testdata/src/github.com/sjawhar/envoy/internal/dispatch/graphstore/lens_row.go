package graphstore

// queueLensArtifactIDs is a listed pass.
func queueLensArtifactIDs() string { return `update graph_nodes set artifact_id = $2 where id = $1` } // allowed: a listed pass
