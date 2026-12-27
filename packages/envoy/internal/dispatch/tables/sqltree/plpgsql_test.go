package sqltree

import "testing"

func TestChangesNewRow(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		want       bool
	}{
		{"field", "begin new.n := 1; return new; end", true},
		{"field of a nested block", "begin if new.n > 0 then begin new.n = 1; end; end if; return new; end", true},
		{"element of a field", "begin new.tags[1] := 'a'; return new; end", true},
		{"whole row", "begin new := null; return new; end", true},
		{"into a field", "begin select 1 into new.n; return new; end", true},
		{"into the row", "begin select e.* into new from entries e; return new; end", true},
		{"execute into a field", "begin execute 'select 1' into new.n; return new; end", true},
		{"loop over a field", "begin for new.n in select 1 loop end loop; return new; end", true},
		{"array loop over a field", "declare a int[]; begin foreach new.n in array a loop end loop; return new; end", true},
		{"diagnostics into a field", "begin get diagnostics new.n = row_count; return new; end", true},
		{"a row of its own", "declare r record; begin r := new; r.n := 1; return r; end", true},
		{"a call that makes the row", "begin return jsonb_populate_record(new, '{\"n\": 1}'); end", true},
		{"reads", "begin if new.n = 1 then raise exception 'one'; end if; perform new.n; return new; end", false},
		{"its own variable", "declare n int; begin n := new.n; select 1 into n; return new; end", false},
		{"either row", "begin return coalesce(new, old); end", false},
		{"no row", "begin return null; end", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tree, err := ParsePLpgSQLFunction("create function f() returns trigger language plpgsql as $f$ " + tc.body + " $f$")
			if err != nil {
				t.Fatal(err)
			}
			if got := ChangesNewRow(tree); got != tc.want {
				t.Fatalf("got %t, want %t", got, tc.want)
			}
		})
	}
}
