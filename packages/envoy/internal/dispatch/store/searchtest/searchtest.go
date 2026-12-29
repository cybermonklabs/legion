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

// LimitEndsABatch raises statement_timeout's error when a batch writes more than most slow rows.
// A sequence keeps evidence of an ended batch because rolling back does not undo nextval.
func LimitEndsABatch(most int) string {
	return fmt.Sprintf(`
		create sequence batches_the_limit_ended;
		create function limit_ends_a_batch() returns trigger language plpgsql as $$
		begin
			if (select count(*) from written where text like 'slow%%') > %d then
				perform nextval('batches_the_limit_ended');
				raise exception 'canceling statement due to statement timeout' using errcode = 'query_canceled';
			end if;
			return null;
		end $$;
		create trigger limit_ends_a_batch after insert on search_items
			referencing new table as written for each statement execute function limit_ends_a_batch()`, most)
}

var ExpectedItemsQuery = `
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
	 where m.issue_key is not null`
