package pgmigrate

import (
	"strings"
	"testing"
)

type plCursorSpelling struct{ name, label, declaration, use string }

func plCursorSpellings() []plCursorSpelling {
	return []plCursorSpelling{
		{name: "plain", declaration: "c cursor for select 1 as id;", use: "c"},
		{name: "parameterized", declaration: "c cursor (k int) for select k as id;", use: "c(1)"},
		{name: "named_argument", declaration: "c cursor (k int) for select k as id;", use: "c(k := 1)"},
		{name: "scroll", declaration: "c scroll cursor for select 1 as id;", use: "c"},
		{name: "no_scroll", declaration: "c no scroll cursor for select 1 as id;", use: "c"},
		{name: "alias_spelled_values", declaration: "c cursor for select 1 as id; values alias for c;", use: "values"},
		{name: "parameterized_alias_spelled_values", declaration: "c cursor (k int) for select k as id; values alias for c;", use: "values(1)"},
		{name: "spaced_arguments_alias_spelled_values", declaration: "c cursor (k int) for select k as id; values alias for c;", use: "values (1)"},
		{name: "ordinary_alias", declaration: "c cursor for select 1 as id; a alias for c;", use: "a"},
		{name: "quoted_cursor", declaration: `"C" cursor for select 1 as id;`, use: `"C"`},
		{name: "quoted_alias", declaration: `c cursor for select 1 as id; "Values" alias for c;`, use: `"Values"`},
		{name: "block_qualified", label: "<<blk>>", declaration: "c cursor for select 1 as id;", use: "blk.c"},
		{name: "block_qualified_parameterized", label: "<<blk>>", declaration: "c cursor (k int) for select k as id;", use: "blk.c(1)"},
		{name: "quoted_block_qualified", label: `<<"Blk">>`, declaration: `"C" cursor for select 1 as id;`, use: `"Blk"."C"`},
		{name: "alias_of_block_qualified_cursor", label: "<<blk>>", declaration: "c cursor for select 1 as id; values alias for blk.c;", use: "values"},
	}
}

func (c plCursorSpelling) body(declared, loop string) string {
	opening := "declare"
	if c.label != "" {
		opening = c.label + " declare"
	}
	return " " + opening + " " + declared + c.declaration + " begin for r in " + c.use + " loop " + loop + " end "
}

func TestReadStatementsGivesCursorForLoopsRecordTargets(t *testing.T) {
	t.Parallel()
	for _, cursor := range plCursorSpellings() {
		t.Run(cursor.name, func(t *testing.T) {
			for _, row := range []struct {
				name, stmt string
				valid      bool
			}{
				{name: "record_field", stmt: "select 2 into r.id", valid: true},
				{name: "quoted_record_field", stmt: `select 2 into "r"."id"`, valid: true},
				{name: "strict_record_field", stmt: "select 2 into strict r.id", valid: true},
				{name: "field_in_scalar_list", stmt: "select 2, 3 into v, r.id", valid: true},
				{name: "whole_record", stmt: "select 2 as id into r", valid: true},
				{name: "whole_record_first_in_scalar_list", stmt: "select 2, 3 into r, v"},
				{name: "whole_record_last_in_scalar_list", stmt: "select 2, 3 into v, r"},
			} {
				t.Run(row.name, func(t *testing.T) {
					body := cursor.body("v integer; ", row.stmt+"; end loop;")
					if !row.valid {
						requirePLBodyRejected(t, "ib_cursor", body, row.stmt, false)
						return
					}
					requirePLBody(t, "ib_cursor", body, plBodyWant{
						facts:    []Placed{{Statement: DML{}, At: strings.Index(body, row.stmt)}},
						followed: []FollowedStatement{{Function: RelationName{Name: "ib_cursor"}, Statement: DML{}}},
					})
				})
			}
		})
	}
}

func TestReadStatementsKeepsCursorLoopRecordsApartFromOuterIntegers(t *testing.T) {
	t.Parallel()
	const template = "execute format('select 1 + %s', r)"
	for _, cursor := range plCursorSpellings() {
		t.Run(cursor.name, func(t *testing.T) {
			t.Run("record_field_shadows_outer_integer", func(t *testing.T) {
				t.Parallel()
				const stmt = "select 2 into r.id"
				body := cursor.body("v integer; r integer; ", stmt+"; end loop;")
				requirePLBody(t, "ib_cursor", body, plBodyWant{
					facts:    []Placed{{Statement: DML{}, At: strings.Index(body, stmt)}},
					followed: []FollowedStatement{{Function: RelationName{Name: "ib_cursor"}, Statement: DML{}}},
				})
			})
			t.Run("refuses_loop_record_in_scalar_list_beside_outer_integer", func(t *testing.T) {
				t.Parallel()
				const stmt = "select 2, 3 into v, r"
				requirePLBodyRejected(t, "ib_cursor", cursor.body("v integer; r integer; ", stmt+"; end loop;"), stmt, false)
			})
			t.Run("loop_record_refuses_outer_integer_template", func(t *testing.T) {
				t.Parallel()
				body := cursor.body("r integer; ", template+"; end loop;")
				requirePLBody(t, "ib_cursor", body, plTemplateArgument("ib_cursor", body, template, false))
			})
			t.Run("outer_integer_template_after_loop", func(t *testing.T) {
				t.Parallel()
				t.Log(plOracleBlockScope)
				body := cursor.body("r integer; ", "null; end loop; "+template+";")
				want := plTemplateArgument("ib_cursor", body, template, true)
				want.withoutOracle = true
				requirePLBody(t, "ib_cursor", body, want)
			})
		})
	}
}

func TestReadStatementsKeepsQueryAndRangeLoopTargets(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, body string
		anchors    []string
		template   string
	}{
		{name: "query_loop_record_field", body: " declare r record; begin for r in select 1 as id loop select 2 into r.id; end loop; end ", anchors: []string{"for r in", "select 2 into r.id"}},
		{name: "values_query_loop", body: " declare r record; begin for r in values (1) loop select 2 into r.column1; end loop; end ", anchors: []string{"for r in", "select 2 into r.column1"}},
		{name: "values_alias_of_integer_is_a_query", body: " declare r record; x integer; values alias for x; begin for r in values (1) loop select 2 into r.column1; end loop; end ", anchors: []string{"for r in", "select 2 into r.column1"}},
		{name: "query_loop_keeps_outer_integer", body: " declare h integer; begin for h in select 1 loop execute format('select 1 + %s', h); end loop; end ", anchors: []string{"for h in"}, template: "execute format('select 1 + %s', h)"},
		{name: "range_loop_scalar_target", body: " declare v integer; begin for i in 1..3 loop select i into v; end loop; end ", anchors: []string{"select i into v"}},
		{name: "reverse_range_loop_scalar_target", body: " declare v integer; begin for i in reverse 3..1 by 1 loop select i into v; end loop; end ", anchors: []string{"select i into v"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var want plBodyWant
			for _, anchor := range row.anchors {
				want.facts = append(want.facts, Placed{Statement: DML{}, At: strings.Index(row.body, anchor)})
				want.followed = append(want.followed, FollowedStatement{Function: RelationName{Name: "ib_loop"}, Statement: DML{}})
			}
			if row.template != "" {
				want.facts = append(want.facts, Placed{Statement: DML{}, Template: true, ValueArgs: true, At: strings.Index(row.body, row.template)})
				want.followed = append(want.followed, FollowedStatement{Function: RelationName{Name: "ib_loop"}, Statement: DML{}, Template: true})
			}
			requirePLBody(t, "ib_loop", row.body, want)
		})
	}
}
