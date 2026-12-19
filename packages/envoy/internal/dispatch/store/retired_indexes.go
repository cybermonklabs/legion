package store

import "slices"

// An index a release retires is one no statement of the release reads any longer. A build of the
// release before may still read it, and two builds serve one database while a release rolls, so
// the index is dropped only by the release after the one that stopped reading it, and only once
// every process of the earlier builds has stopped. This release retires none.

// retiredIndex is one index a release retires, by its schema and name.
type retiredIndex struct {
	schema, name string
}

// retiredIndexes is every index this release retires.
var retiredIndexes = []retiredIndex{}

// qualified is the index's schema-qualified name, as IndexRetired reads one.
func (r retiredIndex) qualified() string {
	return r.schema + "." + r.name
}

// RetiredIndexes is the schema-qualified name of every index this release retires, in the form
// IndexRetired reads: the schema and the index as the catalog spells them (pg_namespace.nspname and
// pg_class.relname), unquoted, joined by a dot. A recurring rebuild of the database's indexes
// rebuilds none of them.
func RetiredIndexes() []string {
	names := make([]string, len(retiredIndexes))
	for i, index := range retiredIndexes {
		names[i] = index.qualified()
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
		return index.qualified() == qualifiedName
	})
}
