// Package graphstoretest holds the register of the store's writers, below the store's directory.
package graphstoretest

// seed is a statement a package below the store's directory, other than graphseedtest, holds.
const seed = "insert into graph_tuples (kind) values ($1)" // want `^storewriters: graphstore/graphstoretest/graphstoretest\.go#package-level declaration writes the store with a statement of its own \(insert into graph_tuples at internal/dispatch/graphstore/graphstoretest/graphstoretest\.go:5\)`
