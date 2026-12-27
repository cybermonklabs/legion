package pgmigrate

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	pgparser "github.com/wasilibs/go-pgquery/parser"
)

type rolePieceWant struct {
	text    string
	placed  []Placed
	refused bool
}

func roleComparableFact(t *testing.T, statement Statement, expected ...Statement) Statement {
	t.Helper()
	switch statement := statement.(type) {
	case CreateFunction:
		return CreateFunction{Name: statement.Name, Args: statement.Args, Language: statement.Language, Body: statement.Body}
	case NoTable:
		return NoTable{Head: statement.Head, DropKind: statement.DropKind, Dropped: statement.Dropped, Created: statement.Created, ChangesRole: statement.ChangesRole}
	case DynamicSQL:
		return DynamicSQL{}
	}
	dml, ok := statement.(DML)
	if !ok {
		return statement
	}
	dml.refusal = anySize{}
	if len(dml.Conflicts) == 0 {
		return dml
	}
	dml.Conflicts = slices.Clone(dml.Conflicts)
	pattern := dml
	if len(expected) != 0 {
		if value, ok := expected[0].(DML); ok {
			pattern = value
		}
	}
	for i, conflict := range dml.Conflicts {
		if i < len(pattern.Conflicts) && pattern.Conflicts[i].Target == "(%I)" {
			if conflict.Target != "(%I)" {
				got, _ := comparableTemplateConflictTargets(t, conflict.Target, "(ib_unknown_arbiter)", "arbiter_identifier", "id")
				dml.Conflicts[i].Target = got
				continue
			}
			conflict.Target = "(ib_unknown_arbiter)"
		}
		tree, err := pgparser.ParseToProtobuf("insert into ib_conflict values (1) on conflict " + conflict.Target + " do nothing")
		if err != nil {
			t.Errorf("conflict target %q is not parseable: %v", conflict.Target, err)
			continue
		}
		parsed, err := pgparser.DeparseFromProtobuf(tree)
		if err != nil {
			t.Errorf("deparse conflict target %q: %v", conflict.Target, err)
			continue
		}
		dml.Conflicts[i].Target = parsed
	}
	return dml
}

func roleComparableFacts(t *testing.T, statements []Statement, expected ...[]Statement) []Statement {
	t.Helper()
	compared := slices.Clone(statements)
	for i := range compared {
		if len(expected) != 0 && i < len(expected[0]) {
			compared[i] = roleComparableFact(t, compared[i], expected[0][i])
		} else {
			compared[i] = roleComparableFact(t, compared[i])
		}
	}
	return compared
}

func roleComparablePlaces(t *testing.T, placed []Placed, expected ...[]Placed) []Placed {
	t.Helper()
	compared := slices.Clone(placed)
	for i := range compared {
		if len(expected) != 0 && i < len(expected[0]) {
			compared[i].Statement = roleComparableFact(t, compared[i].Statement, expected[0][i].Statement)
		} else {
			compared[i].Statement = roleComparableFact(t, compared[i].Statement)
		}
	}
	return compared
}

func requireRoleFacts(t *testing.T, reader string, got, want []Statement) {
	t.Helper()
	if !reflect.DeepEqual(roleComparableFacts(t, got, want), roleComparableFacts(t, want)) {
		t.Errorf("%s facts = %#v, want independently specified %#v", reader, got, want)
	}
	for _, statement := range got {
		if why := ReadInPart(statement); why != "" {
			t.Errorf("%s reads a supported role-bearing statement only in part: %q; %#v", reader, why, statement)
		}
	}
}

func requireRoleRefusal(t *testing.T, reader string, placed Placed, refused bool) {
	t.Helper()
	why, fix := AnySizeRefusal(placed)
	if (why != "") != refused || (fix != "") != refused {
		t.Errorf("%s %T refusal = (%q, %q), want refused=%t", reader, placed.Statement, why, fix, refused)
	}
	if refused {
		if statement, ok := placed.Statement.(NoTable); ok && statement.Head == "set_config" && !strings.Contains(why, "search_path") {
			t.Errorf("%s setting refusal = %q, want the guarded search_path setting", reader, why)
		}
	}
}

func requireRolePieces(t *testing.T, sql string, want []rolePieceWant) Reading {
	t.Helper()
	var statements []Statement
	for _, piece := range want {
		for _, placed := range piece.placed {
			statements = append(statements, placed.Statement)
		}
	}
	oracle, err := libpgQueryRead(sql)
	if err != nil {
		t.Fatalf("libpg_query's walk: %v", err)
	}
	if err := sameReadings(roleComparableFacts(t, statements), roleComparableFacts(t, oracle.statements, statements), oracle.sqlBodies, true); err != nil {
		t.Errorf("libpg_query differs from independently specified facts: %v", err)
	}
	reading := requireRolePiecesFacts(t, sql, want)
	tree, err := parseTree(sql)
	if err != nil || len(tree.GetStmts()) != len(want) {
		t.Fatalf("libpg_query boundaries: %v, %v; want %d statements", tree, err, len(want))
	}
	for i, expected := range want {
		piece := reading.Pieces[i]
		if piece.Err != nil {
			continue
		}
		raw := tree.GetStmts()[i]
		start, end := int(raw.GetStmtLocation()), len(sql)
		if raw.GetStmtLen() > 0 {
			end = start + int(raw.GetStmtLen())
		}
		interval := sql[start:end]
		start += len(interval) - len(strings.TrimLeft(interval, " \t\r\n"))
		end -= len(interval) - len(strings.TrimRight(interval, " \t\r\n"))
		if sql[start:end] != expected.text {
			t.Fatalf("libpg_query statement %d occupies %q, want fixture %q", i, sql[start:end], expected.text)
		}
		if piece.Start != start || piece.End != end || piece.Text != expected.text {
			t.Errorf("piece %d = [%d:%d] %q, want libpg_query's [%d:%d] %q", i, piece.Start, piece.End, piece.Text, start, end, expected.text)
		}
	}
	return reading
}

func requireRolePiecesFacts(t *testing.T, sql string, want []rolePieceWant) Reading {
	t.Helper()
	var statements []Statement
	var texts []string
	for _, piece := range want {
		texts = append(texts, piece.text)
		for _, placed := range piece.placed {
			statements = append(statements, placed.Statement)
		}
	}
	got, err := ReadStatements(sql)
	if err != nil {
		t.Errorf("ReadStatements: %v", err)
	} else {
		requireRoleFacts(t, "ReadStatements", got, statements)
	}
	withCalls, _, err := ReadStatementsAndCalls(sql)
	if err != nil {
		t.Errorf("ReadStatementsAndCalls: %v", err)
	} else {
		requireRoleFacts(t, "ReadStatementsAndCalls", withCalls, statements)
	}
	gotTexts, err := StatementTexts(sql)
	if err != nil || !slices.Equal(gotTexts, texts) {
		t.Errorf("StatementTexts = %q, %v; want %q", gotTexts, err, texts)
	}
	reading, err := ReadPieces(sql)
	if err != nil {
		t.Fatalf("ReadPieces: %v", err)
	}
	if len(reading.Pieces) != len(want) {
		t.Fatalf("ReadPieces has %d pieces, want %d: %#v", len(reading.Pieces), len(want), reading.Pieces)
	}
	at := 0
	for i, expected := range want {
		start := strings.Index(sql[at:], expected.text)
		if start < 0 {
			t.Fatalf("fixture statement %d %q is missing after byte %d", i, expected.text, at)
		}
		start += at
		end := start + len(expected.text)
		at = end
		piece := reading.Pieces[i]
		if piece.Err != nil {
			t.Errorf("piece %d refuses a supported statement: %v", i, piece.Err)
			continue
		}
		if piece.Start != start || piece.End != end || piece.Text != expected.text {
			t.Errorf("piece %d = [%d:%d] %q, want fixture's [%d:%d] %q", i, piece.Start, piece.End, piece.Text, start, end, expected.text)
		}
		if !reflect.DeepEqual(roleComparablePlaces(t, piece.Placed, expected.placed), roleComparablePlaces(t, expected.placed)) {
			t.Errorf("piece %d placement = %#v, want %#v", i, piece.Placed, expected.placed)
		}
		refused := false
		for _, placed := range piece.Placed {
			why, fix := AnySizeRefusal(placed)
			if (why == "") != (fix == "") {
				t.Errorf("piece %d refusal has no matching reason or fix: %q; %q; %#v", i, why, fix, placed)
			}
			refused = refused || why != ""
		}
		if refused != expected.refused {
			t.Errorf("piece %d refused=%t, want %t: %#v", i, refused, expected.refused, piece.Placed)
		}
	}
	return reading
}

func requireRoleRejection(t *testing.T, sql, text string, after rolePieceWant, check func(string, []Statement), placement ...Placed) Reading {
	t.Helper()
	var following []Statement
	for _, placed := range after.placed {
		following = append(following, placed.Statement)
	}
	checkWithFollowing := func(reader string, statements []Statement) {
		t.Helper()
		if len(statements) <= len(following) {
			t.Errorf("%s lost the refused statement or the following ALTER: %#v", reader, statements)
			return
		}
		end := len(statements) - len(following)
		requireRoleFacts(t, reader+" following statement", statements[end:], following)
		check(reader, statements[:end])
	}
	for _, reader := range []struct {
		name string
		read func(string) ([]Statement, error)
	}{
		{"ReadStatements", ReadStatements},
		{"ReadStatementsAndCalls", func(sql string) ([]Statement, error) {
			statements, _, err := ReadStatementsAndCalls(sql)
			return statements, err
		}},
	} {
		statements, err := reader.read(sql)
		if err != nil {
			t.Errorf("%s: %v", reader.name, err)
			continue
		}
		checkWithFollowing(reader.name, statements)
	}
	texts, err := StatementTexts(sql)
	if err != nil || !slices.Equal(texts, []string{text, after.text}) {
		t.Errorf("StatementTexts = %q, %v; want the complete refused statement and independent ALTER", texts, err)
	}
	reading, err := ReadPieces(sql)
	if err != nil || len(reading.Pieces) != 2 {
		t.Fatalf("ReadPieces = %#v, %v; want the refused statement and independent ALTER", reading, err)
	}
	for i, text := range []string{text, after.text} {
		piece := reading.Pieces[i]
		start := strings.Index(sql, text)
		if piece.Err != nil || piece.Start != start || piece.End != start+len(text) || piece.Text != text {
			t.Errorf("piece %d = %#v, want [%d:%d] %q", i, piece, start, start+len(text), text)
		}
	}
	placed := reading.Pieces[0].Placed
	if len(placement) != 0 && len(placed) != len(placement) {
		t.Errorf("refused piece placement = %#v, want %d facts", placed, len(placement))
	}
	var facts []Statement
	for i, p := range placed {
		facts = append(facts, p.Statement)
		want := Placed{Statement: p.Statement}
		if i < len(placement) {
			want = placement[i]
			want.Statement = p.Statement
		}
		if !reflect.DeepEqual(p, want) {
			t.Errorf("statement placement = %#v, want %#v", p, want)
		}
	}
	check("ReadPieces", facts)
	if !reflect.DeepEqual(reading.Pieces[1].Placed, after.placed) {
		t.Errorf("following ALTER placement = %#v, want %#v", reading.Pieces[1].Placed, after.placed)
	}
	return reading
}

func safeFollowingAlter() rolePieceWant {
	return rolePieceWant{
		text: "alter table public.ib_after add column after_value integer",
		placed: []Placed{{
			Statement: AddColumn{Table: RelationName{Name: "ib_after"}, Column: AddedColumn{Name: "after_value", Type: "int4", TypeSchema: "pg_catalog", Catalog: true}},
		}},
	}
}

func unsafeFollowingAlter() rolePieceWant {
	return rolePieceWant{
		text: "alter table public.ib_after add column after_key integer unique",
		placed: []Placed{{
			Statement: AddColumn{Table: RelationName{Name: "ib_after"}, Column: AddedColumn{Name: "after_key", Type: "int4", TypeSchema: "pg_catalog", Catalog: true, Unique: true}},
		}},
	}
}

func forEachFollowingAlter(t *testing.T, check func(*testing.T, rolePieceWant)) {
	t.Helper()
	for _, following := range []struct {
		name  string
		alter rolePieceWant
	}{
		{"unsafe_following_alter", unsafeFollowingAlter()},
		{"safe_following_alter", safeFollowingAlter()},
	} {
		t.Run(following.name, func(t *testing.T) {
			check(t, following.alter)
		})
	}
}

func TestReadStatementsSeparatesRoutineSignaturesFromAtomicBodies(t *testing.T) {
	t.Parallel()
	const nested = "case when true then case when false then (array[1, (2)])[1] else 3 end else 4 end"
	const atomicBody = "select " + nested + "; insert into public.ib_body values (ib_role_inner());"
	const tail = "alter table public.ib_target add column role_key integer unique references public.ib_parent (id), add column role_after integer"
	trailing := []Placed{
		{Statement: AddColumn{Table: RelationName{Name: "ib_target"}, Column: AddedColumn{Name: "role_key", Type: "int4", TypeSchema: "pg_catalog", Catalog: true, Unique: true}, References: []RelationName{{Name: "ib_parent"}}}},
		{Statement: AddColumn{Table: RelationName{Name: "ib_target"}, Column: AddedColumn{Name: "role_after", Type: "int4", TypeSchema: "pg_catalog", Catalog: true}}},
	}
	for _, row := range []struct {
		name, definition, args, body, function string
		bodyStatements                         []Statement
		atomic, innerCall                      bool
	}{
		{name: "bare_function", definition: "create function ib_role(begin atomic) returns integer language sql as 'select 1'", args: "atomic", body: "select 1"},
		{name: "bare_procedure", definition: "create procedure ib_role(in begin atomic) language sql as 'select 1'", args: "atomic", body: "select 1"},
		{name: "signature_default_and_options", definition: "create or replace function public.ib_role(in begin atomic default (null::atomic)) returns integer immutable called on null input parallel safe language sql cost 7 as $$select 1$$", args: "atomic", body: "select 1"},
		{name: "bracketed_argument_default", definition: "create function ib_role(begin atomic, rest integer[] default array[(1), (2)]) returns integer language sql as 'select 1'", args: "atomic, int4[]", body: "select 1"},
		{name: "quoted_qualified_names", definition: `create function public."Rôle"("begin" public."atomic") returns integer language sql as 'select 1'`, args: "atomic", body: "select 1", function: "Rôle"},
		{name: "qualified_type_control", definition: "create function ib_role(begin public.atomic) returns integer language sql as 'select 1'", args: "atomic", body: "select 1"},
		{name: "returns_table_signature", definition: "create function ib_role() returns table (begin atomic) language sql as 'select null::atomic'", body: "select null::atomic"},
		{name: "real_atomic_function", definition: "create function ib_role(begin atomic) returns void language sql begin atomic " + atomicBody + " end", args: "atomic", body: atomicBody, bodyStatements: []Statement{DML{}, DML{Writes: []RelationName{{Name: "ib_body"}}}}, atomic: true, innerCall: true},
		{name: "real_atomic_procedure", definition: "create procedure ib_role(in begin atomic, in rest integer[] default array[(1), (2)]) language sql begin atomic " + atomicBody + " end", args: "atomic, int4[]", body: atomicBody, bodyStatements: []Statement{DML{}, DML{Writes: []RelationName{{Name: "ib_body"}}}}, atomic: true, innerCall: true},
		{name: "sql_return_body", definition: "create function ib_role(begin atomic) returns integer language sql return " + nested, args: "atomic", body: "select " + nested},
		{name: "ordinary_argument_control", definition: "create function ib_role(start integer) returns integer language sql as 'select 1'", args: "int4", body: "select 1"},
	} {
		t.Run(row.name, func(t *testing.T) {
			name := row.function
			if name == "" {
				name = "ib_role"
			}
			definition := CreateFunction{Name: RelationName{Name: name}, Args: row.args, Language: "sql", Body: row.body}
			placed := []Placed{{Statement: definition}}
			body := row.bodyStatements
			if body == nil {
				body = []Statement{DML{}}
			}
			for _, statement := range body {
				placed = append(placed, Placed{Statement: statement, InBody: true, Function: true, At: -1})
			}
			sql := " \n\t" + row.definition + ";\n" + tail + ";"
			reading := requireRolePieces(t, sql, []rolePieceWant{{text: row.definition, placed: placed}, {text: tail, placed: trailing}})
			if !row.atomic {
				if got := Statements(sql); !slices.Equal(got, []string{row.definition, tail}) {
					t.Errorf("Statements = %q, want the independent signature and outer ALTER", got)
				}
			}
			if row.innerCall {
				inner := RelationName{Name: "ib_role_inner"}
				if !slices.Contains(reading.Pieces[0].Calls, inner) || slices.Contains(reading.Pieces[0].ExecutedCalls, inner) || slices.Contains(reading.Pieces[1].Calls, inner) {
					t.Errorf("routine boundary changed a dormant body's call: %#v", reading.Pieces)
				}
			}
			gotBody, _, err := ReadFunctionBody(definition)
			if err != nil {
				t.Fatalf("ReadFunctionBody: %v", err)
			}
			requireRoleFacts(t, "ReadFunctionBody", gotBody, body)
		})
	}
}

func TestReadStatementsKeepsConflictTargetsAfterOutputLabels(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, sql, target string
		writes            []RelationName
	}{
		{name: "select_case_returning_end", sql: "insert into public.ib_target (a, b) select 1 case, 2 on conflict (a, b) do nothing returning a end", target: "(a, b)"},
		{name: "returning_case_is_a_label", sql: "insert into public.ib_target (a, b) values (1, 2) on conflict (b, a) do nothing returning a case", target: "(b, a)"},
		{name: "returning_end_then_case", sql: "insert into public.ib_target (a, b) values (1, 2) on conflict (a, b) do update set b = excluded.b returning a end, b case", target: "(a, b)"},
		{name: "real_nested_case_then_bare_label", sql: "insert into public.ib_target (a, b) select case when true then case when false then (array[1, (2)])[1] else 1 end else 9 end case, 2 on conflict (a, b) do nothing returning a end", target: "(a, b)"},
		{name: "returning_labels_in_modifying_with", sql: "with d as (insert into public.ib_source (x, y) values (3, 4) returning x case, y end) insert into public.ib_target (a, b) select 1 case, 2 on conflict (a, b) do nothing returning a end", target: "(a, b)", writes: []RelationName{{Name: "ib_source"}, {Name: "ib_target"}}},
		{name: "quoted_labels_control", sql: `insert into public.ib_target (a, b) select 1 "case", 2 "end" on conflict (a, b) do nothing returning a "case", b "end"`, target: "(a, b)"},
		{name: "explicit_as_labels_control", sql: "insert into public.ib_target (a, b) select 1 as case, 2 as end on conflict (a, b) do nothing returning a as case, b as end", target: "(a, b)"},
		{name: "qualified_names_control", sql: `insert into public.ib_target (a, b) select q."case", q."end" from (select 1 as "case", 2 as "end") q where true on conflict (b, a) do nothing`, target: "(b, a)"},
		{name: "labels_without_conflict", sql: "insert into public.ib_target (a, b) select 1 case, 2 returning a end"},
		{name: "select_labels_without_a_write", sql: "select 1 case, 2 end", writes: []RelationName{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			writes := row.writes
			if writes == nil {
				writes = []RelationName{{Name: "ib_target"}}
			} else if len(writes) == 0 {
				writes = nil
			}
			want := DML{Writes: writes}
			if row.target != "" {
				want.Conflicts = []Conflict{{Table: RelationName{Name: "ib_target"}, Target: row.target}}
			}
			requireRolePieces(t, " \n"+row.sql+";", []rolePieceWant{{text: row.sql, placed: []Placed{{Statement: want}}}})
		})
	}
}

func TestReadStatementsRefusesLateOrMissingRoleClosers(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, sql string }{
		{"missing_signature_parenthesis", "create function ib_role(begin atomic returns integer language sql as 'select 1'; alter table ib_target add column role_key integer unique"},
		{"late_signature_parenthesis", "create function ib_role(begin atomic returns integer language sql as 'select 1'; alter table ib_target add column role_key integer unique; )"},
		{"missing_atomic_end", "create function ib_role(start integer) returns void language sql begin atomic select 1; alter table ib_target add column role_key integer unique;"},
		{"late_case_end", "insert into ib_target (a) select case when true then 1; update ib_source set x = 2; end"},
		{"late_parenthesis", "insert into ib_target (a) select (1; update ib_source set x = 2; )"},
		{"late_bracket", "insert into ib_target (a) select array[1, (2); update ib_source set x = 2; ]"},
	} {
		t.Run(row.name, func(t *testing.T) {
			if _, err := parseTree(row.sql); err == nil {
				t.Fatal("libpg_query accepts the fixture intended to have an unclosed caller interval")
			}
			check := func(reader string, statements []Statement) {
				t.Helper()
				if len(statements) == 0 {
					t.Fatalf("%s lost the malformed statement without a classification refusal", reader)
				}
				if _, ok := statements[0].(Unclassified); !ok {
					t.Errorf("%s first statement = %#v, want mandatory classification refusal rather than an admitted incomplete reading", reader, statements[0])
					return
				}
				why, fix := AnySizeRefusal(Placed{Statement: statements[0]})
				if why == "" || fix == "" {
					t.Errorf("%s refusal = %q, fix %q; want a classification refusal and a remedy", reader, why, fix)
				}
			}
			statements, err := ReadStatements(row.sql)
			if err != nil {
				t.Fatalf("ReadStatements returned an unrelated reader error instead of classifying the lexically complete malformed scope: %v", err)
			}
			check("ReadStatements", statements)
			reading, err := ReadPieces(row.sql)
			if err != nil || len(reading.Pieces) == 0 {
				t.Fatalf("ReadPieces = %#v, %v; want a piece carrying the mandatory classification refusal", reading, err)
			}
			var placed []Statement
			for _, piece := range reading.Pieces {
				if piece.Err != nil {
					t.Fatalf("ReadPieces returned an unrelated piece error instead of a mandatory classification refusal: %v", piece.Err)
				}
				for _, statement := range piece.Placed {
					placed = append(placed, statement.Statement)
				}
			}
			check("ReadPieces", placed)
		})
	}
}

func TestReadStatementsKeepsRoutineSignatureBoundariesInsidePLpgSQL(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, definition string }{
		{"function", "create function ib_role(begin atomic) returns integer language sql as 'select 1'"},
		{"procedure", "create procedure ib_role(in begin atomic) language sql as 'select 1'"},
	} {
		t.Run(row.name, func(t *testing.T) {
			const alter = "alter table public.ib_target add column role_key integer unique references public.ib_parent (id)"
			text := "do $role$ begin\n" + row.definition + ";\n" + alter + ";\nend $role$"
			sql := text + ";\nselect 7;"
			function := CreateFunction{Name: RelationName{Name: "ib_role"}, Args: "atomic", Language: "sql", Body: "select 1"}
			column := AddColumn{Table: RelationName{Name: "ib_target"}, Column: AddedColumn{Name: "role_key", Type: "int4", TypeSchema: "pg_catalog", Catalog: true, Unique: true}, References: []RelationName{{Name: "ib_parent"}}}
			want := []Statement{function, DML{}, column, DML{}}
			oracle, err := libpgQueryRead(sql)
			if err != nil {
				t.Fatalf("libpg_query's nested routine reading: %v", err)
			}
			for _, reader := range []struct {
				name string
				read func(string) ([]Statement, error)
			}{
				{"ReadStatements", ReadStatements},
				{"ReadStatementsAndCalls", func(sql string) ([]Statement, error) {
					statements, _, err := ReadStatementsAndCalls(sql)
					return statements, err
				}},
			} {
				got, err := reader.read(sql)
				if err != nil {
					t.Errorf("%s: %v", reader.name, err)
					continue
				}
				if err := sameReadings(got, oracle.statements, oracle.sqlBodies, true); err != nil {
					t.Errorf("%s differs from libpg_query: %v", reader.name, err)
				}
				requireRoleFacts(t, reader.name, got, want)
			}
			reading, err := ReadPieces(sql)
			if err != nil || len(reading.Pieces) != 2 {
				t.Fatalf("ReadPieces = %#v, %v; want the do body and independent outer SELECT", reading, err)
			}
			expected := []Placed{
				{Statement: function, InBody: true, At: strings.Index(text, row.definition)},
				{Statement: DML{}, InBody: true, Function: true, At: -1},
				{Statement: column, InBody: true, At: strings.Index(text, alter)},
			}
			if piece := reading.Pieces[0]; piece.Err != nil || piece.Text != text || !reflect.DeepEqual(piece.Placed, expected) {
				t.Errorf("PL/pgSQL routine signature swallowed or misplaced the unsafe outer ALTER: %#v, want %#v", piece, expected)
			}
			if piece := reading.Pieces[1]; piece.Err != nil || piece.Text != "select 7" || !reflect.DeepEqual(piece.Placed, []Placed{{Statement: DML{}}}) {
				t.Errorf("SELECT after the do body = %#v, want an independent top-level DML", piece)
			}
		})
	}
}

func TestReadStatementsKeepsUnicodeRoutineSettingBoundaries(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, definition, body string
		refused                bool
	}{
		{name: "custom_unicode_escape", definition: "create function public.ib_f() returns int language sql set application_name to U&'a!0062' uescape '!' as 'select 1'", body: "select 1"},
		{name: "escaped_unicode_escape_marker", definition: `create function public.ib_f() returns int language sql set application_name to U&'a!0062' uescape E'\x21' as 'select 1'`, body: "select 1"},
		{name: "default_unicode_escape", definition: `create function public.ib_f() returns int language sql set application_name to U&'a\0062' as 'select 1'`, body: "select 1"},
		{name: "unicode_setting_before_language", definition: "create function public.ib_f() returns int set application_name to U&'a!0062' uescape '!' language sql as 'select 1'", body: "select 1"},
		{name: "escaped_marker_setting_before_language", definition: `create function public.ib_f() returns int set application_name to U&'a!0062' uescape E'\x21' language sql as 'select 1'`, body: "select 1"},
		{name: "unicode_setting_list", definition: "create function public.ib_f() returns int language sql set search_path to U&'a!0062' uescape '!', public as 'select 1'", body: "select 1"},
		{name: "escaped_marker_setting_list", definition: `create function public.ib_f() returns int language sql set search_path to U&'a!0062' uescape E'\x21', public as 'select 1'`, body: "select 1"},
		{name: "unicode_setting_atomic_body", definition: "create function public.ib_f() returns int language sql set application_name to U&'a!0062' uescape '!' begin atomic select 1; end", body: "select 1;"},
		{name: "escaped_marker_setting_atomic_body", definition: `create function public.ib_f() returns int language sql set application_name to U&'a!0062' uescape E'\x21' begin atomic select 1; end`, body: "select 1;"},
		{name: "ordinary_setting", definition: "create function public.ib_f() returns int language sql set application_name to 'ab' as 'select 1'", body: "select 1"},
		{name: "default_setting", definition: "create function public.ib_f() returns int language sql set application_name to default as 'select 1'", body: "select 1"},
		{name: "forbidden_setting_same_unicode_value", definition: "create function public.ib_f() returns int language sql set constraint_exclusion to U&'a!0062' uescape '!' as 'select 1'", body: "select 1", refused: true},
		{name: "forbidden_setting_escaped_marker", definition: `create function public.ib_f() returns int language sql set constraint_exclusion to U&'a!0062' uescape E'\x21' as 'select 1'`, body: "select 1", refused: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			forEachFollowingAlter(t, func(t *testing.T, after rolePieceWant) {
				function := CreateFunction{Name: RelationName{Name: "ib_f"}, Language: "sql", Body: row.body}
				placed := []Placed{{Statement: function}, {Statement: DML{}, InBody: true, Function: true, At: -1}}
				sql := " \n\t" + row.definition + ";\n\t" + after.text + ";"
				reading := requireRolePieces(t, sql, []rolePieceWant{{text: row.definition, placed: placed, refused: row.refused}, after})
				if len(reading.Pieces[0].Placed) == 0 {
					t.Fatal("the routine setting consumed the definition and its SQL body")
				}
				gotFunction, ok := reading.Pieces[0].Placed[0].Statement.(CreateFunction)
				if !ok {
					t.Fatalf("definition = %#v, want its ordinary SQL function", reading.Pieces[0].Placed[0].Statement)
				}
				why, fix := AnySizeRefusal(reading.Pieces[0].Placed[0])
				if row.refused && (!strings.Contains(why, "constraint_exclusion") || fix == "") {
					t.Errorf("routine setting refusal = (%q, %q), want the guarded setting and a remedy", why, fix)
				}
				body, _, err := ReadFunctionBody(gotFunction)
				if err != nil {
					t.Fatalf("ReadFunctionBody: %v", err)
				}
				requireRoleFacts(t, "ReadFunctionBody", body, []Statement{DML{}})
			})
		})
	}
}

func TestReadStatementsRefusesUndecodedRoutineLiterals(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, definition, refusal string }{
		{"unicode_as_default_escape", `create function public.ib_f() returns int language sql as U&'select \0031'`, "escape"},
		{"unicode_as_custom_escape", "create function public.ib_f() returns int language sql as U&'select !0031' uescape '!'", "escape"},
		{"unicode_as_escaped_escape_marker", `create function public.ib_f() returns int language sql as U&'select !0031' uescape E'\x21'`, "escape"},
		{"unicode_language_default_escape", `create function public.ib_f() returns int language U&'\0073ql' as 'select 1'`, "language"},
		{"unicode_language_custom_escape", "create function public.ib_f() returns int language U&'!0073ql' uescape '!' as 'select 1'", "language"},
		{"unicode_language_escaped_escape_marker", `create function public.ib_f() returns int language U&'!0073ql' uescape E'\x21' as 'select 1'`, "language"},
		{"unicode_language_atomic_body", `create function public.ib_f() returns int language U&'\0073ql' begin atomic select 1; end`, "language"},
		{"unicode_language_return_body", `create function public.ib_f() returns int language U&'\0073ql' return 1`, "language"},
		{"unicode_language_custom_escape_atomic_body", "create function public.ib_f() returns int language U&'!0073ql' uescape '!' begin atomic select 1; end", "language"},
		{"unicode_language_escaped_escape_marker_atomic_body", `create function public.ib_f() returns int language U&'!0073ql' uescape E'\x21' begin atomic select 1; end`, "language"},
		{"escaped_literal_language", `create function public.ib_f() returns int language E'\x73ql' as 'select 1'`, "language"},
	} {
		t.Run(row.name, func(t *testing.T) {
			forEachFollowingAlter(t, func(t *testing.T, after rolePieceWant) {
				sql := " \n\t" + row.definition + ";\n\t" + after.text + ";"
				if _, err := parseTree(sql); err != nil {
					t.Fatalf("libpg_query refuses the Unicode routine boundary fixture: %v", err)
				}
				requireRoleRejection(t, sql, row.definition, after, func(reader string, statements []Statement) {
					t.Helper()
					refused := false
					for _, statement := range statements {
						switch statement := statement.(type) {
						case Unclassified:
						case DynamicSQL:
							why, fix := AnySizeRefusal(Placed{Statement: statement})
							if !strings.Contains(strings.ToLower(why), row.refusal) || fix == "" {
								t.Errorf("%s refusal = %q, fix %q; want the undecoded %s class and a remedy", reader, why, fix, row.refusal)
							} else {
								refused = true
							}
						case CreateFunction:
							t.Errorf("%s invents a definition from an undecoded routine literal: %#v", reader, statement)
						default:
							t.Errorf("%s derives a body fact from an undecoded routine literal: %#v", reader, statement)
						}
						if why, fix := AnySizeRefusal(Placed{Statement: statement}); why != "" && fix == "" {
							t.Errorf("%s refusal has no remedy: %q", reader, why)
						}
					}
					if !refused {
						t.Errorf("%s has no DynamicSQL with the undecoded literal's refusal %q: %#v", reader, row.refusal, statements)
					}
				})
			})
		})
	}
}

func TestDefinedBelowReplacesARoutineOfTheSameArgsWithItsParameterContext(t *testing.T) {
	t.Parallel()
	const body = " begin select 1 into v; end "
	define := func(parameter string) string {
		return "create function public.ib_ctx(" + parameter + " int) returns void language plpgsql as $$" + body + "$$"
	}
	for _, row := range []struct {
		name, first, last string
		want              Statement
	}{
		{name: "declared_target_last", first: "w", last: "v", want: DML{}},
		{name: "undeclared_target_last", first: "v", last: "w"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			set := []Migration{
				{Version: 10, Name: "0010_m.up.sql", SQL: define(row.first)},
				{Version: 20, Name: "0020_m.up.sql", SQL: "select 1"},
				{Version: 30, Name: "0030_m.up.sql", SQL: define(row.last)},
			}
			name := RelationName{Name: "ib_ctx"}
			lookup := DefinedBelow(set, 1000)
			definitions := lookup(name)
			if len(definitions) != 1 || definitions[0].Name != name || definitions[0].Body != body {
				t.Fatalf("DefinedBelow = %#v, want the one definition of ib_ctx(int) with body %q", definitions, body)
			}
			followed, err := FollowCalls([]RelationName{name}, lookup)
			if err != nil {
				t.Fatalf("FollowCalls: %v", err)
			}
			var facts []Statement
			for _, fact := range followed {
				facts = append(facts, fact.Statement)
			}
			if row.want == nil {
				requireOutputClassificationRefusal(t, "FollowCalls", facts)
			} else {
				requireRoleFacts(t, "FollowCalls", facts, []Statement{row.want})
			}
		})
	}
}

func TestReadStatementsDoesNotTreatCopiedOrShadowedTextAsInteger(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"sqlerrm", "sqlstate"} {
		t.Run(name, func(t *testing.T) {
			for _, row := range []struct {
				name, declaration, opening, expression string
				integer, handled                       bool
			}{
				{name: "outer_integer_outside_handler", declaration: name + " integer;", opening: "begin", expression: name, integer: true},
				{name: "handler_shadows_outer_integer", declaration: name + " integer;", opening: "begin raise exception '0; create table ib_other.hidden (id int)'; exception when others then", expression: name, handled: true},
				{name: "handler_shadows_quoted_outer_integer", declaration: `"` + name + `" integer;`, opening: "begin null; exception when others then", expression: `"` + name + `"`, handled: true},
				{name: "handler_keeps_unrelated_integer", declaration: name + " integer; n integer;", opening: "begin null; exception when others then", expression: "n", integer: true, handled: true},
				{name: "handler_keeps_quoted_uppercase_integer", declaration: `"` + strings.ToUpper(name) + `" integer;`, opening: "begin null; exception when others then", expression: `"` + strings.ToUpper(name) + `"`, integer: true, handled: true},
				{name: "inner_integer_shadows_handler", declaration: name + " integer;", opening: "begin null; exception when others then declare " + name + " integer; begin", expression: name, integer: true, handled: true},
			} {
				t.Run(row.name, func(t *testing.T) {
					stmt := "execute format('select 1 + %s', " + row.expression + ")"
					body := " declare " + row.declaration + " " + row.opening + " " + stmt + "; end "
					if row.name == "inner_integer_shadows_handler" {
						body += "; end "
					}
					var statement Statement = DynamicSQL{}
					if row.integer {
						statement = DML{}
					}
					requirePLBody(t, "ib_handler", body, plBodyWant{
						facts:         []Placed{{Statement: statement, Template: row.integer, ValueArgs: row.integer, Handled: row.handled, At: strings.Index(body, stmt)}},
						refused:       !row.integer,
						calls:         []RelationName{{Name: "format"}},
						followed:      []FollowedStatement{{Function: RelationName{Name: "ib_handler"}, Statement: statement, Template: row.integer}},
						withoutOracle: true,
					})
				})
			}
		})
	}
	for _, typ := range []string{"smallint", "integer", "int", "bigint"} {
		t.Run(typ, func(t *testing.T) {
			for _, row := range []struct {
				name, declaration string
				integer           bool
			}{
				{name: "plain", declaration: "h " + typ + ";", integer: true},
				{name: "constant", declaration: "h constant " + typ + " := 7;", integer: true},
				{name: "not_null_default", declaration: "h " + typ + " not null default 7;", integer: true},
				{name: "copied_text", declaration: `"` + typ + `" text; h ` + typ + "%type := '0; create table ib_other.hidden (id int)';"},
				{name: "copied_integer_is_unproved", declaration: `"` + typ + `" integer; h ` + typ + "%type;"},
				{name: "copied_row", declaration: "h " + typ + "%rowtype;"},
				{name: "quoted", declaration: `h "` + typ + `";`},
				{name: "qualified", declaration: "h public." + typ + ";"},
				{name: "modified", declaration: "h numeric(8, 0);"},
				{name: "array", declaration: "h " + typ + "[];"},
			} {
				t.Run(row.name, func(t *testing.T) {
					stmt := "execute format('select 1 + %s', h)"
					body := " declare " + row.declaration + " begin " + stmt + "; end "
					var statement Statement = DynamicSQL{}
					if row.integer {
						statement = DML{}
					}
					calls := []RelationName{{Name: "format"}}
					if row.name == "modified" {
						calls = []RelationName{{Name: "numeric"}, {Name: "format"}}
					}
					requirePLBody(t, "ib_type", body, plBodyWant{
						facts:         []Placed{{Statement: statement, Template: row.integer, ValueArgs: row.integer, At: strings.Index(body, stmt)}},
						refused:       !row.integer,
						calls:         calls,
						followed:      []FollowedStatement{{Function: RelationName{Name: "ib_type"}, Statement: statement, Template: row.integer}},
						withoutOracle: !row.integer,
					})
				})
			}
		})
	}
}

func TestDefinedBelowKeepsSplitModeIntegerAndTextOverloadsInBothOrders(t *testing.T) {
	t.Parallel()
	const body = " declare n alias for $1; begin execute format('insert into ib_sink values (%s)', n); end "
	for _, order := range []struct {
		name  string
		types [2]string
	}{
		{name: "integer_first", types: [2]string{"integer", "text"}},
		{name: "text_first", types: [2]string{"text", "integer"}},
	} {
		t.Run(order.name, func(t *testing.T) {
			var set []Migration
			for i, typ := range order.types {
				set = append(set, Migration{Version: i + 1, Name: typ + ".up.sql", SQL: "create function public.ib_twins(in out int4 " + typ + ") language plpgsql as $$" + body + "$$"})
			}
			name := RelationName{Name: "ib_twins"}
			lookup := DefinedBelow(set, 1000)
			definitions := lookup(name)
			if len(definitions) != 2 {
				t.Errorf("DefinedBelow = %#v, want independent integer and text overloads", definitions)
			}
			for i, definition := range definitions {
				if i >= len(order.types) {
					break
				}
				args := "int4"
				if order.types[i] == "text" {
					args = "text"
				}
				if definition.Name != name || definition.Args != args || definition.Body != body {
					t.Errorf("definition %d = %#v, want %s(%s) with its complete body", i, definition, name, args)
				}
			}
			followed, err := FollowCalls([]RelationName{name}, lookup)
			if err != nil {
				t.Fatalf("FollowCalls: %v", err)
			}
			if len(followed) != 2 {
				t.Fatalf("FollowCalls = %#v, want one fact per overload", followed)
			}
			for i, typ := range order.types {
				fact := followed[i]
				if fact.Function != name || fact.Template != (typ == "integer") || fact.Retained {
					t.Errorf("FollowCalls %s placement = %#v", typ, fact)
				}
				if typ == "integer" {
					requireRoleFacts(t, "FollowCalls integer", []Statement{fact.Statement}, []Statement{DML{Writes: []RelationName{{Name: "ib_sink"}}}})
				} else {
					requireRoleFacts(t, "FollowCalls text", []Statement{fact.Statement}, []Statement{DynamicSQL{}})
					requireTemplateRefusal(t, "FollowCalls text", Placed{Statement: fact.Statement, InBody: true, Function: true}, "template")
				}
				why, fix := AnySizeRefusal(Placed{Statement: fact.Statement, InBody: true, Function: true, Template: fact.Template})
				if (why != "") != (typ == "text") || (fix != "") != (typ == "text") {
					t.Errorf("FollowCalls %s refusal = (%q, %q), want refusal only for text", typ, why, fix)
				}
			}
		})
	}
}
