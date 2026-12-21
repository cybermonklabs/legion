// Package namedtables reads the setting that names the tables whose index upkeep the server owns.
// It imports the standard library alone, so the deployment's component checks the same setting
// without the server's runtime.
package namedtables

import (
	"fmt"
	"strings"
)

// Match is one entry of the setting: a table of Schema named Name, or, where Prefix is true, every
// table of Schema whose name starts with Name. Both are as the catalog spells them, unquoted.
type Match struct {
	Schema, Name string
	Prefix       bool
}

// Parse reads the setting: comma-separated entries, each <schema>.<table> or <schema>.<prefix>*, as
// the catalog spells them, with * only last. The schema is the text before the first dot. An unset
// setting, the empty string, names no table. Parse refuses an empty entry, an entry with no schema
// or no name, a prefix that is empty, which would name every table of its schema, and a * anywhere
// but last, each naming the entry.
func Parse(raw string) ([]Match, error) {
	if raw == "" {
		return nil, nil
	}
	var matches []Match
	for entry := range strings.SplitSeq(raw, ",") {
		entry = strings.TrimSpace(entry)
		if entry == "" {
			return nil, fmt.Errorf("the index upkeep's tables %q hold an empty entry", raw)
		}
		schema, name, found := strings.Cut(entry, ".")
		prefix := strings.HasSuffix(name, "*")
		name = strings.TrimSuffix(name, "*")
		switch {
		case !found || schema == "":
			return nil, fmt.Errorf("the index upkeep's table %q names no schema: write <schema>.<table> or <schema>.<prefix>*", entry)
		case strings.Contains(schema, "*") || strings.Contains(name, "*"):
			return nil, fmt.Errorf("the index upkeep's table %q holds a * that is not its last character", entry)
		case name == "":
			return nil, fmt.Errorf("the index upkeep's table %q names no table or prefix after its schema", entry)
		}
		matches = append(matches, Match{Schema: schema, Name: name, Prefix: prefix})
	}
	return matches, nil
}

// Matches reports whether m names the table table of schema schema.
func (m Match) Matches(schema, table string) bool {
	if schema != m.Schema {
		return false
	}
	if m.Prefix {
		return strings.HasPrefix(table, m.Name)
	}
	return table == m.Name
}
