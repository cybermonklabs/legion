package store

import "testing"

func TestSearchBuiltinMigrationMatchesItsGenerator(t *testing.T) {
	matchContentMigration(t, "migrations/20261227150000_search_builtin_candidates.up.sql", RowSecuritySearchBuiltinSQL())
	matchContentMigration(t, "migrations/20261227150000_search_builtin_candidates.down.sql", RowSecuritySearchBuiltinDownSQL())
}
