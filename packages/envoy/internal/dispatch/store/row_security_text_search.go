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
	{"issues", "dispatch_issue_search_keys", []RowSecurityColumn{{"key", "text"}}},
	{"messages", "dispatch_message_search_keys", []RowSecurityColumn{{"id", "uuid"}}},
	{"search_text_versions", "dispatch_text_version_search_keys", []RowSecurityColumn{{"kind", "text"}, {"id", "text"}, {"event_seq", "integer"}}},
}

const textSearchArguments = "tsquery, text, integer"

const statusCommentAuthor = `((t.author->>'kind' = 'system' and t.author->>'id' = '` + contracts.DispatchStatusCommentActor + `') is true)`

const partlyHiddenStatusComment = statusCommentAuthor + `
       and not (select public.dispatch_search_sees_every_project())`

type countedSearchItems struct {
	kind, table, id, project string
}

const countedIssueProject = `(select i.project_key from public.issues i where i.key = t.issue_key)`

var countedSearchTables = []countedSearchItems{
	{"ask", "asks", "id", `coalesce(` + countedIssueProject + `,
         (select a.project_key from public.artifacts a where a.id = coalesce(t.artifact_id, t.block_artifact_id)))`},
	{"comment", "comments", "id", `coalesce(` + countedIssueProject + `,
         (select a.project_key from public.artifacts a where a.id = t.artifact_id))`},
	{"document", "document_search", "artifact_id", `(select a.project_key from public.artifacts a where a.id = t.artifact_id and a.kind = 'doc')`},
	{"message", "messages", "id", countedIssueProject},
}

var requestRowViewer = RowSecurityViewer{
	Projects: "(select public.dispatch_viewer_projects())",
	Open:     "(select public.dispatch_viewer_open())",
	Parties:  "(select public.dispatch_viewer_parties())",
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
		"table ("+strings.Join(returned, ", ")+", rank real)", "\nset enable_seqscan = off", fmt.Sprintf(
			`  select %s, case when most is not null then ts_rank_cd(t.search, condition, 32) end as rank
    from public.%s t
   where t.search @@ condition
     and (project is null or t.%s = project or (%s))
     and %s
   order by rank desc
   limit most`, strings.Join(columns, ", "), search.table, classes[search.table].KeyColumn(),
			classes.unfilledRow(search.table, "t"), readable)), nil
}

func beyondOwnProject(table RowSecurityTable, row string) string {
	var limits []string
	if table.Reader {
		limits = append(limits, row+"reader_person is not null")
	}
	if table.HasTargets() {
		limits = append(limits, row+"target_owner_required", "not ("+row+"target_project_keys <@ array["+row+table.KeyColumn()+"])")
	}
	return strings.Join(limits, " or ")
}

func searchTermCountsSQL(classes RowSecurityList) (string, error) {
	var hidden, filled []string
	for _, items := range countedSearchTables {
		filled = append(filled, QuoteLiteral(items.table))
		table := classes[items.table]
		beyond := beyondOwnProject(table, "t.")
		if beyond == "" {
			continue
		}
		predicate, err := RowSecurityPredicate(classes, items.table, "t", requestRowViewer)
		if err != nil {
			return "", err
		}
		read := func(whole bool, held string) string {
			return fmt.Sprintf(`    select %s as kind, t.%s::text as id, t.search, %t as whole
      from public.%s t
     where %s
       and t.%s = project
       and %s = project`, QuoteLiteral(items.kind), items.id, whole, items.table, held, table.KeyColumn(), items.project)
		}
		hidden = append(hidden, read(true, "("+beyond+")\n       and ("+predicate+") is not true"))
		if items.table == "comments" {
			hidden = append(hidden, read(false, partlyHiddenStatusComment+"\n       and ("+predicate+")"))
		}
	}
	queued, err := RowSecurityPredicate(classes, "search_term_queue", "q", requestRowViewer)
	if err != nil {
		return "", err
	}
	totals, err := RowSecurityPredicate(classes, "search_term_totals", "t", requestRowViewer)
	if err != nil {
		return "", err
	}
	return requestReadSQL("dispatch_search_term_counts", "project text, words text[]", "text, text[]",
		"table (word text, ndoc integer, items integer, refreshed_at timestamptz)", "\nset enable_seqscan = off", fmt.Sprintf(
			`  with hidden as materialized (
%[1]s
  ), queued as materialized (
    select distinct on (q.kind, coalesce(q.item_id::text, q.issue_key, q.artifact_id::text))
           q.kind, coalesce(q.item_id::text, q.issue_key, q.artifact_id::text) as id, q.id as entry,
           (%[2]s) as readable
      from public.search_term_queue q
     where coalesce((select i.project_key from public.issues i where i.key = q.issue_key),
             (select a.project_key from public.artifacts a where a.id = q.artifact_id and (q.kind <> 'document' or a.kind = 'doc'))) = project
     order by q.kind, coalesce(q.item_id::text, q.issue_key, q.artifact_id::text), q.id
  ), taken as materialized (
    select case when k.entry is null then k.search else held.old_search end as search,
           k.entry is null or held.old_search is not null as counted, k.whole
      from (select h.search, coalesce(h.whole, true) as whole, q.entry
              from hidden h full join queued q on q.kind = h.kind and q.id = h.id
             where h.id is not null or q.readable is not true) k
      left join public.search_term_queue held on held.id = k.entry
  ), given as (
    select u.lexeme, count(*) as n
      from taken k cross join lateral unnest(k.search) u
      join (select distinct word from unnest(words) word) asked on asked.word = u.lexeme
     group by u.lexeme
  )
  select w.word, greatest(s.ndoc - coalesce(g.n, 0), 0)::integer,
         greatest(t.items - (select count(*) from taken k where k.counted and k.whole), 0)::integer, t.refreshed_at
    from public.search_term_totals t
    cross join unnest(words) w(word)
    left join public.search_term_stats s on s.project_key = t.project_key and s.lexeme = w.word
    left join given g on g.lexeme = w.word
   where t.project_key = project
     and (%[3]s)
     and ((select public.dispatch_viewer_open())
          or (select count(*) from public.key_fills f where f.table_name in (%[4]s) and f.done_at is not null) = %[5]d)`,
			strings.Join(hidden, "\n    union all\n"), queued, totals, strings.Join(filled, ", "), len(filled))), nil
}

func everySearchItemReadableSQL(classes RowSecurityList) string {
	body := `  select not (select public.dispatch_any_project_private())
     and not exists (select from public.people p where p.member_kind = 'restricted')`
	for _, items := range countedSearchTables {
		if classes[items.table].Reader {
			body += "\n     and not exists (select from public." + items.table + " t where t.reader_person is not null)"
		}
	}
	return requestReadSQL("dispatch_every_search_item_readable", "", "", "boolean", "", body)
}

// RowSecurityTextSearchSQL renders the owner-run functions that search a text index for a request, and those that count
// a project's words without what the request may not read. The match operator is not leakproof, so a policy on the
// table takes its index from any search that the request runs itself.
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
	sql.WriteString(everySearchItemReadableSQL(classes))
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

// RowSecurityBeyondProjectIndexSQL renders the partial index of the rows that the project's own readers may not all
// read, which the word counts read in place of the whole table, and its down file.
func RowSecurityBeyondProjectIndexSQL(classes RowSecurityList, name string) (up, down string, err error) {
	table := classes[name]
	beyond := beyondOwnProject(table, "")
	if beyond == "" {
		return "", "", fmt.Errorf("row security: %q has no row beyond its own project", name)
	}
	index := name + "_beyond_project"
	up = fmt.Sprintf("-- pgmigrate:non-transactional\ncreate index concurrently if not exists %s\n    on public.%s (%s) where %s;\n",
		index, name, table.KeyColumn(), beyond)
	return up, "drop index concurrently if exists public." + index + ";\n", nil
}
