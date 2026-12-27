package pgmigrate

import (
	"strings"
	"testing"
)

func plTemplateArgument(function, body, stmt string, integer bool) plBodyWant {
	var statement Statement = DynamicSQL{}
	if integer {
		statement = DML{}
	}
	return plBodyWant{
		facts:    []Placed{{Statement: statement, Template: integer, ValueArgs: integer, At: strings.Index(body, stmt)}},
		refused:  !integer,
		followed: []FollowedStatement{{Function: RelationName{Name: function}, Statement: statement, Template: integer}},
	}
}

func TestReadStatementsReadsSQLKeywordExpressionsAsNoPLVariable(t *testing.T) {
	t.Parallel()
	for _, group := range []struct {
		name     string
		keywords []string
	}{
		{name: "sql_value_function", keywords: []string{
			"current_catalog", "current_date", "current_role", "current_schema", "current_time", "current_timestamp",
			"current_user", "localtime", "localtimestamp", "session_user", "system_user", "user",
		}},
		{name: "boolean_constant", keywords: []string{"true", "false"}},
	} {
		t.Run(group.name, func(t *testing.T) {
			for _, keyword := range group.keywords {
				t.Run(keyword, func(t *testing.T) {
					for _, row := range []struct {
						name, declaration, expression string
						integer                       bool
					}{
						{name: "bare_keyword", declaration: keyword + " integer;", expression: keyword},
						{name: "uppercase_keyword", declaration: keyword + " integer;", expression: strings.ToUpper(keyword)},
						{name: "quoted_declaration_bare_keyword", declaration: `"` + keyword + `" integer;`, expression: keyword},
						{name: "quoted_variable", declaration: keyword + " integer;", expression: `"` + keyword + `"`, integer: true},
					} {
						t.Run(row.name, func(t *testing.T) {
							t.Parallel()
							stmt := "execute format('select 1 + %s', " + row.expression + ")"
							body := " declare " + row.declaration + " begin " + stmt + "; end "
							want := plTemplateArgument("ib_keyword", body, stmt, row.integer)
							want.calls = []RelationName{{Name: "format"}}
							requirePLBody(t, "ib_keyword", body, want)
						})
					}
				})
			}
		})
	}
}

func TestReadStatementsBindsImplicitFound(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, body, stmt string }{
		{name: "found_target", body: " begin select true into found; end ", stmt: "select true into found"},
		{name: "strict_found_target", body: " begin select true into strict found; end ", stmt: "select true into strict found"},
		{name: "found_in_scalar_list", body: " declare v integer; begin select 1, true into v, found; end ", stmt: "select 1, true into v, found"},
		{name: "block_qualified_declared_found", body: " <<blk>> declare found integer; begin select 1 into blk.found; end ", stmt: "select 1 into blk.found"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			requirePLBody(t, "ib_found", row.body, plBodyWant{
				facts:    []Placed{{Statement: DML{}, At: strings.Index(row.body, row.stmt)}},
				followed: []FollowedStatement{{Function: RelationName{Name: "ib_found"}, Statement: DML{}}},
			})
		})
	}
	for _, row := range []struct {
		name, declaration, opening string
		integer                    bool
		oracleLimit                string
	}{
		{name: "implicit_found_is_boolean"},
		{name: "declared_integer_shadows_found", declaration: "declare found integer;", integer: true, oracleLimit: plOracleBlockScope},
		{name: "declared_text_shadows_found", declaration: "declare found text;"},
		{name: "inner_integer_found_ends_with_its_block", opening: "declare found integer; begin null; end;"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			stmt := "execute format('select 1 + %s', found)"
			body := " " + row.declaration + " begin " + row.opening + " " + stmt + "; end "
			want := plTemplateArgument("ib_found", body, stmt, row.integer)
			want.calls = []RelationName{{Name: "format"}}
			want.withoutOracle = row.oracleLimit != ""
			requirePLBody(t, "ib_found", body, want)
		})
	}
}

func TestReadStatementsAdmitsCopiedScalarTypesInIntoLists(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, declaration, stmt string }{
		{name: "copied_integer_after_its_source", declaration: "declare v integer; c v%type;", stmt: "select 1, 2 into v, c"},
		{name: "copied_text_before_its_source", declaration: "declare v text; c v%type;", stmt: "select 'a', 'b' into c, v"},
		{name: "copy_of_a_copy", declaration: "declare v integer; c v%type; d c%type;", stmt: "select 1, 2 into c, d"},
		{name: "block_qualified_copy", declaration: "<<blk>> declare v integer; c blk.v%type;", stmt: "select 1, 2 into v, c"},
		{name: "quoted_copy", declaration: `declare "V" integer; c "V"%type;`, stmt: `select 1, 2 into c, "V"`},
		{name: "strict_copied_list", declaration: "declare v integer; c v%type;", stmt: "select 1, 2 into strict c, v"},
		{name: "single_copied_target", declaration: "declare v integer; c v%type;", stmt: "select 1 into c"},
		{name: "copied_array_in_list", declaration: "declare v integer; c v%type[];", stmt: "select 1, array[2] into v, c"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			body := " " + row.declaration + " begin " + row.stmt + "; end "
			requirePLBody(t, "ib_copied", body, plBodyWant{
				facts:    []Placed{{Statement: DML{}, At: strings.Index(body, row.stmt)}},
				followed: []FollowedStatement{{Function: RelationName{Name: "ib_copied"}, Statement: DML{}}},
			})
		})
	}
	for _, row := range []struct {
		name, declaration, stmt string
		libpgQueryAccepts       bool
	}{
		{name: "copied_record_in_list", declaration: "declare v integer; r record; c r%type;", stmt: "select 1, 2 into v, c", libpgQueryAccepts: true},
		{name: "copied_rowtype_in_list", declaration: "declare v integer; c public.ib_source%rowtype;", stmt: "select 1, 2 into v, c"},
		{name: "copied_column_type_is_unproved_in_list", declaration: "declare v integer; c public.ib_source.id%type;", stmt: "select 1, 2 into c, v", libpgQueryAccepts: true},
	} {
		t.Run("refuses_"+row.name, func(t *testing.T) {
			t.Parallel()
			body := " " + row.declaration + " begin " + row.stmt + "; end "
			requirePLBodyRejected(t, "ib_copied", body, row.stmt, row.libpgQueryAccepts)
		})
	}
	t.Run("copied_integer_stays_unproved_for_templates", func(t *testing.T) {
		t.Parallel()
		stmt := "execute format('select 1 + %s', c)"
		body := " declare v integer; c v%type; begin " + stmt + "; end "
		want := plTemplateArgument("ib_copied", body, stmt, false)
		want.calls = []RelationName{{Name: "format"}}
		requirePLBody(t, "ib_copied", body, want)
	})
}
