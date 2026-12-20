package graphstore

// queueAppendStatement is a listed pass.
func queueAppendStatement() string { return `insert into graph_tuples (kind) values ($1)` } // allowed: a listed pass

// queueChangedByRun is a listed pass.
func queueChangedByRun() string { return `insert into graph_tuples (kind) values ($1)` } // allowed: a listed pass
