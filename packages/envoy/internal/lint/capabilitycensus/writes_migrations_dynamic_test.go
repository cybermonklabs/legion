package capabilitycensus

import (
	"cmp"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	pg_query "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"
)

// A migration's dynamic SQL is read where the census can put it together: an execute's text
// joined by || from string literals and calls of format whose text is a literal, each %s of it
// taking a literal or an integer variable its body declares once, which stands as $0. What that
// text creates is a fault, as a literal's is, a trigger among it. An execute of anything else, a
// do block in a language other than PL/pgSQL or whose body the scanner does not read, a do block
// or a PL/pgSQL function whose body Postgres's PL/pgSQL parser does not read, SQL a body runs that
// Postgres's parser does not read, a create of an extension, a domain, a type, a trigger or an
// event trigger in a literal, a rename in a literal, and an object created or moved outside
// public, or one a set search path or a create of an extension with cascade could make there, are
// faults too; a create in public by its schema's name and a function's own search path are none.
func TestTheMigrationsPutTogetherTheirDynamicSQLAndReportWhatTheyCannot(t *testing.T) {
	t.Parallel()
	const (
		creates  = "holds an execute whose SQL creates a view"
		cannot   = "holds an execute whose SQL the census cannot put together"
		outside  = "creates v in the schema other"
		renaming = "runs, in a do block, an execute or a function's body, SQL that renames"
		unparsed = "runs, in a do block, an execute or a function's body, SQL that Postgres's parser does not read"
		path     = "sets the search path"
	)
	for _, row := range []struct{ name, migration, want string }{
		{"an execute of literals joined", `do $$ begin execute 'CREATE ' || 'VIEW v AS SELECT 1'; end $$;`, creates},
		{"an execute of a format whose %s takes a literal", `do $$ begin execute format('create %s v as select 1', 'view'); end $$;`, creates},
		{"an execute of a format whose %s takes an integer variable its body declares once",
			"do $$\ndeclare h integer;\nbegin\n  -- the bound\n  execute format('alter table public.t add constraint c check (n < %s) not valid', h);\nend $$;", ""},
		{"an execute of a variable", `do $$ declare q text := 'select 1'; begin execute q; end $$;`, cannot},
		{"an execute that joins a call other than format", `do $$ begin execute 'alter table ' || quote_ident('t') || ' add column c int'; end $$;`, cannot},
		{"an execute of a format whose %s takes a variable of another type", `do $$ declare h text; begin execute format('select %s', h); end $$;`, cannot},
		{"an execute of a format whose integer variable a nested block declares again",
			`do $$ declare h integer; begin declare h text; begin execute format('select %s', h); end; end $$;`, cannot},
		{"an execute of a format of %I", `do $$ begin execute format('alter table %I add column c int', 't'); end $$;`, cannot},
		{"a function's execute of its parameter", `create function run(q text) returns void language plpgsql as $$ begin execute q; end $$;`, cannot},
		{"an execute whose SQL the scanner does not read", `do $$ begin execute 'select ''x'; end $$;`, "holds an execute whose SQL Postgres's scanner does not read"},
		{"a do block in another language", `do language plpython3u $$ plpy.execute('select 1') $$;`, "holds a do block in the language plpython3u"},
		{"a do block whose body the scanner does not read", `do $$ begin raise notice 'x; end $$;`, "holds a do block whose body Postgres's scanner does not read"},
		{"a do block in PL/pgSQL by name", `do language plpgsql $$ begin perform 1; end $$;`, ""},
		{"a create of an extension in a literal", `do $$ begin create extension if not exists pgcrypto; end $$;`, "holds a string literal whose text creates an extension"},
		{"a create of a domain in a literal", `do $$ begin create domain d as text; end $$;`, "holds a string literal whose text creates a domain"},
		{"a create of a type in a literal", `do $$ begin create type k as enum ('a'); end $$;`, "holds a string literal whose text creates a type"},
		{"a create of a trigger in an execute", `do $$ begin execute 'create ' || 'trigger t after insert on people for each row execute function f()'; end $$;`,
			"holds an execute whose SQL creates a trigger"},
		{"a create of a constraint trigger in a literal", `do $$ begin create constraint trigger t after insert on people for each row execute function f(); end $$;`,
			"holds a string literal whose text creates a trigger"},
		{"a create of an event trigger in a literal", `do $$ begin create event trigger e on ddl_command_start execute function f(); end $$;`,
			"holds a string literal whose text creates an event trigger"},
		{"a create of a view a comment splits in a literal", `do $$ begin create /* a view */ view v as select 1; end $$;`, "holds a string literal whose text creates a view"},
		{"a rename in a literal", `do $$ begin alter view v rename to w; end $$;`, renaming},
		{"a view in another schema", `create view other.v as select setseed(0.5);`, outside},
		{"a function in another schema", `create function other.v() returns int language sql as $$ select 1 $$;`, outside},
		{"an extension in another schema", `create extension vector with schema other;`, "creates vector in the schema other"},
		{"an extension created with cascade", `create extension vector cascade;`, "creates the extension vector with cascade"},
		{"a view moved into another schema", "create view v as select 1;\nalter view v set schema other;", "moves an object into the schema other"},
		{"a move in a literal", `do $$ begin alter view v set schema other; end $$;`, "moves an object into the schema other"},
		{"a schema", `create schema other;`, "creates a schema"},
		{"a set search path", `set local search_path = other, public;`, path},
		{"a set_config of the search path in a do block", `do $$ begin perform set_config('search_path', 'other', true); end $$;`, path},
		{"a view in public by its schema's name", `create view public.v as select 1;`, ""},
		{"a function's own search path", `create function f() returns int language sql set search_path = pg_catalog as $$ select 1 $$;`, ""},
		{"a function whose body Postgres's PL/pgSQL parser does not read", `create function f() returns void language plpgsql as $$ begin q.x := 1; end $$;`,
			"holds a do block or a function whose body Postgres's PL/pgSQL parser does not read"},
		{"an execute whose SQL Postgres's parser does not read", `do $$ begin execute 'alter table'; end $$;`, unparsed},
		{"an SQL function whose body Postgres's parser does not read", `create function f() returns int language sql as $$ select from where $$;`, unparsed},
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "0001_dynamic.up.sql"), []byte(row.migration), 0o600); err != nil {
			t.Fatal(err)
		}
		faults := readMigrations(t, dir).faults
		switch {
		case row.want == "" && len(faults) > 0:
			t.Errorf("%s: the migration gives the faults %q, want none", row.name, faults)
		case row.want != "" && (len(faults) != 1 || !strings.HasPrefix(faults[0], "0001_dynamic.up.sql "+row.want)):
			t.Errorf("%s: the migration gives the faults %q, want one starting %q", row.name, faults, row.want)
		}
	}
}

// A do block's, an execute's or a function's body, which need not run, adds a partition or an
// inheritance child, with the trigger on it, as a migration's own statement does: a static
// statement of a PL/pgSQL body, as Postgres's PL/pgSQL parser reads it, a variable of a table's
// row type among its declarations, an execute's SQL the census puts together, and a statement of
// an SQL function's body. A detach, a no inherit, a drop of a trigger and an enable or a disable of
// a trigger or of a rule there, which would take away or change what the census holds, report
// themselves, where a drop of a table and an enable of a trigger that change nothing it holds are
// none.
func TestABodyAddsAChildAsAStatementDoesAndReportsWhatItTakesAway(t *testing.T) {
	t.Parallel()
	const legacy = auditedFunction + `
create table tokens_legacy (like agent_tokens);
create trigger legacy_used after update of last_used_at on tokens_legacy for each row execute function audited();
`
	attached := []string{
		"the table tokens_legacy, a partition or an inheritance child of agent_tokens, takes each write of agent_tokens its rows match",
		"the trigger tokens_legacy.legacy_used can fire on the write of api.server.personalTokenActor (Exec 1), and runs audited",
	}
	for _, row := range []struct{ name, body string }{
		{"an execute of a format", "do $$\ndeclare h integer;\nbegin\n  h := 1;\n" +
			"  execute format('alter table public.agent_tokens attach partition public.tokens_legacy for values from (minvalue) to (%s)', h);\nend $$;"},
		{"an execute of a literal", "do $$ begin execute 'alter table tokens_legacy inherit agent_tokens'; end $$;"},
		{"a do block's own statement", "do $$ begin alter table agent_tokens attach partition tokens_legacy for values in ('x'); end $$;"},
		{"a function's own statement beside a variable of a row type", "create function attach() returns void language plpgsql as $$\n" +
			"declare p public.agent_tokens%rowtype;\nbegin\n  select * into p from agent_tokens limit 1;\n  p.id := 1;\n" +
			"  alter table agent_tokens attach partition tokens_legacy for values in ('x');\nend $$;"},
		{"an SQL function's statement", "create function attach() returns void language sql as $$ alter table tokens_legacy inherit agent_tokens $$;"},
	} {
		t.Run(row.name, func(t *testing.T) {
			wantWriteRunFaults(t, legacy+row.body, admittedWrites, nil, attached)
		})
	}
	const taken = "0001_dynamic.up.sql runs, in a do block, an execute or a function's body, which need not run, SQL that "
	for _, row := range []struct{ name, migration, want string }{
		{"a do block's detach", legacy + "alter table agent_tokens attach partition tokens_legacy for values in ('x');\n" +
			"do $$ begin alter table agent_tokens detach partition tokens_legacy; end $$;", "detaches tokens_legacy from agent_tokens"},
		{"an execute's detach", legacy + "alter table agent_tokens attach partition tokens_legacy for values in ('x');\n" +
			"do $$ begin execute 'alter table agent_tokens detach partition tokens_legacy'; end $$;", "detaches tokens_legacy from agent_tokens"},
		{"a function's no inherit", legacy + "alter table tokens_legacy inherit agent_tokens;\n" +
			"create function detach() returns void language plpgsql as $$ begin alter table tokens_legacy no inherit agent_tokens; end $$;",
			"makes tokens_legacy no longer inherit agent_tokens"},
		{"a do block's disable of a trigger", legacy + "do $$ begin alter table tokens_legacy disable trigger legacy_used; end $$;",
			"enables or disables a trigger on tokens_legacy"},
		{"a do block's disable of a rule", legacy + "create rule legacy_quiet as on delete to tokens_legacy do instead nothing;\n" +
			"do $$ begin alter table tokens_legacy disable rule legacy_quiet; end $$;", "enables or disables a rule on tokens_legacy"},
		{"a do block's drop of a trigger", legacy + "do $$ begin drop trigger legacy_used on tokens_legacy; end $$;", "drops the trigger tokens_legacy.legacy_used"},
		{"a do block's drop of a table that holds nothing", legacy + "do $$ begin drop table if exists scratch; end $$;", ""},
		{"a do block's enable of an enabled trigger", legacy + "do $$ begin alter table tokens_legacy enable trigger legacy_used; end $$;", ""},
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "0001_dynamic.up.sql"), []byte(row.migration), 0o600); err != nil {
			t.Fatal(err)
		}
		faults := readMigrations(t, dir).faults
		switch {
		case row.want == "" && len(faults) > 0:
			t.Errorf("%s: the migration gives the faults %q, want none", row.name, faults)
		case row.want != "" && (len(faults) != 1 || !strings.HasPrefix(faults[0], taken+row.want)):
			t.Errorf("%s: the migration gives the faults %q, want one starting %q", row.name, faults, taken+row.want)
		}
	}
}

// stringCreate is what the text of a string literal of text, a statement whose tokens are
// tokens, creates where Postgres runs it, as a do block's body, an execute's argument or a
// function's body is run, read as a migration's statements are, past their comments: "a function",
// "a view", "a cast", "an operator", "a rule", "a policy", "an extension", "a domain", "a type",
// "a trigger" or "an event trigger", the first such create the census meets in a literal or a
// literal within one; "" where it meets none.
func stringCreate(text string, tokens []*pg_query.ScanToken, depth int) string {
	objects := map[pg_query.Token]string{pg_query.Token_FUNCTION: "a function", pg_query.Token_PROCEDURE: "a function", pg_query.Token_AGGREGATE: "a function",
		pg_query.Token_VIEW: "a view", pg_query.Token_CAST: "a cast", pg_query.Token_OPERATOR: "an operator", pg_query.Token_RULE: "a rule", pg_query.Token_POLICY: "a policy",
		pg_query.Token_EXTENSION: "an extension", pg_query.Token_DOMAIN_P: "a domain", pg_query.Token_TYPE_P: "a type", pg_query.Token_TRIGGER: "a trigger",
		pg_query.Token_EVENT: "an event trigger"}
	tokens = codeTokens(tokens)
	for index, token := range tokens {
		if depth > 0 && token.GetToken() == pg_query.Token_CREATE {
			at := index + 1
			for at < len(tokens) && slices.Contains([]pg_query.Token{pg_query.Token_OR, pg_query.Token_REPLACE, pg_query.Token_TEMP, pg_query.Token_TEMPORARY,
				pg_query.Token_RECURSIVE, pg_query.Token_MATERIALIZED, pg_query.Token_CONSTRAINT}, tokens[at].GetToken()) {
				at++
			}
			if at < len(tokens) && objects[tokens[at].GetToken()] != "" && tokens[at].GetToken() != pg_query.Token_OPERATOR ||
				at+1 < len(tokens) && tokens[at].GetToken() == pg_query.Token_OPERATOR && !slices.Contains([]pg_query.Token{pg_query.Token_CLASS, pg_query.Token_FAMILY}, tokens[at+1].GetToken()) {
				return objects[tokens[at].GetToken()]
			}
		}
		if token.GetToken() != pg_query.Token_SCONST || depth > 8 {
			continue
		}
		inner := literalText(text[token.GetStart():token.GetEnd()])
		if scanned, err := pgquery.Scan(inner); err == nil {
			if object := stringCreate(inner, scanned.GetTokens(), depth+1); object != "" {
				return object
			}
		}
	}
	return ""
}

// publicAlone ends the fault of a migration that makes an object outside public, or can: the
// census keys each object by its name alone, so one of another schema would read as public's.
const publicAlone = "the census reads each object the migrations create by its name alone, as public's: keep every one in public"

// dynamicFault is the fault of the SQL text runs where the census reads no statement of its own:
// text is a migration's statement, or, at depth > 0, the text of a string literal within one,
// which a do block, an execute or a function's body runs, or an execute's SQL; tokens are its
// tokens. The faults are a do block in a language other than PL/pgSQL, or whose body Postgres's
// scanner does not read; an execute, within a literal, whose SQL the census cannot put together
// (executeText), the scanner does not read, or that creates an object (stringCreate); a set of the
// search path, by a set that starts a statement or is within a literal, or by set_config, under
// which a name with no schema makes an object outside public; a move of an object into a schema
// other than public; and, within a literal, a rename. "" where it holds none.
func dynamicFault(text string, tokens []*pg_query.ScanToken, depth int) string {
	const (
		searchPath = "sets the search path, under which a name with no schema can make an object outside public, and " + publicAlone
		renames    = "runs, in a do block, an execute or a function's body, SQL that renames an object, which the census does not read there: " +
			"rename it in a statement of its own"
	)
	tokens = codeTokens(tokens)
	is := tokenIs(tokens)
	named := func(index int) string {
		if index >= len(tokens) {
			return ""
		}
		if is(index, pg_query.Token_SCONST) {
			return strings.ToLower(literalText(text[tokens[index].GetStart():tokens[index].GetEnd()]))
		}
		return foldedName(text, tokens[index])
	}
	for index, token := range tokens {
		switch kind := token.GetToken(); {
		case kind == pg_query.Token_DO && is(index+1, pg_query.Token_SCONST, pg_query.Token_LANGUAGE):
			body, language := index+1, "plpgsql"
			if is(index+1, pg_query.Token_LANGUAGE) {
				body, language = index+3, named(index+2)
			} else if is(index+2, pg_query.Token_LANGUAGE) {
				language = named(index + 3)
			}
			if language != "plpgsql" {
				return "holds a do block in the language " + language + ", whose body the census does not read: write it in PL/pgSQL"
			}
			if !is(body, pg_query.Token_SCONST) {
				return "holds a do block with no body the census finds"
			}
			if _, err := pgquery.Scan(literalText(text[tokens[body].GetStart():tokens[body].GetEnd()])); err != nil {
				return "holds a do block whose body Postgres's scanner does not read: " + err.Error()
			}
		case depth > 0 && kind == pg_query.Token_EXECUTE && !is(index+1, pg_query.Token_FUNCTION, pg_query.Token_PROCEDURE):
			sql, why := executeText(text, tokens, index+1, integerVariables(text, tokens))
			if why != "" {
				return "holds an execute whose SQL the census cannot put together, since " + why + ": join it with || from string literals and calls of format " +
					"whose text is a literal and whose every %s takes a literal or an integer variable the body declares once, or run it as a statement of its own"
			}
			scanned, err := pgquery.Scan(sql)
			if err != nil {
				return "holds an execute whose SQL Postgres's scanner does not read: " + strconv.Quote(sql)
			}
			if object := stringCreate(sql, scanned.GetTokens(), depth+1); object != "" {
				return "holds an execute whose SQL creates " + object + ", which the census does not read where a do block or a function runs it: " +
					"create it in a statement of its own"
			}
			if fault := dynamicFault(sql, scanned.GetTokens(), depth+1); fault != "" {
				return fault
			}
		case kind == pg_query.Token_SET:
			at := index + 1
			if is(at, pg_query.Token_SESSION, pg_query.Token_LOCAL) {
				at++
			}
			switch {
			case (depth > 0 || index == 0) && (named(at) == "search_path" || is(at, pg_query.Token_SCHEMA) && is(at+1, pg_query.Token_SCONST)):
				return searchPath
			case is(at, pg_query.Token_SCHEMA) && at+1 < len(tokens) && named(at+1) != "public":
				return "moves an object into the schema " + named(at+1) + ", and " + publicAlone
			}
		case named(index) == "set_config" && is(index+1, pg_query.Token_ASCII_40) && named(index+2) == "search_path":
			return searchPath
		case depth > 0 && kind == pg_query.Token_RENAME:
			return renames
		case kind == pg_query.Token_SCONST && depth <= 8:
			inner := literalText(text[token.GetStart():token.GetEnd()])
			if scanned, err := pgquery.Scan(inner); err == nil {
				if fault := dynamicFault(inner, scanned.GetTokens(), depth+1); fault != "" {
					return fault
				}
			}
		}
	}
	return ""
}

// bodyOf is the language and the body options give, a do block's arguments or a function's
// options: the language clause's, lower-cased, language where none is there, and the one string of
// the as clause, "" where it holds none or more.
func bodyOf(options []*pg_query.Node, language string) (string, string) {
	body := ""
	for _, option := range options {
		switch element := option.GetDefElem(); element.GetDefname() {
		case "language":
			language = strings.ToLower(element.GetArg().GetString_().GetSval())
		case "as":
			items := element.GetArg().GetList().GetItems()
			if text := element.GetArg().GetString_(); text != nil {
				body = text.GetSval()
			} else if len(items) == 1 {
				body = items[0].GetString_().GetSval()
			}
		}
	}
	return language, body
}

// bodyRuns reads into state, by writeRuns as a body's, each statement that source, the body of
// statement, a do block or a create of a function, in language, runs: in SQL, each statement of
// source; in PL/pgSQL, each statement plpgsqlTexts gives. A body in another language runs no SQL
// the census reads (dynamicFault reports a do block's). It answers the fault of what the census
// cannot read of the body, and writeRuns'.
func (state migrationState) bodyRuns(statement, language, source string) string {
	texts := []string{source}
	switch language {
	case "sql":
	case "plpgsql":
		var why string
		if texts, why = plpgsqlTexts(statement, source); why != "" {
			return why
		}
	default:
		return ""
	}
	for _, text := range texts {
		statements, err := migrationStatements(text)
		if err != nil {
			return "runs, in a do block, an execute or a function's body, SQL that Postgres's parser does not read, so the census cannot tell what it " +
				"changes: " + strconv.Quote(text)
		}
		for _, each := range statements {
			if fault := state.writeRuns(each, true); fault != "" {
				return fault
			}
		}
	}
	return ""
}

// plpgsqlTexts is the SQL each statement of source, the PL/pgSQL body of statement, a do block or
// a create of a function, runs, in the order of their lines, as Postgres's PL/pgSQL parser reads
// the body (plpgsqlRuns): a static statement's text, and the SQL of an execute (executeText),
// each %s taking a literal or an integer variable source declares once (integerVariables). why is
// the fault of what the census cannot read there, "" where it reads it all.
func plpgsqlTexts(statement, source string) (texts []string, why string) {
	parsed, err := pgquery.ParsePlPgSqlToJSON(rowtypesAsRecords(statement, source))
	var functions any
	if err == nil {
		err = json.Unmarshal([]byte(parsed), &functions)
	}
	if err != nil {
		return nil, "holds a do block or a function whose body Postgres's PL/pgSQL parser does not read, so the census cannot tell what it runs: " + err.Error()
	}
	var runs []plpgsqlRun
	plpgsqlRuns(functions, &runs)
	slices.SortStableFunc(runs, func(one, other plpgsqlRun) int { return cmp.Compare(one.line, other.line) })
	var integers map[string]bool
	if scanned, err := pgquery.Scan(source); err == nil {
		integers = integerVariables(source, codeTokens(scanned.GetTokens()))
	}
	for _, run := range runs {
		if !run.execute {
			texts = append(texts, run.text)
			continue
		}
		scanned, err := pgquery.Scan(run.text)
		if err != nil {
			return nil, "holds an execute whose argument Postgres's scanner does not read: " + strconv.Quote(run.text)
		}
		sql, why := executeText(run.text, codeTokens(scanned.GetTokens()), 0, integers)
		if why != "" {
			return nil, "holds an execute whose SQL the census cannot put together, since " + why
		}
		texts = append(texts, sql)
	}
	return texts, ""
}

// plpgsqlRun is a statement of a PL/pgSQL body that runs SQL, as Postgres's PL/pgSQL parser gives
// it: the line of the body it starts on; a static statement's text, or an execute's argument; and
// whether it is an execute.
type plpgsqlRun struct {
	line    float64
	text    string
	execute bool
}

// plpgsqlRuns adds to runs each statement that runs SQL within node, JSON of Postgres's PL/pgSQL
// parser: a static statement (PLpgSQL_stmt_execsql) and an execute (PLpgSQL_stmt_dynexecute). The
// other statements that run SQL, a loop's, a cursor's, a perform's or a return's query, run a
// query that returns rows, which no statement writeRuns reads does.
func plpgsqlRuns(node any, runs *[]plpgsqlRun) {
	switch node := node.(type) {
	case []any:
		for _, each := range node {
			plpgsqlRuns(each, runs)
		}
	case map[string]any:
		for _, key := range slices.Sorted(maps.Keys(node)) {
			line, _ := jsonAt(node[key], "lineno").(float64)
			switch key {
			case "PLpgSQL_stmt_execsql":
				text, _ := jsonAt(node[key], "sqlstmt", "PLpgSQL_expr", "query").(string)
				*runs = append(*runs, plpgsqlRun{line: line, text: text})
			case "PLpgSQL_stmt_dynexecute":
				text, _ := jsonAt(node[key], "query", "PLpgSQL_expr", "query").(string)
				*runs = append(*runs, plpgsqlRun{line: line, text: text, execute: true})
			}
			plpgsqlRuns(node[key], runs)
		}
	}
}

// jsonAt is what node, JSON as encoding/json decodes it, holds at the path keys, nil for nothing.
func jsonAt(node any, keys ...string) any {
	for _, key := range keys {
		object, _ := node.(map[string]any)
		node = object[key]
	}
	return node
}

// rowtypesAsRecords is statement, a do block or a create of a function whose body is source, with
// each type%rowtype in source as record. Postgres's PL/pgSQL parser reads no catalog, so it takes
// a variable of a table's row type for a scalar, which no assignment to one of its fields may
// name, where Postgres reads a row; a record's fields it reads as Postgres does, and the SQL the
// body runs is the same.
func rowtypesAsRecords(statement, source string) string {
	scanned, err := pgquery.Scan(source)
	if err != nil {
		return statement
	}
	tokens := scanned.GetTokens()
	var rewritten strings.Builder
	from := 0
	for at := 1; at+1 < len(tokens); at++ {
		if tokens[at].GetToken() != pg_query.Token_ASCII_37 || !strings.EqualFold(source[tokens[at+1].GetStart():tokens[at+1].GetEnd()], "rowtype") {
			continue
		}
		start := at - 1
		for start >= 2 && tokens[start-1].GetToken() == pg_query.Token_ASCII_46 {
			start -= 2
		}
		rewritten.WriteString(source[from:tokens[start].GetStart()])
		rewritten.WriteString("record")
		from = int(tokens[at+1].GetEnd())
	}
	if from == 0 {
		return statement
	}
	rewritten.WriteString(source[from:])
	body := rewritten.String()
	tag := "$body$"
	for strings.Contains(body, tag) {
		tag = tag[:len(tag)-1] + "_$"
	}
	if outer, err := pgquery.Scan(statement); err == nil {
		for _, token := range outer.GetTokens() {
			if token.GetToken() == pg_query.Token_SCONST && literalText(statement[token.GetStart():token.GetEnd()]) == source {
				return statement[:token.GetStart()] + tag + body + tag + statement[token.GetEnd():]
			}
		}
	}
	return statement
}

// executeText is the SQL of the execute whose argument starts at tokens[from], of text, a body
// whose tokens past their comments are tokens: string literals and calls of format (formatText),
// each %s taking a literal or a variable of integers, joined by ||, up to the semicolon, into,
// using or loop after them. why says what else the argument holds, which the census cannot put
// together, "" where it holds nothing else.
func executeText(text string, tokens []*pg_query.ScanToken, from int, integers map[string]bool) (sql, why string) {
	word := func(at int) string {
		if at >= len(tokens) {
			return "nothing"
		}
		return strconv.Quote(text[tokens[at].GetStart():tokens[at].GetEnd()])
	}
	var parts []string
	for at := from; ; at++ {
		switch {
		case at < len(tokens) && tokens[at].GetToken() == pg_query.Token_SCONST:
			parts = append(parts, literalText(text[tokens[at].GetStart():tokens[at].GetEnd()]))
		case at+1 < len(tokens) && tokens[at].GetToken() == pg_query.Token_FORMAT && tokens[at+1].GetToken() == pg_query.Token_ASCII_40:
			formatted, closing, why := formatText(text, tokens, at+1, integers)
			if why != "" {
				return "", why
			}
			parts, at = append(parts, formatted), closing
		default:
			return "", "its argument holds " + word(at) + ", which is neither a string literal nor a call of format"
		}
		next := at + 1
		switch {
		case next < len(tokens) && tokens[next].GetToken() == pg_query.Token_Op && text[tokens[next].GetStart():tokens[next].GetEnd()] == "||":
			at = next
		case next >= len(tokens) || slices.Contains([]pg_query.Token{pg_query.Token_ASCII_59, pg_query.Token_INTO, pg_query.Token_USING}, tokens[next].GetToken()) ||
			foldedName(text, tokens[next]) == "loop":
			return strings.Join(parts, ""), ""
		default:
			return "", "its argument holds " + word(next) + " after a string literal or a call of format, which only || joins"
		}
	}
}

// formatText is the text the call of format whose argument list opens at tokens[open], of text,
// gives, and the index of the parenthesis that closes the list: each argument is one token, the
// first a string literal whose every directive is %% or %s, and each %s takes the next argument,
// a string literal, as its text, or a variable of integers, the integer variables its body
// declares once (integerVariables), as builtPart, which digits or nothing stand for. why says what
// else the call holds, "" where it holds nothing else.
func formatText(text string, tokens []*pg_query.ScanToken, open int, integers map[string]bool) (formatted string, closing int, why string) {
	closing = matchingParenthesis(tokens, open)
	if closing >= len(tokens) {
		return "", closing, "a call of format in it has no closing parenthesis"
	}
	var arguments []*pg_query.ScanToken
	for at := open + 1; at < closing; at++ {
		if (at-open)%2 == 1 {
			arguments = append(arguments, tokens[at])
		} else if tokens[at].GetToken() != pg_query.Token_ASCII_44 {
			return "", closing, "a call of format in it takes an argument of more than one token"
		}
	}
	if len(arguments) == 0 || arguments[0].GetToken() != pg_query.Token_SCONST {
		return "", closing, "a call of format in it has no string literal for its text"
	}
	format := literalText(text[arguments[0].GetStart():arguments[0].GetEnd()])
	var out strings.Builder
	next := 1
	for at := 0; at < len(format); at++ {
		if format[at] != '%' {
			out.WriteByte(format[at])
			continue
		}
		directive := format[at:min(at+2, len(format))]
		at++
		switch {
		case directive == "%%":
			out.WriteByte('%')
		case directive != "%s":
			return "", closing, "a call of format in it has the directive " + strconv.Quote(directive) + ", of which the census reads %% and %s alone"
		case next >= len(arguments):
			return "", closing, "a call of format in it has more directives than arguments"
		case arguments[next].GetToken() == pg_query.Token_SCONST:
			out.WriteString(literalText(text[arguments[next].GetStart():arguments[next].GetEnd()]))
			next++
		case integers[foldedName(text, arguments[next])]:
			out.WriteString(builtPart)
			next++
		default:
			return "", closing, "a call of format in it gives a %s " + strconv.Quote(text[arguments[next].GetStart():arguments[next].GetEnd()]) +
				", which is neither a string literal nor an integer variable the body declares once"
		}
	}
	return out.String(), closing, ""
}

// integerVariables are the variables of an integer type that a body, text whose tokens past their
// comments are tokens, declares once, in the declare section it starts with, where it holds no
// other declare section, whose declaration of the same name would hide one.
func integerVariables(text string, tokens []*pg_query.ScanToken) map[string]bool {
	integers := map[string]bool{}
	if len(tokens) == 0 || tokens[0].GetToken() != pg_query.Token_DECLARE ||
		slices.ContainsFunc(tokens[1:], func(token *pg_query.ScanToken) bool { return token.GetToken() == pg_query.Token_DECLARE }) {
		return integers
	}
	types := []pg_query.Token{pg_query.Token_INTEGER, pg_query.Token_INT_P, pg_query.Token_BIGINT, pg_query.Token_SMALLINT}
	ends := []pg_query.Token{pg_query.Token_ASCII_59, pg_query.Token_COLON_EQUALS, pg_query.Token_DEFAULT, pg_query.Token_ASCII_61, pg_query.Token_NOT}
	declared := map[string]int{}
	start := 1
	for at := 1; at < len(tokens) && tokens[at].GetToken() != pg_query.Token_BEGIN_P; at++ {
		if tokens[at].GetToken() != pg_query.Token_ASCII_59 {
			continue
		}
		declaration := tokens[start : at+1]
		start = at + 1
		name := foldedName(text, declaration[0])
		declared[name]++
		if len(declaration) >= 3 && slices.Contains(types, declaration[1].GetToken()) && slices.Contains(ends, declaration[2].GetToken()) {
			integers[name] = true
		}
	}
	for name, count := range declared {
		if count > 1 {
			delete(integers, name)
		}
	}
	return integers
}

// codeTokens is tokens less their comments.
func codeTokens(tokens []*pg_query.ScanToken) []*pg_query.ScanToken {
	return slices.DeleteFunc(slices.Clone(tokens), func(token *pg_query.ScanToken) bool {
		return token.GetToken() == pg_query.Token_SQL_COMMENT || token.GetToken() == pg_query.Token_C_COMMENT
	})
}

// foldedName is the name token names in text as Postgres folds it: a quoted identifier's within
// its quotes, any other word lower-cased.
func foldedName(text string, token *pg_query.ScanToken) string {
	if word := text[token.GetStart():token.GetEnd()]; !strings.HasPrefix(word, `"`) {
		return strings.ToLower(word)
	}
	return tokenName(text, token)
}

// literalText is the text a string literal, a constant's token as the scanner reads it, holds: a
// dollar-quoted one's between its tags, a quoted one's with each doubled quote one, and an
// escaped one's with each backslash escape of a quote or a backslash undone.
func literalText(literal string) string {
	if strings.HasPrefix(literal, "$") {
		tag := literal[:strings.Index(literal[1:], "$")+2]
		return strings.TrimSuffix(strings.TrimPrefix(literal, tag), tag)
	}
	escaped := strings.HasPrefix(literal, "e") || strings.HasPrefix(literal, "E")
	inner := strings.TrimSuffix(literal[strings.IndexByte(literal, '\'')+1:], "'")
	inner = strings.ReplaceAll(inner, "''", "'")
	if escaped {
		inner = strings.NewReplacer(`\'`, `'`, `\\`, `\`).Replace(inner)
	}
	return inner
}
