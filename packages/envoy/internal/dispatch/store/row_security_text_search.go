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
var requestRowViewer = RowSecurityViewer{
	Projects:                "(select public.dispatch_viewer_projects())",
	Open:                    "(select public.dispatch_viewer_open())",
	Parties:                 "(select public.dispatch_viewer_parties())",
	AllPublic:               "(select public.dispatch_viewer_open() and not coalesce(public.dispatch_privacy_active(), true))",
	ClosedRepositories:      "(select public." + viewerClosedRepositories + "())",
	HiddenNamedRepositories: "(select public." + viewerHiddenNamedRepositories + "())",
}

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

func searchTermCountsSQL(classes RowSecurityList) (string, error) {
	comments, err := RowSecurityPredicate(classes, "comments", "t", requestRowViewer)
	if err != nil {
		return "", err
	}
	return requestReadSQL("dispatch_search_term_counts", "project text, words text[]", "text, text[]",
		"table (word text, ndoc integer, items integer, refreshed_at timestamptz, uncounted uuid[])", "\nset enable_seqscan = off", fmt.Sprintf(
			`  with hidden as materialized (
    select t.id, t.search
      from public.comments t
     where %[1]s
       and (%[2]s)
       and t.%[3]s = project
       and (select i.project_key from public.issues i where i.key = t.issue_key) = project
  ), taken as materialized (
    select k.id, case when k.entry is null then k.search else held.old_search end as search,
           k.entry is not null and held.old_search is null as uncounted
      from (select named.id, min(named.entry) as entry, (array_agg(named.search) filter (where named.entry is null))[1] as search
              from (select h.id, null::bigint as entry, h.search from hidden h
                    union all
                    select q.item_id, q.id, null from public.search_term_queue q
                     where q.kind = 'comment' and (q.item_id in (select h.id from hidden h)) is true) named
             group by named.id) k
      left join public.search_term_queue held on held.id = k.entry
  ), given as (
    select u.lexeme, count(*) as n
      from taken k cross join lateral unnest(k.search) u
      join (select distinct word from unnest(words) word) asked on asked.word = u.lexeme
     group by u.lexeme
  )
  select w.word, greatest(s.ndoc - coalesce(g.n, 0), 0)::integer, t.items, t.refreshed_at,
         array(select k.id from taken k where k.uncounted)
    from public.search_term_totals t
    cross join unnest(words) w(word)
    left join public.search_term_stats s on s.project_key = t.project_key and s.lexeme = w.word
    left join given g on g.lexeme = w.word
   where t.project_key = project
     and t.project_key = any((%[4]s)::text[])
     and ((select public.dispatch_viewer_open())
          or exists (select from public.key_fills f where f.table_name = 'comments' and f.done_at is not null))`,
			partlyHiddenStatusComment, comments, classes["comments"].KeyColumn(), requestRowViewer.Projects)), nil
}

func everySearchItemReadableSQL() string {
	return requestReadSQL("dispatch_every_search_item_readable", "", "", "boolean", "", `  select not (select public.dispatch_privacy_active())
     and not exists (select from public.people p where p.member_kind is distinct from 'full')`)
}

// RowSecurityTextSearchSQL renders the owner-run functions that search a text index for a request, and those that count
// a project's words without what the request may not read, and name the comments whose words the counts do not hold yet.
// The match operator is not leakproof, so a policy on the table takes its index from any search that the request runs
// itself. The counts look a queued write up with "is true" around the condition, which keeps it a hashed lookup: a join
// can read the hidden comments once for each queued write.
func RowSecurityTextSearchSQL(classes RowSecurityList) (string, error) {
	var sql strings.Builder
	for _, search := range textSearches {
		function, err := textSearchSQL(classes, search)
		if err != nil {
			return "", err
		}
		sql.WriteString(function)
	}
	counts, err := searchTermCountsSQL(classes)
	if err != nil {
		return "", err
	}
	sql.WriteString(counts)
	sql.WriteString(everySearchItemReadableSQL())
	return sql.String(), nil
}

// RowSecurityTextSearchDownSQL drops what RowSecurityTextSearchSQL creates.
func RowSecurityTextSearchDownSQL() string {
	var sql strings.Builder
	sql.WriteString("drop function public.dispatch_every_search_item_readable();\ndrop function public.dispatch_search_term_counts(text, text[]);\n")
	for _, search := range textSearches {
		fmt.Fprintf(&sql, "drop function public.%s(%s);\n", search.function, textSearchArguments)
	}
	return sql.String()
}
