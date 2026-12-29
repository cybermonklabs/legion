package api

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
)

const mainHeadlineColumns = `ts_headline('english', src.text, q.tsq,
         'StartSel=' || U&'\E000' || ', StopSel=' || U&'\E001' || ', ' || $5) as headline,
       src.text, U&'\E000'::text, U&'\E001'::text, src.text is not null,
       case when q.term <> '' and strpos(lower(txt.text), lower(q.term)) > 0
            then greatest(1, strpos(lower(txt.text), lower(q.term)) - 1500) else 1 end,
       null::text, null::text[], null::text, null::text`

func searchArgumentsWithoutOrigins[T any](arguments []T) []T {
	return arguments[:len(arguments)-2]
}

const mainAt4975VisibilityHead = `coalesce((select visible_node.visibility <> 'author' or coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or coalesce((visible_node.made_by->>'proven')::boolean, false))
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)`

const mainAt4975SearchKeywordLegs = `
  select 'issue' as kind, 'keyword' as list, i.key as issue_key, null::uuid as owner_artifact_id, null::uuid as artifact_id, i.key as id, null::text as block_id,
         null::text as window_id, null::text[] as covers,
         i.title as issue_title, i.status as issue_status,
         null::text as owner_project, null::text as owner_slug, null::text as owner_name, i.updated_at,
         false as own, ts_rank_cd(i.search, q.tsq, 32) as r
    from issues i, q
   where i.search @@ q.tsq and not (i.key = any(q.own_keys)) and ($2 = '' or i.project_key = $2)
     and (q.status_filter = '' or i.status = q.status_filter)
     and (q.author_filter = '' or i.created_by->>'id' = q.author_filter)
     and (q.updated_since is null or i.updated_at >= q.updated_since)
  union all
  select 'issue', 'keyword', i.key, null::uuid, null::uuid, i.key, null::text,
         null::text, null::text[],
         i.title, i.status, null::text, null::text, null::text, i.updated_at,
         true, ts_rank_cd(i.search, q.tsq, 32)
    from q, unnest(q.own_keys) as named(key), issues i
   where i.key = named.key and ($2 = '' or i.project_key = $2)
     and (q.status_filter = '' or i.status = q.status_filter)
     and (q.author_filter = '' or i.created_by->>'id' = q.author_filter)
     and (q.updated_since is null or i.updated_at >= q.updated_since)
  union all
  select 'document' as kind, 'keyword', a.issue_key, case when a.issue_key is null then a.id else null::uuid end, a.id, a.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name,
         coalesce(i.updated_at, v.created_at),
         false, ts_rank_cd(v.search, q.tsq, 32)
    from document_search v
    join artifacts a on a.id = v.artifact_id
    left join issues i on i.key = a.issue_key
    join projects p on p.key = a.project_key, q
   where a.kind = 'doc' and v.search @@ q.tsq and ($2 = '' or p.key = $2)
     and (q.status_filter = '' or i.status = q.status_filter)
     and (q.author_filter = '' or a.created_by->>'id' = q.author_filter)
     and (q.updated_since is null or v.created_at >= q.updated_since)
  union all
  select 'comment' as kind, 'keyword', c.issue_key, c.artifact_id, coalesce(c.artifact_id, (c.anchor->>'artifact_id')::uuid), c.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name,
         coalesce(i.updated_at, c.created_at),
         false, ts_rank_cd(c.search, q.tsq, 32)
    from comments c
    left join issues i on i.key = c.issue_key
    left join artifacts a on a.id = c.artifact_id
    left join projects p on p.key = a.project_key, q
   where c.search @@ q.tsq and ($2 = '' or coalesce(i.project_key, p.key) = $2)
     and (q.status_filter = '' or i.status = q.status_filter)
     and (q.author_filter = '' or c.author->>'id' = q.author_filter)
     and (q.updated_since is null or coalesce(c.edited_at, c.created_at) >= q.updated_since)
  union all
  select 'ask' as kind, 'keyword', k.issue_key, case when k.issue_key is null then coalesce(k.artifact_id, k.block_artifact_id) else null::uuid end,
         coalesce(k.artifact_id, k.block_artifact_id, (case when pg_input_is_valid(k.anchor->>'artifact_id', 'uuid') then (k.anchor->>'artifact_id')::uuid end)), k.id::text, case when exists (select 1 from document_blocks d where d.artifact_id = k.block_artifact_id and d.block_id = k.block_id) then k.block_id end,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name, coalesce(i.updated_at, k.created_at),
         false, ts_rank_cd(k.search, q.tsq, 32)
    from asks k
    left join issues i on i.key = k.issue_key
    left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
    left join projects p on p.key = a.project_key, q
   where k.search @@ q.tsq and ($2 = '' or coalesce(i.project_key, p.key) = $2)
     and (q.status_filter = '' or i.status = q.status_filter)
     and (q.author_filter = '' or k.author->>'id' = q.author_filter)
     and (q.updated_since is null or coalesce(k.edited_at, k.created_at) >= q.updated_since)
  union all
  select 'message' as kind, 'keyword', m.issue_key, null::uuid, null::uuid, m.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, null::text, null::text, null::text, i.updated_at,
         false, ts_rank_cd(m.search, q.tsq, 32)
    from messages m join issues i on i.key = m.issue_key, q
   where m.search @@ q.tsq and ($2 = '' or i.project_key = $2)
     and (q.status_filter = '' or i.status = q.status_filter)
     and (q.author_filter = '' or m.author->>'id' = q.author_filter)
     and (q.updated_since is null or coalesce(m.edited_at, m.created_at) >= q.updated_since)`

const mainAt4975SearchQuery = `
with q as (select
         case when $9 = '' then websearch_to_tsquery('english', $1)
              when $10 = '' then websearch_to_tsquery('english', $9)
              else websearch_to_tsquery('english', $9) && websearch_to_tsquery('english', $10)
         end as tsq,
         $4::text as term, $11::text[] as own_keys,
         $12::text as status_filter, $13::text as author_filter, $14::timestamptz as updated_since),
kinds as (select * from (` + mainAt4975SearchKeywordLegs + `
) arms where /* visibility predicate: every kind */` + mainAt4975VisibilityHead + `
	end = jsonb_build_object('kind', ($15::jsonb)->>'kind', 'id', case when ($15::jsonb)->>'kind' = 'person' then user_threads_login(($15::jsonb)->>'id') else ($15::jsonb)->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = case arms.kind when 'document' then 'artifact' else arms.kind end and visible_node.id = case case arms.kind when 'document' then 'artifact' else arms.kind end when 'artifact' then (select store_artifact.ref_key from artifacts store_artifact where store_artifact.id::text = arms.id::text) else arms.id::text end), true)
),
ranked as (
  select *, row_number() over (partition by kind order by own desc, r desc, updated_at desc, id) as pos,
         count(*) over (partition by kind) as matches
    from kinds
),
legs as (
  select * from ranked where pos <= $7
),
fused as (
  select kind, id, bool_or(own) as own_lead,
         sum(case list when 'keyword' then 1 * r else 0.4 * r end) / ($8 + 1)
           + case when bool_or(own) then 1 else 0 end as score
    from legs group by kind, id
),
totals as (
  select (select coalesce(sum(matches), 0) from (select max(matches) as matches from legs group by kind) each_kind) as total,
         (select count(*) from fused) as reachable
),
page as (
  select l.*, f.score, f.own_lead
    from legs l join fused f using (kind, id)
   order by f.score desc, case when f.own_lead then l.id end, l.updated_at desc, l.id
   limit $3 offset $6
)
select t.total, t.reachable, r.kind, case when r.owner_artifact_id is null then 'issue' else 'document' end,
       r.issue_key, r.issue_title, r.issue_status,
       r.owner_project, r.owner_slug, r.owner_artifact_id::text, r.owner_name,
       ar.slug, ar.name, coalesce(ar.is_primary, false), r.id, r.block_id, hit.block_id, r.score::float8,
       ` + mainHeadlineColumns + `
  from totals t cross join q
  left join (page r left join artifacts ar on ar.id = r.artifact_id) on true
  -- Mirrors the kind arms in kinds above (issue/document/comment/ask/message -> table and text
  -- column); the two must stay in sync. issue reuses r.issue_title, already carried from the
  -- same issues row by kinds, rather than re-reading it. ask reads the text its search vector is
  -- built from (asks_search: the question, then ask_search_suffix's option labels and
  -- descriptions, answer text and selected labels), so its snippet shows what the query matched.
  left join lateral (
    select case r.kind
      when 'issue' then r.issue_title
      when 'document' then (select v.markdown from artifact_versions v where v.artifact_id = r.artifact_id order by v.number desc limit 1) -- re-resolves the latest version kinds already found once; accepted, bounded by the page size
      when 'comment' then (select c.body from comments c where c.id = r.id::uuid)
      when 'ask' then (select k.question || ' ' || ask_search_suffix(k.options, k.answer) from asks k where k.id = r.id::uuid)
      when 'message' then (select m.body from messages m where m.id = r.id::uuid)
    end as text
  ) txt on true
  -- The window of the text the headline is cut from: the 4000 characters from 1500 before the
  -- query's first term, or the text's head. It is selected beside the headline as well, so the
  -- scan has the very text ts_headline read and can set the headline back into it
  -- (pmdoc.SearchSnippet).
  left join lateral (
    select search_text(case when q.term <> '' and strpos(lower(txt.text), lower(q.term)) > 0
             then substr(txt.text, greatest(1, strpos(lower(txt.text), lower(q.term)) - 1500), 4000)
             else left(txt.text, 4000) end) as text
  ) src on true
  -- The block of r.covers that matched, if the row carries a window. Each covered block's own
  -- text comes from the table its indexer writes it to: a document's, a comment's and an ask's
  -- block texts are kept per version or revision, the latest being the current text. A message
  -- records no revisions, so it keeps no text table (refs/item_blocks.go's table map) and its
  -- block is ranked on the excerpt its row holds, the block's head as refs.BlockExcerpt cuts it,
  -- which an edit of the message rewrites with the block it changed.
  left join lateral (
    select covered.block_id
      from unnest(r.covers) with ordinality as covered(block_id, ord)
      cross join lateral (
        select case r.kind
          when 'document' then (select x.text from document_block_texts x
                                 where x.artifact_id = r.artifact_id and x.block_id = covered.block_id
                                 order by x.version desc limit 1)
          when 'comment' then (select x.text from comment_block_texts x
                                 where x.comment_id = r.id::uuid and x.block_id = covered.block_id
                                 order by x.revision desc limit 1)
          when 'ask' then (select x.text from ask_block_texts x
                                 where x.ask_id = r.id::uuid and x.block_id = covered.block_id
                                 order by x.revision desc limit 1)
          when 'message' then (select x.excerpt from message_blocks x
                                 where x.message_id = r.id::uuid and x.block_id = covered.block_id)
        end as text
      ) block
     where /* visibility predicate: every kind */` + mainAt4975VisibilityHead + `
	end = jsonb_build_object('kind', ($15::jsonb)->>'kind', 'id', case when ($15::jsonb)->>'kind' = 'person' then user_threads_login(($15::jsonb)->>'id') else ($15::jsonb)->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = case r.kind when 'document' then 'block' else r.kind || '_block' end and visible_node.id = case r.kind when 'document' then ar.ref_key else r.kind || '/' || r.id end || '#' || covered.block_id), true)
     order by ts_rank_cd(to_tsvector('english', search_text(coalesce(block.text, ''))), q.tsq) desc, covered.ord
     limit 1
  ) hit on true
 order by r.score desc, case when r.own_lead then r.id end, r.updated_at desc, r.id
`

const mainAt4975SearchMeaningOpener = `
with q as (select
         case when $12 = '' then websearch_to_tsquery('english', $1)
              when $13 = '' then websearch_to_tsquery('english', $12)
              else websearch_to_tsquery('english', $12) && websearch_to_tsquery('english', $13)
         end as tsq,
         $4::text as term, $14::text[] as own_keys,
         $15::text as status_filter, $16::text as author_filter, $17::timestamptz as updated_since),
`

const (
	mainAt4975MeaningDocumentCandidates = `meaning_document_candidates as (
  select a.issue_key, a.id, e.id as window_id, e.covers, i.title as issue_title, i.status as issue_status, p.key as owner_project, a.slug as owner_slug, a.name as owner_name,
         coalesce(i.updated_at, v.created_at) as updated_at,
         1 - (e.embedding <=> $9::vector) as r
    from embeddings e
    join artifacts a on a.id = (case when split_part(e.id, '#', 1) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (split_part(e.id, '#', 1))::uuid end)
    left join issues i on i.key = a.issue_key
    join projects p on p.key = a.project_key
    join lateral (select created_at from artifact_versions v where v.artifact_id = a.id order by v.number desc limit 1) v on true, q
   where e.kind = 'document_block' and a.kind = 'doc' and e.embedding is not null and e.model = $11
     and /* visibility predicate: artifact */` + mainAt4975VisibilityHead + `
	end = jsonb_build_object('kind', ($18::jsonb)->>'kind', 'id', case when ($18::jsonb)->>'kind' = 'person' then user_threads_login(($18::jsonb)->>'id') else ($18::jsonb)->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = 'artifact' and visible_node.id = a.ref_key), true)
     and (q.status_filter = '' or i.status = q.status_filter)
     and (q.author_filter = '' or a.created_by->>'id' = q.author_filter)
     and (q.updated_since is null or v.created_at >= q.updated_since)
   order by e.embedding <=> $9::vector
   limit 1000
)`
	mainAt4975MeaningDocumentCandidatesScoped = `meaning_document_candidates as (
  select a.issue_key, a.id, e.id as window_id, e.covers, i.title as issue_title, i.status as issue_status, p.key as owner_project, a.slug as owner_slug, a.name as owner_name,
         coalesce(i.updated_at, v.created_at) as updated_at,
         1 - (e.embedding <=> $9::vector) as r
    from embeddings e
    join artifacts a on a.id = (case when split_part(e.id, '#', 1) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (split_part(e.id, '#', 1))::uuid end)
    left join issues i on i.key = a.issue_key
    join projects p on p.key = a.project_key
    join lateral (select created_at from artifact_versions v where v.artifact_id = a.id order by v.number desc limit 1) v on true, q
   where e.kind = 'document_block' and a.kind = 'doc' and e.embedding is not null and e.model = $11 and e.project_key = $2
     and /* visibility predicate: artifact */` + mainAt4975VisibilityHead + `
	end = jsonb_build_object('kind', ($18::jsonb)->>'kind', 'id', case when ($18::jsonb)->>'kind' = 'person' then user_threads_login(($18::jsonb)->>'id') else ($18::jsonb)->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = 'artifact' and visible_node.id = a.ref_key), true)
     and (q.status_filter = '' or i.status = q.status_filter)
     and (q.author_filter = '' or a.created_by->>'id' = q.author_filter)
     and (q.updated_since is null or v.created_at >= q.updated_since)
   order by e.embedding <=> $9::vector
   limit 1000
)`
	mainAt4975MeaningDocumentCandidatesJoined = `meaning_document_candidates as (
  select a.issue_key, a.id, e.id as window_id, e.covers, i.title as issue_title, i.status as issue_status, p.key as owner_project, a.slug as owner_slug, a.name as owner_name,
         coalesce(i.updated_at, v.created_at) as updated_at,
         1 - (e.embedding <=> $9::vector) as r
    from embeddings e
    join artifacts a on a.id = (case when split_part(e.id, '#', 1) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (split_part(e.id, '#', 1))::uuid end)
    left join issues i on i.key = a.issue_key
    join projects p on p.key = a.project_key
    join lateral (select created_at from artifact_versions v where v.artifact_id = a.id order by v.number desc limit 1) v on true, q
   where e.kind = 'document_block' and a.kind = 'doc' and e.embedding is not null and e.model = $11 and ($2 = '' or p.key = $2)
     and /* visibility predicate: artifact */` + mainAt4975VisibilityHead + `
	end = jsonb_build_object('kind', ($18::jsonb)->>'kind', 'id', case when ($18::jsonb)->>'kind' = 'person' then user_threads_login(($18::jsonb)->>'id') else ($18::jsonb)->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = 'artifact' and visible_node.id = a.ref_key), true)
     and (q.status_filter = '' or i.status = q.status_filter)
     and (q.author_filter = '' or a.created_by->>'id' = q.author_filter)
     and (q.updated_since is null or v.created_at >= q.updated_since)
   order by e.embedding <=> $9::vector
   limit 1000
)`
)

const (
	mainAt4975SearchMeaningArms = `meaning_issue_candidates as (
  select i.key as issue_key, i.key as id, i.title as issue_title, i.status as issue_status, i.updated_at,
         1 - (e.embedding <=> $9::vector) as r
    from embeddings e
    join issues i on i.key = e.id, q
   where e.kind = 'issue' and e.embedding is not null and e.model = $11
     and /* visibility predicate: issue */` + mainAt4975VisibilityHead + `
	end = jsonb_build_object('kind', ($18::jsonb)->>'kind', 'id', case when ($18::jsonb)->>'kind' = 'person' then user_threads_login(($18::jsonb)->>'id') else ($18::jsonb)->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = 'issue' and visible_node.id = i.key), true)
     and (q.status_filter = '' or i.status = q.status_filter)
     and (q.author_filter = '' or i.created_by->>'id' = q.author_filter)
     and (q.updated_since is null or i.updated_at >= q.updated_since)
   order by e.embedding <=> $9::vector
   limit $7
),
meaning_issue as (
  select 'issue' as kind, 'meaning' as list, issue_key, null::uuid as owner_artifact_id, null::uuid as artifact_id, id, null::text as block_id,
         null::text as window_id, null::text[] as covers,
         issue_title, issue_status, null::text as owner_project, null::text as owner_slug, null::text as owner_name, updated_at,
         false as own, r
    from meaning_issue_candidates where r >= $10
),
` + mainAt4975MeaningDocumentCandidates + `,
meaning_document as (
  select distinct on (meaning_document_candidates.id) 'document' as kind, 'meaning' as list, issue_key, case when issue_key is null then id else null::uuid end, id, id::text, null::text,
         window_id, covers,
         issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at,
         false, r
    from meaning_document_candidates where r >= $10
   order by meaning_document_candidates.id, r desc, window_id
),
meaning_comment_candidates as (
  select e.id as window_id, e.covers, (case when split_part(split_part(e.id, '#', 1), '/', 2) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (split_part(split_part(e.id, '#', 1), '/', 2))::uuid end) as comment_id,
         1 - (e.embedding <=> $9::vector) as r
    from embeddings e
   where e.kind = 'comment_block' and e.embedding is not null and e.model = $11
     and /* visibility predicate: comment */` + mainAt4975VisibilityHead + `
	end = jsonb_build_object('kind', ($18::jsonb)->>'kind', 'id', case when ($18::jsonb)->>'kind' = 'person' then user_threads_login(($18::jsonb)->>'id') else ($18::jsonb)->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = 'comment' and visible_node.id = (case when split_part(split_part(e.id, '#', 1), '/', 2) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (split_part(split_part(e.id, '#', 1), '/', 2))::uuid end)::text), true)
   order by e.embedding <=> $9::vector
   limit 1000
),
meaning_comment as (
  select distinct on (c.id) 'comment' as kind, 'meaning' as list, c.issue_key, c.artifact_id, coalesce(c.artifact_id, (c.anchor->>'artifact_id')::uuid), c.id::text, null::text,
         meaning_comment_candidates.window_id, meaning_comment_candidates.covers,
         i.title, i.status, p.key, a.slug, a.name,
         coalesce(i.updated_at, c.created_at),
         false, meaning_comment_candidates.r
    from meaning_comment_candidates
    join comments c on c.id = meaning_comment_candidates.comment_id
    left join issues i on i.key = c.issue_key
    left join artifacts a on a.id = c.artifact_id
    left join projects p on p.key = a.project_key, q
   where meaning_comment_candidates.r >= $10
     and (q.status_filter = '' or i.status = q.status_filter)
     and (q.author_filter = '' or c.author->>'id' = q.author_filter)
     and (q.updated_since is null or coalesce(c.edited_at, c.created_at) >= q.updated_since)
   order by c.id, meaning_comment_candidates.r desc, meaning_comment_candidates.window_id
),
meaning_ask_candidates as (
  select k.issue_key, k.artifact_id, k.block_artifact_id, k.anchor, k.id, case when exists (select 1 from document_blocks d where d.artifact_id = k.block_artifact_id and d.block_id = k.block_id) then k.block_id end as block_id, e.id as window_id, e.covers,
         i.title as issue_title, i.status as issue_status,
         p.key as owner_project, a.slug as owner_slug, a.name as owner_name, coalesce(i.updated_at, k.created_at) as updated_at,
         1 - (e.embedding <=> $9::vector) as r
    from embeddings e
    join asks k on k.id = (case when split_part(split_part(e.id, '#', 1), '/', 2) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (split_part(split_part(e.id, '#', 1), '/', 2))::uuid end)
    left join issues i on i.key = k.issue_key
    left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
    left join projects p on p.key = a.project_key, q
   where e.kind = 'ask_part' and e.embedding is not null and e.model = $11
     and /* visibility predicate: ask */` + mainAt4975VisibilityHead + `
	end = jsonb_build_object('kind', ($18::jsonb)->>'kind', 'id', case when ($18::jsonb)->>'kind' = 'person' then user_threads_login(($18::jsonb)->>'id') else ($18::jsonb)->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = 'ask' and visible_node.id = k.id::text), true)
     and (q.status_filter = '' or i.status = q.status_filter)
     and (q.author_filter = '' or k.author->>'id' = q.author_filter)
     and (q.updated_since is null or coalesce(k.edited_at, k.created_at) >= q.updated_since)
   order by e.embedding <=> $9::vector
   limit 1000
),
meaning_ask as (
  select distinct on (meaning_ask_candidates.id) 'ask' as kind, 'meaning' as list, issue_key, case when issue_key is null then coalesce(artifact_id, block_artifact_id) else null::uuid end,
         coalesce(artifact_id, block_artifact_id, (case when pg_input_is_valid(anchor->>'artifact_id', 'uuid') then (anchor->>'artifact_id')::uuid end)), id::text, block_id,
         window_id, covers,
         issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at,
         false, r
    from meaning_ask_candidates where r >= $10
   order by meaning_ask_candidates.id, r desc, window_id
),
meaning_message_candidates as (
  select m.issue_key, m.id, e.id as window_id, e.covers, i.title as issue_title, i.status as issue_status, i.updated_at,
         1 - (e.embedding <=> $9::vector) as r
    from embeddings e
    join messages m on m.id = (case when split_part(split_part(e.id, '#', 1), '/', 2) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (split_part(split_part(e.id, '#', 1), '/', 2))::uuid end)
    join issues i on i.key = m.issue_key, q
   where e.kind = 'message_block' and e.embedding is not null and e.model = $11
     and /* visibility predicate: message */` + mainAt4975VisibilityHead + `
	end = jsonb_build_object('kind', ($18::jsonb)->>'kind', 'id', case when ($18::jsonb)->>'kind' = 'person' then user_threads_login(($18::jsonb)->>'id') else ($18::jsonb)->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = 'message' and visible_node.id = m.id::text), true)
     and (q.status_filter = '' or i.status = q.status_filter)
     and (q.author_filter = '' or m.author->>'id' = q.author_filter)
     and (q.updated_since is null or coalesce(m.edited_at, m.created_at) >= q.updated_since)
   order by e.embedding <=> $9::vector
   limit 1000
),
meaning_message as (
  select distinct on (meaning_message_candidates.id) 'message' as kind, 'meaning' as list, issue_key, null::uuid, null::uuid, id::text, null::text,
         window_id, covers,
         issue_title, issue_status, null::text, null::text, null::text, updated_at,
         false, r
    from meaning_message_candidates where r >= $10
   order by meaning_message_candidates.id, r desc, window_id
),
`
	mainAt4975SearchMeaningArmsScoped = `meaning_issue_candidates as (
  select i.key as issue_key, i.key as id, i.title as issue_title, i.status as issue_status, i.updated_at,
         1 - (e.embedding <=> $9::vector) as r
    from embeddings e
    join issues i on i.key = e.id, q
   where e.kind = 'issue' and e.embedding is not null and e.model = $11 and e.project_key = $2
     and /* visibility predicate: issue */` + mainAt4975VisibilityHead + `
	end = jsonb_build_object('kind', ($18::jsonb)->>'kind', 'id', case when ($18::jsonb)->>'kind' = 'person' then user_threads_login(($18::jsonb)->>'id') else ($18::jsonb)->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = 'issue' and visible_node.id = i.key), true)
     and (q.status_filter = '' or i.status = q.status_filter)
     and (q.author_filter = '' or i.created_by->>'id' = q.author_filter)
     and (q.updated_since is null or i.updated_at >= q.updated_since)
   order by e.embedding <=> $9::vector
   limit $7
),
meaning_issue as (
  select 'issue' as kind, 'meaning' as list, issue_key, null::uuid as owner_artifact_id, null::uuid as artifact_id, id, null::text as block_id,
         null::text as window_id, null::text[] as covers,
         issue_title, issue_status, null::text as owner_project, null::text as owner_slug, null::text as owner_name, updated_at,
         false as own, r
    from meaning_issue_candidates where r >= $10
),
` + mainAt4975MeaningDocumentCandidatesScoped + `,
meaning_document as (
  select distinct on (meaning_document_candidates.id) 'document' as kind, 'meaning' as list, issue_key, case when issue_key is null then id else null::uuid end, id, id::text, null::text,
         window_id, covers,
         issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at,
         false, r
    from meaning_document_candidates where r >= $10
   order by meaning_document_candidates.id, r desc, window_id
),
meaning_comment_candidates as (
  select e.id as window_id, e.covers, (case when split_part(split_part(e.id, '#', 1), '/', 2) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (split_part(split_part(e.id, '#', 1), '/', 2))::uuid end) as comment_id,
         1 - (e.embedding <=> $9::vector) as r
    from embeddings e
   where e.kind = 'comment_block' and e.embedding is not null and e.model = $11 and e.project_key = $2
     and /* visibility predicate: comment */` + mainAt4975VisibilityHead + `
	end = jsonb_build_object('kind', ($18::jsonb)->>'kind', 'id', case when ($18::jsonb)->>'kind' = 'person' then user_threads_login(($18::jsonb)->>'id') else ($18::jsonb)->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = 'comment' and visible_node.id = (case when split_part(split_part(e.id, '#', 1), '/', 2) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (split_part(split_part(e.id, '#', 1), '/', 2))::uuid end)::text), true)
   order by e.embedding <=> $9::vector
   limit 1000
),
meaning_comment as (
  select distinct on (c.id) 'comment' as kind, 'meaning' as list, c.issue_key, c.artifact_id, coalesce(c.artifact_id, (c.anchor->>'artifact_id')::uuid), c.id::text, null::text,
         meaning_comment_candidates.window_id, meaning_comment_candidates.covers,
         i.title, i.status, p.key, a.slug, a.name,
         coalesce(i.updated_at, c.created_at),
         false, meaning_comment_candidates.r
    from meaning_comment_candidates
    join comments c on c.id = meaning_comment_candidates.comment_id
    left join issues i on i.key = c.issue_key
    left join artifacts a on a.id = c.artifact_id
    left join projects p on p.key = a.project_key, q
   where meaning_comment_candidates.r >= $10
     and (q.status_filter = '' or i.status = q.status_filter)
     and (q.author_filter = '' or c.author->>'id' = q.author_filter)
     and (q.updated_since is null or coalesce(c.edited_at, c.created_at) >= q.updated_since)
   order by c.id, meaning_comment_candidates.r desc, meaning_comment_candidates.window_id
),
meaning_ask_candidates as (
  select k.issue_key, k.artifact_id, k.block_artifact_id, k.anchor, k.id, case when exists (select 1 from document_blocks d where d.artifact_id = k.block_artifact_id and d.block_id = k.block_id) then k.block_id end as block_id, e.id as window_id, e.covers,
         i.title as issue_title, i.status as issue_status,
         p.key as owner_project, a.slug as owner_slug, a.name as owner_name, coalesce(i.updated_at, k.created_at) as updated_at,
         1 - (e.embedding <=> $9::vector) as r
    from embeddings e
    join asks k on k.id = (case when split_part(split_part(e.id, '#', 1), '/', 2) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (split_part(split_part(e.id, '#', 1), '/', 2))::uuid end)
    left join issues i on i.key = k.issue_key
    left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
    left join projects p on p.key = a.project_key, q
   where e.kind = 'ask_part' and e.embedding is not null and e.model = $11 and e.project_key = $2
     and /* visibility predicate: ask */` + mainAt4975VisibilityHead + `
	end = jsonb_build_object('kind', ($18::jsonb)->>'kind', 'id', case when ($18::jsonb)->>'kind' = 'person' then user_threads_login(($18::jsonb)->>'id') else ($18::jsonb)->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = 'ask' and visible_node.id = k.id::text), true)
     and (q.status_filter = '' or i.status = q.status_filter)
     and (q.author_filter = '' or k.author->>'id' = q.author_filter)
     and (q.updated_since is null or coalesce(k.edited_at, k.created_at) >= q.updated_since)
   order by e.embedding <=> $9::vector
   limit 1000
),
meaning_ask as (
  select distinct on (meaning_ask_candidates.id) 'ask' as kind, 'meaning' as list, issue_key, case when issue_key is null then coalesce(artifact_id, block_artifact_id) else null::uuid end,
         coalesce(artifact_id, block_artifact_id, (case when pg_input_is_valid(anchor->>'artifact_id', 'uuid') then (anchor->>'artifact_id')::uuid end)), id::text, block_id,
         window_id, covers,
         issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at,
         false, r
    from meaning_ask_candidates where r >= $10
   order by meaning_ask_candidates.id, r desc, window_id
),
meaning_message_candidates as (
  select m.issue_key, m.id, e.id as window_id, e.covers, i.title as issue_title, i.status as issue_status, i.updated_at,
         1 - (e.embedding <=> $9::vector) as r
    from embeddings e
    join messages m on m.id = (case when split_part(split_part(e.id, '#', 1), '/', 2) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (split_part(split_part(e.id, '#', 1), '/', 2))::uuid end)
    join issues i on i.key = m.issue_key, q
   where e.kind = 'message_block' and e.embedding is not null and e.model = $11 and e.project_key = $2
     and /* visibility predicate: message */` + mainAt4975VisibilityHead + `
	end = jsonb_build_object('kind', ($18::jsonb)->>'kind', 'id', case when ($18::jsonb)->>'kind' = 'person' then user_threads_login(($18::jsonb)->>'id') else ($18::jsonb)->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = 'message' and visible_node.id = m.id::text), true)
     and (q.status_filter = '' or i.status = q.status_filter)
     and (q.author_filter = '' or m.author->>'id' = q.author_filter)
     and (q.updated_since is null or coalesce(m.edited_at, m.created_at) >= q.updated_since)
   order by e.embedding <=> $9::vector
   limit 1000
),
meaning_message as (
  select distinct on (meaning_message_candidates.id) 'message' as kind, 'meaning' as list, issue_key, null::uuid, null::uuid, id::text, null::text,
         window_id, covers,
         issue_title, issue_status, null::text, null::text, null::text, updated_at,
         false, r
    from meaning_message_candidates where r >= $10
   order by meaning_message_candidates.id, r desc, window_id
),
`
	mainAt4975SearchMeaningArmsJoined = `meaning_issue_candidates as (
  select i.key as issue_key, i.key as id, i.title as issue_title, i.status as issue_status, i.updated_at,
         1 - (e.embedding <=> $9::vector) as r
    from embeddings e
    join issues i on i.key = e.id, q
   where e.kind = 'issue' and e.embedding is not null and e.model = $11 and ($2 = '' or i.project_key = $2)
     and /* visibility predicate: issue */` + mainAt4975VisibilityHead + `
	end = jsonb_build_object('kind', ($18::jsonb)->>'kind', 'id', case when ($18::jsonb)->>'kind' = 'person' then user_threads_login(($18::jsonb)->>'id') else ($18::jsonb)->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = 'issue' and visible_node.id = i.key), true)
     and (q.status_filter = '' or i.status = q.status_filter)
     and (q.author_filter = '' or i.created_by->>'id' = q.author_filter)
     and (q.updated_since is null or i.updated_at >= q.updated_since)
   order by e.embedding <=> $9::vector
   limit $7
),
meaning_issue as (
  select 'issue' as kind, 'meaning' as list, issue_key, null::uuid as owner_artifact_id, null::uuid as artifact_id, id, null::text as block_id,
         null::text as window_id, null::text[] as covers,
         issue_title, issue_status, null::text as owner_project, null::text as owner_slug, null::text as owner_name, updated_at,
         false as own, r
    from meaning_issue_candidates where r >= $10
),
` + mainAt4975MeaningDocumentCandidatesJoined + `,
meaning_document as (
  select distinct on (meaning_document_candidates.id) 'document' as kind, 'meaning' as list, issue_key, case when issue_key is null then id else null::uuid end, id, id::text, null::text,
         window_id, covers,
         issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at,
         false, r
    from meaning_document_candidates where r >= $10
   order by meaning_document_candidates.id, r desc, window_id
),
meaning_comment_candidates as (
  select c.issue_key, c.artifact_id, c.anchor, c.id, e.id as window_id, e.covers, i.title as issue_title, i.status as issue_status, p.key as owner_project, a.slug as owner_slug, a.name as owner_name,
         coalesce(i.updated_at, c.created_at) as updated_at,
         1 - (e.embedding <=> $9::vector) as r
    from embeddings e
    join comments c on c.id = (case when split_part(split_part(e.id, '#', 1), '/', 2) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (split_part(split_part(e.id, '#', 1), '/', 2))::uuid end)
    left join issues i on i.key = c.issue_key
    left join artifacts a on a.id = c.artifact_id
    left join projects p on p.key = a.project_key, q
   where e.kind = 'comment_block' and e.embedding is not null and e.model = $11 and ($2 = '' or coalesce(i.project_key, p.key) = $2)
     and /* visibility predicate: comment */` + mainAt4975VisibilityHead + `
	end = jsonb_build_object('kind', ($18::jsonb)->>'kind', 'id', case when ($18::jsonb)->>'kind' = 'person' then user_threads_login(($18::jsonb)->>'id') else ($18::jsonb)->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = 'comment' and visible_node.id = c.id::text), true)
     and (q.status_filter = '' or i.status = q.status_filter)
     and (q.author_filter = '' or c.author->>'id' = q.author_filter)
     and (q.updated_since is null or coalesce(c.edited_at, c.created_at) >= q.updated_since)
   order by e.embedding <=> $9::vector
   limit 1000
),
meaning_comment as (
  select distinct on (meaning_comment_candidates.id) 'comment' as kind, 'meaning' as list, issue_key, artifact_id, coalesce(artifact_id, (anchor->>'artifact_id')::uuid), id::text, null::text,
         window_id, covers,
         issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at,
         false, r
    from meaning_comment_candidates where r >= $10
   order by meaning_comment_candidates.id, r desc, window_id
),
meaning_ask_candidates as (
  select k.issue_key, k.artifact_id, k.block_artifact_id, k.anchor, k.id, case when exists (select 1 from document_blocks d where d.artifact_id = k.block_artifact_id and d.block_id = k.block_id) then k.block_id end as block_id, e.id as window_id, e.covers,
         i.title as issue_title, i.status as issue_status,
         p.key as owner_project, a.slug as owner_slug, a.name as owner_name, coalesce(i.updated_at, k.created_at) as updated_at,
         1 - (e.embedding <=> $9::vector) as r
    from embeddings e
    join asks k on k.id = (case when split_part(split_part(e.id, '#', 1), '/', 2) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (split_part(split_part(e.id, '#', 1), '/', 2))::uuid end)
    left join issues i on i.key = k.issue_key
    left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
    left join projects p on p.key = a.project_key, q
   where e.kind = 'ask_part' and e.embedding is not null and e.model = $11 and ($2 = '' or coalesce(i.project_key, p.key) = $2)
     and /* visibility predicate: ask */` + mainAt4975VisibilityHead + `
	end = jsonb_build_object('kind', ($18::jsonb)->>'kind', 'id', case when ($18::jsonb)->>'kind' = 'person' then user_threads_login(($18::jsonb)->>'id') else ($18::jsonb)->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = 'ask' and visible_node.id = k.id::text), true)
     and (q.status_filter = '' or i.status = q.status_filter)
     and (q.author_filter = '' or k.author->>'id' = q.author_filter)
     and (q.updated_since is null or coalesce(k.edited_at, k.created_at) >= q.updated_since)
   order by e.embedding <=> $9::vector
   limit 1000
),
meaning_ask as (
  select distinct on (meaning_ask_candidates.id) 'ask' as kind, 'meaning' as list, issue_key, case when issue_key is null then coalesce(artifact_id, block_artifact_id) else null::uuid end,
         coalesce(artifact_id, block_artifact_id, (case when pg_input_is_valid(anchor->>'artifact_id', 'uuid') then (anchor->>'artifact_id')::uuid end)), id::text, block_id,
         window_id, covers,
         issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at,
         false, r
    from meaning_ask_candidates where r >= $10
   order by meaning_ask_candidates.id, r desc, window_id
),
meaning_message_candidates as (
  select m.issue_key, m.id, e.id as window_id, e.covers, i.title as issue_title, i.status as issue_status, i.updated_at,
         1 - (e.embedding <=> $9::vector) as r
    from embeddings e
    join messages m on m.id = (case when split_part(split_part(e.id, '#', 1), '/', 2) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (split_part(split_part(e.id, '#', 1), '/', 2))::uuid end)
    join issues i on i.key = m.issue_key, q
   where e.kind = 'message_block' and e.embedding is not null and e.model = $11 and ($2 = '' or i.project_key = $2)
     and /* visibility predicate: message */` + mainAt4975VisibilityHead + `
	end = jsonb_build_object('kind', ($18::jsonb)->>'kind', 'id', case when ($18::jsonb)->>'kind' = 'person' then user_threads_login(($18::jsonb)->>'id') else ($18::jsonb)->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = 'message' and visible_node.id = m.id::text), true)
     and (q.status_filter = '' or i.status = q.status_filter)
     and (q.author_filter = '' or m.author->>'id' = q.author_filter)
     and (q.updated_since is null or coalesce(m.edited_at, m.created_at) >= q.updated_since)
   order by e.embedding <=> $9::vector
   limit 1000
),
meaning_message as (
  select distinct on (meaning_message_candidates.id) 'message' as kind, 'meaning' as list, issue_key, null::uuid, null::uuid, id::text, null::text,
         window_id, covers,
         issue_title, issue_status, null::text, null::text, null::text, updated_at,
         false, r
    from meaning_message_candidates where r >= $10
   order by meaning_message_candidates.id, r desc, window_id
),
`
)

const mainAt4975SearchMeaningTail = `kinds as (select * from (` + mainAt4975SearchKeywordLegs + `
  union all select * from meaning_issue
  union all select * from meaning_document
  union all select * from meaning_comment
  union all select * from meaning_ask
  union all select * from meaning_message
) arms where /* visibility predicate: every kind */` + mainAt4975VisibilityHead + `
	end = jsonb_build_object('kind', ($18::jsonb)->>'kind', 'id', case when ($18::jsonb)->>'kind' = 'person' then user_threads_login(($18::jsonb)->>'id') else ($18::jsonb)->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = case arms.kind when 'document' then 'artifact' else arms.kind end and visible_node.id = case case arms.kind when 'document' then 'artifact' else arms.kind end when 'artifact' then (select store_artifact.ref_key from artifacts store_artifact where store_artifact.id::text = arms.id::text) else arms.id::text end), true)
),
ranked as (
  select *, row_number() over (partition by kind, list order by own desc, r desc, updated_at desc, id) as pos
    from kinds
),
legs as (
  select * from ranked where pos <= $7
),
fused as (
  select kind, id, bool_or(own) as own_lead,
         sum(case list when 'keyword' then 1 * r else 0.4 * r end) / ($8 + 1)
           + case when bool_or(own) then 1 else 0 end as score
    from legs group by kind, id
),
legs_unique as (
  select distinct on (kind, id) kind, issue_key, owner_artifact_id, artifact_id, id, block_id, covers,
         issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at
    from legs
   order by kind, id, (window_id is null), r desc
),
totals as (
  select (select count(*) from (select distinct kind, id from kinds) u) as total,
         (select count(*) from fused) as reachable
),
page as (
  select l.*, f.score, f.own_lead
    from legs_unique l join fused f using (kind, id)
   order by f.score desc, case when f.own_lead then l.id end, l.updated_at desc, l.id
   limit $3 offset $6
)
select t.total, t.reachable, r.kind, case when r.owner_artifact_id is null then 'issue' else 'document' end,
       r.issue_key, r.issue_title, r.issue_status,
       r.owner_project, r.owner_slug, r.owner_artifact_id::text, r.owner_name,
       ar.slug, ar.name, coalesce(ar.is_primary, false), r.id, r.block_id, hit.block_id, r.score::float8,
       ` + mainHeadlineColumns + `
  from totals t cross join q
  left join (page r left join artifacts ar on ar.id = r.artifact_id) on true
  -- Mirrors the kind arms in kinds above (issue/document/comment/ask/message -> table and text
  -- column); the two must stay in sync. issue reuses r.issue_title, already carried from the
  -- same issues row by kinds, rather than re-reading it. ask reads the text its search vector is
  -- built from (asks_search: the question, then ask_search_suffix's option labels and
  -- descriptions, answer text and selected labels), so its snippet shows what the query matched.
  left join lateral (
    select case r.kind
      when 'issue' then r.issue_title
      when 'document' then (select v.markdown from artifact_versions v where v.artifact_id = r.artifact_id order by v.number desc limit 1) -- re-resolves the latest version kinds already found once; accepted, bounded by the page size
      when 'comment' then (select c.body from comments c where c.id = r.id::uuid)
      when 'ask' then (select k.question || ' ' || ask_search_suffix(k.options, k.answer) from asks k where k.id = r.id::uuid)
      when 'message' then (select m.body from messages m where m.id = r.id::uuid)
    end as text
  ) txt on true
  -- The window of the text the headline is cut from: the 4000 characters from 1500 before the
  -- query's first term, or the text's head. It is selected beside the headline as well, so the
  -- scan has the very text ts_headline read and can set the headline back into it
  -- (pmdoc.SearchSnippet).
  left join lateral (
    select search_text(case when q.term <> '' and strpos(lower(txt.text), lower(q.term)) > 0
             then substr(txt.text, greatest(1, strpos(lower(txt.text), lower(q.term)) - 1500), 4000)
             else left(txt.text, 4000) end) as text
  ) src on true
  -- The block of r.covers that matched, if the row carries a window. Each covered block's own
  -- text comes from the table its indexer writes it to: a document's, a comment's and an ask's
  -- block texts are kept per version or revision, the latest being the current text. A message
  -- records no revisions, so it keeps no text table (refs/item_blocks.go's table map) and its
  -- block is ranked on the excerpt its row holds, the block's head as refs.BlockExcerpt cuts it,
  -- which an edit of the message rewrites with the block it changed.
  left join lateral (
    select covered.block_id
      from unnest(r.covers) with ordinality as covered(block_id, ord)
      cross join lateral (
        select case r.kind
          when 'document' then (select x.text from document_block_texts x
                                 where x.artifact_id = r.artifact_id and x.block_id = covered.block_id
                                 order by x.version desc limit 1)
          when 'comment' then (select x.text from comment_block_texts x
                                 where x.comment_id = r.id::uuid and x.block_id = covered.block_id
                                 order by x.revision desc limit 1)
          when 'ask' then (select x.text from ask_block_texts x
                                 where x.ask_id = r.id::uuid and x.block_id = covered.block_id
                                 order by x.revision desc limit 1)
          when 'message' then (select x.excerpt from message_blocks x
                                 where x.message_id = r.id::uuid and x.block_id = covered.block_id)
        end as text
      ) block
     where /* visibility predicate: every kind */` + mainAt4975VisibilityHead + `
	end = jsonb_build_object('kind', ($18::jsonb)->>'kind', 'id', case when ($18::jsonb)->>'kind' = 'person' then user_threads_login(($18::jsonb)->>'id') else ($18::jsonb)->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = case r.kind when 'document' then 'block' else r.kind || '_block' end and visible_node.id = case r.kind when 'document' then ar.ref_key else r.kind || '/' || r.id end || '#' || covered.block_id), true)
     order by ts_rank_cd(to_tsvector('english', search_text(coalesce(block.text, ''))), q.tsq) desc, covered.ord
     limit 1
  ) hit on true
 order by r.score desc, case when r.own_lead then r.id end, r.updated_at desc, r.id
`

const (
	mainAt4975SearchQueryMeaning       = mainAt4975SearchMeaningOpener + mainAt4975SearchMeaningArms + mainAt4975SearchMeaningTail
	mainAt4975SearchQueryMeaningScoped = mainAt4975SearchMeaningOpener + mainAt4975SearchMeaningArmsScoped + mainAt4975SearchMeaningTail
	mainAt4975SearchQueryMeaningJoined = mainAt4975SearchMeaningOpener + mainAt4975SearchMeaningArmsJoined + mainAt4975SearchMeaningTail
)

var mainAt4975KindNames = [...]string{"issue", "document", "comment", "ask", "message"}

const mainAt4975KindsFilter = "\n) arms where "

func mainAt4975Statement(base string, set uint8) string {
	if set >= 1<<len(mainAt4975KindNames) {
		panic(fmt.Sprintf("mainAt4975Statement: set %d has a bit past the five kinds", set))
	}
	if set == 0 {
		return base
	}
	if count := strings.Count(base, mainAt4975KindsFilter); count != 1 {
		panic(fmt.Sprintf("mainAt4975Statement: the statement holds %q %d times; want once", mainAt4975KindsFilter, count))
	}
	var left []string
	for bit, kind := range mainAt4975KindNames {
		if set&(1<<bit) != 0 {
			left = append(left, "'"+kind+"'")
		}
	}
	return strings.Replace(base, mainAt4975KindsFilter,
		mainAt4975KindsFilter+"not (kind in ("+strings.Join(left, ", ")+")) and ", 1)
}

func mainAt4975Statements(set uint8) *searchStatements {
	return &searchStatements{
		keyword:       mainAt4975Statement(mainAt4975SearchQuery, set),
		meaningEvery:  mainAt4975Statement(mainAt4975SearchQueryMeaning, set),
		meaningScoped: mainAt4975Statement(mainAt4975SearchQueryMeaningScoped, set),
		meaningJoined: mainAt4975Statement(mainAt4975SearchQueryMeaningJoined, set),
	}
}

const mainAt4975RelatedMeaningOpener = `
with q as (select $1::tsquery as tsq, $4::text as term, '{}'::text[] as own_keys,
                  ''::text as status_filter, ''::text as author_filter, null::timestamptz as updated_since),
term_weights as (
  select quote_literal(w.lexeme)::tsquery as tq, w.idf from unnest($12::text[], $13::float8[]) w(lexeme, idf)
),
`

const mainAt4975RelatedKeywordLegs = `
  select 'issue' as kind, 'keyword' as list, i.key as issue_key, null::uuid as owner_artifact_id, null::uuid as artifact_id, i.key as id, null::text as block_id,
         null::text as window_id, null::text[] as covers,
         i.title as issue_title, i.status as issue_status,
         null::text as owner_project, null::text as owner_slug, null::text as owner_name, i.updated_at,
         false as own, ((select sum(w.idf) from term_weights w where i.search @@ w.tq) + 0.001 * ts_rank_cd(i.search, q.tsq, 32)) as r
    from issues i, q
   where i.search @@ q.tsq and not (i.key = any(q.own_keys)) and ($2 = '' or i.project_key = $2)
     and (q.status_filter = '' or i.status = q.status_filter)
     and (q.author_filter = '' or i.created_by->>'id' = q.author_filter)
     and (q.updated_since is null or i.updated_at >= q.updated_since)
  union all
  select 'issue', 'keyword', i.key, null::uuid, null::uuid, i.key, null::text,
         null::text, null::text[],
         i.title, i.status, null::text, null::text, null::text, i.updated_at,
         true, ((select sum(w.idf) from term_weights w where i.search @@ w.tq) + 0.001 * ts_rank_cd(i.search, q.tsq, 32))
    from q, unnest(q.own_keys) as named(key), issues i
   where i.key = named.key and ($2 = '' or i.project_key = $2)
     and (q.status_filter = '' or i.status = q.status_filter)
     and (q.author_filter = '' or i.created_by->>'id' = q.author_filter)
     and (q.updated_since is null or i.updated_at >= q.updated_since)
  union all
  select 'document' as kind, 'keyword', a.issue_key, case when a.issue_key is null then a.id else null::uuid end, a.id, a.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name,
         coalesce(i.updated_at, v.created_at),
         false, ((select sum(w.idf) from term_weights w where v.search @@ w.tq) + 0.001 * ts_rank_cd(v.search, q.tsq, 32))
    from document_search v
    join artifacts a on a.id = v.artifact_id
    left join issues i on i.key = a.issue_key
    join projects p on p.key = a.project_key, q
   where a.kind = 'doc' and v.search @@ q.tsq and ($2 = '' or p.key = $2)
     and (q.status_filter = '' or i.status = q.status_filter)
     and (q.author_filter = '' or a.created_by->>'id' = q.author_filter)
     and (q.updated_since is null or v.created_at >= q.updated_since)
  union all
  select 'comment' as kind, 'keyword', c.issue_key, c.artifact_id, coalesce(c.artifact_id, (c.anchor->>'artifact_id')::uuid), c.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name,
         coalesce(i.updated_at, c.created_at),
         false, ((select sum(w.idf) from term_weights w where c.search @@ w.tq) + 0.001 * ts_rank_cd(c.search, q.tsq, 32))
    from comments c
    left join issues i on i.key = c.issue_key
    left join artifacts a on a.id = c.artifact_id
    left join projects p on p.key = a.project_key, q
   where c.search @@ q.tsq and ($2 = '' or coalesce(i.project_key, p.key) = $2)
     and (q.status_filter = '' or i.status = q.status_filter)
     and (q.author_filter = '' or c.author->>'id' = q.author_filter)
     and (q.updated_since is null or coalesce(c.edited_at, c.created_at) >= q.updated_since)
  union all
  select 'ask' as kind, 'keyword', k.issue_key, case when k.issue_key is null then coalesce(k.artifact_id, k.block_artifact_id) else null::uuid end,
         coalesce(k.artifact_id, k.block_artifact_id, (case when pg_input_is_valid(k.anchor->>'artifact_id', 'uuid') then (k.anchor->>'artifact_id')::uuid end)), k.id::text, case when exists (select 1 from document_blocks d where d.artifact_id = k.block_artifact_id and d.block_id = k.block_id) then k.block_id end,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name, coalesce(i.updated_at, k.created_at),
         false, ((select sum(w.idf) from term_weights w where k.search @@ w.tq) + 0.001 * ts_rank_cd(k.search, q.tsq, 32))
    from asks k
    left join issues i on i.key = k.issue_key
    left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
    left join projects p on p.key = a.project_key, q
   where k.search @@ q.tsq and ($2 = '' or coalesce(i.project_key, p.key) = $2)
     and (q.status_filter = '' or i.status = q.status_filter)
     and (q.author_filter = '' or k.author->>'id' = q.author_filter)
     and (q.updated_since is null or coalesce(k.edited_at, k.created_at) >= q.updated_since)
  union all
  select 'message' as kind, 'keyword', m.issue_key, null::uuid, null::uuid, m.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, null::text, null::text, null::text, i.updated_at,
         false, ((select sum(w.idf) from term_weights w where m.search @@ w.tq) + 0.001 * ts_rank_cd(m.search, q.tsq, 32))
    from messages m join issues i on i.key = m.issue_key, q
   where m.search @@ q.tsq and ($2 = '' or i.project_key = $2)
     and (q.status_filter = '' or i.status = q.status_filter)
     and (q.author_filter = '' or m.author->>'id' = q.author_filter)
     and (q.updated_since is null or coalesce(m.edited_at, m.created_at) >= q.updated_since)`

const mainAt4975RelatedMeaningArmsScoped = `meaning_issue_candidates as (
  select i.key as issue_key, i.key as id, i.title as issue_title, i.status as issue_status, i.updated_at,
         1 - (e.embedding <=> $9::vector) as r
    from embeddings e
    join issues i on i.key = e.id, q
   where e.kind = 'issue' and e.embedding is not null and e.model = $11 and e.project_key = $2
     and /* visibility predicate: issue */` + mainAt4975VisibilityHead + `
	end = jsonb_build_object('kind', ($14::jsonb)->>'kind', 'id', case when ($14::jsonb)->>'kind' = 'person' then user_threads_login(($14::jsonb)->>'id') else ($14::jsonb)->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = 'issue' and visible_node.id = i.key), true)
     and (q.status_filter = '' or i.status = q.status_filter)
     and (q.author_filter = '' or i.created_by->>'id' = q.author_filter)
     and (q.updated_since is null or i.updated_at >= q.updated_since)
   order by e.embedding <=> $9::vector
   limit $7
),
meaning_issue as (
  select 'issue' as kind, 'meaning' as list, issue_key, null::uuid as owner_artifact_id, null::uuid as artifact_id, id, null::text as block_id,
         null::text as window_id, null::text[] as covers,
         issue_title, issue_status, null::text as owner_project, null::text as owner_slug, null::text as owner_name, updated_at,
         false as own, r
    from meaning_issue_candidates where r >= $10
),
meaning_document_candidates as (
  select a.issue_key, a.id, e.id as window_id, e.covers, i.title as issue_title, i.status as issue_status, p.key as owner_project, a.slug as owner_slug, a.name as owner_name,
         coalesce(i.updated_at, v.created_at) as updated_at,
         1 - (e.embedding <=> $9::vector) as r
    from embeddings e
    join artifacts a on a.id = (case when split_part(e.id, '#', 1) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (split_part(e.id, '#', 1))::uuid end)
    left join issues i on i.key = a.issue_key
    join projects p on p.key = a.project_key
    join lateral (select created_at from artifact_versions v where v.artifact_id = a.id order by v.number desc limit 1) v on true, q
   where e.kind = 'document_block' and a.kind = 'doc' and e.embedding is not null and e.model = $11 and e.project_key = $2
     and /* visibility predicate: artifact */` + mainAt4975VisibilityHead + `
	end = jsonb_build_object('kind', ($14::jsonb)->>'kind', 'id', case when ($14::jsonb)->>'kind' = 'person' then user_threads_login(($14::jsonb)->>'id') else ($14::jsonb)->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = 'artifact' and visible_node.id = a.ref_key), true)
     and (q.status_filter = '' or i.status = q.status_filter)
     and (q.author_filter = '' or a.created_by->>'id' = q.author_filter)
     and (q.updated_since is null or v.created_at >= q.updated_since)
   order by e.embedding <=> $9::vector
   limit 1000
),
meaning_document as (
  select distinct on (meaning_document_candidates.id) 'document' as kind, 'meaning' as list, issue_key, case when issue_key is null then id else null::uuid end, id, id::text, null::text,
         window_id, covers,
         issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at,
         false, r
    from meaning_document_candidates where r >= $10
   order by meaning_document_candidates.id, r desc, window_id
),
meaning_comment_candidates as (
  select e.id as window_id, e.covers, (case when split_part(split_part(e.id, '#', 1), '/', 2) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (split_part(split_part(e.id, '#', 1), '/', 2))::uuid end) as comment_id,
         1 - (e.embedding <=> $9::vector) as r
    from embeddings e
   where e.kind = 'comment_block' and e.embedding is not null and e.model = $11 and e.project_key = $2
     and /* visibility predicate: comment */` + mainAt4975VisibilityHead + `
	end = jsonb_build_object('kind', ($14::jsonb)->>'kind', 'id', case when ($14::jsonb)->>'kind' = 'person' then user_threads_login(($14::jsonb)->>'id') else ($14::jsonb)->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = 'comment' and visible_node.id = (case when split_part(split_part(e.id, '#', 1), '/', 2) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (split_part(split_part(e.id, '#', 1), '/', 2))::uuid end)::text), true)
   order by e.embedding <=> $9::vector
   limit 1000
),
meaning_comment as (
  select distinct on (c.id) 'comment' as kind, 'meaning' as list, c.issue_key, c.artifact_id, coalesce(c.artifact_id, (c.anchor->>'artifact_id')::uuid), c.id::text, null::text,
         meaning_comment_candidates.window_id, meaning_comment_candidates.covers,
         i.title, i.status, p.key, a.slug, a.name,
         coalesce(i.updated_at, c.created_at),
         false, meaning_comment_candidates.r
    from meaning_comment_candidates
    join comments c on c.id = meaning_comment_candidates.comment_id
    left join issues i on i.key = c.issue_key
    left join artifacts a on a.id = c.artifact_id
    left join projects p on p.key = a.project_key, q
   where meaning_comment_candidates.r >= $10
     and (q.status_filter = '' or i.status = q.status_filter)
     and (q.author_filter = '' or c.author->>'id' = q.author_filter)
     and (q.updated_since is null or coalesce(c.edited_at, c.created_at) >= q.updated_since)
   order by c.id, meaning_comment_candidates.r desc, meaning_comment_candidates.window_id
),
meaning_ask_candidates as (
  select k.issue_key, k.artifact_id, k.block_artifact_id, k.anchor, k.id, case when exists (select 1 from document_blocks d where d.artifact_id = k.block_artifact_id and d.block_id = k.block_id) then k.block_id end as block_id, e.id as window_id, e.covers,
         i.title as issue_title, i.status as issue_status,
         p.key as owner_project, a.slug as owner_slug, a.name as owner_name, coalesce(i.updated_at, k.created_at) as updated_at,
         1 - (e.embedding <=> $9::vector) as r
    from embeddings e
    join asks k on k.id = (case when split_part(split_part(e.id, '#', 1), '/', 2) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (split_part(split_part(e.id, '#', 1), '/', 2))::uuid end)
    left join issues i on i.key = k.issue_key
    left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
    left join projects p on p.key = a.project_key, q
   where e.kind = 'ask_part' and e.embedding is not null and e.model = $11 and e.project_key = $2
     and /* visibility predicate: ask */` + mainAt4975VisibilityHead + `
	end = jsonb_build_object('kind', ($14::jsonb)->>'kind', 'id', case when ($14::jsonb)->>'kind' = 'person' then user_threads_login(($14::jsonb)->>'id') else ($14::jsonb)->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = 'ask' and visible_node.id = k.id::text), true)
     and (q.status_filter = '' or i.status = q.status_filter)
     and (q.author_filter = '' or k.author->>'id' = q.author_filter)
     and (q.updated_since is null or coalesce(k.edited_at, k.created_at) >= q.updated_since)
   order by e.embedding <=> $9::vector
   limit 1000
),
meaning_ask as (
  select distinct on (meaning_ask_candidates.id) 'ask' as kind, 'meaning' as list, issue_key, case when issue_key is null then coalesce(artifact_id, block_artifact_id) else null::uuid end,
         coalesce(artifact_id, block_artifact_id, (case when pg_input_is_valid(anchor->>'artifact_id', 'uuid') then (anchor->>'artifact_id')::uuid end)), id::text, block_id,
         window_id, covers,
         issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at,
         false, r
    from meaning_ask_candidates where r >= $10
   order by meaning_ask_candidates.id, r desc, window_id
),
meaning_message_candidates as (
  select m.issue_key, m.id, e.id as window_id, e.covers, i.title as issue_title, i.status as issue_status, i.updated_at,
         1 - (e.embedding <=> $9::vector) as r
    from embeddings e
    join messages m on m.id = (case when split_part(split_part(e.id, '#', 1), '/', 2) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (split_part(split_part(e.id, '#', 1), '/', 2))::uuid end)
    join issues i on i.key = m.issue_key, q
   where e.kind = 'message_block' and e.embedding is not null and e.model = $11 and e.project_key = $2
     and /* visibility predicate: message */` + mainAt4975VisibilityHead + `
	end = jsonb_build_object('kind', ($14::jsonb)->>'kind', 'id', case when ($14::jsonb)->>'kind' = 'person' then user_threads_login(($14::jsonb)->>'id') else ($14::jsonb)->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = 'message' and visible_node.id = m.id::text), true)
     and (q.status_filter = '' or i.status = q.status_filter)
     and (q.author_filter = '' or m.author->>'id' = q.author_filter)
     and (q.updated_since is null or coalesce(m.edited_at, m.created_at) >= q.updated_since)
   order by e.embedding <=> $9::vector
   limit 1000
),
meaning_message as (
  select distinct on (meaning_message_candidates.id) 'message' as kind, 'meaning' as list, issue_key, null::uuid, null::uuid, id::text, null::text,
         window_id, covers,
         issue_title, issue_status, null::text, null::text, null::text, updated_at,
         false, r
    from meaning_message_candidates where r >= $10
   order by meaning_message_candidates.id, r desc, window_id
),
`

const mainAt4975RelatedMeaningTail = `kinds as (select * from (` + mainAt4975RelatedKeywordLegs + `
  union all select * from meaning_issue
  union all select * from meaning_document
  union all select * from meaning_comment
  union all select * from meaning_ask
  union all select * from meaning_message
) arms where /* visibility predicate: every kind */` + mainAt4975VisibilityHead + `
	end = jsonb_build_object('kind', ($14::jsonb)->>'kind', 'id', case when ($14::jsonb)->>'kind' = 'person' then user_threads_login(($14::jsonb)->>'id') else ($14::jsonb)->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = case arms.kind when 'document' then 'artifact' else arms.kind end and visible_node.id = case case arms.kind when 'document' then 'artifact' else arms.kind end when 'artifact' then (select store_artifact.ref_key from artifacts store_artifact where store_artifact.id::text = arms.id::text) else arms.id::text end), true)
),
ranked as (
  select *, row_number() over (partition by kind, list order by own desc, r desc, updated_at desc, id) as pos
    from kinds
),
legs as (
  select * from ranked where pos <= $7
),
fused as (
  select kind, id, bool_or(own) as own_lead, sum(1.0 / ($8 + pos)) as score
    from legs group by kind, id
),
legs_unique as (
  select distinct on (kind, id) kind, issue_key, owner_artifact_id, artifact_id, id, block_id, covers,
         issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at
    from legs
   order by kind, id, (window_id is null), r desc
),
totals as (
  select (select count(*) from (select distinct kind, id from kinds) u) as total,
         (select count(*) from fused) as reachable
),
page as (
  select l.*, f.score, f.own_lead
    from legs_unique l join fused f using (kind, id)
   order by f.score desc, case when f.own_lead then l.id end, l.updated_at desc, l.id
   limit $3 offset $6
)
select t.total, t.reachable, r.kind, case when r.owner_artifact_id is null then 'issue' else 'document' end,
       r.issue_key, r.issue_title, r.issue_status,
       r.owner_project, r.owner_slug, r.owner_artifact_id::text, r.owner_name,
       ar.slug, ar.name, coalesce(ar.is_primary, false), r.id, r.block_id, hit.block_id, r.score::float8,
       ` + mainHeadlineColumns + `
  from totals t cross join q
  left join (page r left join artifacts ar on ar.id = r.artifact_id) on true
  -- Mirrors the kind arms in kinds above (issue/document/comment/ask/message -> table and text
  -- column); the two must stay in sync. issue reuses r.issue_title, already carried from the
  -- same issues row by kinds, rather than re-reading it. ask reads the text its search vector is
  -- built from (asks_search: the question, then ask_search_suffix's option labels and
  -- descriptions, answer text and selected labels), so its snippet shows what the query matched.
  left join lateral (
    select case r.kind
      when 'issue' then r.issue_title
      when 'document' then (select v.markdown from artifact_versions v where v.artifact_id = r.artifact_id order by v.number desc limit 1) -- re-resolves the latest version kinds already found once; accepted, bounded by the page size
      when 'comment' then (select c.body from comments c where c.id = r.id::uuid)
      when 'ask' then (select k.question || ' ' || ask_search_suffix(k.options, k.answer) from asks k where k.id = r.id::uuid)
      when 'message' then (select m.body from messages m where m.id = r.id::uuid)
    end as text
  ) txt on true
  -- The window of the text the headline is cut from: the 4000 characters from 1500 before the
  -- query's first term, or the text's head. It is selected beside the headline as well, so the
  -- scan has the very text ts_headline read and can set the headline back into it
  -- (pmdoc.SearchSnippet).
  left join lateral (
    select search_text(case when q.term <> '' and strpos(lower(txt.text), lower(q.term)) > 0
             then substr(txt.text, greatest(1, strpos(lower(txt.text), lower(q.term)) - 1500), 4000)
             else left(txt.text, 4000) end) as text
  ) src on true
  -- The block of r.covers that matched, if the row carries a window. Each covered block's own
  -- text comes from the table its indexer writes it to: a document's, a comment's and an ask's
  -- block texts are kept per version or revision, the latest being the current text. A message
  -- records no revisions, so it keeps no text table (refs/item_blocks.go's table map) and its
  -- block is ranked on the excerpt its row holds, the block's head as refs.BlockExcerpt cuts it,
  -- which an edit of the message rewrites with the block it changed.
  left join lateral (
    select covered.block_id
      from unnest(r.covers) with ordinality as covered(block_id, ord)
      cross join lateral (
        select case r.kind
          when 'document' then (select x.text from document_block_texts x
                                 where x.artifact_id = r.artifact_id and x.block_id = covered.block_id
                                 order by x.version desc limit 1)
          when 'comment' then (select x.text from comment_block_texts x
                                 where x.comment_id = r.id::uuid and x.block_id = covered.block_id
                                 order by x.revision desc limit 1)
          when 'ask' then (select x.text from ask_block_texts x
                                 where x.ask_id = r.id::uuid and x.block_id = covered.block_id
                                 order by x.revision desc limit 1)
          when 'message' then (select x.excerpt from message_blocks x
                                 where x.message_id = r.id::uuid and x.block_id = covered.block_id)
        end as text
      ) block
     where /* visibility predicate: every kind */` + mainAt4975VisibilityHead + `
	end = jsonb_build_object('kind', ($14::jsonb)->>'kind', 'id', case when ($14::jsonb)->>'kind' = 'person' then user_threads_login(($14::jsonb)->>'id') else ($14::jsonb)->>'id' end), false)
		from graph_nodes visible_node where visible_node.kind = case r.kind when 'document' then 'block' else r.kind || '_block' end and visible_node.id = case r.kind when 'document' then ar.ref_key else r.kind || '/' || r.id end || '#' || covered.block_id), true)
     order by ts_rank_cd(to_tsvector('english', search_text(coalesce(block.text, ''))), q.tsq) desc, covered.ord
     limit 1
  ) hit on true
 order by r.score desc, case when r.own_lead then r.id end, r.updated_at desc, r.id
`

const mainAt4975RelatedMeaningScopedQuery = mainAt4975RelatedMeaningOpener + mainAt4975RelatedMeaningArmsScoped + mainAt4975RelatedMeaningTail

var (
	mainAt4975RelatedMeaningQuery = mainAt4975RelatedMeaningOpener +
		strings.ReplaceAll(mainAt4975SearchMeaningArms, "$18", "$14") + mainAt4975RelatedMeaningTail
	mainAt4975RelatedMeaningExcludingQuery       = mainAt4975RelatedMeaningExcluding(mainAt4975SearchMeaningArms)
	mainAt4975RelatedMeaningScopedExcludingQuery = mainAt4975RelatedMeaningExcluding(mainAt4975SearchMeaningArmsScoped)
)

func mainAt4975RelatedMeaningExcluding(arms string) string {
	tail := strings.ReplaceAll(mainAt4975RelatedMeaningTail, "$14", "$15")
	tail = strings.Replace(tail, ") arms where ", `) arms where not (coalesce(case when owner_artifact_id is null then 'issue:' || issue_key
                     else 'document:' || owner_artifact_id end, '') = any($14::text[])
      or (kind = 'document' and 'document:' || id = any($14::text[]))
      or (kind = 'ask' and 'ask:' || id = any($14::text[]))) and `, 1)
	return mainAt4975RelatedMeaningOpener + strings.ReplaceAll(arms, "$18", "$15") + tail
}

const (
	mainAt8853AsOfVisibilityAuthor = `coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or visible_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ({seen}::jsonb -> 'author')->>'kind', 'id', case when ({seen}::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(({seen}::jsonb -> 'author')->>'id') else ({seen}::jsonb -> 'author')->>'id' end), false)`
	mainAt8853AsOfHiddenAuthor = `coalesce(case
		when coalesce(item_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(item_node.made_by->>'owner') else item_node.made_by->>'owner' end)
		when item_node.made_by->>'kind' = 'user' and coalesce(item_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(item_node.made_by->>'id') else item_node.made_by->>'id' end)
		when coalesce(item_node.made_by->>'id', '') <> ''
		     and (coalesce(item_node.made_by->>'kind', '') <> 'session' or item_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(item_node.made_by->>'kind', ''), 'id', case when coalesce(item_node.made_by->>'kind', '') = 'person' then user_threads_login(item_node.made_by->>'id') else item_node.made_by->>'id' end)
		when coalesce(item_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(item_node.made_by->>'service') else item_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ({seen}::jsonb -> 'author')->>'kind', 'id', case when ({seen}::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(({seen}::jsonb -> 'author')->>'id') else ({seen}::jsonb -> 'author')->>'id' end), false)`
	mainAt8853AsOfOpenerKeyword = `
with q as (select websearch_to_tsquery('english', $1) as tsq,
         $4::text as term, $9::text[] as own_keys,
         $10::text as status_filter, $11::text as author_filter, $12::timestamptz as updated_since,
         $14::jsonb as viewer),
`
	mainAt8853AsOfOpenerMeaning = `
with q as not materialized (select websearch_to_tsquery('english', $1) as tsq,
         $4::text as term, $12::text[] as own_keys,
         $13::text as status_filter, $14::text as author_filter, $15::timestamptz as updated_since,
         $17::jsonb as viewer),
`
	mainAt8853AsOfTextVersions = `text_versions as not materialized (select v.kind, v.id, v.issue_key, v.project_key, v.event_id, v.event_seq, v.started_at, v.body,
        v.spec_artifact_id, v.spec_version,
        case when v.kind = 'issue'
                  and (select s.spec_vector from public.search_text_versions_spec s
                        where s.id = v.id and s.event_seq = v.event_seq
                          and s.fill_token = (select f.token from public.search_text_versions_fill f where f.id = 1)) = 'version'
             then coalesce(ts_filter(v.search, '{a}') || setweight((select a.search from public.artifact_versions a
                                            where a.artifact_id = v.spec_artifact_id and a.number = v.spec_version), 'C'), v.search)
             else v.search
        end as search,
        case v.kind
          when 'comment' then (select c.deleted_at from public.comments c
                                where c.id = case when pg_input_is_valid(v.id, 'uuid') then v.id::uuid end)
          when 'message' then (select m.deleted_at from public.messages m
                                where m.id = case when pg_input_is_valid(v.id, 'uuid') then v.id::uuid end)
        end as deleted_at,
        v.search as match_search
   from public.search_text_versions v
  where v.started_at <= '{cut}'::timestamptz
    and not exists (select from public.search_text_versions l
                     where l.kind = v.kind and l.id = v.id and l.event_seq > v.event_seq
                       and l.started_at <= '{cut}'::timestamptz)),
`
	mainAt8853AsOfTextMatchedRanksFirst = `text_matched as materialized (
  select v.kind, v.id, v.project_key, ts_rank_cd(v.search, q.tsq, 32) as r
    from (select v.kind, v.id, v.project_key, v.search from text_versions v, q
           where (select querytree(q.tsq) from q) <> 'T' and v.match_search @@ regexp_replace(querytree(q.tsq), '<[0-9]*-?>', '&', 'g')::tsquery{kinds}
          offset 0) v, q
   where v.search @@ q.tsq
  union all
  select v.kind, v.id, v.project_key, ts_rank_cd(v.search, q.tsq, 32) as r
    from (select v.kind, v.id, v.project_key, v.search from text_versions v, q
           where (select querytree(q.tsq) from q) = 'T'{kinds}
          offset 0) v, q
   where v.search @@ q.tsq
),
`
	mainAt8853AsOfTextMatchedReadWhole = `text_matched as materialized (
  select v.kind, v.id, ts_rank_cd(v.search, q.tsq, 32) as r
    from (select v.kind, v.id, v.search from text_versions v, q
           where (select querytree(q.tsq) from q) <> 'T' and v.match_search @@ regexp_replace(querytree(q.tsq), '<[0-9]*-?>', '&', 'g')::tsquery{kinds}
          offset 0) v, q
   where v.search @@ q.tsq
  union all
  select v.kind, v.id, ts_rank_cd(v.search, q.tsq, 32) as r
    from (select v.kind, v.id, v.search from text_versions v, q
           where (select querytree(q.tsq) from q) = 'T'{kinds}
          offset 0) v, q
   where v.search @@ q.tsq
),
`
	mainAt8853AsOfPostsRanksFirst = `text_standing as materialized (
  select v.kind, v.id, v.r
    from text_matched v
   where v.kind = 'comment' and ($2 = '' or v.project_key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (v.project_key)), false), false) is not null)
     and (case when v.id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (v.id)::uuid end) is not null
     and not exists (select from public.comments d where d.id = (case when v.id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (v.id)::uuid end) and d.deleted_at is not null)
  union all
  select v.kind, v.id, v.r
    from text_matched v
   where v.kind = 'ask' and ($2 = '' or v.project_key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (v.project_key)), false), false) is not null)
     and (case when v.id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (v.id)::uuid end) is not null
  union all
  select v.kind, v.id, v.r
    from text_matched v
   where v.kind = 'message' and ($2 = '' or v.project_key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (v.project_key)), false), false) is not null)
     and (case when v.id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (v.id)::uuid end) is not null
     and not exists (select from public.messages d where d.id = (case when v.id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (v.id)::uuid end) and d.deleted_at is not null)
),
text_bounds as materialized (
  select 'comment' as kind, (
           select min(top.r) from (
             select s.r from (select w.id, w.r from text_standing w where w.kind = 'comment' order by w.r desc offset 0) s
              where /* visibility predicate: comment */(coalesce((select visible_node.visibility <> 'author' or ` + mainAt8853AsOfVisibilityAuthor + `
		from graph_nodes visible_node where visible_node.kind = 'comment' and visible_node.id = s.id), true) and true)
              order by s.r desc limit $7) top) as r
  union all
  select 'ask' as kind, (
           select min(top.r) from (
             select s.r from (select w.id, w.r from text_standing w where w.kind = 'ask' order by w.r desc offset 0) s
              where /* visibility predicate: ask */(coalesce((select visible_node.visibility <> 'author' or ` + mainAt8853AsOfVisibilityAuthor + `
		from graph_nodes visible_node where visible_node.kind = 'ask' and visible_node.id = s.id), true) and true)
              order by s.r desc limit $7) top) as r
  union all
  select 'message' as kind, (
           select min(top.r) from (
             select s.r from (select w.id, w.r from text_standing w where w.kind = 'message' order by w.r desc offset 0) s
              where /* visibility predicate: message */(coalesce((select visible_node.visibility <> 'author' or ` + mainAt8853AsOfVisibilityAuthor + `
		from graph_nodes visible_node where visible_node.kind = 'message' and visible_node.id = s.id), true) and true)
              order by s.r desc limit $7) top) as r
),
text_candidates as materialized (
  select w.kind, w.id::uuid as id, w.r
    from text_standing w join text_bounds b on b.kind = w.kind and w.r >= b.r
),
text_posts as materialized (
  select w.kind, c.id, c.issue_key, c.artifact_id, c.created_at, w.r
    from text_candidates w
    join public.comments c on c.id = w.id
   where w.kind = 'comment'
  union all
  select w.kind, k.id, k.issue_key, k.artifact_id, k.created_at, w.r
    from text_candidates w
    join public.asks k on k.id = w.id
   where w.kind = 'ask'
  union all
  select w.kind, m.id, m.issue_key, null::uuid, m.created_at, w.r
    from text_candidates w
    join public.messages m on m.id = w.id
   where w.kind = 'message'
),
`
	mainAt8853AsOfPostsReadWhole = `text_posts as materialized (
  select 'comment' as kind, c.id, c.issue_key, c.artifact_id, c.author, c.created_at, v.r
    from text_matched v join public.comments c on c.id = (case when v.id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (v.id)::uuid end)
   where v.kind = 'comment' and c.deleted_at is null
  union all
  select 'ask', k.id, k.issue_key, k.artifact_id, k.author, k.created_at, v.r
    from text_matched v join public.asks k on k.id = (case when v.id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (v.id)::uuid end)
   where v.kind = 'ask'
  union all
  select 'message', m.id, m.issue_key, null::uuid, m.author, m.created_at, v.r
    from text_matched v join public.messages m on m.id = (case when v.id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (v.id)::uuid end)
   where v.kind = 'message' and m.deleted_at is null
),
`
	mainAt8853AsOfTextIssues = `text_issues as materialized (
  select i.key, i.project_key, i.title, i.status, i.updated_at
    from issues i
   where i.key in (select p.issue_key from text_posts p)
),
`
	mainAt8853AsOfKeywordIssue = `
  select 'issue' as kind, 'keyword' as list, i.key as issue_key, null::uuid as owner_artifact_id, null::uuid as artifact_id, i.key as id, null::text as block_id,
         null::text as window_id, null::text[] as covers,
         i.title as issue_title, i.status as issue_status,
         null::text as owner_project, null::text as owner_slug, null::text as owner_name, i.updated_at,
         false as own, v.r as r
    from text_matched v join issues i on i.key = v.id, q
   where v.kind = 'issue' and not (i.key = any(q.own_keys)) and ($2 = '' or i.project_key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (i.project_key)), false), false) is not null)
     and (q.status_filter = '' or i.status = q.status_filter)
     and (q.author_filter = '' or i.created_by->>'id' = q.author_filter)
     and (q.updated_since is null or i.updated_at >= q.updated_since)
  union all
  select 'issue', 'keyword', i.key, null::uuid, null::uuid, i.key, null::text,
         null::text, null::text[],
         i.title, i.status, null::text, null::text, null::text, i.updated_at,
         true, ts_rank_cd(v.search, q.tsq, 32)
    from q, unnest(q.own_keys) as named(key), issues i, text_versions v
   where i.key = named.key and v.kind = 'issue' and v.id = i.key and ($2 = '' or i.project_key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (i.project_key)), false), false) is not null)
     and (q.status_filter = '' or i.status = q.status_filter)
     and (q.author_filter = '' or i.created_by->>'id' = q.author_filter)
     and (q.updated_since is null or i.updated_at >= q.updated_since)`
	mainAt8853AsOfKeywordDocument = `
  select 'document' as kind, 'keyword', a.issue_key, case when a.issue_key is null then a.id else null::uuid end, a.id, a.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name,
         coalesce(i.updated_at, v.created_at),
         false, ts_rank_cd(v.search, q.tsq, 32)
    from document_search v
    join artifacts a on a.id = v.artifact_id
    left join issues i on i.key = a.issue_key
    join projects p on p.key = a.project_key, q
   where a.kind = 'doc' and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
     and v.search @@ q.tsq and ($2 = '' or p.key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (p.key)), false), false) is not null) and v.created_at <= '{cut}'::timestamptz
     and (q.status_filter = '' or i.status = q.status_filter)
     and (q.author_filter = '' or a.created_by->>'id' = q.author_filter)
     and (q.updated_since is null or v.created_at >= q.updated_since)
  union all
  select 'document' as kind, 'keyword', a.issue_key, case when a.issue_key is null then a.id else null::uuid end, a.id, a.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name,
         coalesce(i.updated_at, v.created_at),
         false, ts_rank_cd(v.search, q.tsq, 32)
    from document_search d
    join artifacts a on a.id = d.artifact_id
    cross join lateral (select n.number, n.created_at, n.search from artifact_versions n
                         where n.artifact_id = a.id and n.markdown is not null
                         order by n.number desc limit 1) v
    left join issues i on i.key = a.issue_key
    join projects p on p.key = a.project_key, q
   where a.kind = 'doc' and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null)
     and d.created_at > '{cut}'::timestamptz and v.search @@ q.tsq and ($2 = '' or p.key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (p.key)), false), false) is not null)
     and (q.status_filter = '' or i.status = q.status_filter)
     and (q.author_filter = '' or a.created_by->>'id' = q.author_filter)
     and (q.updated_since is null or v.created_at >= q.updated_since)`
	mainAt8853AsOfKeywordCommentRanksFirst = `
  select 'comment' as kind, 'keyword', c.issue_key, c.artifact_id, null::uuid, c.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name,
         coalesce(i.updated_at, c.created_at),
         false, c.r
    from text_posts c
    left join text_issues i on i.key = c.issue_key
    left join artifacts a on a.id = c.artifact_id
    left join projects p on p.key = a.project_key where c.kind = 'comment'`
	mainAt8853AsOfKeywordAskRanksFirst = `
  select 'ask' as kind, 'keyword', k.issue_key, null::uuid, null::uuid, k.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, null::text, null::text, null::text, coalesce(i.updated_at, k.created_at),
         false, k.r
    from text_posts k
    left join text_issues i on i.key = k.issue_key where k.kind = 'ask'`
	mainAt8853AsOfKeywordMessageRanksFirst = `
  select 'message' as kind, 'keyword', m.issue_key, null::uuid, null::uuid, m.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, null::text, null::text, null::text, i.updated_at,
         false, m.r
    from text_posts m join text_issues i on i.key = m.issue_key where m.kind = 'message'`
	mainAt8853AsOfKeywordCommentReadWhole = `
  select 'comment' as kind, 'keyword', c.issue_key, c.artifact_id, null::uuid, c.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name,
         coalesce(i.updated_at, c.created_at),
         false, c.r
    from text_posts c
    left join text_issues i on i.key = c.issue_key
    left join artifacts a on a.id = c.artifact_id
    left join projects p on p.key = a.project_key, q
   where c.kind = 'comment' and ($2 = '' or coalesce(i.project_key, p.key) = $2) and /* access test */ (nullif(/* project access: OwnedRowClause */ coalesce((case when (coalesce(i.project_key, p.key)) is not null then /* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (coalesce(i.project_key, p.key))), false)
		else /* project access: PartyClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false)
		or ((('person:' || ((select q.viewer from q)::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or ('session:' || ((select q.viewer from q)::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or (coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and (not coalesce(((select q.viewer from q)::jsonb->>'private')::boolean, false) or coalesce(cardinality((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), 0) > 0))
				or (not coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and coalesce(cardinality((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), 0) > 0 and not exists (
					select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
					where party not like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
				where party like 'session:%' and not (/* project access: SessionClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or (substr(party, 9)) = (select q.viewer from q)::jsonb->>'session'
		or (coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and not coalesce(((select q.viewer from q)::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), (select q.viewer from q)::jsonb,
			case when coalesce(((select q.viewer from q)::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false) and /* project access: SessionContentClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or (substr(party, 9)) = (select q.viewer from q)::jsonb->>'session'
		or (coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and not coalesce(((select q.viewer from q)::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), (select q.viewer from q)::jsonb)), false))
				offset 0))), false) end), false), false) is not null)
     and (q.status_filter = '' or i.status = q.status_filter)
     and (q.author_filter = '' or c.author->>'id' = q.author_filter)
     and (case when q.updated_since is null or c.created_at >= q.updated_since then true
               else coalesce((select x.edited_at from comments x where x.id = c.id), c.created_at) >= q.updated_since end)`
	mainAt8853AsOfKeywordAskReadWhole = `
  select 'ask' as kind, 'keyword', k.issue_key, null::uuid, null::uuid, k.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, null::text, null::text, null::text, coalesce(i.updated_at, k.created_at),
         false, k.r
    from text_posts k
    left join text_issues i on i.key = k.issue_key, q
   where k.kind = 'ask' and ($2 = '' or coalesce(i.project_key, (
           select p.key from artifacts a join projects p on p.key = a.project_key
            where a.id = coalesce(k.artifact_id, (select b.block_artifact_id from asks b where b.id = k.id)))) = $2) and /* access test */ (nullif((case when (k.issue_key is not null or (
           select p.key from artifacts a join projects p on p.key = a.project_key
            where a.id = coalesce(k.artifact_id, (select b.block_artifact_id from asks b where b.id = k.id))) is not null) then /* access test */ (nullif((case when (select /* project access: EveryProjectClause */ coalesce(not exists (select from public.projects every_project where not /* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (every_project.key)), false)), false)) then true else /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (coalesce(i.project_key, (
           select p.key from artifacts a join projects p on p.key = a.project_key
            where a.id = coalesce(k.artifact_id, (select b.block_artifact_id from asks b where b.id = k.id)))))), false), false) is not null) end), false) is not null) else /* project access: OwnedRowClause */ coalesce((case when (null::text) is not null then /* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (null::text)), false)
		else /* project access: PartyClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false)
		or ((('person:' || ((select q.viewer from q)::jsonb->>'person')) = any((case when ((
           select a.session_id from artifacts a
            where a.id = coalesce(k.artifact_id, (select b.block_artifact_id from asks b where b.id = k.id)))) is not null then array['session:' || ((
           select a.session_id from artifacts a
            where a.id = coalesce(k.artifact_id, (select b.block_artifact_id from asks b where b.id = k.id))))] end)::text[])
				or ('session:' || ((select q.viewer from q)::jsonb->>'session')) = any((case when ((
           select a.session_id from artifacts a
            where a.id = coalesce(k.artifact_id, (select b.block_artifact_id from asks b where b.id = k.id)))) is not null then array['session:' || ((
           select a.session_id from artifacts a
            where a.id = coalesce(k.artifact_id, (select b.block_artifact_id from asks b where b.id = k.id))))] end)::text[])
				or (coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and (not coalesce(((select q.viewer from q)::jsonb->>'private')::boolean, false) or coalesce(cardinality((case when ((
           select a.session_id from artifacts a
            where a.id = coalesce(k.artifact_id, (select b.block_artifact_id from asks b where b.id = k.id)))) is not null then array['session:' || ((
           select a.session_id from artifacts a
            where a.id = coalesce(k.artifact_id, (select b.block_artifact_id from asks b where b.id = k.id))))] end)::text[]), 0) > 0))
				or (not coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and coalesce(cardinality((case when ((
           select a.session_id from artifacts a
            where a.id = coalesce(k.artifact_id, (select b.block_artifact_id from asks b where b.id = k.id)))) is not null then array['session:' || ((
           select a.session_id from artifacts a
            where a.id = coalesce(k.artifact_id, (select b.block_artifact_id from asks b where b.id = k.id))))] end)::text[]), 0) > 0 and not exists (
					select 1 from unnest((case when ((
           select a.session_id from artifacts a
            where a.id = coalesce(k.artifact_id, (select b.block_artifact_id from asks b where b.id = k.id)))) is not null then array['session:' || ((
           select a.session_id from artifacts a
            where a.id = coalesce(k.artifact_id, (select b.block_artifact_id from asks b where b.id = k.id))))] end)::text[]) party
					where party not like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest((case when ((
           select a.session_id from artifacts a
            where a.id = coalesce(k.artifact_id, (select b.block_artifact_id from asks b where b.id = k.id)))) is not null then array['session:' || ((
           select a.session_id from artifacts a
            where a.id = coalesce(k.artifact_id, (select b.block_artifact_id from asks b where b.id = k.id))))] end)::text[]) party
				where party like 'session:%' and not (/* project access: SessionClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or (substr(party, 9)) = (select q.viewer from q)::jsonb->>'session'
		or (coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and not coalesce(((select q.viewer from q)::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), (select q.viewer from q)::jsonb,
			case when coalesce(((select q.viewer from q)::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false) and /* project access: SessionContentClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or (substr(party, 9)) = (select q.viewer from q)::jsonb->>'session'
		or (coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and not coalesce(((select q.viewer from q)::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), (select q.viewer from q)::jsonb)), false))
				offset 0))), false) end), false) end), false) is not null)
     and (q.status_filter = '' or i.status = q.status_filter)
     and (q.author_filter = '' or k.author->>'id' = q.author_filter)
     and (case when q.updated_since is null or k.created_at >= q.updated_since then true
               else coalesce((select x.edited_at from asks x where x.id = k.id), k.created_at) >= q.updated_since end)`
	mainAt8853AsOfKeywordMessageReadWhole = `
  select 'message' as kind, 'keyword', m.issue_key, null::uuid, null::uuid, m.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, null::text, null::text, null::text, i.updated_at,
         false, m.r
    from text_posts m join text_issues i on i.key = m.issue_key, q
   where m.kind = 'message' and ($2 = '' or i.project_key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (i.project_key)), false), false) is not null)
     and (q.status_filter = '' or i.status = q.status_filter)
     and (q.author_filter = '' or m.author->>'id' = q.author_filter)
     and (case when q.updated_since is null or m.created_at >= q.updated_since then true
               else coalesce((select x.edited_at from messages x where x.id = m.id), m.created_at) >= q.updated_since end)`
	mainAt8853AsOfBoundedTail = `  select w.kind, 'keyword', null::text, null::uuid, null::uuid, w.id, null::text,
         null::text, null::text[],
         null::text, null::text, null::text, null::text, null::text, null::timestamptz,
         false, w.r
    from text_standing w join text_bounds b on b.kind = w.kind
   where w.r < b.r`
	mainAt8853AsOfMeaningProjects = `meaning_projects as materialized (select p.key from projects p),
`
	mainAt8853AsOfKeywordColumns = `
) keyword_arms(kind, list, issue_key, owner_artifact_id, artifact_id, id, block_id, window_id, covers,
                issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at, own, r)`
	mainAt8853AsOfMeaningIssue = `meaning_issue_candidates as (
  select w.item as issue_key, w.item as id, w.kept->>'title' as issue_title, w.kept->>'status' as issue_status,
         (w.kept->>'updated_at')::timestamptz as updated_at, w.distance
    from (
      select tested.window_id, tested.covers, tested.item, tested.distance, tested.kept
        from (
          select e.id as window_id, e.covers, e.id as item, e.distance,
                 case when e.id not in (
                   select item_node.id from graph_nodes item_node
                    where item_node.kind = 'issue' and /* visibility predicate: issue */item_node.visibility <> 'project'
                      and not /* visibility predicate: issue */((item_node.visibility <> 'author' or ` + mainAt8853AsOfHiddenAuthor + `) and true)) then (select jsonb_build_object('title', i.title, 'status', i.status, 'updated_at', i.updated_at)
                from (
                  with issue_row as materialized (
                    select i.key, i.title, i.status, i.updated_at, present_issue.title as present_title
                      from public.issues present_issue
                cross join lateral (select (present_issue.updated_at <= '{cut}'::timestamptz) as unchanged offset 0) i_unchanged
                cross join lateral (
                  select present_issue.key, present_issue.project_key, present_issue.title, present_issue.status, present_issue.created_by, present_issue.updated_at where i_unchanged.unchanged
                  union all
                  select x.key, x.project_key, x.title, x.status, x.created_by, x.updated_at from issues x where x.key = present_issue.key and not i_unchanged.unchanged
                ) i, q
                     where present_issue.key = e.id and ($2 = '' or i.project_key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (i.project_key)), false), false) is not null)
     and (q.status_filter = '' or i.status = q.status_filter)
     and (q.author_filter = '' or i.created_by->>'id' = q.author_filter)
     and (q.updated_since is null or i.updated_at >= q.updated_since)
                  )
                  select * from issue_row
                ) i
                join lateral (
                  select n.body, n.spec_artifact_id, n.spec_version from public.search_text_versions n
                   where n.kind = 'issue' and n.id = i.key and n.started_at <= '{cut}'::timestamptz
                   order by n.event_seq desc limit 1
                ) v on v.body = i.present_title
                left join public.artifacts present_spec on present_spec.issue_key = i.key and present_spec.is_primary
               where v.spec_artifact_id is not distinct from present_spec.id
                 and v.spec_version is not distinct from (select max(n.number) from public.artifact_versions n where n.artifact_id = present_spec.id)
                   limit 1) end as kept
            from (
              select x.id, x.covers, x.embedding <=> $9::vector as distance
                from embeddings x
               where x.kind = 'issue' and x.embedding is not null and x.model = $11 and x.embedded_at <= '{cut}'::timestamptz{walk}
               order by x.embedding <=> $9::vector
              offset 0
            ) e
          offset 0
        ) tested
       where tested.kept is not null
       limit $7
    ) w
),
meaning_issue as (
  select 'issue' as kind, 'meaning' as list, issue_key, null::uuid as owner_artifact_id, null::uuid as artifact_id, id, null::text as block_id,
         null::text as window_id, null::text[] as covers,
         issue_title, issue_status, null::text as owner_project, null::text as owner_slug, null::text as owner_name, updated_at,
         false as own, 1 - distance as r
    from meaning_issue_candidates where 1 - distance >= $10
),
`
	mainAt8853AsOfMeaningDocument = `meaning_document_candidates as (
  with meaning_document_walk as materialized (
    select w.window_id, w.covers, w.item, w.distance, w.kept
      from (
      select tested.window_id, tested.covers, tested.item, tested.distance, tested.kept
        from (
          select e.id as window_id, e.covers, (case when split_part(e.id, '#', 1) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (split_part(e.id, '#', 1))::uuid end) as item, e.distance,
                 case when (case when split_part(e.id, '#', 1) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (split_part(e.id, '#', 1))::uuid end) not in (
                   select hidden_document.id from public.artifacts hidden_document
                     join graph_nodes item_node on item_node.id = hidden_document.ref_key
                    where item_node.kind = 'artifact' and /* visibility predicate: artifact */item_node.visibility <> 'project'
                      and not /* visibility predicate: artifact */((item_node.visibility <> 'author' or ` + mainAt8853AsOfHiddenAuthor + `) and true)) then (select jsonb_build_object('issue_key', a.issue_key, 'owner_project', a.owner_project, 'owner_slug', a.slug, 'owner_name', a.name,
                   'created_at', v.created_at)
                from (
                  with document_row as materialized (
                    select a.id, a.issue_key, a.slug, a.name, p.key as owner_project
                      from artifacts a
                      left join artifact_deletions ad on ad.artifact_id = a.id
                      join meaning_projects p on p.key = a.project_key, q
                     where a.id = (case when split_part(e.id, '#', 1) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (split_part(e.id, '#', 1))::uuid end) and a.kind = 'doc' and ad.deleted_at is null
                       and a.ref_key not in (
                   select item_node.id from graph_nodes item_node
                    where item_node.kind = 'artifact' and /* visibility predicate: artifact */item_node.visibility <> 'project'
                      and not /* visibility predicate: artifact */((item_node.visibility <> 'author' or ` + mainAt8853AsOfHiddenAuthor + `) and true)) and ($2 = '' or p.key = $2) and /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (p.key)), false), false) is not null)
     and (q.status_filter = '' or (select (case when (present_issue.updated_at <= '{cut}'::timestamptz) then present_issue.status
                   else (select x.status from issues x where x.key = present_issue.key) end) from public.issues present_issue where present_issue.key = a.issue_key) = q.status_filter)
     and (q.author_filter = '' or a.created_by->>'id' = q.author_filter)
                  )
                  select * from document_row
                ) a
                join lateral (select v.number, v.created_at from public.artifact_versions v where v.artifact_id = a.id order by v.number desc limit 1) v on true, q
               where v.created_at <= '{cut}'::timestamptz
     and (q.updated_since is null or v.created_at >= q.updated_since)
                   limit 1) end as kept
            from (
              select x.id, x.covers, x.embedding <=> $9::vector as distance
                from embeddings x
               where x.kind = 'document_block' and x.embedding is not null and x.model = $11 and x.embedded_at <= '{cut}'::timestamptz{walk}
               order by x.embedding <=> $9::vector
              offset 0
            ) e
          offset 0
        ) tested
       where tested.kept is not null
       limit 1000
    ) w
  ),
  meaning_document_issues as materialized (
    select i.key, i.title, i.status, i.updated_at
      from (
        select present_issue.*
          from (select distinct w.kept->>'issue_key' as key from meaning_document_walk w) keys
          join public.issues present_issue on present_issue.key = keys.key
        offset 0
      ) present_issue
                cross join lateral (select (present_issue.updated_at <= '{cut}'::timestamptz) as unchanged offset 0) i_unchanged
                cross join lateral (
                  select present_issue.key, present_issue.title, present_issue.status, present_issue.updated_at where i_unchanged.unchanged
                  union all
                  select x.key, x.title, x.status, x.updated_at from issues x where x.key = present_issue.key and not i_unchanged.unchanged
                ) i
  )
  select w.kept->>'issue_key' as issue_key, w.item as id, w.window_id, w.covers,
         w.kept->>'owner_project' as owner_project, w.kept->>'owner_slug' as owner_slug, w.kept->>'owner_name' as owner_name, i.title as issue_title, i.status as issue_status,
         coalesce(i.updated_at, (w.kept->>'created_at')::timestamptz) as updated_at, w.distance
    from meaning_document_walk w
    left join meaning_document_issues i on i.key = w.kept->>'issue_key'
),
meaning_document as (
  select distinct on (meaning_document_candidates.id) 'document' as kind, 'meaning' as list, issue_key, case when issue_key is null then id else null::uuid end, id, id::text, null::text,
         window_id, covers,
         issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at,
         false, 1 - distance as r
    from meaning_document_candidates where 1 - distance >= $10
   order by meaning_document_candidates.id, r desc, window_id
),
`
	mainAt8853AsOfMeaningComment = `meaning_comment_candidates as (
  with meaning_comment_walk as materialized (
    select w.window_id, w.covers, w.item, w.distance, w.kept
      from (
      select tested.window_id, tested.covers, tested.item, tested.distance, tested.kept
        from (
          select e.id as window_id, e.covers, (case when split_part(split_part(e.id, '#', 1), '/', 2) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (split_part(split_part(e.id, '#', 1), '/', 2))::uuid end) as item, e.distance,
                 case when (case when split_part(split_part(e.id, '#', 1), '/', 2) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (split_part(split_part(e.id, '#', 1), '/', 2))::uuid end)::text not in (
                   select item_node.id from graph_nodes item_node
                    where item_node.kind = 'comment' and /* visibility predicate: comment */item_node.visibility <> 'project'
                      and not /* visibility predicate: comment */((item_node.visibility <> 'author' or ` + mainAt8853AsOfHiddenAuthor + `) and true)) then (select jsonb_build_object('issue_key', c.issue_key, 'artifact_id', c.artifact_id, 'anchor', c.anchor, 'owner_project', c.owner_project,
                   'owner_slug', c.owner_slug, 'owner_name', c.owner_name, 'created_at', c.created_at)
                from (
                  with comment_row as materialized (
                    select c.id, c.body, c.issue_key, c.artifact_id, c.anchor, c.created_at
                      from public.comments c
                      cross join lateral (select coalesce(bool_or(r.type in ('comment.created', 'comment.answered') and r.created_at <= '{cut}'::timestamptz), false) as created,
                         coalesce(bool_and(r.created_at <= '{cut}'::timestamptz) and bool_or(r.type in ('comment.created', 'comment.answered')), false) as unchanged
                    from (select e.id, e.type, e.created_at, e.payload, e.actor from public.events e
			where e.payload->>'id' = c.id::text and e.type in ('comment.created', 'comment.answered', 'comment.edited', 'comment.deleted', 'comment.resolved', 'comment.reopened', 'comment.anchor_refreshed', 'suggestion.accepted', 'suggestion.rejected')
			offset 0) r) s, q
                     where c.id = (case when split_part(split_part(e.id, '#', 1), '/', 2) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (split_part(split_part(e.id, '#', 1), '/', 2))::uuid end) and c.deleted_at is null and s.created
     and (q.author_filter = '' or c.author->>'id' = q.author_filter)
     and (case when q.updated_since is null or c.created_at >= q.updated_since then true
               else coalesce((case when s.unchanged then c.edited_at else (select x.edited_at from comments x where x.id = c.id) end), c.created_at) >= q.updated_since end)
                  ),
                  comment_owner as materialized (
                    select c.*,
                           p.key as owner_project, a.slug as owner_slug, a.name as owner_name
                      from comment_row c
                      left join lateral (
                        select present_issue.key, present_issue.project_key, present_issue.status, present_issue.updated_at
                          from public.issues present_issue
                         where present_issue.key = c.issue_key and ($2 <> '' or (select q.status_filter from q) <> '' or not (select /* project access: EveryProjectClause */ coalesce(not exists (select from public.projects every_project where not /* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (every_project.key)), false)), false)))
                        offset 0
                      ) present_issue on true
                      left join artifacts a on a.id = c.artifact_id
                      left join meaning_projects p on p.key = a.project_key, q
                     where true and ($2 = '' or coalesce(present_issue.project_key, p.key) = $2) and /* access test */ (nullif((case when (c.issue_key is not null or p.key is not null) then /* access test */ (nullif((case when (select /* project access: EveryProjectClause */ coalesce(not exists (select from public.projects every_project where not /* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (every_project.key)), false)), false)) then true else /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (coalesce(present_issue.project_key, p.key))), false), false) is not null) end), false) is not null) else /* project access: OwnedRowClause */ coalesce((case when (null::text) is not null then /* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (null::text)), false)
		else /* project access: PartyClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false)
		or ((('person:' || ((select q.viewer from q)::jsonb->>'person')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or ('session:' || ((select q.viewer from q)::jsonb->>'session')) = any((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[])
				or (coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and (not coalesce(((select q.viewer from q)::jsonb->>'private')::boolean, false) or coalesce(cardinality((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), 0) > 0))
				or (not coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and coalesce(cardinality((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]), 0) > 0 and not exists (
					select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
					where party not like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest((case when (a.session_id) is not null then array['session:' || (a.session_id)] end)::text[]) party
				where party like 'session:%' and not (/* project access: SessionClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or (substr(party, 9)) = (select q.viewer from q)::jsonb->>'session'
		or (coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and not coalesce(((select q.viewer from q)::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), (select q.viewer from q)::jsonb,
			case when coalesce(((select q.viewer from q)::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false) and /* project access: SessionContentClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or (substr(party, 9)) = (select q.viewer from q)::jsonb->>'session'
		or (coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and not coalesce(((select q.viewer from q)::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), (select q.viewer from q)::jsonb)), false))
				offset 0))), false) end), false) end), false) is not null)
     and (q.status_filter = '' or (case when (present_issue.updated_at <= '{cut}'::timestamptz) then present_issue.status
                   else (select x.status from issues x where x.key = present_issue.key) end) = q.status_filter)
                  )
                  select * from comment_owner
                ) c
                join lateral (
                  select n.body, n.project_key from public.search_text_versions n
                   where n.kind = 'comment' and n.id = c.id::text and n.started_at <= '{cut}'::timestamptz
                   order by n.event_seq desc limit 1
                ) v on v.body = c.body
                   limit 1) end as kept
            from (
              select x.id, x.covers, x.embedding <=> $9::vector as distance
                from embeddings x
               where x.kind = 'comment_block' and x.embedding is not null and x.model = $11 and x.embedded_at <= '{cut}'::timestamptz{walk}
               order by x.embedding <=> $9::vector
              offset 0
            ) e
          offset 0
        ) tested
       where tested.kept is not null
       limit 1000
    ) w
  ),
  meaning_comment_issues as materialized (
    select i.key, i.title, i.status, i.updated_at
      from (
        select present_issue.*
          from (select distinct w.kept->>'issue_key' as key from meaning_comment_walk w) keys
          join public.issues present_issue on present_issue.key = keys.key
        offset 0
      ) present_issue
                cross join lateral (select (present_issue.updated_at <= '{cut}'::timestamptz) as unchanged offset 0) i_unchanged
                cross join lateral (
                  select present_issue.key, present_issue.title, present_issue.status, present_issue.updated_at where i_unchanged.unchanged
                  union all
                  select x.key, x.title, x.status, x.updated_at from issues x where x.key = present_issue.key and not i_unchanged.unchanged
                ) i
  )
  select w.kept->>'issue_key' as issue_key, (w.kept->>'artifact_id')::uuid as artifact_id,
         w.kept->'anchor' as anchor, w.item as id, w.window_id, w.covers, w.kept->>'owner_project' as owner_project,
         w.kept->>'owner_slug' as owner_slug, w.kept->>'owner_name' as owner_name, i.title as issue_title, i.status as issue_status,
         coalesce(i.updated_at, (w.kept->>'created_at')::timestamptz) as updated_at, w.distance
    from meaning_comment_walk w
    left join meaning_comment_issues i on i.key = w.kept->>'issue_key'
),
meaning_comment as (
  select distinct on (meaning_comment_candidates.id) 'comment' as kind, 'meaning' as list, issue_key, artifact_id, coalesce(artifact_id, (anchor->>'artifact_id')::uuid), id::text, null::text,
         window_id, covers,
         issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at,
         false, 1 - distance as r
    from meaning_comment_candidates where 1 - distance >= $10
   order by meaning_comment_candidates.id, r desc, window_id
),
`
	mainAt8853AsOfMeaningAsk = `meaning_ask_candidates as (
  with meaning_ask_walk as materialized (
    select w.window_id, w.covers, w.item, w.distance, w.kept
      from (
      with item_tests as materialized (
        select jsonb_object_agg(k.id::text, jsonb_build_object('issue_key', k.issue_key, 'created_at', k.created_at)) as kept
                from public.asks k
                join lateral (
                  select n.body, n.project_key from public.search_text_versions n
                   where n.kind = 'ask' and n.id = k.id::text and n.started_at <= '{cut}'::timestamptz
                   order by n.event_seq desc limit 1
                ) v
                  on v.body = k.question || ' ' || ask_search_suffix(k.options, k.answer), q
               where k.id::text not in (
                   select item_node.id from graph_nodes item_node
                    where item_node.kind = 'ask' and /* visibility predicate: ask */item_node.visibility <> 'project'
                      and not /* visibility predicate: ask */((item_node.visibility <> 'author' or ` + mainAt8853AsOfHiddenAuthor + `) and true)) and {ask project} and /* access test */ (nullif((case when (v.project_key is not null) then /* access test */ (nullif((case when (select /* project access: EveryProjectClause */ coalesce(not exists (select from public.projects every_project where not /* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (every_project.key)), false)), false)) then true else /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (v.project_key)), false), false) is not null) end), false) is not null) else /* project access: OwnedRowClause */ coalesce((case when (null::text) is not null then /* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (null::text)), false)
		else /* project access: PartyClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false)
		or ((('person:' || ((select q.viewer from q)::jsonb->>'person')) = any((case when ((select owned_document.session_id from public.artifacts owned_document
                   where owned_document.id = coalesce(k.artifact_id, k.block_artifact_id))) is not null then array['session:' || ((select owned_document.session_id from public.artifacts owned_document
                   where owned_document.id = coalesce(k.artifact_id, k.block_artifact_id)))] end)::text[])
				or ('session:' || ((select q.viewer from q)::jsonb->>'session')) = any((case when ((select owned_document.session_id from public.artifacts owned_document
                   where owned_document.id = coalesce(k.artifact_id, k.block_artifact_id))) is not null then array['session:' || ((select owned_document.session_id from public.artifacts owned_document
                   where owned_document.id = coalesce(k.artifact_id, k.block_artifact_id)))] end)::text[])
				or (coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and (not coalesce(((select q.viewer from q)::jsonb->>'private')::boolean, false) or coalesce(cardinality((case when ((select owned_document.session_id from public.artifacts owned_document
                   where owned_document.id = coalesce(k.artifact_id, k.block_artifact_id))) is not null then array['session:' || ((select owned_document.session_id from public.artifacts owned_document
                   where owned_document.id = coalesce(k.artifact_id, k.block_artifact_id)))] end)::text[]), 0) > 0))
				or (not coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and coalesce(cardinality((case when ((select owned_document.session_id from public.artifacts owned_document
                   where owned_document.id = coalesce(k.artifact_id, k.block_artifact_id))) is not null then array['session:' || ((select owned_document.session_id from public.artifacts owned_document
                   where owned_document.id = coalesce(k.artifact_id, k.block_artifact_id)))] end)::text[]), 0) > 0 and not exists (
					select 1 from unnest((case when ((select owned_document.session_id from public.artifacts owned_document
                   where owned_document.id = coalesce(k.artifact_id, k.block_artifact_id))) is not null then array['session:' || ((select owned_document.session_id from public.artifacts owned_document
                   where owned_document.id = coalesce(k.artifact_id, k.block_artifact_id)))] end)::text[]) party
					where party not like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest((case when ((select owned_document.session_id from public.artifacts owned_document
                   where owned_document.id = coalesce(k.artifact_id, k.block_artifact_id))) is not null then array['session:' || ((select owned_document.session_id from public.artifacts owned_document
                   where owned_document.id = coalesce(k.artifact_id, k.block_artifact_id)))] end)::text[]) party
				where party like 'session:%' and not (/* project access: SessionClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or (substr(party, 9)) = (select q.viewer from q)::jsonb->>'session'
		or (coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and not coalesce(((select q.viewer from q)::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), (select q.viewer from q)::jsonb,
			case when coalesce(((select q.viewer from q)::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false) and /* project access: SessionContentClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or (substr(party, 9)) = (select q.viewer from q)::jsonb->>'session'
		or (coalesce(((select q.viewer from q)::jsonb->>'open')::boolean, false) and not coalesce(((select q.viewer from q)::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), (select q.viewer from q)::jsonb)), false))
				offset 0))), false) end), false) end), false) is not null)
     and (q.author_filter = '' or k.author->>'id' = q.author_filter)
      )
      select w.window_id, w.covers, w.item, w.distance, w.kept
        from (
      select tested.window_id, tested.covers, tested.item, tested.distance, tested.kept
        from (
          select e.id as window_id, e.covers, (case when split_part(split_part(e.id, '#', 1), '/', 2) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (split_part(split_part(e.id, '#', 1), '/', 2))::uuid end) as item, e.distance,
                 case when true then (select entry.kept
                  from (select (select t.kept from item_tests t) -> ((case when split_part(split_part(e.id, '#', 1), '/', 2) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (split_part(split_part(e.id, '#', 1), '/', 2))::uuid end))::text as kept offset 0) entry, q
                 where case when entry.kept is null then false else (case when (entry.kept->>'issue_key') is null or $2 = '' then true
                       when (exists (select 1 from events state_event
                            where state_event.issue_key = (entry.kept->>'issue_key') and state_event.type in ('issue.created', 'issue.updated', 'issue.closed'))
                    or exists (select 1 from public.issues present_issue
                                where present_issue.key = (entry.kept->>'issue_key') and (present_issue.updated_at <= '{cut}'::timestamptz))) then {ask issue project}
                       else (select (
           select p.key from artifacts a join projects p on p.key = a.project_key
            where a.id = coalesce(k.artifact_id, (select b.block_artifact_id from asks b where b.id = k.id))) = $2 from public.asks k where k.id = (case when split_part(split_part(e.id, '#', 1), '/', 2) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (split_part(split_part(e.id, '#', 1), '/', 2))::uuid end))
                  end)
     and (q.status_filter = '' or (select (case when (present_issue.updated_at <= '{cut}'::timestamptz) then present_issue.status
                   else (select x.status from issues x where x.key = present_issue.key) end) from public.issues present_issue where present_issue.key = (entry.kept->>'issue_key')) = q.status_filter)
     and (case when q.updated_since is null or (entry.kept->>'created_at')::timestamptz >= q.updated_since then true
               else coalesce((select x.edited_at from asks x where x.id = (case when split_part(split_part(e.id, '#', 1), '/', 2) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (split_part(split_part(e.id, '#', 1), '/', 2))::uuid end)), (entry.kept->>'created_at')::timestamptz) >= q.updated_since end) end
                   limit 1) end as kept
            from (
              select x.id, x.covers, x.embedding <=> $9::vector as distance
                from embeddings x
               where x.kind = 'ask_part' and x.embedding is not null and x.model = $11 and x.embedded_at <= '{cut}'::timestamptz{walk} and (case when split_part(split_part(x.id, '#', 1), '/', 2) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (split_part(split_part(x.id, '#', 1), '/', 2))::uuid end)::text not in (
                   select item_node.id from graph_nodes item_node
                    where item_node.kind = 'ask' and /* visibility predicate: ask */item_node.visibility <> 'project'
                      and not /* visibility predicate: ask */((item_node.visibility <> 'author' or ` + mainAt8853AsOfHiddenAuthor + `) and true))
               order by x.embedding <=> $9::vector
              offset 0
            ) e
          offset 0
        ) tested
       where tested.kept is not null
       limit 1000
    ) w
    ) w
  ),
  meaning_ask_issues as materialized (
    select i.key, i.title, i.status, i.updated_at
      from (
        select present_issue.*
          from (select distinct w.kept->>'issue_key' as key from meaning_ask_walk w) keys
          join public.issues present_issue on present_issue.key = keys.key
        offset 0
      ) present_issue
                cross join lateral (select (present_issue.updated_at <= '{cut}'::timestamptz) as unchanged offset 0) i_unchanged
                cross join lateral (
                  select present_issue.key, present_issue.title, present_issue.status, present_issue.updated_at where i_unchanged.unchanged
                  union all
                  select x.key, x.title, x.status, x.updated_at from issues x where x.key = present_issue.key and not i_unchanged.unchanged
                ) i
  )
  select w.kept->>'issue_key' as issue_key, null::uuid as artifact_id, null::uuid as block_artifact_id,
         null::jsonb as anchor, w.item as id, null::text as block_id, w.window_id, w.covers,
         null::text as owner_project, null::text as owner_slug, null::text as owner_name, i.title as issue_title, i.status as issue_status,
         coalesce(i.updated_at, (w.kept->>'created_at')::timestamptz) as updated_at, w.distance
    from meaning_ask_walk w
    left join meaning_ask_issues i on i.key = w.kept->>'issue_key'
),
meaning_ask as (
  select distinct on (meaning_ask_candidates.id) 'ask' as kind, 'meaning' as list, issue_key, case when issue_key is null then coalesce(artifact_id, block_artifact_id) else null::uuid end,
         coalesce(artifact_id, block_artifact_id, (case when pg_input_is_valid(anchor->>'artifact_id', 'uuid') then (anchor->>'artifact_id')::uuid end)), id::text, block_id,
         window_id, covers,
         issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at,
         false, 1 - distance as r
    from meaning_ask_candidates where 1 - distance >= $10
   order by meaning_ask_candidates.id, r desc, window_id
),
`
	mainAt8853AsOfMeaningMessage = `meaning_message_candidates as (
  with meaning_message_walk as materialized (
    select w.window_id, w.covers, w.item, w.distance, w.kept
      from (
      with item_tests as materialized (
        select jsonb_object_agg(m.id::text, jsonb_build_object('issue_key', m.issue_key, 'created_at', m.created_at)) as kept
                from public.messages m
                join lateral (
                  select n.body, n.project_key from public.search_text_versions n
                   where n.kind = 'message' and n.id = m.id::text and n.started_at <= '{cut}'::timestamptz
                   order by n.event_seq desc limit 1
                ) v on v.body = m.body, q
               where m.deleted_at is null and m.created_at <= '{cut}'::timestamptz
                 and m.id::text not in (
                   select item_node.id from graph_nodes item_node
                    where item_node.kind = 'message' and /* visibility predicate: message */item_node.visibility <> 'project'
                      and not /* visibility predicate: message */((item_node.visibility <> 'author' or ` + mainAt8853AsOfHiddenAuthor + `) and true)) and {message project} and /* access test */ (nullif((case when (select /* project access: EveryProjectClause */ coalesce(not exists (select from public.projects every_project where not /* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (every_project.key)), false)), false)) then true else /* access test */ (nullif(/* project access: ProjectClause */ coalesce((coalesce(((select q.viewer from q)::jsonb->>'all')::boolean, false) or ((select q.viewer from q)::jsonb->'sees') ? (v.project_key)), false), false) is not null) end), false) is not null)
     and (q.author_filter = '' or m.author->>'id' = q.author_filter)
      )
      select w.window_id, w.covers, w.item, w.distance, w.kept
        from (
      select tested.window_id, tested.covers, tested.item, tested.distance, tested.kept
        from (
          select e.id as window_id, e.covers, (case when split_part(split_part(e.id, '#', 1), '/', 2) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (split_part(split_part(e.id, '#', 1), '/', 2))::uuid end) as item, e.distance,
                 case when true then (select entry.kept
                  from (select (select t.kept from item_tests t) -> ((case when split_part(split_part(e.id, '#', 1), '/', 2) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (split_part(split_part(e.id, '#', 1), '/', 2))::uuid end))::text as kept offset 0) entry, q
                 where case when entry.kept is null then false else (exists (select 1 from events state_event
                            where state_event.issue_key = (entry.kept->>'issue_key') and state_event.type in ('issue.created', 'issue.updated', 'issue.closed'))
                    or exists (select 1 from public.issues present_issue
                                where present_issue.key = (entry.kept->>'issue_key') and (present_issue.updated_at <= '{cut}'::timestamptz)))
     and (q.status_filter = '' or (select (case when (present_issue.updated_at <= '{cut}'::timestamptz) then present_issue.status
                   else (select x.status from issues x where x.key = present_issue.key) end) from public.issues present_issue where present_issue.key = (entry.kept->>'issue_key')) = q.status_filter)
     and (case when q.updated_since is null or (entry.kept->>'created_at')::timestamptz >= q.updated_since then true
               else coalesce((select x.edited_at from messages x where x.id = (case when split_part(split_part(e.id, '#', 1), '/', 2) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (split_part(split_part(e.id, '#', 1), '/', 2))::uuid end)), (entry.kept->>'created_at')::timestamptz) >= q.updated_since end) end
                   limit 1) end as kept
            from (
              select x.id, x.covers, x.embedding <=> $9::vector as distance
                from embeddings x
               where x.kind = 'message_block' and x.embedding is not null and x.model = $11 and x.embedded_at <= '{cut}'::timestamptz{walk} and (case when split_part(split_part(x.id, '#', 1), '/', 2) ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (split_part(split_part(x.id, '#', 1), '/', 2))::uuid end)::text not in (
                   select item_node.id from graph_nodes item_node
                    where item_node.kind = 'message' and /* visibility predicate: message */item_node.visibility <> 'project'
                      and not /* visibility predicate: message */((item_node.visibility <> 'author' or ` + mainAt8853AsOfHiddenAuthor + `) and true))
               order by x.embedding <=> $9::vector
              offset 0
            ) e
          offset 0
        ) tested
       where tested.kept is not null
       limit 1000
    ) w
    ) w
  ),
  meaning_message_issues as materialized (
    select i.key, i.title, i.status, i.updated_at
      from (
        select present_issue.*
          from (select distinct w.kept->>'issue_key' as key from meaning_message_walk w) keys
          join public.issues present_issue on present_issue.key = keys.key
        offset 0
      ) present_issue
                cross join lateral (select (present_issue.updated_at <= '{cut}'::timestamptz) as unchanged offset 0) i_unchanged
                cross join lateral (
                  select present_issue.key, present_issue.title, present_issue.status, present_issue.updated_at where i_unchanged.unchanged
                  union all
                  select x.key, x.title, x.status, x.updated_at from issues x where x.key = present_issue.key and not i_unchanged.unchanged
                ) i
  )
  select w.kept->>'issue_key' as issue_key, w.item as id, w.window_id, w.covers, i.title as issue_title, i.status as issue_status,
         coalesce(i.updated_at, (w.kept->>'created_at')::timestamptz) as updated_at, w.distance
    from meaning_message_walk w
    left join meaning_message_issues i on i.key = w.kept->>'issue_key'
),
meaning_message as (
  select distinct on (meaning_message_candidates.id) 'message' as kind, 'meaning' as list, issue_key, null::uuid, null::uuid, id::text, null::text,
         window_id, covers,
         issue_title, issue_status, null::text, null::text, null::text, updated_at,
         false, 1 - distance as r
    from meaning_message_candidates where 1 - distance >= $10
   order by meaning_message_candidates.id, r desc, window_id
),
`
	mainAt8853AsOfAskEveryProject = `($2 = '' or coalesce((select present_issue.project_key from public.issues present_issue where present_issue.key = k.issue_key), (
           select p.key from artifacts a join projects p on p.key = a.project_key
            where a.id = coalesce(k.artifact_id, (select b.block_artifact_id from asks b where b.id = k.id)))) = $2
                   or case when k.issue_key is not null then (select present_block.project_key from public.artifacts present_block where present_block.id = k.block_artifact_id) = $2 end)`
	mainAt8853AsOfAskOneProject = `($2 = '' or k.issue_key in (select present_issue.key from public.issues present_issue where present_issue.project_key = $2)
                   or case when k.issue_key is null then (
           select p.key from artifacts a join projects p on p.key = a.project_key
            where a.id = coalesce(k.artifact_id, (select b.block_artifact_id from asks b where b.id = k.id))) = $2 end)`
	mainAt8853AsOfAskIssueEveryProject = `(select present_issue.project_key from public.issues present_issue where present_issue.key = (entry.kept->>'issue_key')) = $2`
	mainAt8853AsOfMessageEveryProject  = `($2 = '' or (select present_issue.project_key from public.issues present_issue where present_issue.key = m.issue_key) = $2)`
	mainAt8853AsOfMessageOneProject    = `($2 = '' or m.issue_key in (select present_issue.key from public.issues present_issue where present_issue.project_key = $2))`
	mainAt8853AsOfKindsTail            = `
) arms where /* visibility predicate: every kind */(coalesce((select visible_node.visibility <> 'author' or (case when (case when visible_node.kind = 'block' and (visible_node.id like 'lens/%') then 'lens_block' else visible_node.kind end) in ('interaction') then coalesce((coalesce(visible_node.made_by->>'id', '') <> '' or coalesce(visible_node.made_by->>'owner', '') <> '' or coalesce(visible_node.made_by->>'service', '') <> '') and jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', coalesce(visible_node.made_by->>'id', ''), 'owner', visible_node.made_by->'owner', 'service', visible_node.made_by->'service') = ({seen}::jsonb - 'author'::text), false) else ` + mainAt8853AsOfVisibilityAuthor + ` end)
		from graph_nodes visible_node where visible_node.kind = (case case arms.kind when 'document' then 'artifact' else arms.kind end when 'lens_block' then 'block' else case arms.kind when 'document' then 'artifact' else arms.kind end end) and visible_node.id = case case arms.kind when 'document' then 'artifact' else arms.kind end when 'artifact' then (select store_artifact.ref_key from artifacts store_artifact where store_artifact.id::text = arms.id::text) else arms.id::text end), true))
),
`
	mainAt8853AsOfRankedKeyword = `ranked as (
  select *, row_number() over (partition by kind order by own desc, r desc, updated_at desc, id) as pos,
         count(*) over (partition by kind) as matches
    from kinds
),
`
	mainAt8853AsOfRankedMeaning = `ranked as (
  select *, row_number() over (partition by kind, list order by own desc, r desc, updated_at desc, id) as pos
    from kinds
),
`
	mainAt8853AsOfLegsAndFused = `legs as (
  select * from ranked where pos <= $7
),
fused as (
  select kind, id, bool_or(own) as own_lead,
         sum(case list when 'keyword' then 1 * r else 0.4 * r end) / ($8 + 1)
           + case when bool_or(own) then 1 else 0 end as score
    from legs group by kind, id
),
`
	mainAt8853AsOfTotalsKeyword = `totals as (
  select (select coalesce(sum(matches), 0) from (select max(matches) as matches from legs group by kind) each_kind) as total,
         (select count(*) from fused) as reachable,
         false as capped
),
`
	mainAt8853AsOfTotalsMeaning = `legs_unique as (
  select distinct on (kind, id) kind, issue_key, owner_artifact_id, artifact_id, id, block_id, covers,
         issue_title, issue_status, owner_project, owner_slug, owner_name, updated_at
    from legs
   order by kind, id, (window_id is null), r desc
),
totals as (
  select (select count(*) from (select distinct kind, id from kinds) u) as total,
         (select count(*) from fused) as reachable,
         false as capped
),
`
	mainAt8853AsOfPage = `ranked_page as (
  select l.*, f.score, f.own_lead
    from {page legs} l join fused f using (kind, id)
   order by f.score desc, case when f.own_lead then l.id end, l.updated_at desc, l.id
   limit $3 offset $6
),
page as (
  select r.kind, r.issue_key,
         case r.kind when 'ask' then shown_ask.owner_artifact_id else r.owner_artifact_id end as owner_artifact_id,
         case r.kind when 'ask' then shown_ask.artifact_id when 'comment' then shown_comment.artifact_id else r.artifact_id end as artifact_id,
         r.id, case r.kind when 'ask' then shown_ask.block_id else r.block_id end as block_id, r.covers,
         r.issue_title, r.issue_status,
         case r.kind when 'ask' then shown_ask.owner_project else r.owner_project end as owner_project,
         case r.kind when 'ask' then shown_ask.owner_slug else r.owner_slug end as owner_slug,
         case r.kind when 'ask' then shown_ask.owner_name else r.owner_name end as owner_name,
         r.updated_at, r.score, r.own_lead
    from ranked_page r
    left join lateral (
      select case when k.issue_key is null then coalesce(k.artifact_id, k.block_artifact_id) end as owner_artifact_id,
             coalesce(k.artifact_id, k.block_artifact_id, (case when pg_input_is_valid(k.anchor->>'artifact_id', 'uuid') then (k.anchor->>'artifact_id')::uuid end)) as artifact_id,
             case when exists (select 1 from document_blocks d where d.artifact_id = k.block_artifact_id and d.block_id = k.block_id) then k.block_id end as block_id,
             p.key as owner_project, a.slug as owner_slug, a.name as owner_name
        from asks k
        left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
        left join projects p on p.key = a.project_key
       where r.kind = 'ask' and k.id = (case when r.id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (r.id)::uuid end)
      offset 0
    ) shown_ask on true
    left join lateral (
      select coalesce(c.artifact_id, (c.anchor->>'artifact_id')::uuid) as artifact_id
        from comments c
       where r.kind = 'comment' and c.id = (case when r.id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (r.id)::uuid end)
      offset 0
    ) shown_comment on true
)
select t.total, t.reachable, r.kind, case when r.owner_artifact_id is null then 'issue' else 'document' end,
       r.issue_key, r.issue_title, r.issue_status,
       r.owner_project, r.owner_slug, r.owner_artifact_id::text, r.owner_name,
       ar.slug, ar.name, coalesce(ar.is_primary, false), r.id, r.block_id, hit.block_id, r.score::float8,
       ts_headline('english', src.text, q.tsq,
         'StartSel=' || sel.start_sel || ', StopSel=' || sel.stop_sel || ', ' || $5) as headline,
       src.text, sel.start_sel, sel.stop_sel, sel.is_free,
       src.window_start, origin.text as origin_text, origin.pieces as origin_pieces, null::text, null::text, t.capped
  from totals t cross join q
  left join (page r left join artifacts ar on ar.id = r.artifact_id) on true
  -- At a cut, each hit's text as it stood at the cut: a document's newest version at the cut, an
  -- ask's text from the asks shadow, as the present reads it, and every other kind's version in
  -- the keyword table, which its arm matched.
  left join lateral (
    select case r.kind
      when 'document' then (select v.markdown from artifact_versions v where v.artifact_id = r.artifact_id order by v.number desc limit 1)
      when 'ask' then (select k.question || ' ' || ask_search_suffix(k.options, case when k.node_kind is null then k.answer when (select f.to_id from (select distinct on (t.kind) t.to_id, t.asserted
			from graph_tuples t
			where t.from_kind = 'ask' and t.from_id = k.id::text and t.kind = 'answer_state' and t.to_kind = 'value'
			order by t.kind, t.seq desc) f where f.asserted offset 0) = 'answered' then jsonb_build_object(
			'user', (select f.to_id from (select distinct on (t.to_kind, t.to_id) t.to_id, t.asserted
			from graph_tuples t
			where t.from_kind = 'ask' and t.from_id = k.id::text and t.kind = 'answered_by' and t.to_kind <> 'value'
			order by t.to_kind, t.to_id, t.seq desc) f where f.asserted limit 1 offset 0),
			'selected', coalesce(((select f.to_id from (select distinct on (t.kind) t.to_id, t.asserted
			from graph_tuples t
			where t.from_kind = 'ask' and t.from_id = k.id::text and t.kind = 'selected' and t.to_kind = 'value'
			order by t.kind, t.seq desc) f where f.asserted offset 0))::jsonb, '[]'::jsonb),
			'text', (select f.to_id from (select distinct on (t.kind) t.to_id, t.asserted
			from graph_tuples t
			where t.from_kind = 'ask' and t.from_id = k.id::text and t.kind = 'answer' and t.to_kind = 'value'
			order by t.kind, t.seq desc) f where f.asserted offset 0),
			'at', (select f.to_id from (select distinct on (t.kind) t.to_id, t.asserted
			from graph_tuples t
			where t.from_kind = 'ask' and t.from_id = k.id::text and t.kind = 'answered_at' and t.to_kind = 'value'
			order by t.kind, t.seq desc) f where f.asserted offset 0)) end) from asks k where k.id = r.id::uuid)
      else (select tv.body from text_versions tv where tv.kind = r.kind and tv.id = r.id)
    end as text
  ) txt on true
  -- The window of the text the headline is cut from: the 4000 characters from 1500 before the
  -- query's first term, or the text's head. It is selected beside the headline as well, so the
  -- scan has the very text ts_headline read and can set the headline back into it
  -- (pmdoc.SearchSnippet).
  left join lateral (
    select case when q.term <> '' and strpos(lower(txt.text), lower(q.term)) > 0
             then greatest(1, strpos(lower(txt.text), lower(q.term)) - 1500)
             else 1 end as window_start
  ) source_start on true
  left join lateral (
    select search_text(substr(txt.text, source_start.window_start, 4000)) as text,
           source_start.window_start
  ) src on true
  left join lateral (select r.id as id) origin_hit on true
  left join lateral (
    select txt.text as text,
           case when r.kind = 'ask' then (select (with answer as (select case when origin_ask.node_kind is null then origin_ask.answer when (select f.to_id from (select distinct on (t.kind) t.to_id, t.asserted
			from graph_tuples t
			where t.from_kind = 'ask' and t.from_id = origin_ask.id::text and t.kind = 'answer_state' and t.to_kind = 'value'
			order by t.kind, t.seq desc) f where f.asserted offset 0) = 'answered' then jsonb_build_object(
			'user', (select f.to_id from (select distinct on (t.to_kind, t.to_id) t.to_id, t.asserted
			from graph_tuples t
			where t.from_kind = 'ask' and t.from_id = origin_ask.id::text and t.kind = 'answered_by' and t.to_kind <> 'value'
			order by t.to_kind, t.to_id, t.seq desc) f where f.asserted limit 1 offset 0),
			'selected', coalesce(((select f.to_id from (select distinct on (t.kind) t.to_id, t.asserted
			from graph_tuples t
			where t.from_kind = 'ask' and t.from_id = origin_ask.id::text and t.kind = 'selected' and t.to_kind = 'value'
			order by t.kind, t.seq desc) f where f.asserted offset 0))::jsonb, '[]'::jsonb),
			'text', (select f.to_id from (select distinct on (t.kind) t.to_id, t.asserted
			from graph_tuples t
			where t.from_kind = 'ask' and t.from_id = origin_ask.id::text and t.kind = 'answer' and t.to_kind = 'value'
			order by t.kind, t.seq desc) f where f.asserted offset 0),
			'at', (select f.to_id from (select distinct on (t.kind) t.to_id, t.asserted
			from graph_tuples t
			where t.from_kind = 'ask' and t.from_id = origin_ask.id::text and t.kind = 'answered_at' and t.to_kind = 'value'
			order by t.kind, t.seq desc) f where f.asserted offset 0)) end as value),
	options as (
	  select value, ord from jsonb_array_elements(case when jsonb_typeof(origin_ask.options) = 'array' then origin_ask.options else '[]'::jsonb end) with ordinality as o(value, ord)
	), selected as (
	  select s.value, row_number() over (order by s.ord) as ord
	  from answer, jsonb_array_elements_text(case when jsonb_typeof(answer.value->'selected') = 'array' then answer.value->'selected' else '[]'::jsonb end) with ordinality as s(value, ord)
	  where s.value is not null
	), pieces as (
	  select 0 as section, 0::bigint as n, 0 as part, origin_ask.question as value
	  union all select 1, 0, 0, ' '
	  union all select 2, ord, 0, case when ord > 1 then ' ' else '' end from options
	  union all select 2, ord, 1, value->>'label' from options
	  union all select 2, ord, 2, case when value->>'label' is not null and value->>'description' is not null then ' ' else '' end from options
	  union all select 2, ord, 3, value->>'description' from options
	  union all select 3, 0, 0, ' '
	  union all select 4, 0, 0, coalesce(value->>'text', '') from answer
	  union all select 5, 0, 0, ' '
	  union all select 6, ord, 0, case when ord > 1 then ' ' else '' end from selected
	  union all select 6, ord, 1, value from selected
	)
	select array_agg(value order by section, n, part) from pieces where value is not null) from asks origin_ask where origin_ask.id = (case when r.kind = 'ask' then r.id::uuid end)) end as pieces
     where {origin trees}::boolean
       and r.kind not in ('comment', 'message')
       and strpos(src.text, '<!-- -->') > 0
       and case when r.kind <> 'ask' or {origin cut}::timestamptz is null then true
                else not exists (select a.id
	from unnest(array[origin_hit.id]::text[]) as a(id)
	left join lateral (
		select ev.payload from (select e.id, e.type, e.created_at, e.payload, e.actor from public.events e
			where e.payload->>'id' = a.id::text and e.type in ('ask.opened', 'ask.answered', 'ask.edited', 'ask.resolved', 'ask.handed_back', 'ask.asked_of', 'ask.anchor_refreshed') and e.created_at > '-infinity'
			offset 0) ev
		where ev.created_at <= {origin cut}::timestamptz
		order by ev.id desc limit 1
	) s on true
	left join lateral (
		select ev.type, ev.payload from (select e.id, e.type, e.created_at, e.payload, e.actor from public.events e
			where e.payload->>'id' = a.id::text and e.type in ('ask.opened', 'ask.answered', 'ask.edited', 'ask.resolved', 'ask.handed_back', 'ask.asked_of', 'ask.anchor_refreshed') and e.created_at > '-infinity'
			offset 0) ev
		where ev.created_at > {origin cut}::timestamptz
		order by ev.id limit 1
	) n on true
	left join public.asks r on n.type is null and s.payload is not null
		and r.id = (case when pg_input_is_valid(a.id, 'uuid') then a.id::uuid end)
	where case
		when s.payload is null then false
		when n.type is null then r.id is not null and ((coalesce(s.payload->>'question', ''), (select coalesce(jsonb_agg(o.value - 'id' order by o.ordinality), '[]'::jsonb)
		from jsonb_array_elements((case jsonb_typeof(s.payload->'options') when 'array' then s.payload->'options' else '[]'::jsonb end)) with ordinality o), coalesce((s.payload->>'multiple')::boolean, false), coalesce(s.payload->>'urgency', 'med')) is distinct from (r.question, (select coalesce(jsonb_agg(o.value - 'id' order by o.ordinality), '[]'::jsonb)
		from jsonb_array_elements(r.options) with ordinality o), r.multiple, r.urgency))
		when n.type = 'ask.edited' and n.payload->'previous' ? 'question' then ((coalesce(s.payload->>'question', ''), (select coalesce(jsonb_agg(o.value - 'id' order by o.ordinality), '[]'::jsonb)
		from jsonb_array_elements((case jsonb_typeof(s.payload->'options') when 'array' then s.payload->'options' else '[]'::jsonb end)) with ordinality o), coalesce((s.payload->>'multiple')::boolean, false), coalesce(s.payload->>'urgency', 'med')) is distinct from ((n.payload->'previous'->>'question'), (select coalesce(jsonb_agg(o.value - 'id' order by o.ordinality), '[]'::jsonb)
		from jsonb_array_elements((case when jsonb_typeof(n.payload->'previous'->'options') = 'array' then n.payload->'previous'->'options' else (case jsonb_typeof(s.payload->'options') when 'array' then s.payload->'options' else '[]'::jsonb end) end)) with ordinality o), coalesce((n.payload->'previous'->>'multiple')::boolean, coalesce((s.payload->>'multiple')::boolean, false)), coalesce(n.payload->'previous'->>'urgency', coalesce(s.payload->>'urgency', 'med'))))
		else ((coalesce(s.payload->>'question', ''), (select coalesce(jsonb_agg(o.value - 'id' order by o.ordinality), '[]'::jsonb)
		from jsonb_array_elements((case jsonb_typeof(s.payload->'options') when 'array' then s.payload->'options' else '[]'::jsonb end)) with ordinality o), coalesce((s.payload->>'multiple')::boolean, false), coalesce(s.payload->>'urgency', 'med')) is distinct from (coalesce(n.payload->>'question', ''), (select coalesce(jsonb_agg(o.value - 'id' order by o.ordinality), '[]'::jsonb)
		from jsonb_array_elements((case jsonb_typeof(n.payload->'options') when 'array' then n.payload->'options' else '[]'::jsonb end)) with ordinality o), coalesce((n.payload->>'multiple')::boolean, false), coalesce(n.payload->>'urgency', 'med')))
	end) end
  ) origin on true

  -- The pair of private-use characters the headline is cut and read with (searchHeadlineSelectSQL).
  left join lateral (
    select p.start_sel, p.stop_sel,
           coalesce(strpos(src.text, p.start_sel) = 0 and strpos(src.text, p.stop_sel) = 0, false) as is_free
      from (values (1, U&'\E000', U&'\E001'), (2, U&'\E002', U&'\E003'), (3, U&'\E004', U&'\E005'),
                   (4, U&'\E006', U&'\E007'), (5, U&'\E008', U&'\E009'), (6, U&'\E00A', U&'\E00B'),
                   (7, U&'\E00C', U&'\E00D'), (8, U&'\E00E', U&'\E00F')) as p(ord, start_sel, stop_sel)
     order by is_free desc, p.ord
     limit 1
  ) sel on true
  -- The block of r.covers that matched, if the row carries a window. Each covered block's own
  -- text comes from the table its indexer writes it to: a document's, a comment's and an ask's
  -- block texts are kept per version or revision, the latest being the current text. A message
  -- records no revisions, so it keeps no text table (refs/item_blocks.go's table map) and its
  -- block is ranked on the excerpt its row holds, the block's head as refs.BlockExcerpt cuts it,
  -- which an edit of the message rewrites with the block it changed.
  left join lateral (
    select covered.block_id
      from unnest(r.covers) with ordinality as covered(block_id, ord)
      cross join lateral (
        select case r.kind
          when 'document' then (select x.text from document_block_texts x
                                 where x.artifact_id = r.artifact_id and x.block_id = covered.block_id
                                 order by x.version desc limit 1)
          when 'comment' then (select x.text from comment_block_texts x
                                 where x.comment_id = r.id::uuid and x.block_id = covered.block_id
                                 order by x.revision desc limit 1)
          when 'ask' then (select x.text from ask_block_texts x
                                 where x.ask_id = r.id::uuid and x.block_id = covered.block_id
                                 order by x.revision desc limit 1)
          when 'message' then (select x.excerpt from message_blocks x
                                 where x.message_id = r.id::uuid and x.block_id = covered.block_id)
        end as text
      ) block
     where /* visibility predicate: every kind */(coalesce((select visible_node.visibility <> 'author' or (case when (case when visible_node.kind = 'block' and (visible_node.id like 'lens/%') then 'lens_block' else visible_node.kind end) in ('interaction') then coalesce((coalesce(visible_node.made_by->>'id', '') <> '' or coalesce(visible_node.made_by->>'owner', '') <> '' or coalesce(visible_node.made_by->>'service', '') <> '') and jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', coalesce(visible_node.made_by->>'id', ''), 'owner', visible_node.made_by->'owner', 'service', visible_node.made_by->'service') = ({seen}::jsonb - 'author'::text), false) else ` + mainAt8853AsOfVisibilityAuthor + ` end)
		from graph_nodes visible_node where visible_node.kind = (case case r.kind when 'document' then 'block' else r.kind || '_block' end when 'lens_block' then 'block' else case r.kind when 'document' then 'block' else r.kind || '_block' end end) and visible_node.id = case r.kind when 'document' then ar.ref_key else r.kind || '/' || r.id end || '#' || covered.block_id), true))
     order by ts_rank_cd(to_tsvector('english', search_text(coalesce(block.text, ''))), q.tsq) desc, covered.ord
     limit 1
  ) hit on true
 order by r.score desc, case when r.own_lead then r.id end, r.updated_at desc, r.id
`
)

const (
	mainAt8853CutMarker         = "'{cut}'"
	mainAt8853SeenMarker        = "{seen}"
	mainAt8853OriginTreesMarker = "{origin trees}"
	mainAt8853OriginCutMarker   = "{origin cut}"
	mainAt8853AsOfEveryKind     = 1<<len(mainAt4975KindNames) - 1
	mainAt8853AsOfPostKinds     = 1<<2 | 1<<3 | 1<<4
)

func mainAt8853AsOfScope(arm string, scoped bool) string {
	walk, ask, askIssue, message := "", mainAt8853AsOfAskEveryProject, mainAt8853AsOfAskIssueEveryProject, mainAt8853AsOfMessageEveryProject
	if scoped {
		walk, ask, askIssue, message = " and x.project_key = $2", mainAt8853AsOfAskOneProject, "true", mainAt8853AsOfMessageOneProject
	}
	return strings.NewReplacer("{walk}", walk, "{ask project}", ask, "{ask issue project}", askIssue, "{message project}", message).Replace(arm)
}

func mainAt8853AsOfKeywordLegs(ranksFirst bool, set uint8) string {
	arms := [...]string{mainAt8853AsOfKeywordIssue, mainAt8853AsOfKeywordDocument,
		mainAt8853AsOfKeywordCommentReadWhole, mainAt8853AsOfKeywordAskReadWhole, mainAt8853AsOfKeywordMessageReadWhole}
	if ranksFirst {
		arms[2], arms[3], arms[4] = mainAt8853AsOfKeywordCommentRanksFirst, mainAt8853AsOfKeywordAskRanksFirst, mainAt8853AsOfKeywordMessageRanksFirst
	}
	var selected []string
	for bit, arm := range arms {
		if set&(1<<bit) == 0 {
			selected = append(selected, arm)
		}
	}
	text := strings.Join(selected, "\n  union all")
	if set&1 != 0 {
		text = "select * from (" + text + mainAt8853AsOfKeywordColumns
	}
	if ranksFirst && set&mainAt8853AsOfPostKinds != mainAt8853AsOfPostKinds {
		text = "select * from (" + text + ") kept\n  union all\n" + mainAt8853AsOfBoundedTail
	}
	return text
}

func mainAt8853AsOfText(meaning, ranksFirst, scoped bool, set uint8) string {
	if set > mainAt8853AsOfEveryKind {
		panic(fmt.Sprintf("mainAt8853AsOfText: set %d has a bit past the five kinds", set))
	}
	var left []string
	for bit, kind := range mainAt4975KindNames {
		if set&(1<<bit) != 0 {
			left = append(left, "'"+kind+"'")
		}
	}
	only := ""
	if len(left) > 0 {
		only = " and not (v.kind in (" + strings.Join(left, ", ") + "))"
	}
	matched, posts := mainAt8853AsOfTextMatchedReadWhole, mainAt8853AsOfPostsReadWhole
	if ranksFirst {
		matched, posts = mainAt8853AsOfTextMatchedRanksFirst, mainAt8853AsOfPostsRanksFirst
	}
	versions := mainAt8853AsOfTextVersions + strings.ReplaceAll(matched, "{kinds}", only) + posts + mainAt8853AsOfTextIssues
	candidates := set
	if candidates == mainAt8853AsOfEveryKind {
		candidates = 0
	}
	keyword := mainAt8853AsOfKeywordLegs(ranksFirst, candidates)
	if !meaning {
		return mainAt8853AsOfOpenerKeyword + versions + "kinds as (select * from (" + keyword + mainAt8853AsOfKindsTail +
			mainAt8853AsOfRankedKeyword + mainAt8853AsOfLegsAndFused + mainAt8853AsOfTotalsKeyword +
			strings.Replace(mainAt8853AsOfPage, "{page legs}", "legs", 1)
	}
	arms := [...]string{mainAt8853AsOfMeaningIssue, mainAt8853AsOfMeaningDocument, mainAt8853AsOfMeaningComment, mainAt8853AsOfMeaningAsk, mainAt8853AsOfMeaningMessage}
	var body, union strings.Builder
	for bit, arm := range arms {
		if candidates&(1<<bit) == 0 {
			body.WriteString(mainAt8853AsOfScope(arm, scoped))
			union.WriteString("\n  union all select * from meaning_" + mainAt4975KindNames[bit])
		}
	}
	return mainAt8853AsOfOpenerMeaning + versions + mainAt8853AsOfMeaningProjects + body.String() +
		"kinds as (select * from (" + keyword + union.String() + mainAt8853AsOfKindsTail +
		mainAt8853AsOfRankedMeaning + mainAt8853AsOfLegsAndFused + mainAt8853AsOfTotalsMeaning +
		strings.Replace(mainAt8853AsOfPage, "{page legs}", "legs_unique", 1)
}

func mainAt8853AsOfStatement(base string, meaning bool, cut time.Time, set uint8) string {
	for _, marker := range []string{mainAt8853CutMarker, mainAt8853SeenMarker, mainAt8853OriginTreesMarker, mainAt8853OriginCutMarker} {
		if !strings.Contains(base, marker) {
			panic("mainAt8853AsOfStatement: the statement holds no " + marker + " to write")
		}
	}
	seen := 13
	if meaning {
		seen = 16
	}
	written := strings.NewReplacer(
		mainAt8853CutMarker, "'"+cut.UTC().Truncate(time.Microsecond).Format("2006-01-02T15:04:05.000000Z07:00")+"'",
		mainAt8853SeenMarker, fmt.Sprintf("$%d", seen),
		mainAt8853OriginTreesMarker, fmt.Sprintf("$%d", seen+2),
		mainAt8853OriginCutMarker, fmt.Sprintf("$%d", seen+3),
	).Replace(base)
	return mainAt4975Statement(written, set)
}

func mainAt8853AsOfMeaningWithoutDocumentAndCommentArms(base string, scoped bool, set uint8) string {
	candidates := set
	if candidates == mainAt8853AsOfEveryKind {
		candidates = 0
	}
	for _, removed := range []struct {
		mask uint8
		kind string
		arm  string
	}{
		{1 << 1, "document", mainAt8853AsOfMeaningDocument},
		{1 << 2, "comment", mainAt8853AsOfMeaningComment},
	} {
		want := 1
		if candidates&removed.mask != 0 {
			want = 0
		}
		for _, text := range []string{mainAt8853AsOfScope(removed.arm, scoped), "\n  union all select * from meaning_" + removed.kind} {
			if count := strings.Count(base, text); count != want {
				panic(fmt.Sprintf("mainAt8853AsOfMeaningWithoutDocumentAndCommentArms: the %s arm's %q occurs %d times; want %d", removed.kind, text[:min(len(text), 40)], count, want))
			}
			base = strings.Replace(base, text, "", want)
		}
	}
	return base
}

const searchResultsItems = 1500

var searchResultsKinds = []struct{ kind, word string }{
	{"issue", "wombat"}, {"document", "ibex"}, {"comment", "okapi"}, {"ask", "quokka"}, {"message", "tapir"},
}

var searchResultsBase = time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)

type searchResultsFixture struct {
	database *store.Store
	embedder *fakeEmbedder
	projects [2]string
	since    time.Time
	oldest   map[string]string
}

const searchResultsItem = `
			from generate_series(1, $4::int) n
			cross join lateral (
			  select case when n % 2 = 1 then $1::text else $2::text end as key,
			         jsonb_build_object('kind', 'user', 'id', case when n % 4 = 0 then 'bob' else 'alice' end) as author,
			         $3::timestamptz + make_interval(mins => n) as at
			) item`

func searchResultsVectorSQL(dimension, n string) string {
	return pairVectorSQL("("+dimension+") + 1",
		fmt.Sprintf("%d + (%d * (%s) + (%s)) %% %d", len(searchResultsKinds)+1, len(searchResultsKinds), n, dimension, embed.Dimension-len(searchResultsKinds)),
		"0.9 - 0.0002 * ("+n+")")
}

const searchResultsTemplate = "R3's corpus (writeSearchResultsCorpus)"

var searchResultsProjects = [2]string{"ANSA", "BETA"}

func newSearchResultsFixture(t *testing.T) searchResultsFixture {
	t.Helper()
	embedder := &fakeEmbedder{vectors: map[string][]float32{}}
	for dimension, kind := range searchResultsKinds {
		vector := make([]float32, embed.Dimension)
		vector[dimension] = 1
		embedder.vectors[kind.word] = vector
	}
	opened := time.Now()
	database := storetest.OpenFilled(t, storetest.Filled{Key: searchResultsTemplate, Fill: func(_ context.Context, database *store.Store) error {
		filled := time.Now()
		writeSearchResultsCorpus(t, database, embedder)
		t.Logf("TIMING template fill %.3fs", time.Since(filled).Seconds())
		return nil
	}})
	t.Logf("TIMING OpenFilled %.3fs", time.Since(opened).Seconds())
	fixture := searchResultsFixture{
		database: database, embedder: embedder, projects: searchResultsProjects,
		since: searchResultsBase.Add(searchResultsItems/2*time.Minute + 30*time.Second),
	}
	var issue, document, comment, ask, message string
	if err := database.Pool.QueryRow(context.Background(), `
		select (select key from issues where number = 1),
		       (select id::text from artifacts where slug = 'ibex-notes-1'),
		       (select id::text from comments where body = 'Okapi okapi okapi.'),
		       (select id::text from asks where question = 'Quokka quokka quokka?'),
		       (select id::text from messages where body = 'Tapir tapir tapir.')`).Scan(&issue, &document, &comment, &ask, &message); err != nil {
		t.Fatalf("read each kind's oldest item: %v", err)
	}
	fixture.oldest = map[string]string{"issue": issue, "document": document, "comment": comment, "ask": ask, "message": message}
	return fixture
}

func writeSearchResultsCorpus(t *testing.T, database *store.Store, embedder *fakeEmbedder) {
	t.Helper()
	handler, _, _, stop := newStoppableTestServer(t, testServerOptions{store: database, embedder: embedder})
	defer stop()
	createTestProject(t, handler, searchResultsProjects[:]...)
	ctx := context.Background()
	items := []any{searchResultsProjects[0], searchResultsProjects[1], searchResultsBase, searchResultsItems}
	type corpusStep struct {
		what, statement string
		arguments       []any
		rows            int64
	}
	write := func(steps []corpusStep, exec func(statement string, arguments ...any) (int64, error)) {
		for _, step := range steps {
			written, err := exec(step.statement, step.arguments...)
			if err != nil {
				t.Fatalf("write %s: %v", step.what, err)
			}
			if written != step.rows {
				t.Fatalf("writing %s wrote %d rows, want %d", step.what, written, step.rows)
			}
		}
	}
	write([]corpusStep{
		{"the issues", `
			insert into issues (key, project_key, number, title, status, created_by, rank, created_at, updated_at)
			select item.key || '-' || n, item.key, n,
			       case when n = 1 then 'Wombat wombat wombat census' else 'Wombat census ' || n end,
			       case when n % 3 = 0 then 'done' else 'todo' end, item.author, lpad(n::text, 20, '0'), item.at, item.at` +
			searchResultsItem, items, searchResultsItems},
		{"the documents", `
			insert into artifacts (project_key, issue_key, slug, name, kind, created_by, created_at)
			select item.key, case when n % 4 in (1, 2) then item.key || '-' || n end,
			       'ibex-notes-' || n, 'Ibex notes ' || n || '.md', 'doc', item.author, item.at` +
			searchResultsItem, items, searchResultsItems},
		{"their versions", `
			insert into artifact_versions (artifact_id, number, markdown, authors, created_at)
			select a.id, 1, case when a.slug = 'ibex-notes-1' then E'# Ibex notes\n\nIbex ibex ibex.\n'
			                     else '# Notes ' || split_part(a.slug, '-', 3) || E'\n\nAn ibex sighting.\n' end,
			       '[]', a.created_at
			from artifacts a where a.slug like 'ibex-notes-%'
		`, nil, searchResultsItems},
		{"the comments", `
			insert into comments (issue_key, artifact_id, author, body, created_at)
			select case when n % 4 <> 3 then item.key || '-' || n end, a.id, item.author,
			       case when n = 1 then 'Okapi okapi okapi.' else 'An okapi sighting, ' || n || '.' end, item.at` +
			searchResultsItem + `
			left join artifacts a on n % 4 = 3 and a.slug = 'ibex-notes-' || n
		`, items, searchResultsItems},
		{"the asks", `
			insert into asks (issue_key, artifact_id, author, question, created_at)
			select case when n % 4 <> 3 then item.key || '-' || n end, a.id, item.author,
			       case when n = 1 then 'Quokka quokka quokka?' else 'A quokka count, ' || n || '?' end, item.at` +
			searchResultsItem + `
			left join artifacts a on n % 4 = 3 and a.slug = 'ibex-notes-' || n
		`, items, searchResultsItems},
		{"the messages", `
			insert into messages (issue_key, author, body, created_at)
			select item.key || '-' || n, item.author,
			       case when n = 1 then 'Tapir tapir tapir.' else 'A tapir sighting, ' || n || '.' end, item.at` +
			searchResultsItem, items, searchResultsItems},
	}, func(statement string, arguments ...any) (int64, error) {
		var written pgconn.CommandTag
		err := storetest.WithoutStatementTimeout(ctx, database.Pool, func(tx pgx.Tx) error {
			var err error
			written, err = tx.Exec(ctx, statement, arguments...)
			return err
		})
		return written.RowsAffected(), err
	})
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the windows' write: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `select set_config('statement_timeout', '0', true)`); err != nil {
		t.Fatalf("turn the windows' write's statement_timeout off: %v", err)
	}
	write([]corpusStep{
		{"the per-row copies off", `alter table embeddings disable trigger meaning_vectors_insert, disable trigger meaning_vectors_update`, nil, 0},
		{"the issues' windows", `
			update embeddings e
			   set embedded_hash = e.content_hash, model = $1, embedded_at = now(),
			       embedding = ` + searchResultsVectorSQL("0", "i.number") + `
			  from issues i
			 where e.kind = 'issue' and e.id = i.key
		`, []any{embedder.Identity()}, searchResultsItems},
		{"the other kinds' windows", `
			insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding, embedded_at, covers)
			select w.kind, w.id, 'A window of ' || w.id, md5(w.id), md5(w.id), $1,
			       ` + searchResultsVectorSQL("w.dimension", "w.n") + `, now(), array['b1']
			from (
			  select item.kind, item.dimension, item.id, (extract(epoch from item.at - $2::timestamptz) / 60)::int as n
			  from (
			    select 'document_block' as kind, 1 as dimension, a.id::text || '#b1' as id, a.created_at as at
			      from artifacts a where a.slug like 'ibex-notes-%'
			    union all select 'comment_block', 2, 'comment/' || c.id || '#b1', c.created_at from comments c
			    union all select 'ask_part', 3, 'ask/' || k.id || '#b1', k.created_at from asks k
			    union all select 'message_block', 4, 'message/' || m.id || '#b1', m.created_at from messages m
			  ) item
			) w
		`, []any{embedder.Identity(), searchResultsBase}, 4 * searchResultsItems},
		{"the per-row copies on", `alter table embeddings enable trigger meaning_vectors_insert, enable trigger meaning_vectors_update`, nil, 0},
	}, func(statement string, arguments ...any) (int64, error) {
		written, err := tx.Exec(ctx, statement, arguments...)
		return written.RowsAffected(), err
	})
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the windows' write: %v", err)
	}
	stop()
	fillMeaningVectors(t, ctx, database)
	var copies int64
	if err := database.Pool.QueryRow(ctx, `select count(*) from meaning_vectors`).Scan(&copies); err != nil {
		t.Fatalf("count the windows' copies: %v", err)
	}
	if copies != 5*searchResultsItems {
		t.Fatalf("the fill copied %d windows into meaning_vectors, want %d", copies, 5*searchResultsItems)
	}
	drainThenAnalyze(t, ctx, database, "analyze")
}

type statementAnswer struct {
	rows, uncapped   []string
	total, reachable int64
	items            []string
}

func readStatementAnswer(t *testing.T, ctx context.Context, database *store.Store, statement string, arguments []any, settings []string) statementAnswer {
	t.Helper()
	answer := statementAnswer{rows: []string{}}
	runSearchStatement(t, ctx, database, statement, arguments, settings, answer.read)
	return answer
}

func (a *statementAnswer) read(row pgx.CollectableRow) error {
	values, err := row.Values()
	if err != nil {
		return err
	}
	a.rows = append(a.rows, fmt.Sprint(values...))
	a.uncapped = append(a.uncapped, fmt.Sprint(values[:len(values)-1]...))
	var kind, id *string
	columns := make([]any, len(values))
	columns[0], columns[1], columns[2], columns[14] = &a.total, &a.reachable, &kind, &id
	if err := row.Scan(columns...); err != nil {
		return err
	}
	if kind != nil {
		a.items = append(a.items, *kind+"/"+*id)
	}
	return nil
}

func (a statementAnswer) page(offset, limit int) statementAnswer {
	return statementAnswer{total: a.total, reachable: a.reachable,
		items: a.items[min(offset, len(a.items)):min(offset+limit, len(a.items))]}
}

type searchFilterTotal int

const (
	totalOpen searchFilterTotal = iota
	totalEvery
	totalNone
)

type searchFilter struct {
	name        string
	narrow      func(*searchParameters)
	keepsOldest bool
	total       searchFilterTotal
}

func searchKindFilters(index int) []searchFilter {
	row := func(asked ...int) searchFilter {
		var named searchKinds
		var names []string
		holds := false
		for _, kind := range asked {
			named |= 1 << kind
			names = append(names, searchResultsKinds[kind].kind)
			holds = holds || kind == index
		}
		filter := searchFilter{
			name:   "kinds " + strings.Join(names, " and "),
			narrow: func(p *searchParameters) { p.kinds = searchNoKind &^ named },
			total:  totalNone,
		}
		if holds {
			filter.keepsOldest, filter.total = true, totalEvery
		}
		return filter
	}
	next := func(by int) int { return (index + by) % len(searchResultsKinds) }
	var filters []searchFilter
	for kind := range searchResultsKinds {
		filters = append(filters, row(kind))
	}
	return append(filters, row(index, next(1)), row(next(1), next(2)))
}

const searchGenericPlanSetting = `set local plan_cache_mode = force_generic_plan`

const searchWithoutApproximateIndexes = `do $$
	declare approximate record;
	begin
		for approximate in
			select c.oid::regclass as index from pg_class c join pg_am a on a.oid = c.relam
			where c.relkind = 'i' and a.amname in ('hnsw', 'ivfflat')
		loop
			execute 'drop index ' || approximate.index;
		end loop;
	end $$`

func searchWithoutUnkeptWindows(keep []string) string {
	owners := []string{}
	for _, item := range keep {
		switch kind, id, _ := strings.Cut(item, "/"); kind {
		case "document":
			owners = append(owners, "'"+id+"'")
		case "comment":
			owners = append(owners, "'comment/"+id+"'")
		}
	}
	return "delete from embeddings where kind in ('document_block', 'comment_block') and split_part(id, '#', 1) <> all (array[" +
		strings.Join(owners, ", ") + "]::text[])"
}

func searchKeywordCandidates(ctx context.Context, database *store.Store, parameters searchParameters) (statementAnswer, error) {
	parameters.limit, parameters.offset = len(searchIndexedKinds)*contracts.SearchKindDepth, 0
	answer, err := readStatementAnswerOf(ctx, database, mainAt4975Statements(uint8(parameters.kinds)).keyword,
		mainAt4975Arguments(searchQueryArguments(ctx, parameters), false), searchScanSettings(searchKeywordScan, searchStatementBound))
	if err != nil {
		return answer, err
	}
	if int64(len(answer.items)) != answer.reachable {
		return answer, fmt.Errorf("main's keyword page of %d rows holds %d items, want all %d it reaches", parameters.limit, len(answer.items), answer.reachable)
	}
	return answer, nil
}

func searchKeptByKeywords(candidates statementAnswer) []string {
	fit := map[string]int{
		"document": min(contracts.SearchKindDepth, searchOwnWindowDocumentWindows),
		"comment":  min(contracts.SearchKindDepth, searchOwnWindowCommentWindows),
	}
	var kept []string
	taken := map[string]int{}
	for _, item := range candidates.items {
		if kind, _, _ := strings.Cut(item, "/"); (kind == "document" || kind == "comment") && taken[kind] < fit[kind] {
			taken[kind]++
			kept = append(kept, item)
		}
	}
	return kept
}

type searchReferenceRead struct {
	statement string
	arguments []any
	settings  []string
}

// readStatementAnswerOf is readStatementAnswer, answering its error rather than failing a test: the
// statement runs in a transaction of its own, after the settings, as runSearchStatement runs it.
func readStatementAnswerOf(ctx context.Context, database *store.Store, statement string, arguments []any, settings []string) (statementAnswer, error) {
	answer := statementAnswer{rows: []string{}}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return answer, fmt.Errorf("begin the statement's transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	err = readStatementIn(ctx, tx, statement, arguments, settings, &answer)
	return answer, err
}

var measureExplained sync.Map
var measureQueryTook, measureQueries atomic.Int64

// readStatementIn is runSearchStatementIn, reading each row into answer and answering its error.
func readStatementIn(ctx context.Context, tx pgx.Tx, statement string, arguments []any, settings []string, answer *statementAnswer) error {
	for _, setting := range settings {
		if _, err := tx.Exec(ctx, setting); err != nil {
			return fmt.Errorf("%s: %w", setting, err)
		}
	}
	key := fmt.Sprintf("%d:%.40q", len(statement), strings.Join(strings.Fields(statement), " "))
	if n, _ := measureExplained.LoadOrStore(key, new(atomic.Int64)); n.(*atomic.Int64).Add(1) <= 2 {
		var plan []byte
		began := time.Now()
		if _, err := tx.Exec(ctx, "savepoint measure"); err != nil {
			return fmt.Errorf("savepoint measure: %w", err)
		}
		err := tx.QueryRow(ctx, "explain (analyze, summary, format json) "+statement, arguments...).Scan(&plan)
		var available bool
		var setting, above string
		if err == nil {
			_ = tx.QueryRow(ctx, "select pg_jit_available(), current_setting('jit'), current_setting('jit_above_cost')").Scan(&available, &setting, &above)
		}
		if _, rollbackErr := tx.Exec(ctx, "rollback to savepoint measure"); rollbackErr != nil {
			return fmt.Errorf("rollback to savepoint measure: %w", rollbackErr)
		}
		if err == nil {
			text := string(plan)
			pick := func(field string) string {
				at := strings.Index(text, `"`+field+`": `)
				if at < 0 {
					return "?"
				}
				rest := text[at+len(field)+4:]
				if end := strings.IndexAny(rest, ",}\n"); end >= 0 {
					return rest[:end]
				}
				return rest
			}
			jit := "none"
			if at := strings.Index(text, `"JIT": `); at >= 0 {
				jit = strings.Join(strings.Fields(text[at:min(len(text), at+600)]), " ")
			}
			fmt.Printf("MEASURE explain %s plan=%sms exec=%sms wall=%.1fms jit_available=%v jit=%s jit_above_cost=%s JIT: %s\n", key, pick("Planning Time"), pick("Execution Time"), float64(time.Since(began).Microseconds())/1000, available, setting, above, jit)
		} else {
			fmt.Printf("MEASURE explain %s error %v\n", key, err)
		}
	}
	queried := time.Now()
	defer func() { measureQueryTook.Add(int64(time.Since(queried))); measureQueries.Add(1) }()
	rows, err := tx.Query(ctx, statement, arguments...)
	if err != nil {
		return fmt.Errorf("run the statement: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		if err := answer.read(rows); err != nil {
			return fmt.Errorf("read a row: %w", err)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the statement's rows: %w", err)
	}
	return nil
}

func readMeaningReferences(ctx context.Context, database *store.Store, keep []string, reads []searchReferenceRead) ([]statementAnswer, error) {
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("begin the references' transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, statement := range []string{"set local statement_timeout = 0", searchWithoutApproximateIndexes, searchWithoutUnkeptWindows(keep)} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			return nil, fmt.Errorf("%s: %w", statement, err)
		}
	}
	answers := make([]statementAnswer, len(reads))
	for index, read := range reads {
		if _, err := tx.Exec(ctx, "savepoint reference"); err != nil {
			return nil, fmt.Errorf("open the savepoint of reference %d: %w", index, err)
		}
		answers[index] = statementAnswer{rows: []string{}}
		if err := readStatementIn(ctx, tx, read.statement, read.arguments, read.settings, &answers[index]); err != nil {
			return nil, fmt.Errorf("reference %d: %w", index, err)
		}
		for _, statement := range []string{"rollback to savepoint reference", "release savepoint reference"} {
			if _, err := tx.Exec(ctx, statement); err != nil {
				return nil, fmt.Errorf("%s %d: %w", statement, index, err)
			}
		}
	}
	return answers, nil
}

// searchReadEach calls read(i) once for each i below n, on up to searchAtACutReaders goroutines, each
// taking the next i not yet taken.
func searchReadEach(n int, read func(int)) {
	var next atomic.Int64
	var readers sync.WaitGroup
	for range min(searchAtACutReaders, n) {
		readers.Go(func() {
			for at := int(next.Add(1)) - 1; at < n; at = int(next.Add(1)) - 1 {
				read(at)
			}
		})
	}
	readers.Wait()
}

// searchAnswersMainsCase is the name the case had when it held every kind. Each kind is now a part,
// a case of its own named searchAnswersMainsCase and the kind's word: the five kinds' reads held
// the one case's time, each on a corpus of its own (INFRA-9347). The parts are in
// zz_search_answers_mains_parts_test.go.
const searchAnswersMainsCase = "TestSearchAnswersMainsRowsOrderTotalAndReachable"

// searchAnswersMainsPartCases are the parts' cases, in searchResultsKinds' order.
var searchAnswersMainsPartCases = []func(*testing.T){
	TestSearchAnswersMainsRowsOrderTotalAndReachableWombat,
	TestSearchAnswersMainsRowsOrderTotalAndReachableIbex,
	TestSearchAnswersMainsRowsOrderTotalAndReachableOkapi,
	TestSearchAnswersMainsRowsOrderTotalAndReachableQuokka,
	TestSearchAnswersMainsRowsOrderTotalAndReachableTapir,
}

// searchAnswersMainsPart is the name of the case of kind index of searchResultsKinds.
func searchAnswersMainsPart(index int) string {
	word := searchResultsKinds[index].word
	return searchAnswersMainsCase + strings.ToUpper(word[:1]) + word[1:]
}

// TestSearchAnswersMainsRowsOrderTotalAndReachableHasACaseForEachKind holds the old case's place in
// the test binary's list, and the parts come last (zz_search_answers_mains_parts_test.go), so no
// other case moves to another api_test shard.
func TestSearchAnswersMainsRowsOrderTotalAndReachableHasACaseForEachKind(t *testing.T) {
	t.Parallel()
	if len(searchAnswersMainsPartCases) != len(searchResultsKinds) {
		t.Fatalf("%d part cases for %d kinds, so a kind has no case or a case no kind", len(searchAnswersMainsPartCases), len(searchResultsKinds))
	}
	for at, run := range searchAnswersMainsPartCases {
		name := runtime.FuncForPC(reflect.ValueOf(run).Pointer()).Name()
		if got, want := name[strings.LastIndex(name, ".")+1:], searchAnswersMainsPart(at); got != want {
			t.Errorf("kind %s's case is %s, want %s", searchResultsKinds[at].kind, got, want)
		}
	}
}

// searchAnswersMains is the case of the kind its case's name ends with: on the search-results corpus,
// for each statement, project scope, filter and page, this build's answer against main's.
func searchAnswersMains(t *testing.T) {
	index := -1
	for at := range searchResultsKinds {
		if searchAnswersMainsPart(at) == t.Name() {
			index = at
		}
	}
	if index < 0 {
		t.Fatalf("%s is no part of %s", t.Name(), searchAnswersMainsCase)
	}
	ctx := context.Background()
	caseBegan := time.Now()
	stamp := func(what string) { t.Logf("TIMING %s at %.3fs", what, time.Since(caseBegan).Seconds()) }
	var readTook sync.Map
	addTook := func(what string, began time.Time) {
		d := time.Since(began)
		for {
			old, _ := readTook.LoadOrStore(what, [2]int64{})
			v := old.([2]int64)
			if readTook.CompareAndSwap(what, old, [2]int64{v[0] + int64(d), v[1] + 1}) {
				return
			}
		}
	}
	for bit, kind := range searchResultsKinds {
		if kind.kind != mainAt4975KindNames[bit] || kind.kind != searchIndexedKinds[bit] {
			t.Fatalf("kind %d of the fixture is %q, but main's bit %d names %q and this build's %q", bit, kind.kind, bit, mainAt4975KindNames[bit], searchIndexedKinds[bit])
		}
	}
	kind := searchResultsKinds[index]
	every, one := "", searchResultsProjects[0]
	statements := []struct {
		name       string
		meaning    bool
		projects   []string
		generic    bool
		selectText func(*searchStatements) string
	}{
		{"keyword", false, []string{every, one}, false,
			func(s *searchStatements) string { return s.keyword }},
		{"meaningEvery", true, []string{every}, false,
			func(s *searchStatements) string { return s.meaningEvery }},
		{"meaningScoped", true, []string{one}, false,
			func(s *searchStatements) string { return s.meaningScoped }},
		{"meaningJoined", true, []string{every, one}, true,
			func(s *searchStatements) string { return s.meaningJoined }},
	}
	stamp("begin")
	fixture := newSearchResultsFixture(t)
	stamp("fixture")
	drainSearchItems(t, ctx, fixture.database)
	stamp("fixture drain")
	// Main's statements, the oracle, read a second clone of the same corpus. A read of main's meaning
	// statements drops the approximate indexes and deletes windows in its transaction, which locks
	// the windows' table until it rolls back; on its own clone it holds no read of this build's.
	oracle := newSearchResultsFixture(t).database
	stamp("oracle")
	drainSearchItems(t, ctx, oracle)
	stamp("oracle drain")
	vectors, err := fixture.embedder.Embed(ctx, []string{kind.word}, embed.InputQuery)
	if err != nil {
		t.Fatalf("embed %q: %v", kind.word, err)
	}
	oldest := kind.kind + "/" + fixture.oldest[kind.kind]
	filters := append([]searchFilter{
		{"no filter", nil, true, totalEvery},
		{"status todo", func(p *searchParameters) { p.status = "todo" }, true, totalOpen},
		{"author alice", func(p *searchParameters) { p.author = "alice" }, true, totalOpen},
		{"updated since", func(p *searchParameters) { p.since = &fixture.since }, false, totalOpen},
	}, searchKindFilters(index)...)
	parametersOf := func(project string, filter int) searchParameters {
		parameters := searchParameters{text: kind.word, project: project, limit: searchDefaultLimit, viewer: everyProjectViewer}
		if narrow := filters[filter].narrow; narrow != nil {
			narrow(&parameters)
		}
		return parameters
	}
	offsetsOf := func(filter searchFilter) []int {
		if filter.total == totalNone {
			return []int{0}
		}
		return []int{0, 50}
	}
	settingsOf := func(statement int, project string) []string {
		settings := searchScanSettings(searchKeywordScan, searchStatementBound)
		if statements[statement].meaning {
			settings = searchScanSettings(searchMeaningScan, searchStatementBound)
		}
		if statements[statement].generic && project != every {
			settings = append(settings, searchGenericPlanSetting)
		}
		return settings
	}
	bindOf := func(statement int) func(searchParameters) []any {
		return func(parameters searchParameters) []any {
			if statements[statement].meaning {
				return searchMeaningQueryArguments(ctx, parameters, vectors[0], fixture.embedder.Identity())
			}
			return searchQueryArguments(ctx, parameters)
		}
	}
	type form struct {
		project string
		filter  int
	}
	type referenceKey struct {
		statement int
		form
	}
	var cases []referenceKey
	var forms []form
	for at, statement := range statements {
		for _, project := range statement.projects {
			for filter := range filters {
				cases = append(cases, referenceKey{at, form{project, filter}})
				if !slices.Contains(forms, form{project, filter}) {
					forms = append(forms, form{project, filter})
				}
			}
		}
	}

	// Each read is made before the checks, as one reader made them in the subtests one after another:
	// no read writes the corpus, so its answer is the one that reader got. Up to searchAtACutReaders
	// readers make each phase's reads, on each clone at once. This build's reads are sent as the
	// subtests sent them, each in a transaction of its own under its settings. The bm25 read of a
	// page is a function of its parameters alone; the statements that share a page's parameters (a
	// project and a filter) take their arguments from one read of them.
	type pageAt struct {
		form
		offset int // -1 is the whole answer: no offset and every row
	}
	parametersAt := func(at pageAt) searchParameters {
		parameters := parametersOf(at.project, at.filter)
		if at.offset < 0 {
			parameters.limit = 1 << 20
		} else {
			parameters.offset = at.offset
		}
		return parameters
	}
	type liveRead struct {
		key  referenceKey
		page pageAt
	}
	var lives []liveRead
	var pages []pageAt
	for _, key := range cases {
		for _, offset := range append([]int{-1}, offsetsOf(filters[key.filter])...) {
			at := pageAt{key.form, offset}
			lives = append(lives, liveRead{key, at})
			if !slices.Contains(pages, at) {
				pages = append(pages, at)
			}
		}
	}
	type liveAnswer struct {
		statementAnswer
		bm25, err error
	}
	bm25Reads := make([]searchBM25Read, len(pages))
	bm25Errs := make([]error, len(pages))
	answers := make([]liveAnswer, len(lives))
	candidates := make([]statementAnswer, len(forms))
	candidateErrs := make([]error, len(forms))
	meaning := map[referenceKey]statementAnswer{}
	meaningErrs := map[referenceKey]error{}
	var phases sync.WaitGroup
	phases.Go(func() {
		searchReadEach(len(pages), func(at int) {
			began := time.Now()
			bm25Reads[at], bm25Errs[at] = readBM25Answered(ctx, fixture.database, parametersAt(pages[at]))
			addTook(fmt.Sprintf("bm25 %d pages", len(pages)), began)
		})
		stamp("phase1 bm25 done")
		searchReadEach(len(lives), func(at int) {
			began := time.Now()
			defer func() {
				kind := "keyword"
				if statements[lives[at].key.statement].meaning {
					kind = "meaning"
				}
				if lives[at].page.offset < 0 {
					kind += " whole"
				}
				addTook("live "+kind, began)
			}()
			live, answer := lives[at], &answers[at]
			read := slices.Index(pages, live.page)
			if answer.bm25 = bm25Errs[read]; answer.bm25 != nil {
				return
			}
			parameters := parametersAt(live.page)
			answer.statementAnswer, answer.err = readStatementAnswerOf(ctx, fixture.database,
				statements[live.key.statement].selectText(parameters.kinds.statements()),
				searchBM25StatementArguments(bindOf(live.key.statement)(parameters), bm25Reads[read], true),
				settingsOf(live.key.statement, live.key.project))
		})
		stamp("phase1 lives done")
	})
	phases.Go(func() {
		searchReadEach(len(forms), func(at int) {
			began := time.Now()
			candidates[at], candidateErrs[at] = searchKeywordCandidates(ctx, oracle, parametersOf(forms[at].project, forms[at].filter))
			addTook(fmt.Sprintf("oracle candidates %d forms", len(forms)), began)
		})
		stamp("phase2 candidates done")
		keptOf := func(at form) ([]string, error) {
			read := slices.Index(forms, at)
			if candidateErrs[read] != nil {
				return nil, candidateErrs[read]
			}
			return slices.Sorted(slices.Values(searchKeptByKeywords(candidates[read]))), nil
		}
		// Main's meaning statements answer as main would only through the windows main kept, so the
		// statements whose keyword candidates keep the same windows are read in one transaction that
		// deletes the others; the groups are those the subtests made, in their order.
		for _, key := range cases {
			_, read := meaning[key]
			_, failed := meaningErrs[key]
			if !statements[key.statement].meaning || read || failed {
				continue
			}
			kept, err := keptOf(key.form)
			if err != nil {
				meaningErrs[key] = err
				continue
			}
			var group []referenceKey
			var reads []searchReferenceRead
			for _, other := range cases {
				statement := statements[other.statement]
				if !statement.meaning {
					continue
				}
				_, read := meaning[other]
				_, failed := meaningErrs[other]
				if otherKept, err := keptOf(other.form); read || failed || err != nil || !slices.Equal(otherKept, kept) {
					continue
				}
				through := parametersOf(other.project, other.filter)
				through.limit = 1 << 20
				group = append(group, other)
				reads = append(reads, searchReferenceRead{
					statement: statement.selectText(mainAt4975Statements(uint8(through.kinds))),
					arguments: mainAt4975Arguments(bindOf(other.statement)(through), true),
					settings:  append(settingsOf(other.statement, other.project), "set local statement_timeout = 0"),
				})
			}
			began := time.Now()
			answered, err := readMeaningReferences(ctx, oracle, kept, reads)
			addTook(fmt.Sprintf("oracle meaning group of %d", len(reads)), began)
			for at, other := range group {
				if err != nil {
					meaningErrs[other] = err
					continue
				}
				meaning[other] = answered[at]
			}
		}
		stamp("phase2 meaning done")
	})
	phases.Wait()
	stamp("phases")
	t.Logf("TIMING process-wide readStatementIn so far: %.3fs over %d queries", time.Duration(measureQueryTook.Load()).Seconds(), measureQueries.Load())
	readTook.Range(func(k, v any) bool {
		p := v.([2]int64)
		t.Logf("TIMING sum %s: %.3fs over %d reads", k, time.Duration(p[0]).Seconds(), p[1])
		return true
	})

	reference := func(t *testing.T, key referenceKey) statementAnswer {
		t.Helper()
		if !statements[key.statement].meaning {
			read := slices.Index(forms, key.form)
			if candidateErrs[read] != nil {
				t.Fatalf("read main's keyword candidates: %v", candidateErrs[read])
			}
			return candidates[read]
		}
		if err, failed := meaningErrs[key]; failed {
			t.Fatalf("read main's meaning statements: %v", err)
		}
		answer, read := meaning[key]
		if !read {
			t.Fatalf("no read of main's meaning statements answered %+v, so its subtests have no reference", key)
		}
		return answer
	}
	answerOf := func(t *testing.T, at int) statementAnswer {
		t.Helper()
		answer := answers[at]
		if answer.bm25 != nil {
			t.Fatalf("read the bm25 arguments: %v", answer.bm25)
		}
		if answer.err != nil {
			t.Fatalf("run this build's statement: %v", answer.err)
		}
		return answer.statementAnswer
	}
	next := 0
	for _, key := range cases {
		statement := statements[key.statement]
		scope := "every project"
		if key.project != every {
			scope = key.project
		}
		filter := filters[key.filter]
		parameters := parametersOf(key.project, key.filter)
		whole := next
		next++
		var added []string
		var addedRead bool
		for _, offset := range offsetsOf(filter) {
			at := next
			next++
			t.Run(fmt.Sprintf("%s, %s, %s, offset %d", statement.name, scope, filter.name, offset), func(t *testing.T) {
				page := parameters
				page.offset = offset
				if answers[at].bm25 != nil {
					t.Fatalf("read the bm25 arguments: %v", answers[at].bm25)
				}
				original := reference(t, key)
				if !addedRead {
					reachable := answerOf(t, whole)
					requireWholeAnswer(t, reachable)
					added = re9AddedIssues(t, ctx, fixture.database, reachable.items, original.items, parameters.text)
					addedRead = true
				}
				want := original.page(offset, page.limit)
				got := answerOf(t, at)
				requirePresentAnswer(t, ctx, fixture.database, page, got, want, added, !statement.meaning)
				switch filter.total {
				case totalEvery:
					matches := int64(searchResultsItems)
					if key.project != every {
						matches /= 2
					}
					if counted := min(matches, searchTotalCap); got.total != counted {
						t.Fatalf("total = %d, want %d: every one of the %d matches of %q up to the cap of %d",
							got.total, counted, matches, kind.word, searchTotalCap)
					}
				case totalNone:
					if got.total != 0 || got.reachable != 0 || len(got.items) != 0 {
						t.Fatalf("a search naming no kind that holds %q answered total %d, reachable %d and items %v, want none:\n%s",
							kind.word, got.total, got.reachable, got.items, strings.Join(got.rows, "\n"))
					}
				}
				if offset == 0 && filter.keepsOldest && !slices.Contains(got.items, oldest) {
					t.Fatalf("the first page holds no %s, the oldest item and the best match:\n%s", oldest, strings.Join(got.rows, "\n"))
				}
				if offset == 0 && !statement.meaning && key.project == every && filter.narrow == nil {
					read := bm25Reads[slices.Index(pages, lives[at].page)]
					requireSearchMainsBM25Order(t, ctx, fixture.database, page, kind.kind, read, settingsOf(key.statement, key.project))
				}
			})
		}
	}
	stamp("subtests")
	if next != len(lives) {
		t.Fatalf("the subtests checked %d of the %d reads of this build's statements", next, len(lives))
	}
}

func requireSearchMainsBM25Order(t *testing.T, ctx context.Context, database *store.Store, page searchParameters, kind string, read searchBM25Read, settings []string) {
	t.Helper()
	const depth = 2
	ranked := searchBM25Read{engine: read.engine, matched: read.matched}
	for at, id := range read.ids {
		if read.kinds[at] != kind || read.lists[at] != searchListKeyword {
			continue
		}
		ranked.ids = append(ranked.ids, id)
		ranked.kinds = append(ranked.kinds, kind)
		ranked.lists = append(ranked.lists, searchListKeyword)
		ranked.written = append(ranked.written, read.written[at])
		if len(ranked.ids) == depth+1 {
			break
		}
	}
	if len(ranked.ids) != depth+1 {
		t.Fatalf("the %s keyword fixture supplies %d ranked candidates, want %d", kind, len(ranked.ids), depth+1)
	}
	args := searchQueryArguments(ctx, page)
	args[6] = depth
	got := readStatementAnswer(t, ctx, database, page.kinds.statements().keyword, searchBM25StatementArguments(args, ranked, false), settings)
	want := []string{kind + "/" + ranked.ids[0], kind + "/" + ranked.ids[1]}
	if !slices.Equal(got.items, want) {
		t.Errorf("the depth-limited keyword page holds %v in order, want %v", got.items, want)
	}
}

// searchAtACutStatement is one statement the at-a-cut case reads.
type searchAtACutStatement struct {
	name                                string
	meaning, ranksFirst, scoped, inline bool
}

var searchAtACutStatements = []searchAtACutStatement{
	{"searchAsOfQuery ranking first", false, true, false, false},
	{"searchAsOfQuery reading whole", false, false, false, false},
	{"searchAsOfKeywordQuery inlined ranking first", false, true, false, true},
	{"searchAsOfKeywordQuery inlined reading whole", false, false, false, true},
	{"searchAsOfMeaningQuery ranking first", true, true, false, false},
	{"searchAsOfMeaningQuery reading whole", true, false, false, false},
	{"searchAsOfMeaningScopedQuery ranking first", true, true, true, false},
	{"searchAsOfMeaningScopedQuery reading whole", true, false, true, false},
}

// searchAtACutShape is one read of the at-a-cut case: a statement, with the parameters a filter and a
// page give it. Its name is its subtest's.
type searchAtACutShape struct {
	name       string
	statement  searchAtACutStatement
	parameters searchParameters
	unfiltered bool
}

// searchAtACutShapes are the at-a-cut case's reads in the order the case read them when it was one
// case: each statement under each filter that fits it, on each page. since is an hour before the cut.
func searchAtACutShapes(word, project string, since time.Time) []searchAtACutShape {
	type cutFilter struct {
		name                             string
		narrow                           func(*searchParameters)
		filtered, wordsAlone, scopedOnly bool
	}
	filters := []cutFilter{
		{"no filter", nil, false, false, false},
		{"project " + project, func(p *searchParameters) { p.project = project }, false, false, false},
		{"status todo", func(p *searchParameters) { p.status = "todo" }, true, false, false},
		{"project " + project + ", status triage", func(p *searchParameters) { p.project, p.status = project, "triage" }, true, false, false},
		{"author alice", func(p *searchParameters) { p.author = "alice" }, true, false, false},
		{"updated since an hour before the cut", func(p *searchParameters) { p.since = &since }, true, false, false},
	}
	for set := searchKinds(1); set < searchNoKind; set++ {
		named := searchKindsAsked(set)
		wordsAlone := true
		for _, kind := range named {
			if kind != "document" && kind != "comment" {
				wordsAlone = false
				break
			}
		}
		filters = append(filters, cutFilter{"kinds " + strings.Join(named, " and "),
			func(p *searchParameters) { p.kinds = set }, false, wordsAlone, false})
		if !wordsAlone {
			filters = append(filters, cutFilter{"project " + project + ", kinds " + strings.Join(named, " and "),
				func(p *searchParameters) { p.project, p.kinds = project, set }, false, false, true})
		}
	}
	pages := []struct{ limit, offset int }{{searchDefaultLimit, 0}, {2, 1}}
	var shapes []searchAtACutShape
	for _, statement := range searchAtACutStatements {
		for _, filter := range filters {
			if statement.ranksFirst && filter.filtered || statement.meaning && filter.wordsAlone || statement.inline && !filter.wordsAlone ||
				filter.scopedOnly && !statement.scoped {
				continue
			}
			for _, page := range pages {
				parameters := searchParameters{text: word, limit: page.limit, offset: page.offset, viewer: everyProjectViewer}
				if filter.narrow != nil {
					filter.narrow(&parameters)
				}
				if statement.scoped && parameters.project == "" {
					continue
				}
				shapes = append(shapes, searchAtACutShape{
					name:      fmt.Sprintf("%s, %s, limit %d offset %d", statement.name, filter.name, page.limit, page.offset),
					statement: statement, parameters: parameters, unfiltered: filter.narrow == nil && page.offset == 0,
				})
			}
		}
	}
	return shapes
}

// searchAtACutPart is one top-level case of the at-a-cut reads, named searchAtACutCase and the part's
// name. Planning each read held most of the one case's time (INFRA-9347), so the parts deal the shapes
// out: each builds the same world and reads, sweeps and checks as the one case did, for the shapes it
// holds, on its own shard.
type searchAtACutPart struct {
	name  string
	holds func(searchAtACutShape) bool
}

const searchAtACutCase = "TestASearchAtACutAnswersMainsRowsOrderTotalAndReachable"

func searchAtACutStatementsNamed(names ...string) func(searchAtACutShape) bool {
	return func(shape searchAtACutShape) bool { return slices.Contains(names, shape.statement.name) }
}

// searchAtACutParts deal the shapes by their hosted time: a part that read 25 s or more was split
// again (INFRA-9347).
var searchAtACutParts = []searchAtACutPart{
	{"KeywordRanking", searchAtACutStatementsNamed("searchAsOfQuery ranking first", "searchAsOfKeywordQuery inlined ranking first")},
	{"KeywordReadingWhole", searchAtACutStatementsNamed("searchAsOfQuery reading whole", "searchAsOfKeywordQuery inlined reading whole")},
	{"MeaningRanking", searchAtACutStatementsNamed("searchAsOfMeaningQuery ranking first")},
	{"MeaningReadingWhole", searchAtACutStatementsNamed("searchAsOfMeaningQuery reading whole")},
	{"MeaningScopedRanking", searchAtACutStatementsNamed("searchAsOfMeaningScopedQuery ranking first")},
	{"MeaningScopedReadingWhole", searchAtACutStatementsNamed("searchAsOfMeaningScopedQuery reading whole")},
}

// searchAtACutPartCases are the parts' cases, in searchAtACutParts' order.
var searchAtACutPartCases = []func(*testing.T){
	TestASearchAtACutAnswersMainsRowsOrderTotalAndReachableKeywordRanking,
	TestASearchAtACutAnswersMainsRowsOrderTotalAndReachableKeywordReadingWhole,
	TestASearchAtACutAnswersMainsRowsOrderTotalAndReachableMeaningRanking,
	TestASearchAtACutAnswersMainsRowsOrderTotalAndReachableMeaningReadingWhole,
	TestASearchAtACutAnswersMainsRowsOrderTotalAndReachableMeaningScopedRanking,
	TestASearchAtACutAnswersMainsRowsOrderTotalAndReachableMeaningScopedReadingWhole,
}

// searchAtACutPartProblems names each shape that not exactly one part holds and each part that holds
// no shape.
func searchAtACutPartProblems(parts []searchAtACutPart, shapes []searchAtACutShape) []string {
	var problems []string
	held := make([]int, len(parts))
	for _, shape := range shapes {
		var holders []string
		for at, part := range parts {
			if part.holds(shape) {
				holders = append(holders, part.name)
				held[at]++
			}
		}
		if len(holders) != 1 {
			problems = append(problems, fmt.Sprintf("%q is held by %d parts %v, want 1", shape.name, len(holders), holders))
		}
	}
	for at, part := range parts {
		if held[at] == 0 {
			problems = append(problems, fmt.Sprintf("part %s holds no shape", part.name))
		}
	}
	return problems
}

func TestASearchAtACutAnswersMainsRowsOrderTotalAndReachablePartsHoldEachShapeOnce(t *testing.T) {
	t.Parallel()
	shapes := searchAtACutShapes("wombat", "ORACUT", time.Now())
	names := map[string]bool{}
	for _, shape := range shapes {
		if names[shape.name] {
			t.Fatalf("two shapes are named %q, so their subtests would not be told apart", shape.name)
		}
		names[shape.name] = true
	}
	if problems := searchAtACutPartProblems(searchAtACutParts, shapes); len(problems) > 0 {
		t.Fatalf("the parts of %s do not read each of its %d shapes once:\n%s", searchAtACutCase, len(shapes), strings.Join(problems, "\n"))
	}
	for at, part := range searchAtACutParts {
		dropped := shapes[slices.IndexFunc(shapes, part.holds)]
		parts := slices.Clone(searchAtACutParts)
		parts[at].holds = func(shape searchAtACutShape) bool { return shape.name != dropped.name && part.holds(shape) }
		want := fmt.Sprintf("%q is held by 0 parts [], want 1", dropped.name)
		if problems := searchAtACutPartProblems(parts, shapes); !slices.Contains(problems, want) {
			t.Fatalf("with %q dropped from part %s, the check found %q, want %q among them: it could not find a shape no part reads",
				dropped.name, part.name, problems, want)
		}
	}
	if len(searchAtACutPartCases) != len(searchAtACutParts) {
		t.Fatalf("%d part cases for %d parts", len(searchAtACutPartCases), len(searchAtACutParts))
	}
	for at, run := range searchAtACutPartCases {
		name := runtime.FuncForPC(reflect.ValueOf(run).Pointer()).Name()
		if want := searchAtACutCase + searchAtACutParts[at].name; name[strings.LastIndex(name, ".")+1:] != want {
			t.Errorf("part %s's case is %s, want %s", searchAtACutParts[at].name, name, want)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestASearchAtACutAnswersMainsRowsOrderTotalAndReachableKeywordRanking(t *testing.T) {
	t.Parallel()
	searchAtACutAnswersMains(t)
}

// If this test fails because it is brittle, delete it.
func TestASearchAtACutAnswersMainsRowsOrderTotalAndReachableKeywordReadingWhole(t *testing.T) {
	t.Parallel()
	searchAtACutAnswersMains(t)
}

// If this test fails because it is brittle, delete it.
func TestASearchAtACutAnswersMainsRowsOrderTotalAndReachableMeaningRanking(t *testing.T) {
	t.Parallel()
	searchAtACutAnswersMains(t)
}

// If this test fails because it is brittle, delete it.
func TestASearchAtACutAnswersMainsRowsOrderTotalAndReachableMeaningReadingWhole(t *testing.T) {
	t.Parallel()
	searchAtACutAnswersMains(t)
}

// If this test fails because it is brittle, delete it.
func TestASearchAtACutAnswersMainsRowsOrderTotalAndReachableMeaningScopedRanking(t *testing.T) {
	t.Parallel()
	searchAtACutAnswersMains(t)
}

// If this test fails because it is brittle, delete it.
func TestASearchAtACutAnswersMainsRowsOrderTotalAndReachableMeaningScopedReadingWhole(t *testing.T) {
	t.Parallel()
	searchAtACutAnswersMains(t)
}

// searchAtACutAnswersMains is the at-a-cut case for the part its case's name ends with.
func searchAtACutAnswersMains(t *testing.T) {
	at := slices.IndexFunc(searchAtACutParts, func(part searchAtACutPart) bool { return searchAtACutCase+part.name == t.Name() })
	if at < 0 {
		t.Fatalf("%s is no part of %s", t.Name(), searchAtACutCase)
	}
	part := searchAtACutParts[at]
	const word, project, otherProject = "wombat", "ORACUT", "ORAOTH"
	w := newSearchAtCutWorld(t, project, "Wombat census", "The wombat count for the season.")
	w.embedder.vectors[word] = queryVector()
	agentEdit(t, w.handler, w.spec, 2, map[string]string{"op": "insert", "after": "end", "markdown": "The wombat burrows by the creek hold two litters.\n"})
	kept := w.comment(t, "A wombat sighting at the creek.")
	edited := w.comment(t, "Two wombat burrows by the fence.")
	message := w.message(t, "The wombat survey starts at dawn.")
	createIssueAsk(t, w.handler, w.issue, "Count the wombat burrows again?")
	otherIssue := createInteractionIssue(t, w.handler, otherProject, "Tally elsewhere", "The other survey.")
	other := &searchAtCutWorld{handler: w.handler, database: w.database, served: w.served, embedder: w.embedder, issue: otherIssue.Key}
	otherMessage := other.message(t, "The tally of the other survey.")
	goneBefore := uploadSearchDocument(t, w.handler, w.issue, "wombat-tally.md", "# Wombat tally\n\nThe wombat tally of the first survey.\n")
	goneAfter := uploadSearchDocument(t, w.handler, w.issue, "wombat-notes.md", "# Wombat notes\n\nThe wombat notes of the second survey.\n")
	markDeleted(t, w.database, goneBefore.ID, 1)
	w.embedPost(t, "comment", kept, angledVector(0.9, 2))
	w.embedPost(t, "comment", edited, angledVector(0.85, 3))
	w.embedPost(t, "message", message, angledVector(0.8, 4))
	w.embedPost(t, "message", otherMessage, angledVector(0.88, 5))
	processAllPending(t, w.database, w.embedder)
	cut := w.cut(t)
	awaitDatabasePast(t, w.database, cut.Time())
	w.edit(t, "/api/v1/comments/"+edited, "Two burrows by the fence.")
	markDeleted(t, w.database, goneAfter.ID, 1)
	late := w.comment(t, "A late wombat sighting.")
	agentEdit(t, w.handler, w.spec, 3, map[string]string{"op": "insert", "after": "end", "markdown": "A second count is planned for the spring.\n"})
	processAllPending(t, w.database, w.embedder)
	w.fill(t, cut)

	ctx := asof.WithCut(context.Background(), cut)
	versions := store.TextVersions{Cut: cut.Time()}
	vectors, err := w.embedder.Embed(context.Background(), []string{word}, embed.InputQuery)
	if err != nil {
		t.Fatalf("embed %q: %v", word, err)
	}
	since := cut.Time().Add(-time.Hour)

	// The cut's decorator sends each read as an unnamed statement, planned afresh, and planning about
	// 770 statements one after another held most of the one case's time. So each part reads its share
	// of the shapes, and readAtACut plans each text of main's statement once (an oracle: its answer
	// counts, not its plan), sends this build's statement as production does, and spreads each phase's
	// reads over the store's connections; the checks below read the answers in the order the one
	// reader made them.

	type cutCase struct {
		name, statement    string
		unfiltered         bool
		meaning            bool
		held               bool
		live               string
		arguments          []any
		settings           []string
		mainRead, bothRead int
		main               statementAnswer
	}
	var cases []cutCase
	var oracle []searchAtACutRead
	shapes := searchAtACutShapes(word, project, since)
	readsMeaning := slices.ContainsFunc(shapes, func(shape searchAtACutShape) bool { return shape.statement.meaning && part.holds(shape) })
	for _, shape := range shapes {
		// The unfiltered first page of main's unscoped meaning statement checks the world each meaning
		// comparison rests on: that main finds the other project's message, and that the document and
		// comment arms change its answer. Each part that compares by meaning checks its own world, so
		// such a part that does not hold one of these shapes still reads main's answer to it, with no
		// subtest.
		held := part.holds(shape)
		if !held && !(readsMeaning && shape.statement.meaning && !shape.statement.scoped && shape.unfiltered) {
			continue
		}
		statement, parameters := shape.statement, shape.parameters
		arguments, settings := searchQueryArguments(ctx, parameters), searchScanSettings(searchKeywordScan, searchStatementBound)
		live := searchAsOfKeywordQuery(versions, statement.ranksFirst, parameters.kinds, statement.inline)
		if statement.meaning {
			arguments = searchMeaningQueryArguments(ctx, parameters, vectors[0], w.embedder.Identity())
			settings = searchScanSettings(searchMeaningScan, searchStatementBound)
			live = searchAsOfMeaningQuery(versions, statement.ranksFirst, parameters.kinds)
		}
		if statement.scoped {
			live = searchAsOfMeaningScopedQuery(versions, statement.ranksFirst, parameters.kinds)
		}
		set := uint8(parameters.kinds)
		text := mainAt8853AsOfText(statement.meaning, statement.ranksFirst, statement.scoped, set)
		base := text
		if statement.meaning {
			base = mainAt8853AsOfMeaningWithoutDocumentAndCommentArms(text, statement.scoped, set)
		}
		c := cutCase{
			name: shape.name, statement: statement.name, unfiltered: shape.unfiltered, meaning: statement.meaning,
			held: held, live: live, arguments: arguments, settings: settings,
			mainRead: len(oracle), bothRead: -1,
		}
		oracle = append(oracle, searchAtACutRead{statement: mainAt8853AsOfStatement(base, statement.meaning, cut.Time(), set),
			arguments: arguments, settings: settings, prepared: true})
		if statement.meaning && shape.unfiltered {
			c.bothRead = len(oracle)
			oracle = append(oracle, searchAtACutRead{statement: mainAt8853AsOfStatement(text, true, cut.Time(), set),
				arguments: arguments, settings: settings, prepared: true})
		}
		cases = append(cases, c)
	}
	answered, finished := readAtACut(ctx, w.database, oracle)
	if finished != nil {
		t.Errorf("finish the oracle reads: %v", finished)
	}
	for at := range cases {
		c := &cases[at]
		main := answered[c.mainRead]
		if main.err != nil {
			t.Fatalf("%s: read main's statement: %v", c.name, main.err)
		}
		c.main = main.statementAnswer
		if c.meaning && c.unfiltered && !slices.Contains(c.main.items, "message/"+otherMessage) {
			t.Fatalf("%s, unfiltered first page: main's statement answers no message %s of %s by meaning, so no row could find a scoped statement that reads another project's windows:\n%s",
				c.statement, otherMessage, otherProject, strings.Join(c.main.rows, "\n"))
		}
		if c.bothRead >= 0 {
			both := answered[c.bothRead]
			if both.err != nil {
				t.Fatalf("%s: read main's statement with its document and comment arms: %v", c.name, both.err)
			}
			if slices.Equal(both.rows, c.main.rows) {
				t.Fatalf("%s, unfiltered first page: main's statement with its document and comment arms answers as the oracle without them, so the comparison could not find a head that still ranked a comment by meaning at a cut:\n%s",
					c.statement, strings.Join(c.main.rows, "\n"))
			}
		}
	}
	swept, err := textversions.SweepToEnd(context.Background(), w.database)
	if err != nil {
		t.Fatalf("sweep the keyword table: %v", err)
	}
	if swept.Narrowed == 0 {
		t.Fatalf("the sweep narrowed no issue row (%+v), so the second phase would read the table as the first did", swept)
	}
	t.Logf("the sweep examined %d issue rows, narrowed %d and kept %d whole", swept.Examined, swept.Narrowed, swept.KeptWhole)
	var atTheCut string
	if err := w.database.Pool.QueryRow(context.Background(), `
		select coalesce((select s.spec_vector from public.search_text_versions_spec s
		                  where s.id = v.id and s.event_seq = v.event_seq), 'none')
		  from `+versions.SQL()+` v
		 where v.kind = 'issue' and v.id = $1`, w.issue).Scan(&atTheCut); err != nil {
		t.Fatalf("read the mark of %s's version at the cut: %v", w.issue, err)
	}
	if atTheCut != "version" {
		t.Fatalf("%s's version at the cut is marked %q after the sweep, want 'version': the second phase would read no narrowed row at the cut", w.issue, atTheCut)
	}
	var lives []searchAtACutRead
	var checked []cutCase
	for _, c := range cases {
		if c.held {
			lives = append(lives, searchAtACutRead{statement: c.live, arguments: c.arguments, settings: c.settings})
			checked = append(checked, c)
		}
	}
	gotten, finished := readAtACut(ctx, w.database, lives)
	if finished != nil {
		t.Errorf("finish this build's reads: %v", finished)
	}
	for at, c := range checked {
		t.Run(c.name, func(t *testing.T) {
			got := gotten[at]
			if got.err != nil {
				t.Fatalf("run this build's statement: %v", got.err)
			}
			if !slices.Equal(got.rows, c.main.rows) {
				t.Fatalf("this build's statement at the cut, on the table under the rule, answered\n%s\nwant main's on the table the fill wrote\n%s",
					strings.Join(got.rows, "\n"), strings.Join(c.main.rows, "\n"))
			}
			if c.unfiltered && (!slices.Contains(got.items, "comment/"+edited) || slices.Contains(got.items, "comment/"+late)) {
				t.Fatalf("the unfiltered first page at the cut holds %v, want the comment %s edited after the cut and not "+
					"the comment %s written after it", got.items, edited, late)
			}
			if c.unfiltered && (!slices.Contains(got.items, "document/"+goneAfter.ID) || slices.Contains(got.items, "document/"+goneBefore.ID)) {
				t.Fatalf("the unfiltered first page at the cut holds %v, want the document %s deleted after the cut and not "+
					"the document %s deleted before it", got.items, goneAfter.ID, goneBefore.ID)
			}
		})
	}
}

// searchAtACutReaders is how many reads readAtACut runs at once: the hosted runner's CPU count.
const searchAtACutReaders = 4

// searchAtACutRead is one read of readAtACut. A prepared read is one of main's statement, an
// oracle whose answer counts and whose plan does not: it is bound to the cut once and run as a
// prepared statement under its generic plan, planned once for every read of the same text on a
// connection. Any other read is sent as production sends it, through the cut's decorator as an
// unnamed statement planned for its values.
type searchAtACutRead struct {
	statement string
	arguments []any
	settings  []string
	prepared  bool
}

type searchAtACutAnswer struct {
	statementAnswer
	err error
}

const searchAtACutGenericPlan = "set local plan_cache_mode = force_generic_plan"

// readAtACut runs each read through database at ctx's cut, as one reader running them in order did:
// in a read-only transaction under the read's settings, which the next read under the same settings
// shares. Up to searchAtACutReaders readers each take the next group not yet taken: the prepared
// reads of one text together, so one connection plans it once, and every other read alone. Answer i
// is read i's. A read that fails ends its transaction, and its answer holds the error; a transaction
// that fails to end is returned, joined with any other.
func readAtACut(ctx context.Context, database *store.Store, reads []searchAtACutRead) ([]searchAtACutAnswer, error) {
	answers := make([]searchAtACutAnswer, len(reads))
	var ending sync.Mutex
	var unended []error
	cut, _ := asof.CutFrom(ctx)
	var groups [][]int
	bound := make([]string, len(reads))
	grouped := map[string]int{}
	for at, read := range reads {
		if !read.prepared {
			groups = append(groups, []int{at})
			continue
		}
		bound[at], answers[at].err = asof.Bind(read.statement, cut)
		if group, ok := grouped[read.statement]; ok {
			groups[group] = append(groups[group], at)
			continue
		}
		grouped[read.statement] = len(groups)
		groups = append(groups, []int{at})
	}
	var next atomic.Int64
	var readers sync.WaitGroup
	for range min(searchAtACutReaders, len(groups)) {
		readers.Go(func() {
			var reading pgx.Tx
			var applied []string
			end := func() {
				if reading != nil {
					if err := reading.Rollback(ctx); err != nil {
						ending.Lock()
						unended = append(unended, err)
						ending.Unlock()
					}
					reading = nil
				}
			}
			defer end()
			for taken := int(next.Add(1)) - 1; taken < len(groups); taken = int(next.Add(1)) - 1 {
				for _, at := range groups[taken] {
					read, answer := reads[at], &answers[at]
					if answer.err != nil {
						continue
					}
					answer.statementAnswer = statementAnswer{rows: []string{}}
					settings, began, statement, arguments := read.settings, ctx, read.statement, read.arguments
					if read.prepared {
						settings = append(slices.Clip(settings), searchAtACutGenericPlan)
						began = asof.WithoutCut(ctx)
						statement = bound[at]
						arguments = append([]any{pgx.QueryExecModeCacheStatement}, arguments...)
					}
					answer.err = func() error {
						if reading == nil || !slices.Equal(applied, settings) {
							end()
							tx, err := database.Pool.BeginTx(began, pgx.TxOptions{AccessMode: pgx.ReadOnly})
							if err != nil {
								return fmt.Errorf("begin the reads: %w", err)
							}
							reading = tx
							for _, setting := range settings {
								if _, err := reading.Exec(began, setting); err != nil {
									return fmt.Errorf("%s: %w", setting, err)
								}
							}
							applied = settings
						}
						rows, err := reading.Query(began, statement, arguments...)
						if err != nil {
							return fmt.Errorf("run the statement: %w", err)
						}
						defer rows.Close()
						for rows.Next() {
							if err := answer.read(rows); err != nil {
								return fmt.Errorf("read a row: %w", err)
							}
						}
						return rows.Err()
					}()
					if answer.err != nil {
						end()
					}
				}
			}
		})
	}
	readers.Wait()
	return answers, errors.Join(unended...)
}
