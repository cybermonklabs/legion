package pgmigrate

import (
	"slices"
	"strings"
	"testing"
)

// FunctionChanges reads each definition and drop of a migration in its order, by the name as
// written and the input argument types that tell overloads apart: a schema-qualified name keeps its
// schema, a quoted name with a dot or a quote stays one part, a quoted type name with a dot stays
// one part apart from a schema's type of the same spelling, OUT and TABLE parameters are no part
// of an overload's identity, a procedure is read as a function is, a drop names its argument types
// or names none, and a text the parser refuses is refused.
func TestFunctionChangesReadsEachDefinitionAndDropInOrder(t *testing.T) {
	t.Parallel()
	sql := `create table things (id bigint);
create function audit.touch(id bigint, out touched boolean) language sql as $$ select true $$;
create or replace function touch(id bigint) returns void language plpgsql as $$ begin end $$;
create function touch(ids bigint[], note text default '') returns void language sql as $$ select $$;
create function "with.dot"() returns setof things language sql as $$ select * from things $$;
create function "esc""aped"() returns table (id bigint) language sql as $$ select id from things $$;
create procedure prune() language sql as $$ delete from things $$;
drop function touch(bigint);
drop routine if exists audit.touch;
create function "s.f"(x "a.b") returns void language sql as $$ select $$;
create function s.f(x a.b) returns void language sql as $$ select $$;`
	changes, err := FunctionChanges(sql)
	if err != nil {
		t.Fatal(err)
	}
	type read struct {
		name, arguments   string
		given, definition bool
	}
	var got []read
	for _, c := range changes {
		got = append(got, read{strings.Join(c.Name, "|"), strings.Join(c.Arguments, ","), c.ArgumentsGiven, c.Definition != ""})
	}
	want := []read{
		{"audit|touch", "pg_catalog.int8", true, true},
		{"touch", "pg_catalog.int8", true, true},
		{"touch", "pg_catalog.int8[],text", true, true},
		{"with.dot", "", true, true},
		{`esc"aped`, "", true, true},
		{"prune", "", true, true},
		{"touch", "pg_catalog.int8", true, false},
		{"audit|touch", "", false, false},
		{"s.f", `"a.b"`, true, true},
		{"s|f", "a.b", true, true},
	}
	if !slices.Equal(got, want) {
		t.Errorf("FunctionChanges read\n%+v\nwant\n%+v", got, want)
	}
	if !strings.HasPrefix(strings.TrimSpace(changes[3].Definition), `create function "with.dot"()`) {
		t.Errorf("the quoted function's definition is %q, want its own statement's text", changes[3].Definition)
	}
	if _, err := FunctionChanges("create function broken( returns void"); err == nil {
		t.Error("a text the parser refuses was read")
	}
}
