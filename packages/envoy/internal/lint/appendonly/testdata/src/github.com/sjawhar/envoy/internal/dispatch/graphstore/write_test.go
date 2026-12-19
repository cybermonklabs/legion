package graphstore

// cleanUp deletes the fixture rows a test wrote, as a test does on purpose.
func cleanUp() {
	_ = "delete from graph_nodes where kind = 'fixture'" // allowed: a test file is outside the rule
}
