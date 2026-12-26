package pgmigrate

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestReadStatementsKeepsCaseDefaultKeys(t *testing.T) {
	t.Parallel()
	for _, expression := range []struct {
		name, sql string
	}{
		{"ordinary_case", "case when true then 1 else 2 end"},
		{"qualified_case", "case when true then null::public.case end"},
		{"qualified_end", "case when true then null::public.end end"},
		{"nested_case", "case when true then case when false then null::public.end else null::public.case end else null::public.case end"},
		{"quoted_names", `case when true then null::public."case" else null::public."end" end`},
		{"nested_parentheses", "case when true then ((null::public.case)) else ((null::public.end)) end"},
		{"parenthesized_case", "((case when true then null::public.case end))"},
		{"ordinary_default", "(1)"},
	} {
		for _, key := range []string{"unique", "primary key"} {
			for _, later := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s/%s/later_%t", expression.name, strings.ReplaceAll(key, " ", "_"), later), func(t *testing.T) {
					sql := "alter table public.ib_child add column v integer default " + expression.sql + " " + key
					if later {
						sql += ", add column after_scope integer"
					}
					defer func() {
						if value := recover(); value != nil {
							t.Fatalf("reader panicked on PostgreSQL-valid inline %s: %v; SQL: %s", key, value, sql)
						}
					}()
					statements := readsAsLibpgQueryDoes(t, sql)
					wantCount := 1
					if later {
						wantCount++
					}
					if len(statements) != wantCount {
						t.Fatalf("read %d statements, want %d: %#v", len(statements), wantCount, statements)
					}
					column, ok := statements[0].(AddColumn)
					if !ok || column.Column.Unique != (key == "unique") || column.Column.PrimaryKey != (key == "primary key") {
						t.Fatalf("read %#v, want the inline %s on v", statements[0], key)
					}
					for _, statement := range statements {
						if why := ReadInPart(statement); why != "" {
							t.Errorf("supported CASE default reads only in part: %q; statement: %#v", why, statement)
						}
					}
					if later {
						last, ok := statements[1].(AddColumn)
						if !ok || last.Column.Name != "after_scope" || last.Column.Unique || last.Column.PrimaryKey {
							t.Errorf("later subcommand reads %#v, want an independent unkeyed after_scope column", statements[1])
						}
					}
				})
			}
		}
	}
}

func TestReadStatementsKeepsCaseDefaultReferences(t *testing.T) {
	t.Parallel()
	for _, expression := range []struct {
		name, sql string
	}{
		{"qualified_case", "case when true then null::public.case end"},
		{"qualified_end", "case when true then null::public.end end"},
		{"nested_case", "case when true then case when false then null::public.end else null::public.case end end"},
		{"quoted_names", `case when true then null::public."case" else null::public."end" end`},
		{"nested_parentheses", "((case when true then ((null::public.case)) end))"},
		{"partial_typed_literal", "date $$2026-01-01$$"},
		{"partial_inside_case", "case when true then date $$2026-01-01$$ else null::public.case end"},
	} {
		for _, parent := range []string{"public.ib_parent", "ib_other.ib_parent", "pg_temp.ib_parent"} {
			for _, form := range []struct {
				name, sql string
			}{
				{"add_last", "alter table public.ib_child add column v date default @default@ references @parent@ (v)"},
				{"add_before_later", "alter table public.ib_child add column v date default @default@ references @parent@ (v), add column after_scope integer"},
				{"create", "create table public.ib_child (v date default @default@ references @parent@ (v))"},
				{"create_inheriting", "create table public.ib_child (v date default @default@ references @parent@ (v)) inherits (public.ib_base)"},
				{"create_partitioned", "create table public.ib_child (v date default @default@ references @parent@ (v)) partition by list (v)"},
			} {
				t.Run(expression.name+"/"+parent+"/"+form.name, func(t *testing.T) {
					sql := strings.ReplaceAll(strings.ReplaceAll(form.sql, "@default@", expression.sql), "@parent@", parent)
					defer func() {
						if value := recover(); value != nil {
							t.Fatalf("reader panicked before retaining a PostgreSQL reference: %v; SQL: %s", value, sql)
						}
					}()
					readsAsLibpgQueryDoes(t, sql)
					assertRelationSyntax(t, sql, sql, nil, false)
				})
			}
		}
	}
}

func TestReadStatementsKeepsAtomicKeywordNamesInsideTheirBody(t *testing.T) {
	t.Parallel()
	for _, expression := range []struct {
		name, sql string
	}{
		{"qualified_case", "null::public.case"},
		{"qualified_end", "null::public.end"},
		{"nested_case", "case when true then case when false then null::public.case else null::public.end end end"},
		{"quoted_names", `case when true then null::public."case" else null::public."end" end`},
		{"nested_parentheses", "((case when true then ((null::public.case)) else ((null::public.end)) end))"},
		{"ordinary_case", "case when true then 1 else 2 end"},
	} {
		t.Run(expression.name, func(t *testing.T) {
			sql := "create function ib_scope() returns void language sql begin atomic select " + expression.sql + "; insert into public.ib_body values (ib_inner()); end; update public.ib_after set v = ib_outer()"
			statements := readsAsLibpgQueryDoes(t, sql)
			if len(statements) != 4 {
				t.Fatalf("read %#v, want the definition, its SELECT and INSERT, then the outer UPDATE", statements)
			}
			reading, err := ReadPieces(sql)
			if err != nil || len(reading.Pieces) != 2 {
				t.Fatalf("ReadPieces gave %d pieces, %v; want the complete definition and the outer UPDATE", len(reading.Pieces), err)
			}
			definition, after := reading.Pieces[0], reading.Pieces[1]
			if definition.Err != nil || after.Err != nil || len(definition.Placed) != 3 || len(after.Placed) != 1 {
				t.Fatalf("body or outer statement escaped its piece: %#v", reading.Pieces)
			}
			tree, err := parseTree(sql)
			if err != nil || len(tree.GetStmts()) != 2 {
				t.Fatalf("PostgreSQL statement boundaries: %v, %v", tree, err)
			}
			texts, err := StatementTexts(sql)
			if err != nil || len(texts) != 2 {
				t.Fatalf("StatementTexts = %q, %v; want the definition and outer UPDATE", texts, err)
			}
			for i, raw := range tree.GetStmts() {
				start, end := int(raw.GetStmtLocation()), len(sql)
				if raw.GetStmtLen() > 0 {
					end = start + int(raw.GetStmtLen())
				}
				want := strings.TrimSpace(sql[start:end])
				piece := reading.Pieces[i]
				if texts[i] != want || piece.Text != want || sql[piece.Start:piece.End] != want {
					t.Errorf("statement %d boundaries: texts=%q piece=%q slice=%q, want PostgreSQL's %q",
						i, texts[i], piece.Text, sql[piece.Start:piece.End], want)
				}
			}
			if !slices.Contains(definition.Calls, RelationName{Name: "ib_inner"}) ||
				slices.Contains(definition.ExecutedCalls, RelationName{Name: "ib_inner"}) ||
				slices.Contains(definition.Calls, RelationName{Name: "ib_outer"}) ||
				!slices.Contains(after.ExecutedCalls, RelationName{Name: "ib_outer"}) {
				t.Errorf("atomic boundary changed dormant or executing calls: definition=%#v after=%#v", definition, after)
			}
			for i, placed := range definition.Placed {
				if placed.InBody != (i > 0) || placed.Function != (i > 0) {
					t.Errorf("definition statement %d has InBody=%t Function=%t, want both %t", i, placed.InBody, placed.Function, i > 0)
				}
			}
			if placed := after.Placed[0]; placed.InBody || placed.Function {
				t.Errorf("outer UPDATE remained in the function body: %#v", placed)
			}
			function, ok := statements[0].(CreateFunction)
			if !ok {
				t.Fatalf("first statement is %#v, want a function definition", statements[0])
			}
			body, calls, err := ReadFunctionBody(function)
			if err != nil {
				t.Fatal(err)
			}
			requireStatements(t, sql, body, []Statement{DML{}, DML{Writes: []RelationName{{Name: "ib_body"}}}})
			if !slices.Contains(calls, RelationName{Name: "ib_inner"}) || slices.Contains(calls, RelationName{Name: "ib_outer"}) {
				t.Errorf("function body calls %v, want ib_inner and not the following statement's ib_outer", calls)
			}
		})
	}
}

func TestReadStatementsRefusesTruncatedScopesAtAnySize(t *testing.T) {
	t.Parallel()
	for _, sql := range []string{
		"alter table ib_child add column v integer default case when true then 1",
		"alter table ib_child add column v integer default case when true then null::public.case",
		"alter table ib_child add column v integer default (1",
		"alter table ib_child add column v integer default array[1, 2",
		"alter table ib_child add column v integer default (1]",
		"alter table ib_child add column v integer default case when true then 1, add column after_scope integer",
		"create table ib_child (v integer default (1)",
		"create function ib_scope() returns void language sql begin atomic select 1;",
		"create function ib_scope() returns void language sql begin atomic select null::public.end;",
		"create function ib_scope() returns void language sql begin atomic select case when true then 1 end;",
		"create function ib_scope() returns void language sql begin atomic select (1; end",
	} {
		t.Run(sql, func(t *testing.T) {
			defer func() {
				if value := recover(); value != nil {
					t.Fatalf("reader panicked instead of refusing an unclosed or mismatched scope: %v", value)
				}
			}()
			if _, err := parseTree(sql); err == nil {
				t.Fatal("PostgreSQL accepts a fixture intended to have an unclosed or mismatched scope")
			}
			check := func(reader string, statements []Placed, err error) {
				t.Helper()
				if err != nil {
					return
				}
				for _, placed := range statements {
					why, fix := AnySizeRefusal(placed)
					if why != "" {
						if fix == "" {
							t.Errorf("%s refuses a broken scope without a fix: %q", reader, why)
						}
						return
					}
				}
				t.Errorf("%s admits an unclosed or mismatched scope at small-table size: %#v", reader, statements)
			}
			statements, err := ReadStatements(sql)
			placed := make([]Placed, len(statements))
			for i, statement := range statements {
				placed[i] = Placed{Statement: statement}
			}
			check("ReadStatements", placed, err)
			reading, err := ReadPieces(sql)
			var pieces []Placed
			for _, piece := range reading.Pieces {
				if piece.Err != nil {
					err = piece.Err
					break
				}
				pieces = append(pieces, piece.Placed...)
			}
			check("ReadPieces", pieces, err)
		})
	}
}

func TestReadStatementsKeepsNamedDoubleTypeIdentity(t *testing.T) {
	t.Parallel()
	for _, typ := range []struct {
		name, sql, schema, catalogName, args string
		catalog                              bool
	}{
		{name: "bare", sql: "double", catalogName: "double", args: "double"},
		{name: "public", sql: "public.double", schema: "public", catalogName: "double", args: "double"},
		{name: "quoted", sql: `"double"`, catalogName: "double", args: "double"},
		{name: "public_quoted", sql: `public."double"`, schema: "public", catalogName: "double", args: "double"},
		{name: "builtin", sql: "double precision", schema: "pg_catalog", catalogName: "float8", args: "float8", catalog: true},
	} {
		for _, form := range []struct {
			name, sql string
		}{
			{"create", "create table public.ib_child (v @type@ references public.ib_parent (v))"},
			{"add", "alter table public.ib_child add column v @type@ references public.ib_parent (v)"},
			{"unnamed_argument", "create function ib_double(@type@) returns @type@ language sql as 'select $1'"},
			{"named_argument", "create function ib_double(v @type@) returns @type@ language sql as 'select v'"},
		} {
			t.Run(typ.name+"/"+form.name, func(t *testing.T) {
				sql := strings.ReplaceAll(form.sql, "@type@", typ.sql)
				statements := readsAsLibpgQueryDoes(t, sql)
				if len(statements) == 0 {
					t.Fatal("the reader lost the declaration")
				}
				switch statement := statements[0].(type) {
				case AddColumn:
					if column := statement.Column; column.TypeSchema != typ.schema || column.Type != typ.catalogName || column.Catalog != typ.catalog {
						t.Errorf("column type is %#v, want schema=%q name=%q catalog=%t", column, typ.schema, typ.catalogName, typ.catalog)
					}
					if !slices.Equal(statement.References, []RelationName{{Name: "ib_parent"}}) {
						t.Errorf("column references %v, want public.ib_parent", statement.References)
					}
				case CreateTable:
					if !slices.Equal(statement.References, []RelationName{{Name: "ib_parent"}}) {
						t.Errorf("creation references %v, want public.ib_parent", statement.References)
					}
				case CreateFunction:
					if statement.Args != typ.args {
						t.Errorf("function argument identity %q, want %q", statement.Args, typ.args)
					}
				default:
					t.Fatalf("read %#v, want a legal type-bearing declaration", statements[0])
				}
				for _, placed := range placedOf(t, sql) {
					if why, fix := AnySizeRefusal(placed); why != "" {
						t.Errorf("legal public named type refused: %q; fix: %q", why, fix)
					}
					if why := ReadInPart(placed.Statement); why != "" {
						t.Errorf("legal type-bearing declaration read only in part: %q", why)
					}
				}
			})
		}
	}
}

func TestReadStatementsKeepsValidCreateTableTail(t *testing.T) {
	t.Parallel()
	const sql = "create table public.ib_child (v integer references public.ib_parent (v)) with (fillfactor = 90) tablespace pg_default"
	readsAsLibpgQueryDoes(t, sql)
	for _, placed := range placedOf(t, sql) {
		if why, fix := AnySizeRefusal(placed); why != "" {
			t.Errorf("valid CREATE TABLE tail refused: %q; fix: %q", why, fix)
		}
		if why := ReadInPart(placed.Statement); why != "" {
			t.Errorf("valid CREATE TABLE tail read only in part: %q", why)
		}
	}
}

func TestReadStatementsKeepsCreatedDoubleColumnASTIdentity(t *testing.T) {
	t.Parallel()
	for _, typ := range []struct {
		sql, schema, name string
	}{
		{"double", "", "double"},
		{"public.double", "public", "double"},
		{`"double"`, "", "double"},
		{`public."double"`, "public", "double"},
		{"double precision", "pg_catalog", "float8"},
	} {
		t.Run(typ.sql, func(t *testing.T) {
			sql := "create table public.ib_child (v " + typ.sql + " references public.ib_parent (v))"
			tree, err := parseTree(sql)
			if err != nil || len(tree.GetStmts()) != 1 {
				t.Fatalf("PostgreSQL AST: %v, %v", tree, err)
			}
			column := tree.GetStmts()[0].GetStmt().GetCreateStmt().GetTableElts()[0].GetColumnDef()
			schema, name, dimensions, modifiers := typeParts(column.GetTypeName())
			if schema != typ.schema || name != typ.name || dimensions != 0 || len(modifiers) != 0 {
				t.Fatalf("PostgreSQL type is %q.%q, dimensions=%d modifiers=%v; want %q.%q",
					schema, name, dimensions, modifiers, typ.schema, typ.name)
			}
			readsAsLibpgQueryDoes(t, sql)
			assertRelationSyntax(t, sql, sql, nil, false)
		})
	}
}
