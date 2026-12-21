package program

import "testing"

// TestAStopPinsTheWholeStatement holds readStatement's hash, the pin of a one-row or a same-read
// stop, to the whole parse tree: an edit of a constant changes it, spacing, comments and the case
// of keywords do not. Every single statement that parses has one, and a one-row stop can hold only
// a SELECT and an INSERT ... RETURNING with no ON CONFLICT of one VALUES row or of an aggregate
// SELECT with no GROUP BY, HAVING, LIMIT or OFFSET.
func TestAStopPinsTheWholeStatement(t *testing.T) {
	t.Parallel()
	_, pinned := readStatement("select title from rows where key = $1 limit 1")
	if len(pinned.Hash) != 16 {
		t.Fatalf("a SELECT hashes to %q, want 16 hexadecimal digits", pinned.Hash)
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
		if _, pin := readStatement(each.sql); (pin.Hash == pinned.Hash) != each.same {
			t.Errorf("%q hashes to %q beside %q; want the same hash %t", each.sql, pin.Hash, pinned.Hash, each.same)
		}
	}
	for _, each := range []struct {
		sql              string
		one, pin, oneRow bool
		insert           string
	}{
		{sql: "select now()", one: true},
		{sql: "select coalesce(count(*), 0) from rows where key = $1", one: true},
		{sql: "select generate_series(1, count(*)) from rows", pin: true, oneRow: true},
		{sql: "with a as (select 1) select (select 1 from a)", pin: true, oneRow: true},
		{sql: "insert into rows (key) values ($1) returning key", pin: true, oneRow: true, insert: "rows"},
		{sql: "insert into public.rows (key) values ($1) returning key", pin: true, oneRow: true, insert: "public.rows"},
		{sql: "insert into rows (key) values ($1), ($2) returning key", pin: true},
		{sql: "insert into rows (key) values ($1) on conflict do nothing returning key", pin: true},
		{sql: "insert into rows (key) values ($1) on conflict (key) do update set key = excluded.key returning key", pin: true},
		{sql: "insert into rows (key) select $1 returning key", pin: true},
		{sql: "insert into rows (key, n) select $1, coalesce(max(n), 0) + 1 from rows where key = $1 returning n", pin: true, oneRow: true, insert: "rows"},
		{sql: "insert into rows (key, n) select $1, coalesce(max(n), 0) + 1 from rows where key = $1 having max(n) > 0 returning n", pin: true},
		{sql: "insert into rows (key, n) select $1, coalesce(max(n), 0) + 1 from rows where key = $1 on conflict do nothing returning n", pin: true},
		{sql: "insert into rows (key, n) select key, max(n) from rows group by key returning n", pin: true},
		{sql: "insert into rows (key, n) select $1, n from rows where key = $1 returning n", pin: true},
		{sql: "insert into rows (key, n) select $1, coalesce(max(n), 0) + 1 from rows where key = $1", pin: true},
		{sql: "insert into rows (key) values ($1)", pin: true},
		{sql: "update rows set key = $1 returning key", pin: true},
		{sql: "delete from rows returning key", pin: true},
		{sql: "select 1; select 2"},
		{sql: "select from where"},
	} {
		one, pin := readStatement(each.sql)
		if one != each.one || (pin.Hash != "") != each.pin || pin.OneRow != each.oneRow || pin.Insert != each.insert {
			t.Errorf("%q reads as one row %t with hash %q, a one-row pin %t, into %q; want one row %t, a hash %t, a one-row pin %t, into %q",
				each.sql, one, pin.Hash, pin.OneRow, pin.Insert, each.one, each.pin, each.oneRow, each.insert)
		}
	}
}
