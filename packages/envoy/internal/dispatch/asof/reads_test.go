package asof_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

// Reads reads a statement as Bind does: one statement whose first word after its WITH list is
// select, values, table or "(", whose list holds no write. A write, a list that writes, two
// statements and a setting are no read, and neither is nothing.
func TestReadsReadsAStatementAsBindDoes(t *testing.T) {
	t.Parallel()
	for statement, reads := range map[string]bool{
		"select 1": true,
		"  -- a comment\n SELECT key FROM issues":        true,
		"with recent as (select 1) select * from recent": true,
		"values (1), (2)":                         true,
		"table issues":                            true,
		"(select 1) union (select 2)":             true,
		"select nextval('a')":                     true,
		"select 1;":                               true,
		"insert into issues (key) values ('A-1')": false,
		"update issues set title = 'x'":           false,
		"delete from issues":                      false,
		"with moved as (delete from issues returning key) select * from moved": false,
		"select 1; select 2":                 false,
		"set local statement_timeout = 1000": false,
		"begin":                              false,
		"":                                   false,
		"-- nothing but a comment":           false,
	} {
		if got := asof.Reads(statement); got != reads {
			t.Errorf("Reads(%q) = %t; want %t", statement, got, reads)
		}
	}
}
