//go:build testhooks

package store

import (
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
)

type textSearch struct {
	table, function string
	keys            []RowSecurityColumn
}

var textSearches = []textSearch{
	{"asks", "dispatch_ask_search_keys", []RowSecurityColumn{{"id", "uuid"}}},
	{"comments", "dispatch_comment_search_keys", []RowSecurityColumn{{"id", "uuid"}}},
	{"document_search", "dispatch_document_search_keys", []RowSecurityColumn{{"artifact_id", "uuid"}}},
	{"messages", "dispatch_message_search_keys", []RowSecurityColumn{{"id", "uuid"}}},
	{"search_text_versions", "dispatch_text_version_search_keys", []RowSecurityColumn{{"kind", "text"}, {"id", "text"}, {"event_seq", "integer"}}},
}

const textSearchArguments = "tsquery, text, integer"

const statusCommentAuthor = `((t.author->>'kind' = 'system' and t.author->>'id' = '` + contracts.DispatchStatusCommentActor + `') is true)`

const partlyHiddenStatusComment = statusCommentAuthor + `
       and not (select public.dispatch_search_sees_every_project())`

// PostgreSQL calls a function that is the argument of unnest while it plans, once for each place that reads the table,
// so the projects come from a subquery of their own.
func requestReadSQL(name, parameters, arguments, returns, settings, body string) string {
	return fmt.Sprintf(`create function public.%[1]s(%[2]s) returns %[4]s
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp%[5]s
as $$
%[6]s
$$;
revoke all on function public.%[1]s(%[3]s) from public;
grant execute on function public.%[1]s(%[3]s) to dispatch_app;
`, name, parameters, arguments, returns, settings, body)
}

// textSearchSQL renders the search of one table. Beside its key each row has its place in the table, item, by which the
// statement that calls the function reads the row again without an index: under one snapshot a row keeps its place.
// A limit gives any rows that match, so the search stops at it and does not read every match of a common word.
func textSearchSQL(classes RowSecurityList, search textSearch) (string, error) {
	predicate, err := RowSecurityPredicate(classes, search.table, "t", requestRowViewer)
	if err != nil {
		return "", err
	}
	columns, returned := make([]string, len(search.keys)), make([]string, len(search.keys))
	for i, key := range search.keys {
		columns[i], returned[i] = "t."+key.Name, key.Name+" "+key.Type
	}
	readable := "(" + predicate + ")"
	if search.table == "comments" {
		readable += "\n     and not (" + partlyHiddenStatusComment + ")"
	}
	return requestReadSQL(search.function, "condition tsquery, project text, most integer", textSearchArguments,
		"table ("+strings.Join(returned, ", ")+", item tid)", "\nset enable_seqscan = off", fmt.Sprintf(
			`  select %s, t.ctid
    from public.%s t
   where t.search @@ condition
     and (project is null or t.%s = project or (%s))
     and %s
   limit most`, strings.Join(columns, ", "), search.table, classes[search.table].KeyColumn(),
			classes.unfilledRow(search.table, "t"), readable)), nil
}

func everySearchItemReadableSQL() string {
	return requestReadSQL("dispatch_every_search_item_readable", "", "", "boolean", "", `  select not (select public.dispatch_privacy_active())
     and not exists (select from public.people p where p.member_kind is distinct from 'full')`)
}

// RowSecurityTextSearchSQL renders the owner-run functions that search a text index for a request, and the one that says
// whether every item of the search is readable. The match operator is not leakproof, so a policy on the table takes its
// index from any search that the request runs itself.
func RowSecurityTextSearchSQL(classes RowSecurityList) (string, error) {
	var sql strings.Builder
	for _, search := range textSearches {
		function, err := textSearchSQL(classes, search)
		if err != nil {
			return "", err
		}
		sql.WriteString(function)
	}
	sql.WriteString(everySearchItemReadableSQL())
	return sql.String(), nil
}

// RowSecurityTextSearchDownSQL drops what RowSecurityTextSearchSQL creates.
func RowSecurityTextSearchDownSQL() string {
	var sql strings.Builder
	sql.WriteString("drop function public.dispatch_every_search_item_readable();\n")
	for _, search := range textSearches {
		fmt.Fprintf(&sql, "drop function public.%s(%s);\n", search.function, textSearchArguments)
	}
	return sql.String()
}

const documentWordsOfRows = `string_agg(''''' || replace(replace(w.word, '', '\'), ''''', ''''''') || '''''
                                || case when w.places = '' then '' else ':' || w.places end, ' ')::tsvector`

// RowSecurityDocumentWordsSQL renders the owner-run function that answers a search with the words of documents. It shows
// only the documents that the policies of document_search show to the caller.
func RowSecurityDocumentWordsSQL(classes RowSecurityList) (string, error) {
	predicate, err := RowSecurityPredicate(classes, "document_search", "t", requestRowViewer)
	if err != nil {
		return "", err
	}
	return requestReadSQL("dispatch_document_words", "words text[], wanted tsquery, phrase_words text[], phrase tsquery, project text, saved_until timestamptz",
		"text[], tsquery, text[], tsquery, text, timestamptz", "table (artifact_id uuid, created_at timestamptz, search tsvector)",
		"\nset enable_seqscan = off\nrows 1000", fmt.Sprintf(`  with hits as materialized (
    select t.artifact_id, t.created_at, case when t.words_version = t.number then t.words_no end as no,
           case when t.words_version is distinct from t.number then t.search end as search
      from public.document_search t
     where t.search @@ wanted and t.created_at <= saved_until
       and (project = '' or t.project_key = project or (%s))
       and (not (select public.dispatch_request_role()) or (%s))
  ), held as materialized (
    select w.no
      from public.document_words w
     where w.word = any(phrase_words) and w.no = any(array(select hits.no from hits where hits.no is not null))
     group by w.no
    having %s @@ phrase
  )
  select h.artifact_id, h.created_at, coalesce(h.search, found.search)
    from hits h
    left join (select w.no, %s as search
                 from public.document_words w
                where w.word = any(words)
                  and w.no = any(case when phrase is null then array(select hits.no from hits where hits.no is not null)
                                      else array(select held.no from held) end)
                group by w.no) found on found.no = h.no`, classes.unfilledRow("document_search", "t"), predicate, documentWordsOfRows, documentWordsOfRows)), nil
}
