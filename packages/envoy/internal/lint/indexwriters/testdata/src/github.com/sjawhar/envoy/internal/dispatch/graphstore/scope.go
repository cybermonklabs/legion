package graphstore

// FillScopes is a listed pass.
func FillScopes() string { return `update graph_nodes set project = $2 where id = $1` } // allowed: a listed pass
