package program

import "testing"

// TestAOneRowStopPinsTheWholeStatement holds readStatement's hash, the pin of a one-row stop, to
// the whole parse tree: an edit of a constant changes it, spacing, comments and the case of
// keywords do not, and a statement a one-row stop cannot hold has none.
func TestAOneRowStopPinsTheWholeStatement(t *testing.T) {
	t.Parallel()
	_, pinned, _ := readStatement("select title from rows where key = $1 limit 1")
	if len(pinned) != 16 {
		t.Fatalf("a SELECT hashes to %q, want 16 hexadecimal digits", pinned)
	}
	for _, each := range []struct {
		sql  string
		same bool
	}{
		{sql: "SELECT title\n  FROM rows -- the row\n WHERE key = $1 LIMIT 1", same: true},
		{sql: "select title from rows where key = $1 limit 0"},
		{sql: "select title from rows where key = $2 limit 1"},
		{sql: "select name from rows where key = $1 limit 1"},
	} {
		if _, hash, _ := readStatement(each.sql); (hash == pinned) != each.same {
			t.Errorf("%q hashes to %q beside %q; want the same hash %t", each.sql, hash, pinned, each.same)
		}
	}
	for _, each := range []struct {
		sql      string
		one, pin bool
		insert   string
	}{
		{sql: "select now()", one: true},
		{sql: "select coalesce(count(*), 0) from rows where key = $1", one: true},
		{sql: "select generate_series(1, count(*)) from rows", pin: true},
		{sql: "with a as (select 1) select (select 1 from a)", pin: true},
		{sql: "insert into rows (key) values ($1) returning key", pin: true, insert: "rows"},
		{sql: "insert into public.rows (key) values ($1) returning key", pin: true, insert: "public.rows"},
		{sql: "insert into rows (key) values ($1), ($2) returning key"},
		{sql: "insert into rows (key) values ($1) on conflict do nothing returning key"},
		{sql: "insert into rows (key) select $1 returning key"},
		{sql: "insert into rows (key) values ($1)"},
		{sql: "update rows set key = $1 returning key"},
		{sql: "delete from rows returning key"},
		{sql: "select 1; select 2"},
		{sql: "select from where"},
	} {
		one, hash, insert := readStatement(each.sql)
		if one != each.one || (hash != "") != each.pin || insert != each.insert {
			t.Errorf("%q reads as one row %t with hash %q into %q; want one row %t, a hash %t, into %q", each.sql, one, hash, insert, each.one, each.pin, each.insert)
		}
	}
}
