//go:build testhooks

package store

import "testing"

func TestSearchBuiltinMigrationMatchesItsGenerator(t *testing.T) {
	matchContentMigration(t, "migrations/20261229080520_search_builtin_candidates.up.sql", RowSecuritySearchBuiltinSQL())
	matchContentMigration(t, "migrations/20261229080520_search_builtin_candidates.down.sql", RowSecuritySearchBuiltinDownSQL())
}
