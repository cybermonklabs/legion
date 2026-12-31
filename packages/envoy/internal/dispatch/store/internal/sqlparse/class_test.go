package sqlparse

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/internal/sqlclass"
)

func TestClassOfKeepsParserEffectsAndErrors(t *testing.T) {
	function := func(name string) sqlclass.Class {
		if name == "write_effect" {
			return sqlclass.Write
		}
		return sqlclass.Read
	}
	for _, row := range []struct {
		sql        string
		class      sqlclass.Class
		parseError bool
	}{
		{"select 1", sqlclass.Read, false},
		{"; -- no statement", sqlclass.Read, false},
		{"with gone as (delete from rows returning id) select * from gone", sqlclass.Write, false},
		{"with gone as (delete from request_keys returning id) insert into request_key_steps select id from gone", sqlclass.Bookkeeping, false},
		{"with gone as (delete from rows returning id) update request_keys set id=1", sqlclass.Write, false},
		{"select * from rows for key share", sqlclass.Lock, false},
		{"select pg_catalog.pg_advisory_xact_lock(1)", sqlclass.Lock, false},
		{`select public."write_effect"()`, sqlclass.Write, false},
		{"select coalesce(write_effect(), 1)", sqlclass.Write, false},
		{"select 1, write_effect()", sqlclass.Write, false},
		{"select 1 union all select write_effect()", sqlclass.Write, false},
		{"select pg_advisory_lock(1) from rows where write_effect()", sqlclass.Write, false},
		{"truncate request_keys, request_key_steps", sqlclass.Bookkeeping, false},
		{"truncate request_keys, rows", sqlclass.Write, false},
		{"copy rows from stdin", sqlclass.Copy, false},
		{"copy (select write_effect()) to stdout", sqlclass.Write, false},
		{"select pg_advisory_lock(1); copy rows from stdin", sqlclass.Copy, false},
		{"update request_keys set id=1; copy rows from stdin", sqlclass.Copy, false},
		{"copy rows from stdin; select write_effect()", sqlclass.Write, false},
		{"show transaction_read_only; set local statement_timeout='5s'", sqlclass.Read, false},
		{"select write_effect.harmless()", sqlclass.Read, false},
		{`select 'FuncCall', '{"intoClause":1}' as "LockingClause", "InsertStmt" from "relation"`, sqlclass.Read, false},
		{"copy rows to stdout", sqlclass.Write, false},
		{"merge into request_keys using rows on false when matched then delete", sqlclass.Bookkeeping, false},
		{"with a as (with b as (delete from rows returning id) select id from b) select id from a", sqlclass.Write, false},
		{"select 1 into made", sqlclass.Write, false},
		{"select 'unterminated", sqlclass.Write, true},
		{"telescope", sqlclass.Write, true},
		{"select '\xff'", sqlclass.Write, true},
		{"select \xff", sqlclass.Write, true},
		{"select \"\xff\"", sqlclass.Write, true},
		{"select 1 -- \xff", sqlclass.Write, true},
		{`select E'\x41\u00e9', U&'\00e9'`, sqlclass.Read, false},
		{`select E'\xff'`, sqlclass.Write, true},
	} {
		got, err := ClassOf(row.sql, function)
		if got != row.class || (err != nil) != row.parseError {
			t.Errorf("ClassOf(%q) = %s, %v; want %s, parse error %t", row.sql, got, err, row.class, row.parseError)
		}
	}
}

func TestAnUnknownStatementKindIsAWrite(t *testing.T) {
	read := func(kind string) bool {
		t.Helper()
		effects, err := readEffects([]byte(`{"stmts":[{"stmt":{"`+kind+`":{}}}]}`), func(string) sqlclass.Class { return sqlclass.Read })
		if err != nil {
			t.Fatal(err)
		}
		return effects.write
	}
	if read("SelectStmt") {
		t.Fatal("a select is a write")
	}
	if !read("SomeNewStmt") {
		t.Fatal("a statement kind that the reader does not know is no write")
	}
}
