// Package searchtest holds what tests of Dispatch's search share: text for its vectors and the rows
// its search table should hold. It imports no Dispatch package, so the store package's own tests
// use it as well as the packages that test through the store.
package searchtest

import (
	"fmt"
	"strings"
)

// DistinctWords is n words no two alike, `w000001 w000002 …`, a space after each and paragraph
// after every hundredth instead. Each word is a lexeme of its own, which a search vector holds as
// its seven bytes and five more (an alignment byte, a position count and a position), so 100,000
// of them, 800 KB of text inside every write's 1 MiB bound, make 1.2 MB: past the 1,048,575 bytes
// of lexemes and positions Postgres holds in one tsvector.
func DistinctWords(n int, paragraph string) string {
	var text strings.Builder
	for word := 1; word <= n; word++ {
		fmt.Fprintf(&text, "w%06d", word)
		if word%100 == 0 {
			text.WriteString(paragraph)
		} else {
			text.WriteString(" ")
		}
	}
	return text.String()
}

// ExpectedItemsQuery is the row of every item today's five keyword arms search, as the table's
// design gives search_items' columns, read from the live tables, in the columns kind, id,
// project_key, issue_key, author (as text), written_at, node_kind, node_id, first and second (the
// two parts the name is made of, which the test makes the name of), text and search (as text).
// Each search is the vector today's arm of the kind matches: the item's own search column, and
// for a document the search column of its latest version with markdown, which document_search
// holds a copy of; a document's name and slug are in its text and not in its vector. An issue's
// text holds, after its key and title and before its spec, a line `<repo>#<number> <title>` for
// each pull request attributed to it or named by its own URL in one of its external links, once a
// pull request, and its vector holds those lines' lexemes. Each text and each vector then hold
// the words of the text's slash-joined tokens and URLs, after the text on lines of their own and
// after the vector's lexemes, as search_items' trigger adds them, unless the text already ends
// with them. The rows are written apart from the store's own read (store.searchItemSources) so
// that the two do not share a mistake: an issue's spec by its own join of the primary document's
// latest version; its pull requests grouped by repository and number where the store's read keeps
// the first of each, a link told by its URL's parts where the store's read matches a pattern, and
// joined to its head row by the URL the head's repository and number spell where the store's
// read joins by the parts it reads from the link; a document's latest version with markdown by a
// lateral over artifact_versions rather than through document_search; a project by scalar reads
// rather than joins. The words are not: the expression calls the trigger's own functions,
// search_token_words and search_vector_with_words, so a fault in either is caught by their own
// tests in the store package, not by this one. The `offset 0` keeps the planner from inlining the
// words' subquery into each of their three uses, so search_token_words runs once a row.
const ExpectedItemsQuery = `
	select e.kind, e.id, e.project_key, e.issue_key, e.author, e.written_at, e.node_kind, e.node_id, e.first, e.second,
	       e.text || case when w.adds then E'\n' || w.words else '' end as text,
	       case when w.adds then search_vector_with_words(e.search::tsvector, w.words) else e.search::tsvector end::text as search
	  from (
	select 'issue' as kind, i.key as id, i.project_key as project_key, i.key as issue_key, i.created_by::text as author,
	       i.created_at as written_at, 'issue' as node_kind, i.key as node_id, i.key as first, i.title as second,
	       search_text(i.key) || ' ' || search_text(i.title) || E'\n' || coalesce(pulls.lines || E'\n', '') ||
	         search_document_text(coalesce((
	         select v.markdown
	           from artifacts a join artifact_versions v on v.artifact_id = a.id
	          where a.issue_key = i.key and a.is_primary
	          order by v.number desc limit 1), '')) as text,
	       coalesce(case when pulls.lines is null then i.search
	                     else search_vector_with_words(coalesce(i.search, ''::tsvector), pulls.lines) end, ''::tsvector)::text as search
	  from issues i
	  left join lateral (
	    select string_agg(search_text(n.repo || '#' || n.number || coalesce(nullif(' ' || n.title, ' '), '')), E'\n'
	                      order by lower(n.repo), n.number) as lines
	      from (
	        select min(named.repo) as repo, named.number, max(named.title) as title
	          from (
	            select h.repo, h.number, h.title from pull_request_heads h where h.issue_key = i.key
	            union all
	            select coalesce(h.repo, split_part(m.path, '/', 1) || '/' || split_part(m.path, '/', 2)),
	                   split_part(m.path, '/', 4)::integer, coalesce(h.title, '')
	              from issue_external_links e
	              cross join lateral (select substr(e.url, 20) as path) m
	              left join pull_request_heads h on lower(e.url) = lower('https://github.com/' || h.repo || '/pull/' || h.number)
	             where e.issue_key = i.key and lower(left(e.url, 19)) = 'https://github.com/'
	               and m.path ~ '^[A-Za-z0-9][A-Za-z0-9_-]{0,38}/[A-Za-z0-9._-]+/pull/[1-9][0-9]{0,8}$'
	          ) named
	         group by lower(named.repo), named.number
	      ) n
	  ) pulls on true
	union all
	select 'document', a.id::text, a.project_key, a.issue_key, a.created_by::text, latest.created_at, 'artifact', a.ref_key,
	       a.name, a.slug,
	       search_text(a.name) || ' ' || search_text(a.slug) || E'\n' || search_document_text(latest.markdown),
	       coalesce(latest.search, ''::tsvector)::text
	  from artifacts a
	  cross join lateral (
	    select v.created_at, v.markdown, v.search from artifact_versions v
	     where v.artifact_id = a.id and v.markdown is not null
	     order by v.number desc limit 1) latest
	 where a.kind = 'doc' and a.project_key is not null
	union all
	select 'comment', c.id::text,
	       coalesce((select i.project_key from issues i where i.key = c.issue_key),
	                (select a.project_key from artifacts a where a.id = c.artifact_id)),
	       c.issue_key, c.author::text, coalesce(c.edited_at, c.created_at), 'comment', c.id::text, '', '',
	       search_text(c.body), coalesce(c.search, ''::tsvector)::text
	  from comments c
	union all
	select 'ask', k.id::text,
	       coalesce((select i.project_key from issues i where i.key = k.issue_key),
	                (select a.project_key from artifacts a where a.id = coalesce(k.artifact_id, k.block_artifact_id))),
	       k.issue_key, k.author::text, coalesce(k.edited_at, k.created_at), 'ask', k.id::text, '', '',
	       search_text(k.question || ' ' || ask_search_suffix(k.options, k.answer)),
	       coalesce(k.search, ''::tsvector)::text
	  from asks k
	union all
	select 'message', m.id::text, (select i.project_key from issues i where i.key = m.issue_key), m.issue_key,
	       m.author::text, coalesce(m.edited_at, m.created_at), 'message', m.id::text, '', '',
	       search_text(m.body), coalesce(m.search, ''::tsvector)::text
	  from messages m
	 where m.issue_key is not null
	) e
	 cross join lateral (
	   select t.words, t.words <> '' and right(e.text, length(t.words) + 1) <> E'\n' || t.words as adds
	     from (select search_token_words(e.text) as words offset 0) t) w`
