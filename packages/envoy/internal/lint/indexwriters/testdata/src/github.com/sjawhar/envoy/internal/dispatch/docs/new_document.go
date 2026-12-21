package docs

// QueueNewArtifact is a listed pass: a map of statements a function runs through an index, which
// folds no text.
var QueueNewArtifact = map[string]string{
	"node": `insert into graph_nodes (kind, id) values ($1, $2)`, // allowed: a listed pass
}

// queueArtifactNode runs one of them, and is no pass of its own.
func queueArtifactNode(exec func(string, ...any)) {
	exec(QueueNewArtifact["node"]) // allowed: the statement is QueueNewArtifact's, a listed pass
}
