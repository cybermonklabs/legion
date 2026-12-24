package searchtest

import (
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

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

var ExpectedItemsQuery = `
	select e.kind, e.id, e.project_key, e.issue_key, e.author, e.written_at, e.node_kind, e.node_id,
	       e.first, e.second, case when w.adds then e.text || E'\n' || w.words else e.text end as text,
	       (case when w.adds then search_vector_with_words(v.named, w.words) else v.named end)::text as search
	  from (
	select 'issue' as kind, i.key as id, i.project_key as project_key, i.key as issue_key, i.created_by::text as author,
	       i.created_at as written_at, 'issue' as node_kind, i.key as node_id, i.key as first, i.title as second,
	       search_text(i.key) || ' ' || search_text(i.title) || E'\n' || search_document_text(coalesce((
	         select ` + versions.TextOf("v") + `
	           from artifacts a join artifact_versions v on v.artifact_id = a.id
	          where a.issue_key = i.key and a.is_primary
	          order by v.number desc limit 1), '')) as text,
	       coalesce(i.search, ''::tsvector)::text as search
	  from issues i
	union all
	select 'document', a.id::text, a.project_key, a.issue_key, a.created_by::text, latest.created_at, 'artifact', a.ref_key,
	       a.name, a.slug,
	       search_text(a.name) || ' ' || search_text(a.slug) || E'\n' || search_document_text(latest.text),
	       coalesce(latest.vector, ''::tsvector)::text
	  from artifacts a
	  cross join lateral (
	    select v.created_at, ` + versions.TextOf("v") + ` as text, ` + versions.SearchOf("v") + ` as vector from artifact_versions v
	     where v.artifact_id = a.id and ` + versions.IsDocument("v") + `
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
	   select case when e.kind = 'document' then search_vector_with_words(e.search::tsvector, split_part(e.text, E'\n', 1))
	               else e.search::tsvector end as named) v
	 cross join lateral (
	   select t.words, t.words <> '' and right(e.text, length(t.words) + 1) <> E'\n' || t.words as adds
	     from (select search_token_words(e.text) as words offset 0) t) w`
