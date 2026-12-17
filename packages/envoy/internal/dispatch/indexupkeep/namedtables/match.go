// Package namedtables reads the setting that names the tables whose index upkeep the server owns.
// It imports the standard library alone, so the deployment's component checks the same setting
// without the server's runtime.
package namedtables

// Match is one entry of the setting: a table of Schema named Name, or, where Prefix is true, every
// table of Schema whose name starts with Name. Both are as the catalog spells them, unquoted.
type Match struct {
	Schema, Name string
	Prefix       bool
}

// Parse reads the setting: comma-separated entries, each <schema>.<table> or <schema>.<prefix>*.
func Parse(raw string) ([]Match, error) {
	return nil, nil
}

// Matches reports whether m names the table table of schema schema.
func (m Match) Matches(schema, table string) bool {
	return false
}
