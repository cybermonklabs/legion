package pgmigrate

import (
	"context"
	"slices"
	"testing"

	pg_query "github.com/pganalyze/pg_query_go/v6"
	"github.com/sjawhar/envoy/internal/testpg"
)

func requireQuerySemanticsSetting(t *testing.T, reader string, placed []Placed, role bool, remedy string) {
	t.Helper()
	if len(placed) != 1 {
		t.Errorf("%s = %#v, want one setting operation", reader, placed)
		return
	}
	setting, ok := placed[0].Statement.(NoTable)
	if !ok || setting.ChangesRole != role {
		t.Errorf("%s = %#v, want NoTable with ChangesRole=%t", reader, placed[0].Statement, role)
	}
	why, fix := AnySizeRefusal(placed[0])
	if remedy == "" {
		if why != "" || fix != "" {
			t.Errorf("%s refuses a supported setting operation: %q; %q", reader, why, fix)
		}
	} else if why == "" || fix != remedy {
		t.Errorf("%s refusal = (%q, %q), want a guarded setting and remedy %q", reader, why, fix, remedy)
	}
}

func TestQuerySemanticsSetSchemaMeansSearchPath(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, sql string
		role      bool
	}{
		{"role", "alter role ib_reader set schema 'ib_other'", true},
		{"user", "alter user ib_reader set schema 'ib_other'", true},
		{"database", "alter database ib_database set schema 'ib_other'", false},
		{"role_database", "alter role ib_reader in database ib_database set schema 'ib_other'", true},
		{"user_database", "alter user ib_reader in database ib_database set schema 'ib_other'", true},
		{"escaped_schema_value", "alter role ib_reader set schema E'ib_other'", true},
		{"dollar_schema_value", "alter database ib_database set schema $schema$ib_other$schema$", false},
		{"set_schema", "set schema 'ib_other'", false},
		{"set_local_schema", "set local schema 'ib_other'", false},
		{"set_session_schema", "set session schema 'ib_other'", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			tree, err := parseTree(row.sql)
			if err != nil || len(tree.GetStmts()) != 1 {
				t.Fatalf("PostgreSQL refuses the setting fixture: %v", err)
			}
			node := tree.GetStmts()[0].GetStmt()
			setting := node.GetAlterRoleSetStmt().GetSetstmt()
			if !row.role {
				setting = node.GetAlterDatabaseSetStmt().GetSetstmt()
			}
			if node.GetVariableSetStmt() != nil {
				setting = node.GetVariableSetStmt()
			}
			if setting.GetName() != "search_path" {
				t.Fatalf("PostgreSQL setting identity = %q, want search_path", setting.GetName())
			}
			for _, source := range []string{row.sql, "do $body$ begin " + row.sql + "; end $body$"} {
				statements, err := ReadStatements(source)
				if err != nil {
					t.Fatal(err)
				}
				placed := make([]Placed, len(statements))
				for i, statement := range statements {
					placed[i] = Placed{Statement: statement}
				}
				requireQuerySemanticsSetting(t, "ReadStatements", placed, row.role, fixPublic)
				statements, _, err = ReadStatementsAndCalls(source)
				if err != nil {
					t.Fatal(err)
				}
				placed = make([]Placed, len(statements))
				for i, statement := range statements {
					placed[i] = Placed{Statement: statement}
				}
				requireQuerySemanticsSetting(t, "ReadStatementsAndCalls", placed, row.role, fixPublic)
				reading, err := ReadPieces(source)
				if err != nil || len(reading.Pieces) != 1 || reading.Pieces[0].Err != nil {
					t.Fatalf("ReadPieces = %#v, %v", reading, err)
				}
				requireQuerySemanticsSetting(t, "ReadPieces", reading.Pieces[0].Placed, row.role, fixPublic)
			}
			for _, language := range []string{"sql", "plpgsql"} {
				body := row.sql
				if language == "plpgsql" {
					body = "begin " + row.sql + "; end"
				}
				statements, _, err := ReadFunctionBody(CreateFunction{Name: RelationName{Name: "ib_schema_setting"}, Language: language, Body: body})
				if err != nil {
					t.Fatal(err)
				}
				placed := make([]Placed, len(statements))
				for i, statement := range statements {
					placed[i] = Placed{Statement: statement, InBody: true, Function: true}
				}
				requireQuerySemanticsSetting(t, "ReadFunctionBody "+language, placed, row.role, fixPublic)
			}
		})
	}
}

func requireQuerySemanticsRoutineSchema(t *testing.T, reader string, placed []Placed, move bool) {
	t.Helper()
	if len(placed) != 1 {
		t.Errorf("%s = %#v, want one routine alteration", reader, placed)
		return
	}
	function := RelationName{Name: "ib_routine"}
	if move {
		statement, ok := placed[0].Statement.(RenameFunction)
		if !ok || statement.Function != function || statement.To != (RelationName{Schema: "ib_other", Name: "ib_routine"}) {
			t.Errorf("%s = %#v, want ib_routine moved to ib_other", reader, placed[0].Statement)
		}
	} else {
		statement, ok := placed[0].Statement.(AlterFunction)
		if !ok || statement.Function != function {
			t.Errorf("%s = %#v, want an option change on ib_routine", reader, placed[0].Statement)
		}
	}
	why, fix := AnySizeRefusal(placed[0])
	if move {
		if why == "" || fix == "" {
			t.Errorf("%s admits a routine schema move: refusal (%q, %q)", reader, why, fix)
		}
	} else if why != "" || fix != "" {
		t.Errorf("%s refuses a routine-local search_path option: (%q, %q)", reader, why, fix)
	}
}

func TestQuerySemanticsRoutineSetSchemaDistinguishesStringAndIdentifier(t *testing.T) {
	t.Parallel()
	for _, routine := range []struct {
		spelling string
		object   pg_query.ObjectType
	}{
		{"function", pg_query.ObjectType_OBJECT_FUNCTION},
		{"procedure", pg_query.ObjectType_OBJECT_PROCEDURE},
		{"routine", pg_query.ObjectType_OBJECT_ROUTINE},
	} {
		for _, value := range []struct {
			name, sql string
			move      bool
		}{
			{"string", "'ib_other'", false},
			{"escaped_string", "E'ib_other'", false},
			{"dollar_string", "$schema$ib_other$schema$", false},
			{"identifier", "ib_other", true},
			{"quoted_identifier", `"ib_other"`, true},
		} {
			t.Run(routine.spelling+"_"+value.name, func(t *testing.T) {
				sql := "alter " + routine.spelling + " public.ib_routine() set schema " + value.sql
				tree, err := parseTree(sql)
				if err != nil || len(tree.GetStmts()) != 1 {
					t.Fatalf("PostgreSQL refuses the routine fixture: %v", err)
				}
				node := tree.GetStmts()[0].GetStmt()
				if value.move {
					move := node.GetAlterObjectSchemaStmt()
					if move == nil || move.GetObjectType() != routine.object || move.GetNewschema() != "ib_other" {
						t.Fatalf("PostgreSQL schema move = %v, want %s moved to ib_other", move, routine.spelling)
					}
				} else {
					alter := node.GetAlterFunctionStmt()
					if alter == nil || alter.GetObjtype() != routine.object || len(alter.GetActions()) != 1 {
						t.Fatalf("PostgreSQL routine alteration = %v, want one %s option", alter, routine.spelling)
					}
					option := alter.GetActions()[0].GetDefElem()
					setting := option.GetArg().GetVariableSetStmt()
					if option.GetDefname() != "set" || setting.GetName() != "search_path" || len(setting.GetArgs()) != 1 ||
						setting.GetArgs()[0].GetAConst().GetSval().GetSval() != "ib_other" {
						t.Fatalf("PostgreSQL routine option = %v, want search_path = ib_other", option)
					}
				}
				for _, reader := range []struct {
					name string
					read func(string) ([]Statement, error)
				}{
					{"libpg_query", libpgQueryStatements},
					{"ReadStatements", ReadStatements},
					{"ReadStatementsAndCalls", func(sql string) ([]Statement, error) {
						statements, _, err := ReadStatementsAndCalls(sql)
						return statements, err
					}},
				} {
					statements, err := reader.read(sql)
					if err != nil {
						t.Fatalf("%s: %v", reader.name, err)
					}
					placed := make([]Placed, len(statements))
					for i, statement := range statements {
						placed[i] = Placed{Statement: statement}
					}
					requireQuerySemanticsRoutineSchema(t, reader.name, placed, value.move)
				}
				reading, err := ReadPieces(sql)
				if err != nil || len(reading.Pieces) != 1 || reading.Pieces[0].Err != nil {
					t.Fatalf("ReadPieces = %#v, %v", reading, err)
				}
				requireQuerySemanticsRoutineSchema(t, "ReadPieces", reading.Pieces[0].Placed, value.move)
			})
		}
	}
}

func TestQuerySemanticsRoutineSetSchemaRefusesUnreadableValues(t *testing.T) {
	t.Parallel()
	for _, spelling := range []string{"function", "procedure", "routine"} {
		for _, value := range []struct {
			name, sql string
			parseable bool
		}{
			{"missing", "", false},
			{"unicode_string", ` U&'ib_oth\0065r'`, true},
		} {
			t.Run(spelling+"_"+value.name, func(t *testing.T) {
				sql := "alter " + spelling + " public.ib_routine() set schema" + value.sql
				tree, err := parseTree(sql)
				if (err == nil) != value.parseable {
					t.Fatalf("PostgreSQL parses=%t, want %t: %v", err == nil, value.parseable, err)
				}
				if value.parseable {
					if len(tree.GetStmts()) != 1 {
						t.Fatalf("PostgreSQL parsed %d statements, want one", len(tree.GetStmts()))
					}
					actions := tree.GetStmts()[0].GetStmt().GetAlterFunctionStmt().GetActions()
					if len(actions) != 1 {
						t.Fatalf("PostgreSQL routine options = %v, want one search_path setting", actions)
					}
					setting := actions[0].GetDefElem().GetArg().GetVariableSetStmt()
					if setting.GetName() != "search_path" || len(setting.GetArgs()) != 1 ||
						setting.GetArgs()[0].GetAConst().GetSval().GetSval() != "ib_other" {
						t.Fatalf("PostgreSQL decoded setting = %v, want search_path = ib_other", setting)
					}
				}
				requireRefused := func(reader string, statements []Statement, err error) {
					t.Helper()
					if err != nil {
						return
					}
					if len(statements) != 1 {
						t.Errorf("%s = %#v, want one refused routine alteration", reader, statements)
						return
					}
					why, fix := AnySizeRefusal(Placed{Statement: statements[0]})
					if why == "" || fix == "" {
						t.Errorf("%s admits an unreadable schema value: %#v, refusal (%q, %q)", reader, statements[0], why, fix)
					}
				}
				statements, err := libpgQueryStatements(sql)
				requireRefused("libpg_query", statements, err)
				statements, err = ReadStatements(sql)
				requireRefused("ReadStatements", statements, err)
				statements, _, err = ReadStatementsAndCalls(sql)
				requireRefused("ReadStatementsAndCalls", statements, err)
				reading, err := ReadPieces(sql)
				if err == nil {
					if len(reading.Pieces) != 1 {
						t.Fatalf("ReadPieces = %#v, want one refused piece", reading)
					}
					piece := reading.Pieces[0]
					statements = nil
					for _, placed := range piece.Placed {
						statements = append(statements, placed.Statement)
					}
					requireRefused("ReadPieces", statements, piece.Err)
				}
			})
		}
	}
}

func TestQuerySemanticsRoutineSetSchemaLiteralTemplateRemainsRefused(t *testing.T) {
	t.Parallel()
	for _, spelling := range []string{"function", "procedure", "routine"} {
		t.Run(spelling, func(t *testing.T) {
			source, literal, _ := renderRelationSyntaxFormat(t, "alter "+spelling+" public.ib_routine() set schema %L", "plain", "integer")
			tree, err := parseTree(literal)
			if err != nil || len(tree.GetStmts()) != 1 || tree.GetStmts()[0].GetStmt().GetAlterFunctionStmt() == nil {
				t.Fatalf("PostgreSQL refuses the concrete routine option: %v", err)
			}
			for _, reader := range []struct {
				name string
				read func(string) ([]Statement, error)
			}{
				{"libpg_query", libpgQueryStatements},
				{"ReadStatements", ReadStatements},
				{"ReadStatementsAndCalls", func(sql string) ([]Statement, error) {
					statements, _, err := ReadStatementsAndCalls(sql)
					return statements, err
				}},
			} {
				statements, err := reader.read(source)
				if err != nil || len(statements) != 1 {
					t.Fatalf("%s = %#v, %v; want one template refusal", reader.name, statements, err)
				}
				requireTemplateRefusal(t, reader.name, Placed{Statement: statements[0]}, "template")
			}
			reading, err := ReadPieces(source)
			if err != nil || len(reading.Pieces) != 1 || reading.Pieces[0].Err != nil || len(reading.Pieces[0].Placed) != 1 {
				t.Fatalf("ReadPieces = %#v, %v; want one template refusal", reading, err)
			}
			requireTemplateRefusal(t, "ReadPieces", reading.Pieces[0].Placed[0], "template")
		})
	}
}

func TestQuerySemanticsRoutineSetSchemaCatalogSeparatesOptionsAndMoves(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := connect(t, ctx, testpg.URL(t))
	if _, err := conn.Exec(ctx, `create schema ib_other;
		create function public.ib_function() returns integer language sql as 'select 1';
		create procedure public.ib_procedure() language sql as 'select 1'`); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		spelling, name, kind, value, move string
	}{
		{"function", "ib_function", "f", "'ib_other'", "ib_other"},
		{"procedure", "ib_procedure", "p", "E'ib_other'", `"ib_other"`},
		{"routine", "ib_function", "f", "$schema$ib_other$schema$", `"ib_other"`},
	} {
		t.Run(row.spelling, func(t *testing.T) {
			if _, err := conn.Exec(ctx, "alter "+row.spelling+" public."+row.name+"() reset all"); err != nil {
				t.Fatal(err)
			}
			var oid, namespace uint32
			var kind string
			var options []string
			if err := conn.QueryRow(ctx, `select oid, pronamespace, prokind::text, proconfig
				from pg_proc where oid = $1::regprocedure`, "public."+row.name+"()").Scan(&oid, &namespace, &kind, &options); err != nil {
				t.Fatal(err)
			}
			if kind != row.kind || len(options) != 0 {
				t.Fatalf("routine before SET SCHEMA: kind=%q, proconfig=%q; want %q and no options", kind, options, row.kind)
			}
			readCatalog := func(wantSchema string, wantNamespace uint32) {
				t.Helper()
				var gotNamespace uint32
				var schema, gotKind string
				var gotOptions []string
				if err := conn.QueryRow(ctx, `select p.pronamespace, n.nspname, p.prokind::text, p.proconfig
					from pg_proc p join pg_namespace n on n.oid = p.pronamespace where p.oid = $1`, oid).Scan(&gotNamespace, &schema, &gotKind, &gotOptions); err != nil {
					t.Fatal(err)
				}
				if gotNamespace != wantNamespace || schema != wantSchema || gotKind != row.kind ||
					!slices.Equal(gotOptions, []string{"search_path=ib_other"}) {
					t.Errorf("routine catalog = (namespace %d, schema %q, kind %q, options %q), want (%d, %q, %q, [search_path=ib_other])",
						gotNamespace, schema, gotKind, gotOptions, wantNamespace, wantSchema, row.kind)
				}
			}
			if _, err := conn.Exec(ctx, "alter "+row.spelling+" public."+row.name+"() set schema "+row.value); err != nil {
				t.Fatal(err)
			}
			readCatalog("public", namespace)
			var targetNamespace uint32
			if err := conn.QueryRow(ctx, "select oid from pg_namespace where nspname = 'ib_other'").Scan(&targetNamespace); err != nil {
				t.Fatal(err)
			}
			if _, err := conn.Exec(ctx, "alter "+row.spelling+" public."+row.name+"() set schema "+row.move); err != nil {
				t.Fatal(err)
			}
			readCatalog("ib_other", targetNamespace)
			if _, err := conn.Exec(ctx, "alter "+row.spelling+" ib_other."+row.name+"() set schema public"); err != nil {
				t.Fatal(err)
			}
			readCatalog("public", namespace)
		})
	}
	if _, err := conn.Exec(ctx, "alter function public.ib_function() set schema"); err == nil {
		t.Fatal("PostgreSQL accepts SET SCHEMA without a string or identifier value")
	}
}

func TestQuerySemanticsSettingIdentifierAndValueSlotsStaySupported(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, template string
		role           bool
	}{
		{"role", "alter role %I set statement_timeout = %L", true},
		{"user", "alter user %I set statement_timeout = %L", true},
		{"role_database", "alter role %I in database %I set statement_timeout = %L", true},
		{"user_database", "alter user %I in database %I set statement_timeout = %L", true},
		{"database", "alter database %I set statement_timeout = %L", false},
		{"create_user", "create user %I nologin", true},
		{"create_user_without_options", "create user %I", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, profile := range []string{"plain", "quoted", "database_keyword"} {
				t.Run(profile, func(t *testing.T) {
					source, literal, _ := renderRelationSyntaxFormat(t, row.template, profile, "integer")
					if _, err := parseTree(literal); err != nil {
						t.Fatalf("PostgreSQL refuses independent identifier/value rendering %q: %v", literal, err)
					}
					for _, sql := range []string{literal, source} {
						reading, err := ReadPieces(sql)
						if err != nil || len(reading.Pieces) != 1 || reading.Pieces[0].Err != nil {
							t.Fatalf("ReadPieces(%q) = %#v, %v", sql, reading, err)
						}
						piece := reading.Pieces[0]
						remedy := ""
						if sql == source && !row.role {
							remedy = fixTopLevel + fixEntry
						}
						requireQuerySemanticsSetting(t, "setting slots", piece.Placed, row.role, remedy)
						for _, call := range piece.Calls {
							if call.Placeholder != "" {
								t.Errorf("identifier/value slot invented an unknown call: %#v", call)
							}
						}
					}
				})
			}
		})
	}
	for _, sql := range []string{"create user mapping", "create user mapping nologin", `create user "mapping" nologin`} {
		t.Run(sql, func(t *testing.T) {
			if _, err := parseTree(sql); err != nil {
				t.Fatalf("PostgreSQL refuses a create-user identifier slot: %v", err)
			}
			reading, err := ReadPieces(sql)
			if err != nil || len(reading.Pieces) != 1 || reading.Pieces[0].Err != nil {
				t.Fatalf("ReadPieces = %#v, %v", reading, err)
			}
			requireQuerySemanticsSetting(t, "create-user identifier", reading.Pieces[0].Placed, true, "")
		})
	}
}

func TestQuerySemanticsSetSchemaTemplateKeepsSettingRefusal(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, template string
		role           bool
	}{
		{"role", "alter role %I set schema %L", true},
		{"user", "alter user %I set schema %L", true},
		{"role_database", "alter role %I in database %I set schema %L", true},
		{"database", "alter database %I set schema %L", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			source, literal, _ := renderRelationSyntaxFormat(t, row.template, "plain", "integer")
			if _, err := parseTree(literal); err != nil {
				t.Fatalf("PostgreSQL refuses independent SET SCHEMA rendering: %v", err)
			}
			reading, err := ReadPieces(source)
			if err != nil || len(reading.Pieces) != 1 || reading.Pieces[0].Err != nil {
				t.Fatalf("ReadPieces = %#v, %v", reading, err)
			}
			requireQuerySemanticsSetting(t, "SET SCHEMA template", reading.Pieces[0].Placed, row.role, fixPublic)
		})
	}
}

func TestQuerySemanticsSetConfigArgumentPlaceholderNeedsNoCallGap(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, template, arguments, literal string
	}{
		{"setting_name", "select pg_catalog.set_config(%L, %L, true)", "'search_path', 'public'", "select pg_catalog.set_config('search_path', 'public', true)"},
		{"setting_name_in_values", "values (pg_catalog.set_config(%L, %L, true))", "'search_path', 'public'", "values (pg_catalog.set_config('search_path', 'public', true))"},
	} {
		t.Run(row.name, func(t *testing.T) {
			if _, err := parseTree(row.literal); err != nil {
				t.Fatal(err)
			}
			source := "do $body$ begin execute format(" + relationSyntaxLiteral(row.template) + ", " + row.arguments + "); end $body$"
			reading, err := ReadPieces(source)
			if err != nil || len(reading.Pieces) != 1 || reading.Pieces[0].Err != nil {
				t.Fatalf("ReadPieces = %#v, %v", reading, err)
			}
			piece := reading.Pieces[0]
			call := RelationName{Schema: "pg_catalog", Name: "set_config"}
			for _, calls := range [][]RelationName{callsOf(t, source), piece.Calls, piece.ExecutedCalls} {
				if !slices.Contains(calls, call) {
					t.Errorf("calls = %#v, missing the named set_config call", calls)
				}
			}
			refused := false
			for _, placed := range piece.Placed {
				if _, dynamic := placed.Statement.(DynamicSQL); dynamic {
					t.Errorf("ordinary argument placeholder lost the known call: %#v", placed)
				}
				why, fix := AnySizeRefusal(placed)
				if (why == "") != (fix == "") {
					t.Errorf("refusal lacks a matching fix: %q; %q", why, fix)
				}
				refused = refused || why != ""
			}
			if !refused {
				t.Errorf("unknown set_config argument was admitted: %#v", piece.Placed)
			}
		})
	}
}

func TestQuerySemanticsCreateUserMappingAmbiguityIsNotARoleSlot(t *testing.T) {
	t.Parallel()
	const literal = "create user mapping for current_user server ib_server"
	tree, err := parseTree(literal)
	if err != nil || len(tree.GetStmts()) != 1 || tree.GetStmts()[0].GetStmt().GetCreateUserMappingStmt() == nil {
		t.Fatalf("PostgreSQL does not identify CREATE USER MAPPING: %v", err)
	}
	const source = "do $body$ begin execute format('create user %I for current_user server ib_server', 'mapping'); end $body$"
	reading, err := ReadPieces(source)
	if err != nil || len(reading.Pieces) != 1 || reading.Pieces[0].Err != nil || len(reading.Pieces[0].Placed) != 1 {
		t.Fatalf("ReadPieces = %#v, %v; want a semantic keyword refusal", reading, err)
	}
	requireTemplateRefusal(t, "CREATE USER MAPPING ambiguity", reading.Pieces[0].Placed[0], "keyword")
}
