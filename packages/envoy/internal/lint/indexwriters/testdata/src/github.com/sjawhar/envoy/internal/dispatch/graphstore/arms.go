package graphstore

// nodeArm is a listed pass.
func nodeArm() string { return `insert into graph_nodes (kind, id) values ($1, $2)` } // allowed: a listed pass

// claimArms is a listed pass.
func claimArms() string { return `insert into graph_tuples (kind) values ($1)` } // allowed: a listed pass

// tupleInsert is a listed pass.
func tupleInsert() string { return `insert into graph_tuples (kind) values ($1)` } // allowed: a listed pass
