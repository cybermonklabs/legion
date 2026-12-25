package pgmigrate

import (
	"testing"

	pg_query "github.com/pganalyze/pg_query_go/v6" // allowed: a test file's import is no part of what pgmigrate's callers link
)

func TestATestMayReadTheTypedTree(t *testing.T) {
	_ = pg_query.ParseResult{}
}
