package store

import "slices"

// An index a release retires is one no statement of the release reads any longer. A build of the
// release before may still read it, and two builds serve one database while a release rolls, so
// the index is dropped only by the release after the one that stopped reading it, and only once
// every process of the earlier builds has stopped. A rollback onto a build that reads it builds it
// again first, with the statement each entry's build part writes. This release retires none.

// retiredIndex is one index a release retires: its table, its name, and the definition by which
// its drop knows a leftover of a concurrent rebuild of it.
type retiredIndex struct {
	schema, table, name string
	// definition is pg_get_indexdef's text of the index with %I where its name stands, which
	// format() fills with the name of the index it is compared with: a leftover of REINDEX
	// CONCURRENTLY (<name>_ccnew, <name>_ccold) is the index under another name.
	definition string
	// build is the text after the table of the statement that builds the index: the access
	// method, the column and its operator class, and the predicate, as the migration wrote them.
	build string
}

// retiredIndexes is every index this release retires.
var retiredIndexes = []retiredIndex{}

// qualified is the schema-qualified name of the index name of r's table, as IndexRetired reads one.
func (r retiredIndex) qualified(name string) string {
	return r.schema + "." + name
}

// RetiredIndexes is the schema-qualified name of every index this release retires, in the form
// IndexRetired reads: the schema and the index as the catalog spells them (pg_namespace.nspname and
// pg_class.relname), unquoted, joined by a dot. A recurring rebuild of the database's indexes
// rebuilds none of them.
func RetiredIndexes() []string {
	names := make([]string, len(retiredIndexes))
	for i, index := range retiredIndexes {
		names[i] = index.qualified(index.name)
	}
	return names
}

// IndexRetired reports whether qualifiedName, an index's schema and name as the catalog spells
// them (pg_namespace.nspname and pg_class.relname), unquoted and joined by a dot, names an index
// this release retires (RetiredIndexes). A recurring rebuild of the database's indexes asks it of
// each index it finds and starts no rebuild of one it answers true for. A name without its schema
// is no retired index's.
func IndexRetired(qualifiedName string) bool {
	return slices.ContainsFunc(retiredIndexes, func(index retiredIndex) bool {
		return index.qualified(index.name) == qualifiedName
	})
}
