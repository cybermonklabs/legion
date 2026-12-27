package pgmigrate

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestReadStatementsExcisesPLpgSQLIntoAroundAndInsideOnConflict(t *testing.T) {
	t.Parallel()
	table := RelationName{Name: "ib_pl"}
	withConflict := func(target string) DML {
		return DML{Writes: []RelationName{table}, Conflicts: []Conflict{{Table: table, Target: target}}}
	}

	for _, row := range []struct {
		name    string
		decl    string
		stmt    string
		want    Statement
		refused bool
		calls   []RelationName
	}{
		{
			name: "into_splits_on_and_conflict",
			decl: "declare v int;",
			stmt: "insert into public.ib_pl values (1) on into v conflict (id) do nothing returning id",
			want: withConflict("(id)"),
		},
		{
			name: "into_strict_splits_on_and_conflict",
			decl: "declare v int;",
			stmt: "insert into public.ib_pl values (1) on into strict v conflict (id) do nothing returning id",
			want: withConflict("(id)"),
		},
		{
			name: "into_between_conflict_and_target",
			decl: "declare v int;",
			stmt: "insert into public.ib_pl values (1) on conflict into v (id) do nothing returning id",
			want: withConflict("(id)"),
		},
		{
			name: "into_between_target_and_do",
			decl: "declare v int;",
			stmt: "insert into public.ib_pl values (1) on conflict (id) into v do nothing returning id",
			want: withConflict("(id)"),
		},
		{
			name: "into_after_conflict_where_before_do",
			decl: "declare v int;",
			stmt: "insert into public.ib_pl values (1) on conflict (id) where id > 0 into v do nothing returning id",
			want: withConflict("(id) where id > 0"),
		},
		{
			name: "into_strictly_inside_conflict_target",
			decl: "declare v int;",
			stmt: "insert into public.ib_pl values (1) on conflict (id) into v where id > 0 do nothing returning id",
			want: withConflict("(id)        where id > 0"),
		},
		{
			name: "into_splits_targetless_on_conflict",
			decl: "declare v int;",
			stmt: "insert into public.ib_pl values (1) on into v conflict do nothing returning id",
			want: withConflict(""),
		},
		{
			name: "multi_target_and_record_field_into",
			decl: "declare a int; b int; rec record;",
			stmt: "insert into public.ib_pl values (1) on into a, b, rec.c conflict (id) do nothing returning id, 2, 3",
			want: withConflict("(id)"),
		},
		{
			name: "into_inside_modifying_cte_on_conflict",
			decl: "declare v int;",
			stmt: "with d as (insert into public.ib_pl values (1) on into v conflict (id) do nothing returning id) select id from d",
			want: withConflict("(id)"),
		},
		{
			name: "returning_into_control",
			decl: "declare v int;",
			stmt: "insert into public.ib_pl values (1) on conflict (id) do nothing returning id into v",
			want: withConflict("(id)"),
		},
		{
			name: "select_into_control",
			decl: "declare v int;",
			stmt: "select a into v from public.ib_pl",
			want: DML{},
		},
		{
			name: "insert_into_control",
			stmt: "insert into public.ib_pl values (1)",
			want: DML{Writes: []RelationName{table}},
		},
		{
			name: "merge_into_control",
			stmt: "merge into public.ib_pl t using (select 1 as id) s on t.id = s.id when matched then do nothing",
			want: DML{Writes: []RelationName{table}},
		},
		{
			name:    "retained_sql_into_after_insert_column",
			stmt:    "select insert into temp created from public.ib_source",
			want:    CreateTable{Table: RelationName{Name: "created"}, Temporary: true},
			refused: true,
		},
		{
			name:    "retained_sql_into_after_merge_column",
			stmt:    "select merge into public.created from public.ib_source",
			want:    CreateTable{Table: RelationName{Name: "created"}},
			refused: true,
		},
		{
			name: "select_insert_expression_procedural_into_control",
			decl: "declare v int;",
			stmt: "select insert + 0 into v from public.ib_source",
			want: DML{},
		},
		{
			name: "select_merge_expression_procedural_into_strict_control",
			decl: "declare v int;",
			stmt: "select merge + 0 into strict v from public.ib_source",
			want: DML{},
		},
		{
			name:  "function_call_split_by_procedural_into",
			decl:  "declare v int;",
			stmt:  "select public.ib_f into v (1)",
			want:  DML{},
			calls: []RelationName{{Name: "ib_f"}},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			body := " begin " + row.stmt + "; end "
			if row.decl != "" {
				body = " " + row.decl + body
			}
			after := unsafeFollowingAlter()
			checkCalls := func(t *testing.T, sql string) {
				t.Helper()
				if row.calls == nil {
					return
				}
				_, calls, err := ReadStatementsAndCalls(sql)
				if err != nil {
					t.Fatalf("ReadStatementsAndCalls: %v", err)
				}
				if !slices.Equal(calls, row.calls) {
					t.Errorf("ReadStatementsAndCalls calls = %#v, want %#v without an INTO-target call", calls, row.calls)
				}
			}

			t.Run("do_block", func(t *testing.T) {
				doText := "do $$" + body + "$$"
				sql := " \n\t" + doText + ";\n\t" + after.text + ";"
				placed := []Placed{{Statement: row.want, InBody: true, At: strings.Index(doText, row.stmt)}}
				reading := requireRolePieces(t, sql, []rolePieceWant{{text: doText, placed: placed, refused: row.refused}, after})
				checkCalls(t, sql)
				if row.calls != nil && !slices.Equal(reading.Pieces[0].Calls, row.calls) {
					t.Errorf("ReadPieces calls = %#v, want %#v without an INTO-target call", reading.Pieces[0].Calls, row.calls)
				}
			})

			t.Run("dormant_function", func(t *testing.T) {
				fnName := RelationName{Name: "ib_pl_fn"}
				definition := CreateFunction{Name: fnName, Language: "plpgsql", Body: body}
				fnText := "create function public.ib_pl_fn() returns void language plpgsql as $$" + body + "$$"
				sql := " \n\t" + fnText + ";\n\t" + after.text + ";"
				placed := []Placed{
					{Statement: definition},
					{Statement: row.want, InBody: true, Function: true, At: -1},
				}
				reading := requireRolePieces(t, sql, []rolePieceWant{{text: fnText, placed: placed, refused: row.refused}, after})
				checkCalls(t, sql)
				if row.calls != nil && !slices.Equal(reading.Pieces[0].Calls, row.calls) {
					t.Errorf("ReadPieces calls = %#v, want %#v without an INTO-target call", reading.Pieces[0].Calls, row.calls)
				}

				gotBody, bodyCalls, err := ReadFunctionBody(definition)
				if err != nil {
					t.Fatalf("ReadFunctionBody: %v", err)
				}
				requireRoleFacts(t, "ReadFunctionBody", gotBody, []Statement{row.want})
				if row.calls != nil && !slices.Equal(bodyCalls, row.calls) {
					t.Errorf("ReadFunctionBody calls = %#v, want %#v without an INTO-target call", bodyCalls, row.calls)
				}

				followed, err := FollowCalls([]RelationName{fnName}, func(call RelationName) []CreateFunction {
					if call.Same(fnName) {
						return []CreateFunction{definition}
					}
					if row.calls != nil && call.Same(RelationName{Name: "ib_f"}) {
						return []CreateFunction{{Name: RelationName{Name: "ib_f"}, Args: "int4", Language: "sql", Body: "select 1"}}
					}
					return nil
				})
				if err != nil {
					t.Fatalf("FollowCalls: %v", err)
				}
				wantFollowed := []FollowedStatement{{Function: fnName, Statement: row.want}}
				if row.calls != nil {
					wantFollowed = append(wantFollowed, FollowedStatement{Function: RelationName{Name: "ib_f"}, Statement: DML{}})
				}
				if !reflect.DeepEqual(followed, wantFollowed) {
					t.Errorf("FollowCalls = %#v, want %#v", followed, wantFollowed)
				}
			})
		})
	}

	for _, row := range []struct {
		name string
		decl string
		stmt string
	}{
		{
			name: "duplicate_procedural_into",
			decl: "declare a int; b int;",
			stmt: "insert into public.ib_pl values (1) into a on into b conflict (id) do nothing returning id",
		},
		{
			name: "empty_into_at_statement_end",
			decl: "declare v int;",
			stmt: "insert into public.ib_pl values (1) on conflict (id) do nothing returning id into",
		},
		{
			name: "empty_into_strict_at_statement_end",
			decl: "declare v int;",
			stmt: "insert into public.ib_pl values (1) on conflict (id) do nothing returning id into strict",
		},
		{
			name: "numeric_into_target",
			decl: "declare v int;",
			stmt: "insert into public.ib_pl values (1) on into 123 conflict (id) do nothing returning id",
		},
		{
			name: "trailing_comma_in_into_targets",
			decl: "declare a int;",
			stmt: "insert into public.ib_pl values (1) on conflict (id) do nothing returning id into a,",
		},
	} {
		t.Run("refuses_"+row.name, func(t *testing.T) {
			t.Parallel()
			body := " " + row.decl + " begin " + row.stmt + "; end "
			after := unsafeFollowingAlter()

			t.Run("do_block", func(t *testing.T) {
				doText := "do $$" + body + "$$"
				sql := " \n\t" + doText + ";\n\t" + after.text + ";"
				if _, err := libpgQueryRead(sql); err == nil {
					t.Fatal("libpg_query accepts the malformed PL/pgSQL INTO fixture")
				}
				requirePLBodyUnclassified(t, sql, doText, row.stmt, nil, after)
			})

			t.Run("dormant_function", func(t *testing.T) {
				definition := CreateFunction{Name: RelationName{Name: "ib_pl_bad"}, Language: "plpgsql", Body: body}
				fnText := "create function public.ib_pl_bad() returns void language plpgsql as $$" + body + "$$"
				sql := " \n\t" + fnText + ";\n\t" + after.text + ";"
				if _, err := libpgQueryRead(sql); err == nil {
					t.Fatal("libpg_query accepts the malformed PL/pgSQL INTO function fixture")
				}
				requirePLBodyUnclassified(t, sql, fnText, row.stmt, &definition, after)

				gotBody, _, err := ReadFunctionBody(definition)
				if err != nil {
					t.Fatalf("ReadFunctionBody: %v", err)
				}
				requireUnclassifiedRefusal(t, "ReadFunctionBody", gotBody)
			})
		})
	}
}

func requireUnclassifiedRefusal(t *testing.T, reader string, statements []Statement) {
	t.Helper()
	if len(statements) != 1 {
		t.Errorf("%s = %#v, want one Unclassified refusal", reader, statements)
		return
	}
	if _, ok := statements[0].(Unclassified); !ok {
		t.Errorf("%s = %#v, want Unclassified rather than an admitted reading", reader, statements[0])
		return
	}
	why, fix := AnySizeRefusal(Placed{Statement: statements[0]})
	if why == "" || fix == "" {
		t.Errorf("%s AnySizeRefusal(%#v) = (%q, %q), want non-empty reason and fix", reader, statements[0], why, fix)
	}
}

func requirePLBodyUnclassified(t *testing.T, sql, pieceText, innerStmt string, definition *CreateFunction, after rolePieceWant) {
	t.Helper()
	function := definition != nil
	following := []Statement{after.placed[0].Statement}
	checkStatements := func(reader string, got []Statement) {
		t.Helper()
		wantCount := 1 + len(following)
		if function {
			wantCount++
		}
		if len(got) != wantCount {
			t.Errorf("%s = %#v, want %d statements preserving the following ALTER", reader, got, wantCount)
			return
		}
		requireRoleFacts(t, reader+" following statement", got[len(got)-len(following):], following)
		bodyStatements := got[:len(got)-len(following)]
		if function {
			if !reflect.DeepEqual(bodyStatements[0], *definition) {
				t.Errorf("%s first statement = %#v, want %#v", reader, bodyStatements[0], *definition)
				return
			}
			bodyStatements = bodyStatements[1:]
		}
		requireUnclassifiedRefusal(t, reader, bodyStatements)
	}

	if got, err := ReadStatements(sql); err != nil {
		t.Errorf("ReadStatements: %v", err)
	} else {
		checkStatements("ReadStatements", got)
	}
	if got, _, err := ReadStatementsAndCalls(sql); err != nil {
		t.Errorf("ReadStatementsAndCalls: %v", err)
	} else {
		checkStatements("ReadStatementsAndCalls", got)
	}
	texts, err := StatementTexts(sql)
	if err != nil || !slices.Equal(texts, []string{pieceText, after.text}) {
		t.Errorf("StatementTexts = %q, %v; want [%q %q]", texts, err, pieceText, after.text)
	}
	reading, err := ReadPieces(sql)
	if err != nil || len(reading.Pieces) != 2 {
		t.Fatalf("ReadPieces = %#v, %v; want the refused body and following ALTER", reading, err)
	}
	for i, text := range []string{pieceText, after.text} {
		piece := reading.Pieces[i]
		start := strings.Index(sql, text)
		if piece.Err != nil || piece.Start != start || piece.End != start+len(text) || piece.Text != text {
			t.Errorf("piece %d = %#v, want [%d:%d] %q", i, piece, start, start+len(text), text)
		}
	}
	placed := reading.Pieces[0].Placed
	if function {
		if len(placed) != 2 {
			t.Fatalf("function piece placement = %#v, want CreateFunction and Unclassified", placed)
		}
		if !reflect.DeepEqual(placed[0], Placed{Statement: *definition}) {
			t.Errorf("function piece placed[0] = %#v, want %#v", placed[0], Placed{Statement: *definition})
		}
		placed = placed[1:]
	} else if len(placed) != 1 {
		t.Fatalf("do piece placement = %#v, want one Unclassified", placed)
	}
	p := placed[0]
	wantAt := strings.Index(pieceText, innerStmt)
	if function {
		wantAt = -1
	}
	if !p.InBody || p.Function != function || p.At != wantAt {
		t.Errorf("refused body placement = %#v, want InBody=true Function=%t At=%d", p, function, wantAt)
	}
	requireUnclassifiedRefusal(t, "ReadPieces", []Statement{p.Statement})
	if why, fix := AnySizeRefusal(p); why == "" || fix == "" {
		t.Errorf("ReadPieces AnySizeRefusal(%#v) = (%q, %q), want non-empty reason and fix", p, why, fix)
	}
	if !reflect.DeepEqual(reading.Pieces[1].Placed, after.placed) {
		t.Errorf("following ALTER placement = %#v, want %#v", reading.Pieces[1].Placed, after.placed)
	}
}

func TestReadStatementsRefusesFormatPlaceholderInDMLKeywordSlot(t *testing.T) {
	t.Parallel()
	sink := RelationName{Name: "ib_sink"}
	placeholderTable := RelationName{Placeholder: "%I"}

	for _, row := range []struct {
		name            string
		execute         string
		want            Statement
		refused         bool
		wantWhy         string
		wantIsDML       bool
		placeholderCall bool
	}{
		{
			name:    "literal_table_on_placeholder",
			execute: "execute format('insert into ib_sink values (1) on %I do nothing', 'conflict')",
			want:    DynamicSQL{why: dynamicKeyword},
			refused: true,
			wantWhy: dynamicKeyword,
		},
		{
			name:    "placeholder_table_on_placeholder",
			execute: "execute format('insert into %I values (1) on %I do nothing', 'ib_sink', 'conflict')",
			want:    DynamicSQL{why: dynamicKeyword},
			refused: true,
			wantWhy: dynamicKeyword,
		},
		{
			name:            "placeholder_table_on_placeholder_with_target",
			execute:         "execute format('insert into %I values (1) on %I (id) do nothing', 'ib_sink', 'conflict')",
			want:            DynamicSQL{why: dynamicKeyword},
			refused:         true,
			wantWhy:         dynamicKeyword,
			placeholderCall: true,
		},
		{
			name:      "legal_table_placeholder_control",
			execute:   "execute format('insert into %I (id) values (1)', 'ib_sink')",
			want:      DML{Writes: []RelationName{placeholderTable}},
			wantIsDML: true,
		},
		{
			name:      "legal_join_on_placeholder_control",
			execute:   "execute format('insert into ib_sink (id) select a.id from ib_a a join ib_b b on %I = b.id', 'a.id')",
			want:      DML{Writes: []RelationName{sink}},
			wantIsDML: true,
		},
		{
			name:      "literal_on_conflict_target_placeholder_control",
			execute:   "execute format('insert into ib_sink values (1) on conflict (%I) do nothing', 'id')",
			want:      DML{Writes: []RelationName{sink}, Conflicts: []Conflict{{Table: sink, Target: "(" + templatePlaceholder("%I") + ")"}}, refusal: conflictRefusal},
			refused:   true,
			wantWhy:   conflictRefusal.why,
			wantIsDML: true,
		},
		{
			name:      "placeholder_table_literal_on_conflict_control",
			execute:   "execute format('insert into %I values (1) on conflict (id) do nothing', 'ib_sink')",
			want:      DML{Writes: []RelationName{placeholderTable}, Conflicts: []Conflict{{Table: placeholderTable, Target: "(id)"}}, refusal: conflictRefusal},
			refused:   true,
			wantWhy:   conflictRefusal.why,
			wantIsDML: true,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			body := " begin " + row.execute + "; end "
			after := unsafeFollowingAlter()

			checkStatementKindAndRefusal := func(t *testing.T, placed Placed) {
				t.Helper()
				_, isDML := placed.Statement.(DML)
				_, isDynamic := placed.Statement.(DynamicSQL)
				if row.wantIsDML && !isDML {
					t.Errorf("statement = %#v, want DML rather than %T", placed.Statement, placed.Statement)
				}
				if !row.wantIsDML && !isDynamic {
					t.Errorf("statement = %#v, want DynamicSQL rather than %T", placed.Statement, placed.Statement)
				}
				why, fix := AnySizeRefusal(placed)
				if row.refused {
					if why == "" || fix == "" {
						t.Errorf("AnySizeRefusal(%#v) = (%q, %q), want non-empty reason and fix", placed, why, fix)
					}
					if why != row.wantWhy {
						t.Errorf("AnySizeRefusal(%#v) why = %q, want %q", placed, why, row.wantWhy)
					}
				} else if why != "" || fix != "" {
					t.Errorf("AnySizeRefusal(%#v) = (%q, %q), want no refusal", placed, why, fix)
				}
			}

			t.Run("do_block", func(t *testing.T) {
				doText := "do $$" + body + "$$"
				sql := " \n\t" + doText + ";\n\t" + after.text + ";"
				placed := Placed{
					Statement:    row.want,
					InBody:       true,
					Template:     true,
					NameTemplate: true,
					ValueArgs:    true,
					At:           strings.Index(doText, row.execute),
				}
				reading := requireRolePieces(t, sql, []rolePieceWant{{text: doText, placed: []Placed{placed}, refused: row.refused}, after})
				if len(reading.Pieces) > 0 && len(reading.Pieces[0].Placed) == 1 {
					checkStatementKindAndRefusal(t, reading.Pieces[0].Placed[0])
				}
			})

			t.Run("dormant_function", func(t *testing.T) {
				fnName := RelationName{Name: "ib_tpl"}
				definition := CreateFunction{Name: fnName, Language: "plpgsql", Body: body}
				fnText := "create function public.ib_tpl() returns void language plpgsql as $$" + body + "$$"
				sql := " \n\t" + fnText + ";\n\t" + after.text + ";"
				bodyPlaced := Placed{
					Statement:    row.want,
					InBody:       true,
					Function:     true,
					Template:     true,
					NameTemplate: true,
					ValueArgs:    true,
					At:           -1,
				}
				reading := requireRolePieces(t, sql, []rolePieceWant{{text: fnText, placed: []Placed{{Statement: definition}, bodyPlaced}, refused: row.refused}, after})
				if len(reading.Pieces) > 0 && len(reading.Pieces[0].Placed) == 2 {
					checkStatementKindAndRefusal(t, reading.Pieces[0].Placed[1])
				}

				gotBody, _, err := ReadFunctionBody(definition)
				if err != nil {
					t.Fatalf("ReadFunctionBody: %v", err)
				}
				requireRoleFacts(t, "ReadFunctionBody", gotBody, []Statement{row.want})

				if !row.placeholderCall {
					followed, err := FollowCalls([]RelationName{fnName}, func(call RelationName) []CreateFunction {
						if call.Same(fnName) {
							return []CreateFunction{definition}
						}
						return nil
					})
					if err != nil {
						t.Fatalf("FollowCalls: %v", err)
					}
					wantFollowed := []FollowedStatement{{Function: fnName, Statement: row.want, Template: true}}
					if !reflect.DeepEqual(followed, wantFollowed) {
						t.Errorf("FollowCalls = %#v, want %#v", followed, wantFollowed)
					}
				}
			})
		})
	}
}

func TestReadStatementsSeparatesInsertSourceFromConflictTailAndDoBoundary(t *testing.T) {
	t.Parallel()
	table := RelationName{Name: "ib_t"}

	for _, row := range []struct {
		name      string
		sql       string
		conflicts []Conflict
	}{
		{
			name:      "join_on_conflict_before_real_conflict",
			sql:       "insert into public.ib_t (a, b) select p.a, p.b from public.ib_a p join public.ib_b q on conflict where p.a > 0 on conflict (a, b) do nothing",
			conflicts: []Conflict{{Table: table, Target: "(a, b)"}},
		},
		{
			name: "join_on_conflict_without_real_conflict",
			sql:  "insert into public.ib_t (a, b) select p.a, p.b from public.ib_a p join public.ib_b q on conflict",
		},
		{
			name:      "conflict_where_qualified_do",
			sql:       "insert into public.ib_t (a, b) values (1, 2) on conflict (a, b) where probe.do > 0 do nothing",
			conflicts: []Conflict{{Table: table, Target: "(a, b) where probe.do > 0"}},
		},
		{
			name:      "conflict_where_parenthesized_qualified_do",
			sql:       "insert into public.ib_t (a, b) values (1, 2) on conflict (a, b) where (ib_t.do > 0) do update set b = excluded.b",
			conflicts: []Conflict{{Table: table, Target: "(a, b) where (ib_t.do > 0)"}},
		},
		{
			name: "parenthesized_join_rhs_without_real_conflict",
			sql:  "insert into public.ib_t (id) select p.id from public.ib_a p join (public.ib_b q cross join public.ib_c r) on conflict",
		},
		{
			name:      "parenthesized_join_rhs_before_real_conflict",
			sql:       "insert into public.ib_t (id) select p.id from public.ib_a p join (public.ib_b q cross join public.ib_c r) on conflict on conflict (id) do nothing",
			conflicts: []Conflict{{Table: table, Target: "(id)"}},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			want := DML{Writes: []RelationName{table}, Conflicts: row.conflicts}
			after := unsafeFollowingAlter()
			sql := " \n\t" + row.sql + ";\n\t" + after.text + ";"
			requireRolePieces(t, sql, []rolePieceWant{{text: row.sql, placed: []Placed{{Statement: want}}}, after})
		})
	}
}
