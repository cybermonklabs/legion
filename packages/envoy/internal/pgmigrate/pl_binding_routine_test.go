package pgmigrate

import (
	"slices"
	"testing"
)

const (
	plOracleRoutineLabel    = "PG17 libpg_query uses the first qualified routine-name component as its PL namespace label"
	plOracleRecordParameter = "PG17 libpg_query treats an unqualified record parameter as a scalar without catalog type resolution"
	plOracleTriggerResult   = "PG17 libpg_query recognizes any return-type component named trigger without schema, array, SETOF, modifier or copied-type checks"
	plOracleAliasBinding    = "PG17 libpg_query does not expose ALIAS namespace entries or expression namespace snapshots in its PL JSON"
	plOracleBlockScope      = "PG17 libpg_query PL JSON lists datums without block scope, so same-named datums stay ambiguous to the oracle"
)

type plRoutineVariant struct {
	name        string
	spelling    string
	arguments   string
	result      string
	want        Statement
	template    bool
	args        string
	oracleLimit string
}

type plRoutineContextCase struct {
	name             string
	body             string
	variants         [2]plRoutineVariant
	calls            []RelationName
	implicitReturn   bool
	definitionOrders bool
	sameOverload     bool
	checkArgs        bool
}

func TestFunctionBodiesKeepsRoutineContextInBothCacheOrders(t *testing.T) {
	t.Parallel()
	sink := DML{Writes: []RelationName{{Name: "ib_sink"}}}
	rows := []plRoutineContextCase{
		{name: "parameter_name", body: " begin select 1 into v; end ", variants: [2]plRoutineVariant{{arguments: "v int", want: DML{}}, {arguments: "w int"}}},
		{name: "scalar_and_record_parameter", body: " begin select 1, 2 into r, v; end ", variants: [2]plRoutineVariant{{arguments: "r int, v int", want: DML{}}, {arguments: "r record, v int", oracleLimit: plOracleRecordParameter}}},
		{name: "routine_qualifier", body: " begin select 1 into ib_ctx_a.v; end ", variants: [2]plRoutineVariant{{name: "ib_ctx_a", arguments: "v int", want: DML{}, oracleLimit: plOracleRoutineLabel}, {name: "ib_ctx_b", arguments: "v int"}}},
		{name: "integer_and_text_template_parameter", body: " begin execute format('insert into ib_sink values (%s)', n); end ", variants: [2]plRoutineVariant{{arguments: "n int", want: sink, template: true}, {arguments: "n text", want: DynamicSQL{}}}, calls: []RelationName{{Name: "format"}}},
		{name: "integer_and_unknown_template_parameter", body: " begin execute format('insert into ib_sink values (%s)', n); end ", variants: [2]plRoutineVariant{{arguments: "n int", want: sink, template: true}, {arguments: "w int", want: DynamicSQL{}}}, calls: []RelationName{{Name: "format"}}},
		{name: "trigger_new_field", body: " begin select 1 into new.written_version; end ", variants: [2]plRoutineVariant{{result: "trigger", want: DML{}}, {result: "void"}}},
		{name: "trigger_old_field", body: " begin select 1 into old.written_version; end ", variants: [2]plRoutineVariant{{result: "trigger", want: DML{}}, {result: "void"}}},
		{name: "trigger_folded_new_and_old_fields", body: " begin select 1, 2 into NEW.written_version, OLD.written_version; end ", variants: [2]plRoutineVariant{{result: "TRIGGER", want: DML{}}, {result: "event_trigger"}}},
		{name: "trigger_quoted_record_and_field_names", body: ` begin select 1, 2 into "new"."WrittenVersion", "old"."WrittenVersion"; end `, variants: [2]plRoutineVariant{{result: `"trigger"`, want: DML{}}, {result: `"TRIGGER"`}}},
		{name: "trigger_routine_qualified_new_field", body: " begin select 1 into ib_ctx.new.written_version; end ", variants: [2]plRoutineVariant{{result: "pg_catalog.trigger", want: DML{}, oracleLimit: plOracleRoutineLabel}, {result: "void"}}},
		{name: "trigger_quoted_routine_qualified_old_field", body: ` begin select 1 into "ib_ctx"."old"."written_version"; end `, variants: [2]plRoutineVariant{{result: `"pg_catalog"."trigger"`, want: DML{}, oracleLimit: plOracleRoutineLabel}, {result: "public.trigger", oracleLimit: plOracleTriggerResult}}},
		{name: "trigger_return_schema_case_is_significant", body: " begin select 1 into new.written_version; end ", variants: [2]plRoutineVariant{{result: `pg_catalog."trigger"`, want: DML{}}, {result: `"PG_CATALOG".trigger`, oracleLimit: plOracleTriggerResult}}},
		{name: "trigger_whole_record_target", body: " begin select 1 as written_version into new; end ", variants: [2]plRoutineVariant{{result: "trigger", want: DML{}}, {result: "void"}}},
		{name: "trigger_record_cannot_be_a_scalar_list_item", body: " declare v integer; begin select 1, 2 into new, v; end ", variants: [2]plRoutineVariant{{result: "trigger"}, {result: "void"}}},
		{name: "trigger_uppercase_quoted_new_is_not_implicit", body: ` begin select 1 into "NEW".written_version; end `, variants: [2]plRoutineVariant{{result: "trigger"}, {result: "void"}}},
		{name: "trigger_wrong_routine_qualifier_is_not_implicit", body: " begin select 1 into ib_other.old.written_version; end ", variants: [2]plRoutineVariant{{result: "trigger"}, {result: "void"}}},
		{name: "declared_new_scalar_shadows_trigger_record", body: " declare new integer; v integer; begin select 1, 2 into new, v; end ", variants: [2]plRoutineVariant{{result: "trigger", want: DML{}}, {result: "void", want: DML{}}}},
		{name: "declared_old_scalar_shadows_trigger_record", body: " declare old integer; v integer; begin select 1, 2 into v, old; end ", variants: [2]plRoutineVariant{{result: "trigger", want: DML{}}, {result: "void", want: DML{}}}},
		{name: "dotted_new_ignores_inner_scalar_declaration", body: " declare new integer; begin select 1 into new.written_version; end ", variants: [2]plRoutineVariant{{result: "trigger", want: DML{}}, {result: "void"}}},
		{name: "dotted_old_ignores_inner_scalar_declaration", body: " declare old integer; begin select 1 into old.written_version; end ", variants: [2]plRoutineVariant{{result: "trigger", want: DML{}}, {result: "void"}}},
		{name: "routine_qualifier_bypasses_shadowing_scalar", body: " declare new integer; begin select 1 into ib_ctx.new.written_version; end ", variants: [2]plRoutineVariant{{result: "trigger", want: DML{}, oracleLimit: plOracleRoutineLabel}, {result: "void"}}},
		{name: "quoted_uppercase_declaration_does_not_shadow_new", body: ` declare "NEW" integer; begin select 1 into new.written_version; end `, variants: [2]plRoutineVariant{{result: "trigger", want: DML{}}, {result: "void"}}},
		{name: "block_qualified_scalar_declaration_shadows_new", body: " <<blk>> declare new integer; v integer; begin select 1, 2 into blk.new, v; end ", variants: [2]plRoutineVariant{{result: "trigger", want: DML{}}, {result: "void", want: DML{}}}},
		{name: "declared_new_record_is_valid_without_trigger_context", body: " declare new record; begin select 1 into new.written_version; end ", variants: [2]plRoutineVariant{{result: "trigger", want: DML{}}, {result: "void", want: DML{}}}},
		{name: "declared_old_record_is_valid_without_trigger_context", body: " declare old record; begin select 1 into old.written_version; end ", variants: [2]plRoutineVariant{{result: "trigger", want: DML{}}, {result: "void", want: DML{}}}},
		{name: "setof_trigger_does_not_supply_trigger_records", body: " begin select 1 into new.written_version; end ", variants: [2]plRoutineVariant{{result: "trigger", want: DML{}}, {result: "setof trigger", oracleLimit: plOracleTriggerResult}}},
		{name: "trigger_array_does_not_supply_trigger_records", body: " begin select 1 into old.written_version; end ", variants: [2]plRoutineVariant{{result: "trigger", want: DML{}}, {result: "trigger[]", oracleLimit: plOracleTriggerResult}}},
		{name: "modified_trigger_type_does_not_supply_trigger_records", body: " begin select 1 into new.written_version; end ", variants: [2]plRoutineVariant{{result: "trigger", want: DML{}}, {result: "trigger(1)", oracleLimit: plOracleTriggerResult}}},
		{name: "copied_trigger_type_does_not_supply_trigger_records", body: " begin select 1 into old.written_version; end ", variants: [2]plRoutineVariant{{result: "trigger", want: DML{}}, {result: "ib_source.trigger%type", oracleLimit: plOracleTriggerResult}}},
		{name: "routine_qualified_implicit_found", body: " begin select true into ib_ctx.found; end ", variants: [2]plRoutineVariant{{want: DML{}, oracleLimit: plOracleRoutineLabel}, {name: "ib_other"}}, definitionOrders: true},
		{name: "trigger_tg_op_is_text_not_an_integer_parameter", body: " begin execute format('insert into ib_sink values (%s)', tg_op); end ", variants: [2]plRoutineVariant{{arguments: "tg_op integer", want: sink, template: true}, {result: "trigger", want: DynamicSQL{}}}, calls: []RelationName{{Name: "format"}}, definitionOrders: true},
		{name: "handler_keeps_parameter_type", body: " begin null; exception when others then execute format('insert into ib_sink values (%s)', n); end ", variants: [2]plRoutineVariant{{arguments: "n integer", want: sink, template: true}, {arguments: "n text", want: DynamicSQL{}}}, calls: []RelationName{{Name: "format"}}, definitionOrders: true},
		{name: "handler_text_shadows_integer_parameter", body: " begin null; exception when others then execute format('insert into ib_sink values (%s)', sqlstate); end ", variants: [2]plRoutineVariant{{arguments: "sqlstate integer", want: DynamicSQL{}}, {arguments: "sqlstate text", want: DynamicSQL{}}}, calls: []RelationName{{Name: "format"}}, definitionOrders: true},
		{name: "unquoted_value_keyword_is_not_a_parameter_reference", body: " begin execute format('insert into ib_sink values (%s)', current_schema); end ", variants: [2]plRoutineVariant{{arguments: `"current_schema" integer`, want: DynamicSQL{}}, {arguments: `"current_schema" text`, want: DynamicSQL{}}}, calls: []RelationName{{Name: "format"}}, definitionOrders: true},
		{name: "quoted_value_keyword_is_a_parameter_reference", body: ` begin execute format('insert into ib_sink values (%s)', "current_schema"); end `, variants: [2]plRoutineVariant{{arguments: `"current_schema" integer`, want: sink, template: true}, {arguments: `"current_schema" text`, want: DynamicSQL{}}}, calls: []RelationName{{Name: "format"}}, definitionOrders: true},
	}
	rows = append(rows, generatedPLRoutineContexts()...)
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			check := func(t *testing.T, reader string, got []Statement, want Statement) {
				t.Helper()
				if want == nil {
					requireOutputClassificationRefusal(t, reader, got)
					return
				}
				requireRoleFacts(t, reader, got, []Statement{want})
				_, refused := want.(DynamicSQL)
				for _, statement := range got {
					placed := Placed{Statement: statement, InBody: true, Function: true, At: -1}
					requireRoleRefusal(t, reader, placed, refused)
					if refused {
						requireTemplateRefusal(t, reader, placed, "template")
					}
				}
			}
			var definitions [2]CreateFunction
			for i, variant := range row.variants {
				name := variant.name
				if name == "" {
					name = "ib_ctx"
				}
				spelling := variant.spelling
				if spelling == "" {
					spelling = name
				}
				result := variant.result
				if result == "" {
					result = "void"
				}
				resultClause := " returns " + result
				if row.implicitReturn {
					resultClause = ""
				}
				text := "create function public." + spelling + "(" + variant.arguments + ")" + resultClause + " language plpgsql as $$" + row.body + "$$"
				statements, err := ReadStatements(text)
				if err != nil || len(statements) < 1 {
					t.Fatalf("ReadStatements definition %d = %#v, %v", i, statements, err)
				}
				definition, ok := statements[0].(CreateFunction)
				if !ok || definition.Name != (RelationName{Name: name}) || definition.Language != "plpgsql" || definition.Body != row.body {
					t.Fatalf("ReadStatements definition %d = %#v, want %s's PL/pgSQL body %q", i, statements[0], name, row.body)
				}
				if row.checkArgs && definition.Args != variant.args {
					t.Errorf("ReadStatements definition %d Args = %q, want independently specified %q", i, definition.Args, variant.args)
				}
				if variant.oracleLimit == "" {
					oracle, oracleErr := libpgQueryRead(text)
					if variant.want == nil {
						if oracleErr == nil {
							t.Errorf("libpg_query accepts variant %d with an unbound or nonscalar INTO target: %#v", i, oracle.statements)
						}
					} else if oracleErr != nil {
						t.Errorf("libpg_query refuses variant %d: %v", i, oracleErr)
					} else if len(oracle.statements) == 0 {
						t.Errorf("libpg_query loses variant %d's definition", i)
					} else {
						requireRoleFacts(t, "libpg_query definition", oracle.statements[:1], []Statement{CreateFunction{Name: definition.Name, Args: definition.Args, Language: "plpgsql", Body: row.body}})
						requireRoleFacts(t, "libpg_query body", oracle.statements[1:], []Statement{variant.want})
					}
				} else {
					t.Logf("variant %d oracle limit: %s", i, variant.oracleLimit)
				}
				definitions[i] = definition
				check(t, "ReadStatements body", statements[1:], variant.want)
				body, calls, err := ReadFunctionBody(definition)
				if err != nil {
					t.Fatalf("ReadFunctionBody definition %d: %v", i, err)
				}
				check(t, "ReadFunctionBody", body, variant.want)
				if !slices.Equal(calls, row.calls) {
					t.Errorf("ReadFunctionBody definition %d calls = %#v, want %#v", i, calls, row.calls)
				}
				reading, err := ReadPieces(text)
				if err != nil || len(reading.Pieces) != 1 || reading.Pieces[0].Err != nil {
					t.Fatalf("ReadPieces definition %d = %#v, %v", i, reading, err)
				}
				piece := reading.Pieces[0]
				if len(piece.Placed) == 0 {
					t.Fatalf("ReadPieces definition %d loses its declaration", i)
				}
				var pieceBody []Statement
				for _, placed := range piece.Placed[1:] {
					pieceBody = append(pieceBody, placed.Statement)
					if !placed.InBody || !placed.Function || placed.At != -1 || placed.Template != variant.template {
						t.Errorf("ReadPieces definition %d body placement = %#v", i, placed)
					}
				}
				check(t, "ReadPieces body", pieceBody, variant.want)
			}
			for _, order := range []struct {
				name    string
				indices [2]int
			}{
				{name: "admitted_first", indices: [2]int{0, 1}},
				{name: "refused_first", indices: [2]int{1, 0}},
			} {
				t.Run(order.name, func(t *testing.T) {
					var bodies FunctionBodies
					for _, i := range order.indices {
						definition := definitions[i]
						followed, err := bodies.FollowCalls([]RelationName{definition.Name}, func(call RelationName) []CreateFunction {
							if call == definition.Name {
								return []CreateFunction{definition}
							}
							return nil
						})
						if err != nil {
							t.Fatalf("FollowCalls definition %d: %v", i, err)
						}
						var facts []Statement
						for _, fact := range followed {
							facts = append(facts, fact.Statement)
							if fact.Function != definition.Name || fact.Template != row.variants[i].template || fact.Retained {
								t.Errorf("FollowCalls definition %d placement = %#v", i, fact)
							}
						}
						check(t, "FollowCalls", facts, row.variants[i].want)
					}
					if !row.definitionOrders {
						return
					}
					var overloads Overloads
					for _, i := range order.indices {
						overloads.Read(definitions[i])
					}
					indices := order.indices[:]
					if row.sameOverload {
						indices = indices[1:]
					}
					var roots []RelationName
					for _, i := range indices {
						if !slices.Contains(roots, definitions[i].Name) {
							roots = append(roots, definitions[i].Name)
						}
					}
					followed, err := FollowCalls(roots, overloads.Define)
					if err != nil || len(followed) != len(indices) {
						t.Fatalf("FollowCalls of ordered definitions = %#v, %v; want %d body readings", followed, err, len(indices))
					}
					for j, i := range indices {
						fact := followed[j]
						if fact.Function != definitions[i].Name || fact.Template != row.variants[i].template || fact.Retained {
							t.Errorf("ordered definition %d placement = %#v", i, fact)
						}
						check(t, "FollowCalls of ordered definitions", []Statement{fact.Statement}, row.variants[i].want)
					}
				})
			}
		})
	}
}

func generatedPLRoutineContexts() []plRoutineContextCase {
	var rows []plRoutineContextCase
	for _, mode := range []struct{ name, spelling string }{
		{name: "implicit"}, {name: "in", spelling: "in "}, {name: "inout", spelling: "inout "}, {name: "in_out", spelling: "in out "},
	} {
		for _, binding := range []struct{ name, parameter, expression, declaration, oracleLimit string }{
			{name: "named", parameter: "int4", expression: "int4"},
			{name: "positional", parameter: "int4", expression: "n", declaration: "declare n alias for $1;", oracleLimit: plOracleAliasBinding},
			{name: "quoted_name", parameter: `"Int4"`, expression: `"Int4"`},
			{name: "quoted_positional", parameter: `"Int4"`, expression: "n", declaration: "declare n alias for $1;", oracleLimit: plOracleAliasBinding},
		} {
			rows = append(rows, plRoutineContextCase{name: "complete_mode_" + mode.name + "_" + binding.name, body: " " + binding.declaration + " begin execute format('insert into ib_sink values (%s)', " + binding.expression + "); end ", variants: [2]plRoutineVariant{{arguments: mode.spelling + binding.parameter + " integer", want: DML{Writes: []RelationName{{Name: "ib_sink"}}}, template: true, args: "int4", oracleLimit: binding.oracleLimit}, {arguments: mode.spelling + binding.parameter + " text", want: DynamicSQL{}, args: "text", oracleLimit: binding.oracleLimit}}, calls: []RelationName{{Name: "format"}}, implicitReturn: mode.name == "inout" || mode.name == "in_out", definitionOrders: true, checkArgs: true})
		}
	}
	for _, typ := range []struct{ name, spelling string }{
		{name: "qualified_quoted", spelling: `public."int"`}, {name: "catalog_deparsed_quoted", spelling: `"int"`},
		{name: "qualified_unquoted", spelling: "public.int4"}, {name: "modified", spelling: "numeric(8, 0)"},
		{name: "array", spelling: "integer[]"}, {name: "copied", spelling: "public.ib_source.id%type"},
	} {
		for _, binding := range []struct{ name, expression, declaration, oracleLimit string }{
			{name: "named", expression: "n"},
			{name: "positional", expression: "v", declaration: "declare v alias for $1;", oracleLimit: plOracleAliasBinding},
		} {
			rows = append(rows, plRoutineContextCase{name: "complete_type_" + typ.name + "_" + binding.name, body: " " + binding.declaration + " begin execute format('insert into ib_sink values (%s)', " + binding.expression + "); end ", variants: [2]plRoutineVariant{{arguments: "n integer", want: DML{Writes: []RelationName{{Name: "ib_sink"}}}, template: true, oracleLimit: binding.oracleLimit}, {arguments: "n " + typ.spelling, want: DynamicSQL{}, oracleLimit: binding.oracleLimit}}, calls: []RelationName{{Name: "format"}}, definitionOrders: true})
		}
	}
	for _, binding := range []struct {
		name, body   string
		variants     [2]plRoutineVariant
		sameOverload bool
	}{
		{name: "direct_positional_target", body: " begin select 1 into $1; end ", variants: [2]plRoutineVariant{{arguments: "v integer", want: DML{}}, {}}},
		{name: "second_positional_target", body: " begin select 1 into $2; end ", variants: [2]plRoutineVariant{{arguments: "v integer, w integer", want: DML{}}, {arguments: "v integer"}}},
		{name: "quoted_routine_qualifier", body: ` begin select 1 into "Ctx"."V"; end `, variants: [2]plRoutineVariant{{name: "Ctx", spelling: `"Ctx"`, arguments: `"V" integer`, want: DML{}, oracleLimit: plOracleRoutineLabel}, {name: "ctx", spelling: `"ctx"`, arguments: `"V" integer`}}},
		{name: "quoted_parameter_qualifier", body: ` begin select 1 into "ib_ctx"."V"; end `, variants: [2]plRoutineVariant{{arguments: `"V" integer`, want: DML{}, oracleLimit: plOracleRoutineLabel}, {arguments: `"v" integer`}}, sameOverload: true},
		{name: "block_qualifier_case", body: ` <<"Scope">> declare r alias for $1; begin select 1 into "Scope".r.id; end `, variants: [2]plRoutineVariant{{arguments: "p record", want: DML{}, oracleLimit: plOracleRecordParameter}, {arguments: "p integer"}}},
	} {
		rows = append(rows, plRoutineContextCase{name: binding.name, body: binding.body, variants: binding.variants, definitionOrders: true, sameOverload: binding.sameOverload})
	}
	return rows
}

func TestReadStatementsKeepsCompletePLParameterListBoundaries(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, parameters, result string }{
		{name: "default_value", parameters: "v integer default 1", result: " returns void"},
		{name: "equals_default", parameters: "v integer = 1", result: " returns void"},
		{name: "comma_in_default", parameters: "v integer default coalesce(null, 1)", result: " returns void"},
		{name: "keyword_parameter_named_default", parameters: `"default" integer, v integer default 1`, result: " returns void"},
		{name: "inout_without_returns", parameters: "in out v integer"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const body = " begin select 1 into v; end "
			text := "create function public.ib_boundary(" + row.parameters + ")" + row.result + " language plpgsql as $$" + body + "$$"
			after := unsafeFollowingAlter()
			statements := readsAsLibpgQueryDoes(t, text)
			if len(statements) != 2 {
				t.Fatalf("ReadStatements = %#v, want a definition and its body", statements)
			}
			definition, ok := statements[0].(CreateFunction)
			if !ok || definition.Body != body {
				t.Fatalf("definition = %#v, want the complete PL body", statements[0])
			}
			requireRolePieces(t, text + ";\n" + after.text + ";", []rolePieceWant{
				{text: text, placed: []Placed{{Statement: definition}, {Statement: DML{}, InBody: true, Function: true, At: -1}}}, after,
			})
			got, _, err := ReadFunctionBody(definition)
			if err != nil {
				t.Fatal(err)
			}
			requireRoleFacts(t, "ReadFunctionBody", got, []Statement{DML{}})
		})
	}
	for _, row := range []struct {
		name, signature string
		grammarAccepts  bool
	}{
		{name: "named_setof_parameter", signature: "(v setof integer) returns void", grammarAccepts: true},
		{name: "unnamed_setof_parameter", signature: "(setof integer) returns void", grammarAccepts: true},
		{name: "in_setof_parameter", signature: "(in v setof integer) returns void", grammarAccepts: true},
		{name: "trailing_parameter_comma", signature: "(v integer,) returns void"},
		{name: "default_without_value", signature: "(v integer default) returns void"},
		{name: "equals_without_value", signature: "(v integer =) returns void"},
		{name: "default_before_comma", signature: "(v integer default, w integer) returns void"},
		{name: "returns_table_trailing_comma", signature: "() returns table (v integer,)"},
		{name: "returns_table_default", signature: "() returns table (v integer default 1)"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			text := "create function public.ib_boundary" + row.signature + " language plpgsql as $$ begin select 1 into v; end $$"
			if _, err := parseTree(text); (err == nil) != row.grammarAccepts {
				t.Fatalf("PostgreSQL grammar accepts=%t, want %t: %v", err == nil, row.grammarAccepts, err)
			}
			forEachFollowingAlter(t, func(t *testing.T, after rolePieceWant) {
				requireRoleRejection(t, " \n" + text + ";\n" + after.text + ";", text, after, func(reader string, statements []Statement) {
					requireOutputClassificationRefusal(t, reader, statements)
				}, Placed{})
			})
		})
	}
}
