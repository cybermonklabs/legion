package pgmigrate

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testpg"
)

func TestQuerySemanticsFloatPrecisionUsesPostgreSQLIntegers(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ precision, identity string }{
		{"1", "float4"},
		{"24", "float4"},
		{"2_4", "float4"},
		{"0x18", "float4"},
		{"0X_18", "float4"},
		{"0o30", "float4"},
		{"0O_30", "float4"},
		{"0b1_1000", "float4"},
		{"0B_11000", "float4"},
		{"25", "float8"},
		{"2_5", "float8"},
		{"0x19", "float8"},
		{"0o31", "float8"},
		{"0b11001", "float8"},
		{"53", "float8"},
		{"5_3", "float8"},
		{"0x35", "float8"},
	} {
		t.Run(row.precision, func(t *testing.T) {
			typ := "float(" + row.precision + ")"
			for _, sql := range []string{
				"create function ib_float(" + typ + ") returns integer language sql as 'select 1'",
				"create function ib_float(v " + typ + ") returns integer language sql as 'select 1'",
			} {
				tree, err := parseTree(sql)
				if err != nil || len(tree.GetStmts()) != 1 {
					t.Fatalf("PostgreSQL refuses precision %q: %v", row.precision, err)
				}
				parameters := tree.GetStmts()[0].GetStmt().GetCreateFunctionStmt().GetParameters()
				if len(parameters) != 1 || len(parameters[0].GetFunctionParameter().GetArgType().GetNames()) != 2 {
					t.Fatalf("PostgreSQL did not produce one built-in parameter: %#v", parameters)
				}
				names := parameters[0].GetFunctionParameter().GetArgType().GetNames()
				if names[0].GetString_().GetSval() != "pg_catalog" || names[1].GetString_().GetSval() != row.identity {
					t.Fatalf("PostgreSQL parameter type = %v, want pg_catalog.%s", names, row.identity)
				}
				statements := readsAsLibpgQueryDoes(t, sql)
				if len(statements) == 0 {
					t.Fatal("reader lost the function definition")
				}
				function, ok := statements[0].(CreateFunction)
				if !ok || function.Args != row.identity {
					t.Errorf("function = %#v, want parameter identity %q", statements[0], row.identity)
				}
			}
			sql := "alter table public.ib_float_table add column value " + typ
			statements := readsAsLibpgQueryDoes(t, sql)
			if len(statements) != 1 {
				t.Fatalf("column statements = %#v, want one", statements)
			}
			column, ok := statements[0].(AddColumn)
			if !ok || column.Column.Type != row.identity || column.Column.TypeSchema != "pg_catalog" || !column.Column.Catalog || ReadInPart(column) != "" {
				t.Errorf("column = %#v, want a complete pg_catalog.%s column", statements[0], row.identity)
			}
		})
	}
}

func TestQuerySemanticsFloatOverloadsSurviveBothDefinitionAndCacheOrders(t *testing.T) {
	t.Parallel()
	for _, spelling := range []string{"float(2_4)", "float(0x18)", "float(0o30)", "float(0b11000)"} {
		t.Run(spelling, func(t *testing.T) {
			for _, other := range []string{"real", "double precision"} {
				t.Run(other, func(t *testing.T) {
					for _, warmReverse := range []bool{false, true} {
						name := "forward_cache"
						if warmReverse {
							name = "reverse_cache"
						}
						t.Run(name, func(t *testing.T) {
							var cache FunctionBodies
							orders := []bool{false, true}
							if warmReverse {
								orders = []bool{true, false}
							}
							for _, reverse := range orders {
								first, second := spelling, other
								if reverse {
									first, second = other, spelling
								}
								set := []Migration{
									{Version: 1, SQL: "create or replace function ib_float(" + first + ") returns integer language sql as $body$ insert into public.ib_first values (1) returning id $body$"},
									{Version: 2, SQL: "create or replace function ib_float(" + second + ") returns integer language sql as $body$ insert into public.ib_second values (1) returning id $body$"},
								}
								define := DefinedBelow(set, 3)
								wantBodies := []string{"insert into public.ib_first values (1) returning id", "insert into public.ib_second values (1) returning id"}
								want := []Statement{DML{Writes: []RelationName{{Name: "ib_first"}}}, DML{Writes: []RelationName{{Name: "ib_second"}}}}
								if other == "real" {
									wantBodies, want = wantBodies[1:], want[1:]
								}
								var bodies []string
								for _, definition := range define(RelationName{Name: "ib_float"}) {
									bodies = append(bodies, strings.TrimSpace(definition.Body))
								}
								if !slices.Equal(bodies, wantBodies) {
									t.Errorf("definitions %s then %s = %q, want %q", first, second, bodies, wantBodies)
								}
								followed, err := cache.FollowCalls([]RelationName{{Name: "ib_float"}}, define)
								if err != nil {
									t.Fatal(err)
								}
								var effects []Statement
								for _, effect := range followed {
									effects = append(effects, effect.Statement)
								}
								requireRoleFacts(t, "cached overload effects", effects, want)
							}
						})
					}
				})
			}
		})
	}
}

func TestQuerySemanticsInvalidFloatPrecisionCannotReplaceAnOverload(t *testing.T) {
	t.Parallel()
	for _, modifier := range []string{"()", "(0)", "(54)", "(0x36)", "(0o66)", "(0b110110)", "(2147483648)", "(2_)", "(0x)", "(24, 25)", "(24 + 1)", "(24"} {
		t.Run(modifier, func(t *testing.T) {
			invalid := "create or replace function ib_float(float" + modifier + ") returns integer language sql as 'select 20'"
			if _, err := parseTree(invalid); err == nil {
				t.Fatalf("PostgreSQL accepts the incomplete or out-of-range FLOAT fixture %q", invalid)
			}
			for _, valid := range []string{"real", "double precision"} {
				t.Run(valid, func(t *testing.T) {
					set := []Migration{
						{Version: 1, SQL: "create or replace function ib_float(" + valid + ") returns integer language sql as 'select 10'"},
						{Version: 2, SQL: invalid},
					}
					definitions := DefinedBelow(set, 3)(RelationName{Name: "ib_float"})
					if !slices.ContainsFunc(definitions, func(definition CreateFunction) bool { return strings.TrimSpace(definition.Body) == "select 10" }) {
						t.Errorf("invalid precision replaced the existing %s overload: %#v", valid, definitions)
					}
				})
			}
		})
	}
}

func TestQuerySemanticsCatalogFloatIdentityAgreesWithSource(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := connect(t, ctx, testpg.URL(t))
	for _, typ := range []string{"float(2_4)", "float(0x18)", "float(0o30)", "float(0b11000)"} {
		t.Run(typ, func(t *testing.T) {
			source := "create or replace function ib_float(" + typ + ") returns integer language sql as 'select 10'"
			if _, err := conn.Exec(ctx, source); err != nil {
				t.Fatalf("PostgreSQL refuses valid FLOAT precision: %v", err)
			}
			var catalog string
			if err := conn.QueryRow(ctx, "select pg_get_functiondef('ib_float(real)'::regprocedure)").Scan(&catalog); err != nil {
				t.Fatalf("PostgreSQL did not define the real overload: %v", err)
			}
			for _, sql := range []string{source, catalog} {
				statements, err := ReadStatements(sql)
				if err != nil || len(statements) == 0 {
					t.Fatalf("ReadStatements(%q) = %#v, %v", sql, statements, err)
				}
				function, ok := statements[0].(CreateFunction)
				if !ok || function.Args != "float4" {
					t.Errorf("source/catalog parameter = %#v, want real's float4 identity", statements[0])
				}
			}
		})
	}
	for _, typ := range []string{"float(0)", "float(54)", "float(0x36)", "float()"} {
		if _, err := conn.Exec(ctx, "create or replace function ib_float("+typ+") returns integer language sql as 'select 20'"); err == nil {
			t.Errorf("PostgreSQL accepted invalid precision %s", typ)
		}
	}
	var value int
	if err := conn.QueryRow(ctx, "select ib_float(1::real)").Scan(&value); err != nil || value != 10 {
		t.Fatalf("invalid precision changed the real overload: %d, %v; want 10", value, err)
	}
}
