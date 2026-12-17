package store

// retiredIndex is one index a release retires.
type retiredIndex struct {
	schema, table, name string
	definition         string
	build              string
}

// retiredIndexes is every index this release retires.
var retiredIndexes = []retiredIndex{}

// RetiredIndexes is the schema-qualified name of every index this release retires.
func RetiredIndexes() []string {
	return nil
}

// IndexRetired reports whether qualifiedName names an index this release retires.
func IndexRetired(qualifiedName string) bool {
	return false
}
