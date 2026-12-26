package pgmigrate

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestReadStatementsKeepsConflictTargetsAfterOutputExpressions(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, sql, table, target string
	}{
		{name: "within_group", sql: "insert into public.ib_t (a, b) select mode() within group (order by 1), 2 case on conflict (a, b) do nothing returning a end", table: "ib_t", target: "(a, b)"},
		{name: "is_not_distinct_from", sql: "insert into public.ib_tb (a, b) select 1 is not distinct from 1, 2 case on conflict (a, b) do nothing returning b end", table: "ib_tb", target: "(a, b)"},
		{name: "zone_column", sql: "insert into public.ib_t (a, b) select zone case, 2 from public.ib_z on conflict (a, b) do nothing returning a end", table: "ib_t", target: "(a, b)"},
		{name: "timestamp_with_time_zone", sql: "insert into public.ib_tz (a, b) select '2026-01-01'::timestamp with time zone case, 2 on conflict (a, b) do nothing returning b end", table: "ib_tz", target: "(a, b)"},
		{name: "bare_label_without_later_end", sql: "insert into public.ib_t (a, b) select 1 is distinct from 2, 2 case on conflict (b, a) do nothing", table: "ib_t", target: "(b, a)"},
		{name: "distinct_from_nested_case_operand", sql: "insert into public.ib_t (a, b) select 1 is not distinct from case when true then case when false then 2 else 1 end else 3 end case, 2 on conflict (b, a) do nothing returning a end", table: "ib_t", target: "(b, a)"},
		{name: "real_at_time_zone", sql: "insert into public.ib_tz (a, b) select timestamp '2026-01-01' at time zone case when true then 'UTC' else 'Europe/Paris' end case, 2 on conflict (a, b) do nothing returning b end", table: "ib_tz", target: "(a, b)"},
		{name: "explicit_labels", sql: "insert into public.ib_t (a, b) select mode() within group (order by 1) as case, 2 as end on conflict (b, a) do nothing returning a as end", table: "ib_t", target: "(b, a)"},
		{name: "quoted_labels", sql: `insert into public.ib_t (a, b) select 1 is distinct from 2 "case", 2 "end" on conflict (a, b) do nothing returning a "end"`, table: "ib_t", target: "(a, b)"},
		{name: "no_conflict", sql: "insert into public.ib_t (a, b) select mode() within group (order by 1), 2 case returning a end", table: "ib_t"},
		{name: "case_subquery_join_on_conflict_column", sql: "insert into public.ib_t (a, b) select case when (select l.conflict from (select true as conflict) l join (select 1) r on conflict) then 1 else 2 end case, 2 on conflict (a, b) do nothing returning a end", table: "ib_t", target: "(a, b)"},
		{name: "case_keyword_identifiers", sql: "insert into public.ib_t (a, b) select case when q.on then q.into else q.returning end case, 2 from (select true as on, 1 as into, 2 as returning) q on conflict (b, a) do nothing returning a end", table: "ib_t", target: "(b, a)"},
	} {
		t.Run(row.name, func(t *testing.T) {
			want := DML{Writes: []RelationName{{Name: row.table}}}
			if row.target != "" {
				want.Conflicts = []Conflict{{Table: RelationName{Name: row.table}, Target: row.target}}
			}
			after := unsafeFollowingAlter()
			sql := " \n\t" + row.sql + ";\n\t" + after.text + ";"
			requireRolePieces(t, sql, []rolePieceWant{{text: row.sql, placed: []Placed{{Statement: want}}}, after})
		})
	}
}

func TestReadStatementsKeepsIntoAfterOutputExpressions(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, sql, schema string
	}{
		{name: "distinct_from_label_union", sql: "select 1 is distinct from 2 case into ib_other.created union all select false end", schema: "ib_other"},
		{name: "ordinary_into_union", sql: "select true into ib_other.created union all select false", schema: "ib_other"},
		{name: "leftmost_into_nested_set_operations", sql: "select true into ib_other.created union all select false union all select true", schema: "ib_other"},
		{name: "public_timestamp_label_union", sql: "select '2026-01-01'::timestamp with time zone case into public.created union all select '2026-01-02'::timestamp with time zone end"},
		{name: "public_zone_label", sql: "select zone case into public.created from public.ib_z"},
	} {
		t.Run(row.name, func(t *testing.T) {
			after := unsafeFollowingAlter()
			want := CreateTable{Table: RelationName{Schema: row.schema, Name: "created"}}
			sql := " \n\t" + row.sql + ";\n\t" + after.text + ";"
			requireRolePieces(t, sql, []rolePieceWant{{text: row.sql, placed: []Placed{{Statement: want}}, refused: row.schema != ""}, after})
		})
	}
}

func TestReadStatementsKeepsOutputExpressionsInsideAtomicBodies(t *testing.T) {
	t.Parallel()
	const insert = "insert into public.ib_t (a, b) select mode() within group (order by 1), 2 case on conflict (a, b) do nothing returning a end"
	after := unsafeFollowingAlter()
	body := insert + "; " + after.text + ";"
	definition := "create function public.ib_output() returns void language sql begin atomic " + body + " end"
	function := CreateFunction{Name: RelationName{Name: "ib_output"}, Language: "sql", Body: body}
	placed := []Placed{
		{Statement: function},
		{Statement: DML{Writes: []RelationName{{Name: "ib_t"}}, Conflicts: []Conflict{{Table: RelationName{Name: "ib_t"}, Target: "(a, b)"}}}, InBody: true, Function: true, At: -1},
		{Statement: after.placed[0].Statement, InBody: true, Function: true, At: -1},
	}
	requireRolePieces(t, " \n"+definition+";\n"+after.text+";", []rolePieceWant{{text: definition, placed: placed, refused: true}, after})
}

func TestReadStatementsRefusesCaseSwallowingOuterQueryClauses(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, sql string }{
		{"on_conflict", "insert into public.ib_t (a, b) select case when true then 1 on conflict (a, b) do nothing returning a end, 2"},
		{"returning", "insert into public.ib_t (a, b) select case when true then 1 returning a end, 2"},
		{"into", "select case when true then 1 into ib_other.created end"},
	} {
		t.Run(row.name, func(t *testing.T) {
			after := unsafeFollowingAlter()
			sql := " \n" + row.sql + ";\n" + after.text + ";"
			if _, err := parseTree(sql); err == nil {
				t.Fatal("libpg_query accepts the fixture intended to put an outer clause inside CASE")
			}
			check := func(reader string, statements []Statement) {
				t.Helper()
				if len(statements) != 2 {
					t.Errorf("%s = %#v, want a refused CASE and the independent unsafe ALTER", reader, statements)
					return
				}
				if why, fix := AnySizeRefusal(Placed{Statement: statements[0]}); why == "" || fix == "" {
					t.Errorf("%s incomplete mandatory reading has no refusal and remedy: %q; %q", reader, why, fix)
				}
				requireRoleFacts(t, reader+" following statement", statements[1:], []Statement{after.placed[0].Statement})
			}
			statements, err := ReadStatements(sql)
			if err != nil {
				t.Fatalf("ReadStatements: %v", err)
			}
			check("ReadStatements", statements)
			statements, _, err = ReadStatementsAndCalls(sql)
			if err != nil {
				t.Fatalf("ReadStatementsAndCalls: %v", err)
			}
			check("ReadStatementsAndCalls", statements)
			texts, err := StatementTexts(sql)
			if err != nil || !slices.Equal(texts, []string{row.sql, after.text}) {
				t.Errorf("StatementTexts = %q, %v; want the refused CASE and independent ALTER", texts, err)
			}
			reading, err := ReadPieces(sql)
			if err != nil || len(reading.Pieces) != 2 {
				t.Fatalf("ReadPieces = %#v, %v; want the refused CASE and independent ALTER", reading, err)
			}
			var facts []Statement
			for i, text := range []string{row.sql, after.text} {
				piece := reading.Pieces[i]
				start := strings.Index(sql, text)
				if piece.Err != nil || piece.Start != start || piece.End != start+len(text) || piece.Text != text {
					t.Errorf("piece %d = %#v, want [%d:%d] %q", i, piece, start, start+len(text), text)
				}
				for _, placed := range piece.Placed {
					facts = append(facts, placed.Statement)
				}
			}
			check("ReadPieces", facts)
			if !reflect.DeepEqual(reading.Pieces[1].Placed, after.placed) {
				t.Errorf("following ALTER placement = %#v, want %#v", reading.Pieces[1].Placed, after.placed)
			}
		})
	}
}
