//go:build testhooks

package search_test

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

var joinedRun = regexp.MustCompile(`(?:[A-Za-z0-9.-]+_){17,}`)

type parserCall struct{ body, stack string }

type parserEntry struct {
	name, returns  string
	inputs, outs   []string
	retset, strict bool
}

var parserEntryNames = []string{"to_tsvector", "json_to_tsvector", "jsonb_to_tsvector", "to_tsquery", "plainto_tsquery",
	"phraseto_tsquery", "websearch_to_tsquery", "ts_parse", "ts_debug", "ts_headline"}

func parserEntries(t *testing.T, ctx context.Context, database *store.Store) []parserEntry {
	t.Helper()
	rows, err := database.Pool.Query(ctx, `
		select p.proname::text, format_type(p.prorettype, null), p.proretset, p.proisstrict,
		       array(select format_type(a.t, null) from unnest(p.proargtypes::oid[]) with ordinality as a(t, n) order by a.n),
		       coalesce(array(select quote_ident(p.proargnames[a.n]) || ' ' || format_type(a.t, null)
		                        from unnest(p.proallargtypes, p.proargmodes) with ordinality as a(t, m, n)
		                       where a.m = 'o' order by a.n), '{}')
		  from pg_proc p
		 where p.pronamespace = 'pg_catalog'::regnamespace
		   and exists (select 1 from unnest(p.proargtypes::oid[]) a(t) where a.t in ('text'::regtype, 'json'::regtype, 'jsonb'::regtype))
		   and (p.prorettype in ('tsvector'::regtype, 'tsquery'::regtype) or p.proname ~ '^ts_')
		 order by 1`)
	if err != nil {
		t.Fatalf("read the parser's entry points: %v", err)
	}
	entries, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (parserEntry, error) {
		var entry parserEntry
		return entry, row.Scan(&entry.name, &entry.returns, &entry.retset, &entry.strict, &entry.inputs, &entry.outs)
	})
	if err != nil {
		t.Fatalf("read the parser's entry points: %v", err)
	}
	for _, name := range parserEntryNames {
		if !slices.ContainsFunc(entries, func(entry parserEntry) bool { return entry.name == name }) {
			t.Fatalf("pg_proc answered %d entry points of the parser and no %s: the read cannot see the parser", len(entries), name)
		}
	}
	return entries
}

func recordParserInput(t *testing.T, ctx context.Context, database *store.Store) (conn *pgx.Conn, take func() []parserCall) {
	t.Helper()
	const hint = "parser input"
	var calls []parserCall
	config := database.Pool.Config().ConnConfig.Copy()
	config.OnNotice = func(_ *pgconn.PgConn, notice *pgconn.Notice) {
		if notice.Hint == hint {
			calls = append(calls, parserCall{body: notice.Message, stack: notice.Detail})
		}
	}
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	testcleanup.Add(t, func() { conn.Close(context.Background()) })
	statements := []string{`create schema parser_input`}
	for _, entry := range parserEntries(t, ctx, database) {
		var params, args, records []string
		for i, input := range entry.inputs {
			arg := fmt.Sprintf("a%d", i+1)
			params, args = append(params, arg+" "+input), append(args, arg)
			if input == "text" || input == "json" || input == "jsonb" {
				records = append(records, fmt.Sprintf("raise notice using message = %s::text, detail = parser_input_stack, hint = '%s';", arg, hint))
			}
		}
		for _, out := range entry.outs {
			params = append(params, "out "+out)
		}
		returns, answer := entry.returns, fmt.Sprintf("return pg_catalog.%s(%s);", entry.name, strings.Join(args, ", "))
		if entry.retset {
			answer = fmt.Sprintf("return query select * from pg_catalog.%s(%s);", entry.name, strings.Join(args, ", "))
			returns = "setof " + returns
		}
		strict := ""
		if entry.strict {
			strict = " strict"
		}
		statements = append(statements, fmt.Sprintf(`create function parser_input.%s(%s) returns %s language plpgsql volatile%s as $$
		 declare
		   parser_input_stack text;
		 begin
		   get diagnostics parser_input_stack = pg_context;
		   %s
		   %s
		 end $$`, entry.name, strings.Join(params, ", "), returns, strict, strings.Join(records, "\n\t\t   "), answer))
	}
	statements = append(statements, `do $$
		declare
		  pinned regprocedure;
		begin
		  for pinned in select p.oid from pg_proc p
		    where p.pronamespace = 'public'::regnamespace and p.prokind = 'f' and p.proowner = current_user::regrole
		      and exists (select from unnest(p.proconfig) setting where setting like 'search_path=%') loop
		    execute format('alter function %s set search_path = parser_input, public, pg_catalog', pinned);
		  end loop;
		end $$`, `set search_path = parser_input, public, pg_catalog`)
	for _, statement := range statements {
		if _, err := conn.Exec(ctx, statement); err != nil {
			t.Fatalf("record the parser's input: %s: %v", statement, err)
		}
	}
	return conn, func() []parserCall {
		taken := calls
		calls = nil
		return taken
	}
}

var stackFunction = regexp.MustCompile(`function ([a-z_]+)\(`)

func callerFunctions(stack string) []string {
	var names []string
	for _, line := range strings.Split(stack, "\n")[1:] {
		if match := stackFunction.FindStringSubmatch(line); match != nil {
			names = append(names, match[1])
		}
	}
	return names
}

func TestSearchHandsTheParserNoRunJoinedAcrossAnAskBlock(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	const actor = `{"kind":"user","id":"alice"}`
	var specID, notesID string
	if err := database.Pool.QueryRow(ctx, `
		with p as (insert into projects (key, name, default_assignee) values ('PARSE', 'Parse', 'alice') returning key),
		i as (insert into issues (key, project_key, number, title, created_by, rank)
		      select 'PARSE-1', key, 1, 'Parser input', '`+actor+`', 'A' from p returning key),
		a as (insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		      select key, 'PARSE', slug, slug || '.md', 'doc', slug = 'spec', '`+actor+`'
		        from i cross join (values ('spec'), ('notes')) s(slug) returning slug, id)
		select (select id::text from a where slug = 'spec'), (select id::text from a where slug = 'notes')
	`).Scan(&specID, &notesID); err != nil {
		t.Fatalf("seed the project, the issue and its documents: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors, created_at)
		values ($1, 1, 'Waits so long for its words that each later save makes its own.', '[]', now() - interval '1 hour')`, notesID); err != nil {
		t.Fatalf("seed a version that waits for its words: %v", err)
	}

	conn, take := recordParserInput(t, ctx, database)

	text := strings.Repeat(strings.Repeat("a_", 15)+"\n:::ask{}\n:::\n", 40) + "\n\n" + strings.Repeat("a_", 600)
	retitled := "Parser input, retitled " + strings.Repeat("a_", 400)
	const insertVersion = `insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, $2, $3, '[]')`
	for _, row := range []struct {
		name      string
		statement string
		args      []any
		callers   []string
	}{
		{"a document version", insertVersion, []any{notesID, 2, text}, []string{"artifact_versions_search"}},
		{"a version of an issue's spec", insertVersion, []any{specID, 1, text}, []string{"artifact_versions_search"}},
		{"a retitle of an issue with that spec", `update issues set title = $1 where key = 'PARSE-1'`, []any{retitled}, []string{"issues_search"}},
		{"a comment", `insert into comments (issue_key, author, body) values ('PARSE-1', '` + actor + `', $1)`, []any{text}, []string{"search_vector"}},
		{"an ask", `insert into asks (issue_key, author, question) values ('PARSE-1', '` + actor + `', $1)`, []any{text}, []string{"search_vector"}},
		{"a message", `insert into messages (issue_key, author, body) values ('PARSE-1', '{"kind":"session","id":"s1"}', $1)`, []any{text}, []string{"search_vector"}},
		{"the related-item picker", searchkit.RelatedTermsSQLForTest, []any{text, "Parser input"}, []string{"search_vector"}},
		{"the duplicate check", graphkit.DuplicateEqualLexemesQueryForTest, []any{"PARSE", retitled, text, []string{},
			refs.VisibilityArg(model.Actor{}), access.VisibilityArgument(apitest.EveryProjectViewer)}, []string{"search_vector"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			take()
			if _, err := conn.Exec(ctx, row.statement, row.args...); err != nil {
				t.Fatalf("run it: %v", err)
			}
			if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
				_, err := store.DrainSearchItemsQueueIn(ctx, tx, versions.HeadForm, false, store.SearchItemsAsk{Rows: store.SearchItemsQueueBatch})
				return err
			}); err != nil {
				t.Fatalf("write the search items that it queued: %v", err)
			}
			recorded := take()
			handed := map[string]bool{}
			for _, call := range recorded {
				if !strings.Contains(call.body, "a_a_") {
					continue
				}
				callers := callerFunctions(call.stack)
				if len(callers) > 0 {
					handed[callers[len(callers)-1]] = true
				}
				if run := joinedRun.FindString(call.body); run != "" {
					slices.Reverse(callers)
					t.Errorf("%s handed the parser a run of %d underscore-joined segments, more than search_text's 16",
						strings.Join(callers, " > "), strings.Count(run, "_"))
				}
			}
			for _, caller := range row.callers {
				if !handed[caller] {
					t.Errorf("%s handed the parser no text of the row's shape in the %d calls recorded: the record cannot see that path", caller, len(recorded))
				}
			}
		})
	}
}
