// Package graphstoretest seeds the store in tests, below its directory, and holds the register of
// the store's writers.
package graphstoretest

// seed is a statement a test helper below the store's directory holds.
const seed = "insert into graph_tuples (kind) values ($1)" // allowed: a file under internal/dispatch/graphstore is not read for statements
