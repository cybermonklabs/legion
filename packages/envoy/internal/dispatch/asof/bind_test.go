package asof_test

import (
	"errors"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

func mustCut(t *testing.T, raw string) asof.Cut {
	t.Helper()
	cut, err := asof.ParseCut(raw)
	if err != nil {
		t.Fatalf("ParseCut(%q): %v", raw, err)
	}
	return cut
}

type boundRow struct {
	name string
	sql  string
	want string
}

func TestBindKeepsTheStatementsOwnWithList(t *testing.T) {
	cut := mustCut(t, "2026-11-10T00:00:00Z")
	shadows := asof.Shadows(cut, "events")
	if !strings.Contains(shadows, "public.events") || !strings.Contains(shadows, "'2026-11-10T00:00:00.000000Z'::timestamptz") {
		t.Fatalf("Shadows(%s, events) = %q, want the events shadow reading public.events up to the cut's literal", cut, shadows)
	}

	for _, row := range ownWithListRows(cut) {
		t.Run(row.name, func(t *testing.T) {
			got, err := asof.Bind(row.sql, cut)
			if err != nil {
				t.Fatalf("Bind(%q): %v", row.sql, err)
			}
			if got != row.want {
				t.Errorf("Bind(%q)\n got: %q\nwant: %q", row.sql, got, row.want)
			}
		})
	}
}

func ownWithListRows(cut asof.Cut) []boundRow {
	shadows := asof.Shadows(cut, "events")
	return []boundRow{
		{
			name: "a plain select",
			sql:  "select count(*) from events",
			want: "with " + shadows + "\nselect count(*) from events",
		},
		{
			name: "a leading comment and blank lines stay first",
			sql:  "-- the issue's events\n\n/* newest /* nested */ first */\n  select id from events order by id desc",
			want: "-- the issue's events\n\n/* newest /* nested */ first */\n  with " + shadows + "\nselect id from events order by id desc",
		},
		{
			name: "its own WITH list",
			sql:  "WITH x AS (SELECT id FROM events) SELECT * FROM x",
			want: "WITH " + shadows + ", x AS (SELECT id FROM events) SELECT * FROM x",
		},
		{
			name: "with recursive keeps recursive",
			sql:  "with recursive chain(key, depth) as materialized (select 'A-1', 0 union all select issues.parent_key, chain.depth + 1 from issues join chain on issues.key = chain.key) select key from chain",
			want: "with recursive " + asof.Shadows(cut, "issues") + ", chain(key, depth) as materialized (select 'A-1', 0 union all select issues.parent_key, chain.depth + 1 from issues join chain on issues.key = chain.key) select key from chain",
		},
		{
			name: "search and cycle clauses stay in its list",
			sql:  "with recursive walk(n, m) as (select 1, 1 union all select n + 1, m from walk where n < 3) search depth first by n, m set ordering cycle n, m set looped to 'Y' default 'N' using path, again as not materialized (select n from walk) select n from again where n in (select id from events)",
			want: "with recursive " + shadows + ", walk(n, m) as (select 1, 1 union all select n + 1, m from walk where n < 3) search depth first by n, m set ordering cycle n, m set looped to 'Y' default 'N' using path, again as not materialized (select n from walk) select n from again where n in (select id from events)",
		},
		{
			name: "a string literal or a dollar-quoted body holds with and insert",
			sql:  "select 'with x as (insert into t values (1))' as w, $body$ ) with insert $body$ as b from events",
			want: "with " + shadows + "\nselect 'with x as (insert into t values (1))' as w, $body$ ) with insert $body$ as b from events",
		},
		{
			name: "literals inside its own WITH list hold a closing parenthesis and delete",
			sql:  `with x as (select $$ ) insert into t $$ as b, E'it\'s ) delete' as e, 'a'') update' as s, "update)" from events) select * from x`,
			want: "with " + shadows + `, x as (select $$ ) insert into t $$ as b, E'it\'s ) delete' as e, 'a'') update' as s, "update)" from events) select * from x`,
		},
		{
			name: "parenthesised selects",
			sql:  "(select id from events where type = 'a') union (select id from events where type = 'b')",
			want: "with " + shadows + "\n(select id from events where type = 'a') union (select id from events where type = 'b')",
		},
	}
}

func TestABoundStatementThatWritesIsRefused(t *testing.T) {
	cut := mustCut(t, "2026-11-10T00:00:00Z")

	for _, row := range refusedWriteRows {
		t.Run(row.name, func(t *testing.T) {
			bound, err := asof.Bind(row.sql, cut)
			var refused *asof.RefusedError
			if !errors.As(err, &refused) {
				t.Fatalf("Bind(%q) = %q, %v; want an *asof.RefusedError", row.sql, bound, err)
			}
			if refused.Statement != row.statement {
				t.Errorf("Bind(%q) refusal names %q, want %q", row.sql, refused.Statement, row.statement)
			}
			if !strings.Contains(err.Error(), row.statement) {
				t.Errorf("Bind(%q) refusal %q does not name the statement %q", row.sql, err.Error(), row.statement)
			}
		})
	}

	t.Run("select for update is a read by this rule, not a refusal", func(t *testing.T) {
		const sql = selectForUpdate
		bound, err := asof.Bind(sql, cut)
		if err != nil {
			t.Fatalf("Bind(%q): %v, want it bound", sql, err)
		}
		if want := "with " + asof.Shadows(cut, "issues") + "\n" + sql; bound != want {
			t.Errorf("Bind(%q)\n got: %q\nwant: %q", sql, bound, want)
		}
	})
}

const longWrite = "delete from events where type in ('issue.created', 'issue.updated', 'issue.closed', 'ask.opened')"

var refusedWriteRows = []struct {
	name      string
	sql       string
	statement string
}{
	{name: "insert", sql: "insert into events (type) values ('x')", statement: "insert into events (type) values ('x')"},
	{name: "update", sql: "UPDATE issues SET title = 'x'", statement: "UPDATE issues SET title = 'x'"},
	{name: "delete", sql: "  -- clean up\n  delete from events", statement: "delete from events"},
	{name: "merge", sql: "merge into issues using projects on false when not matched then do nothing", statement: "merge into issues using projects on false when not matched then do nothing"},
	{
		name:      "a data-modifying member of its own WITH list",
		sql:       "with m as (insert into events (type) values ('x') returning id) select id from m",
		statement: "with m as (insert into events (type) values ('x') returning id) select id from m",
	},
	{name: "a write after its own WITH list", sql: "with x as (select 1) delete from events", statement: "with x as (select 1) delete from events"},
	{name: "a second statement after a read", sql: "select 1; delete from events", statement: "select 1; delete from events"},
	{name: "a second statement after a setting", sql: "set local statement_timeout = '15s'; delete from events", statement: "set local statement_timeout = '15s'; delete from events"},
	{name: "a long statement is named by its first 80 characters", sql: longWrite, statement: longWrite[:80]},
}

const selectForUpdate = "select id from issues where key = $1 for update"

func TestBindWritesOnlyTheShadowsAStatementNames(t *testing.T) {
	cut := mustCut(t, "2026-11-10T00:00:00Z")

	for _, row := range namedShadowsRows(cut) {
		t.Run(row.name, func(t *testing.T) {
			got, err := asof.Bind(row.sql, cut)
			if err != nil {
				t.Fatalf("Bind(%q): %v", row.sql, err)
			}
			if got != row.want {
				t.Errorf("Bind(%q)\n got: %q\nwant: %q", row.sql, got, row.want)
			}
		})
	}

	t.Run("a write that names no shadowed table is refused", func(t *testing.T) {
		const sql = unshadowedWrite
		bound, err := asof.Bind(sql, cut)
		var refused *asof.RefusedError
		if !errors.As(err, &refused) {
			t.Fatalf("Bind(%q) = %q, %v; want an *asof.RefusedError", sql, bound, err)
		}
	})
}

func namedShadowsRows(cut asof.Cut) []boundRow {
	return []boundRow{
		{
			name: "a statement that names asks and issues gets those two shadows, in the shadows' order",
			sql:  "select a.id from asks a join issues i on i.key = a.issue_key",
			want: "with " + asof.Shadows(cut, "issues", "asks") + "\nselect a.id from asks a join issues i on i.key = a.issue_key",
		},
		{
			name: "a word in capitals and a quoted identifier in the table's case name their tables",
			sql:  `select * from ISSUES join "asks" on true join "Events" on true`,
			want: "with " + asof.Shadows(cut, "issues", "asks") + "\n" + `select * from ISSUES join "asks" on true join "Events" on true`,
		},
		{
			name: "its own WITH list gets only the shadows its members name",
			sql:  "with mine as (select key from issues) select key from mine",
			want: "with " + asof.Shadows(cut, "issues") + ", mine as (select key from issues) select key from mine",
		},
		{
			name: "a statement that names no shadowed table",
			sql:  "select login from people where login = $1",
			want: "select login from people where login = $1",
		},
		{
			name: "its own WITH list that names no shadowed table",
			sql:  "with x as (select 1 as n) select n from x",
			want: "with x as (select 1 as n) select n from x",
		},
		{
			name: "table names inside a string literal, a dollar-quoted body and comments",
			sql:  "-- events\nselect 'issues' as a, E'asks' as b, $q$ comments $q$ as c /* messages */ from people",
			want: "-- events\nselect 'issues' as a, E'asks' as b, $q$ comments $q$ as c /* messages */ from people",
		},
		{
			name: "an E string that goes on after a newline",
			sql:  "select e'x'\n'\\'' as a from events where 'y' = 'y'",
			want: "with " + asof.Shadows(cut, "events") + "\nselect e'x'\n'\\'' as a from events where 'y' = 'y'",
		},
		{
			name: "a -- comment that a carriage return ends",
			sql:  "select 1 -- n\rfrom events",
			want: "with " + asof.Shadows(cut, "events") + "\nselect 1 -- n\rfrom events",
		},
		{
			name: "B'...' and X'...' literals",
			sql:  "select B'101' as b, X'1F' as x from events",
			want: "with " + asof.Shadows(cut, "events") + "\nselect B'101' as b, X'1F' as x from events",
		},
	}
}

const unshadowedWrite = "insert into people (login) values ('x')"

func TestBindPassesStatementsThatReadNoTable(t *testing.T) {
	cut := mustCut(t, "2026-11-10T00:00:00Z")
	for _, sql := range passedStatements {
		t.Run(sql, func(t *testing.T) {
			bound, err := asof.Bind(sql, cut)
			if err != nil {
				t.Fatalf("Bind(%q): %v, want it passed", sql, err)
			}
			if bound != sql {
				t.Errorf("Bind(%q) = %q, want the statement unchanged", sql, bound)
			}
		})
	}
}

var passedStatements = []string{
	"set local statement_timeout = '15s'",
	"SET LOCAL hnsw.ef_search = 400",
	"show statement_timeout",
	"savepoint sp_1",
	"release savepoint sp_1",
	"rollback to savepoint sp_1",
	"rollback to savepoint x",
	"rollback transaction to x",
	"ROLLBACK WORK TO SAVEPOINT sp_1",
	"set local statement_timeout = default",
	"set local hnsw.iterative_scan = relaxed_order",
}

func TestBindRefusesAStatementThatLeavesTheReadOnlyTransaction(t *testing.T) {
	cut := mustCut(t, "2026-11-10T00:00:00Z")
	for _, row := range leavingReadOnlyRows() {
		t.Run(row.sql, func(t *testing.T) {
			bound, err := asof.Bind(row.sql, cut)
			var refused *asof.RefusedError
			if !errors.As(err, &refused) {
				t.Fatalf("Bind(%q) = %q, %v; want an *asof.RefusedError", row.sql, bound, err)
			}
			if refused.Statement != row.sql {
				t.Errorf("Bind(%q) refusal names %q, want the statement", row.sql, refused.Statement)
			}
			if refused.Reason != row.reason {
				t.Errorf("Bind(%q) refusal says %q, want %q", row.sql, refused.Reason, row.reason)
			}
		})
	}
}

func leavingReadOnlyRows() []struct {
	sql    string
	reason string
} {
	const (
		modes     = "it sets the modes of a transaction, and read write can make a read at a cut read-write"
		readOnly  = "it sets transaction_read_only, and off can make a read at a cut read-write"
		byDefault = "it sets default_transaction_read_only, and off can make a read at a cut read-write"
		rollsBack = "it ends the transaction rather than roll back to a savepoint, and the statements after it run outside the read-only transaction of the cut"
		notARead  = "it begins with abort, not with select, values, table or ("
	)
	return []struct {
		sql    string
		reason string
	}{
		{sql: "set transaction read write", reason: modes},
		{sql: "SET TRANSACTION ISOLATION LEVEL SERIALIZABLE, READ WRITE", reason: modes},
		{sql: "set local transaction read write", reason: modes},
		{sql: "set session transaction read write", reason: modes},
		{sql: "set session characteristics as transaction read write", reason: modes},
		{sql: "set local session characteristics as transaction read write", reason: modes},
		{sql: "set transaction_read_only = off", reason: readOnly},
		{sql: "set transaction_read_only to off", reason: readOnly},
		{sql: "set local transaction_read_only = off", reason: readOnly},
		{sql: "set session transaction_read_only to off", reason: readOnly},
		{sql: "SET Transaction_Read_Only = OFF", reason: readOnly},
		{sql: `set "transaction_read_only" = off`, reason: readOnly},
		{sql: `set local "TRANSACTION_READ_ONLY" to off`, reason: readOnly},
		{sql: "set default_transaction_read_only = off", reason: byDefault},
		{sql: "set session default_transaction_read_only to off", reason: byDefault},
		{sql: `set "Default_Transaction_Read_Only" = off`, reason: byDefault},
		{sql: "rollback", reason: rollsBack},
		{sql: "ROLLBACK WORK", reason: rollsBack},
		{sql: "rollback transaction", reason: rollsBack},
		{sql: "rollback and chain", reason: rollsBack},
		{sql: "rollback;", reason: rollsBack},
		{sql: "abort", reason: notARead},
	}
}

func TestBindRefusesAUnicodeEscapedIdentifier(t *testing.T) {
	cut := mustCut(t, "2026-11-10T00:00:00Z")
	for _, sql := range unicodeIdentifierStatements {
		t.Run(sql, func(t *testing.T) {
			bound, err := asof.Bind(sql, cut)
			var refused *asof.RefusedError
			if !errors.As(err, &refused) {
				t.Fatalf("Bind(%q) = %q, %v; want an *asof.RefusedError", sql, bound, err)
			}
			if refused.Statement != sql {
				t.Errorf("Bind(%q) refusal names %q, want the statement", sql, refused.Statement)
			}
		})
	}

	const literal = unicodeLiteral
	if bound, err := asof.Bind(literal, cut); err != nil || bound != literal {
		t.Errorf("Bind(%q) = %q, %v; want the statement unchanged", literal, bound, err)
	}
}

func TestBindCutsOnlyTheReservedRankRevisionExpression(t *testing.T) {
	t.Parallel()
	cut := mustCut(t, "2026-11-10T00:00:00Z")
	const marker = "nullif('dispatch_rank_revision_cut', 'dispatch_rank_revision_cut')::timestamptz"
	for _, test := range []struct{ name, sql, want string }{
		{"scalar", "select " + marker, "select " + cut.Literal()},
		{"both occurrences", "select " + marker + ", " + marker, "select " + cut.Literal() + ", " + cut.Literal()},
		{"existing with list", "with mine as (select " + marker + " as at) select at from mine", "with mine as (select " + cut.Literal() + " as at) select at from mine"},
		{"shadowed relation", "select " + marker + " from issues", "with " + asof.Shadows(cut, "issues") + "\nselect " + cut.Literal() + " from issues"},
		{"comments", "-- " + marker + "\nselect /* " + marker + " */ " + marker, "-- " + marker + "\nselect /* " + marker + " */ " + cut.Literal()},
		{"nested comment", "select /* outer /* " + marker + " */ outer */ " + marker, "select /* outer /* " + marker + " */ outer */ " + cut.Literal()},
		{"dollar quoted", "select $body$" + marker + "$body$, " + marker, "select $body$" + marker + "$body$, " + cut.Literal()},
		{"quoted identifier", "select \"" + marker + "\", " + marker, "select \"" + marker + "\", " + cut.Literal()},
		{"plain literal", "select 'nullif(''dispatch_rank_revision_cut'', ''dispatch_rank_revision_cut'')::timestamptz', " + marker, "select 'nullif(''dispatch_rank_revision_cut'', ''dispatch_rank_revision_cut'')::timestamptz', " + cut.Literal()},
		{"other expression", "select nullif('another_cut', 'another_cut')::timestamptz", "select nullif('another_cut', 'another_cut')::timestamptz"},
		{"longer identifier", "select x" + marker, "select x" + marker},
		{"longer cast", "select " + marker + "_other", "select " + marker + "_other"},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := asof.Bind(test.sql, cut)
			if err != nil || got != test.want {
				t.Fatalf("Bind(%q) = %q, %v; want %q", test.sql, got, err, test.want)
			}
		})
	}
}

var unicodeIdentifierStatements = []string{`select * from U&"\0065vents"`, `select * from people join u&"asks" on true`}

const unicodeLiteral = `select U&'\0065vents' as a from people`

// PostgreSQL's lexer refuses a text that holds a literal, a quoted identifier, a dollar-quoted
// body or a comment that it does not close, a number or a parameter with trailing junk
// ($1events, 1.from, 123abc), or an escape that spells no character (e'\uD800'). Bind reads a
// text as that lexer does, so it cannot tell which tables such a text was meant to name
// ($1events holds no word events to the lexer): it refuses the text rather than send it unbound,
// a setting that it would pass unchanged and a text of comments alone too. The refusal names the
// byte of the text, leading comments counted, where the lexer refuses it.
func TestBindRefusesATextPostgreSQLsLexerRefuses(t *testing.T) {
	t.Parallel()
	cut := mustCut(t, "2026-11-10T00:00:00Z")
	for _, row := range lexerRefusedRows {
		t.Run(row.sql, func(t *testing.T) {
			bound, err := asof.Bind(row.sql, cut)
			var refused *asof.RefusedError
			if !errors.As(err, &refused) {
				t.Fatalf("Bind(%q) = %q, %v; want an *asof.RefusedError", row.sql, bound, err)
			}
			if refused.Statement != row.statement {
				t.Errorf("Bind(%q) refusal names %q, want %q", row.sql, refused.Statement, row.statement)
			}
			if want := "PostgreSQL's lexer refuses it at byte " + strconv.Itoa(row.at) + " of its text"; refused.Reason != want {
				t.Errorf("Bind(%q) refusal says %q, want %q", row.sql, refused.Reason, want)
			}
		})
	}
}

var lexerRefusedRows = []struct {
	sql       string
	statement string
	at        int
}{
	{sql: "select $1events", statement: "select $1events", at: 7},
	{sql: `select e'\uD800' from events`, statement: `select e'\uD800' from events`, at: 7},
	{sql: "select 1.from events", statement: "select 1.from events", at: 7},
	{sql: "select 123abc from events", statement: "select 123abc from events", at: 7},
	{sql: "select 'abc from events", statement: "select 'abc from events", at: 7},
	{sql: `select * from "events`, statement: `select * from "events`, at: 14},
	{sql: "select $q$ x from events", statement: "select $q$ x from events", at: 7},
	{sql: "select id from events /* the open ones", statement: "select id from events /* the open ones", at: 22},
	{sql: "set local statement_timeout = '15s", statement: "set local statement_timeout = '15s", at: 30},
	{sql: "-- the events\nselect $1events", statement: "select $1events", at: 21},
	{sql: "/* events", statement: "", at: 0},
}

const bindStatementCorpus = "testdata/bind-statements.txt"

// The statements that the tests of Bind and BenchmarkBind bind are in a file too,
// testdata/bind-statements.txt, so that the tests of a package that cannot import asof read the
// same statements. Each statement those tests bind (boundStatements) is a line of the file, a Go
// string literal as strconv.Quote writes it, and the test names each one that is not by that
// line. A row added to a table of rows is in boundStatements already; a test that binds a
// statement of no table adds it there.
func TestTheBindStatementCorpusHoldsEveryBindStatement(t *testing.T) {
	t.Parallel()
	text, err := os.ReadFile(bindStatementCorpus)
	if err != nil {
		t.Fatal(err)
	}
	held := map[string]bool{}
	for index, line := range strings.Split(string(text), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if !strings.HasPrefix(line, `"`) {
			t.Fatalf("%s:%d begins with neither # nor a double quote: %s", bindStatementCorpus, index+1, line)
		}
		statement, err := strconv.Unquote(line)
		if err != nil {
			t.Fatalf("%s:%d is not a Go string literal (%v): %s", bindStatementCorpus, index+1, err, line)
		}
		held[statement] = true
	}
	for _, statement := range boundStatements(t) {
		if !held[statement] {
			t.Errorf("%s holds no line %s, a statement that a test of Bind or BenchmarkBind binds", bindStatementCorpus, strconv.Quote(statement))
		}
	}
}

func boundStatements(t *testing.T) []string {
	cut := mustCut(t, "2026-11-10T00:00:00Z")
	var statements []string
	for _, row := range ownWithListRows(cut) {
		statements = append(statements, row.sql)
	}
	for _, row := range refusedWriteRows {
		statements = append(statements, row.sql)
	}
	statements = append(statements, selectForUpdate)
	for _, row := range namedShadowsRows(cut) {
		statements = append(statements, row.sql)
	}
	statements = append(statements, unshadowedWrite)
	statements = append(statements, passedStatements...)
	for _, row := range leavingReadOnlyRows() {
		statements = append(statements, row.sql)
	}
	statements = append(statements, unicodeIdentifierStatements...)
	statements = append(statements, unicodeLiteral)
	for _, row := range lexerRefusedRows {
		statements = append(statements, row.sql)
	}
	return append(statements, benchmarkStatements...)
}
