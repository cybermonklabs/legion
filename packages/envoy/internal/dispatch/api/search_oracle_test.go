package api

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
)

// This file holds search's statements as main ran them at commit 497581c7, frozen for this
// change: the keyword statement searchQuery, search's three meaning statements, the related-item
// check's meaning statement of one project, and the meaning document arm of search's three
// apart, and the rule main builds each of them for a set of kinds with (mainAt4975Statement).
// Their meaning document arm reads each document's latest version through a lateral over
// artifact_versions for its date, and they are the before side this change is held to: the plan
// tests fail on them, the measurement reads them beside the head's, and the equality tests hold
// the head's statements to their answers.
//
// Main's statements moved after df18d9be, the earlier base commit, so this file was
// frozen again at main's commit 497581c7: cybermonklabs/legion#3125 changed the headline window
// the page tail selects and added the kinds a search can leave out, and #3512 made the comment,
// ask and message arms' updated_since filters read coalesce(edited_at, created_at).
//
// The base was then moved to main's commit 588af9ce, and main's statements of the present did not
// move with it: each of the 32 sets' four statements and each statement of the related-item check
// that main builds at 588af9ce is byte for byte the text it built at 497581c7, so the mainAt4975
// texts are main's at 588af9ce as well and keep their names. A search at a past time runs
// statements of its own: searchAsOfQuery, searchAsOfMeaningQuery and searchAsOfMeaningScopedQuery.
// They were frozen at main's commit 5b6049e0, after main made their document keyword arms leave
// out a document its delete marked at the cut, and frozen again at main's commit 88530c67, with the
// prefix mainAt8853 (mainAt8853AsOfText, mainAt8853AsOfStatement): main had changed the page
// those three statements share, which now selects the headline window's start and, from a lateral
// of its own, the whole text behind a snippet and an ask's authored pieces, under two parameters
// after the caller's viewer (whether the search reads display trees, and its cut). Every other
// piece is the text main built at 5b6049e0. A search at a past time now leaves the document and
// comment meaning arms out: its meaning statements are held to main's less exactly those two arms
// (mainAt8853AsOfMeaningWithoutDocumentAndCommentArms), and a search whose kinds are documents,
// comments or both runs the keyword statement, which is held to main's keyword statement.
//
// Every piece is written out, including the ones the package builds in Go: refs' visibility
// predicate (refs.VisibleKind, refs.VisibleEnd) over each statement's own credential parameter,
// store.CanonicalUUID's and store.CastableUUID's casts, askBlockNodeSQL, searchWindowLimit's
// `limit 1000`, searchFusedSQL's weights and searchQOpener's parameter numbers. Nothing here
// calls the package's builders, since an oracle built from them would move with the change it
// is the oracle of. A piece several statements share is one constant, written once. Each
// statement of the present is the concatenation of its pieces in the order the package's builders
// join them, and each statement at a cut is composed from its pieces for a set of kinds and a
// project scope as main's builders compose it (mainAt8853AsOfText), so every byte of every
// statement is in this file.
//
// The one piece that is not main's text is the headline's columns (mainHeadlineColumns), since
// the columns a hit carries grew and headlineOptions ($5) no longer holds the sentinels.
//
// These are not the main* oracles of document_search_oracle_test.go, which are the release
// before document_search and keep their names; the mainAt4975 and mainAt8853 prefixes say whose
// these are. They are frozen: they never follow an edit to the package's statements, since that
// edit is what they exist to be compared with.
//
// The end of the file is R3's two oracle tests. TestSearchAnswersMainsRowsOrderTotalAndReachable
// holds search's four statements to main's, for every set of kinds a request can name, over a
// corpus whose word matches more items of each kind than any arm's limit, with main's meaning
// statements read over that corpus less the document and comment windows of the items its keyword
// statement does not keep, whose meaning this build's statements of the present read from their own
// windows alone (searchOwnWindowLegs).
// TestASearchAtACutAnswersMainsRowsOrderTotalAndReachable holds search's statements at a cut to
// main's at 88530c67, less their document and comment meaning arms, over a corpus written through
// the routes, so a cut has events to read.

// mainHeadlineColumns is main's headline and the text it is cut from, with main's sentinels,
// U+E000 and U+E001, written into the options before headlineOptions ($5), which no longer holds
// them, and after them the three columns this change adds: the hit's sentinel pair and whether it
// is free (searchSentinelLateralSQL). They are written as that lateral answers for a text that
// holds no private-use character, which no text of these tests holds: U+E000 and U+E001, free
// wherever the row has a text. The oracles and document_search_oracle_test.go's share it.
// The next three columns match the source-context scanner shape. These oracle reads request
// no trees, so the full source and authored pieces are null; the start is the frozen window's
// own PostgreSQL expression, not a current-state lookup. The last two are the headline of a
// joined name's parts and the text it is cut from, which main did not cut: null, as the statement
// answers them for every row whose first headline marks something.
const mainHeadlineColumns = `ts_headline('english', src.text, q.tsq,
         'StartSel=' || U&'\E000' || ', StopSel=' || U&'\E001' || ', ' || $5) as headline,
       src.text, U&'\E000'::text, U&'\E001'::text, src.text is not null,
       case when q.term <> '' and strpos(lower(txt.text), lower(q.term)) > 0
            then greatest(1, strpos(lower(txt.text), lower(q.term)) - 1500) else 1 end,
       null::text, null::text[], null::text, null::text`

// searchArgumentsWithoutOrigins removes the two trailing snippet-origin arguments for frozen
// statements that predate those inputs. The ranking, filters, credential and viewer stay
// unchanged; withoutViewer then removes the viewer for a statement that predates it too.
func searchArgumentsWithoutOrigins[T any](arguments []T) []T {
	return arguments[:len(arguments)-2]
}

// mainAt4975VisibilityHead is the opening of refs' visibility predicate as main rendered it, up
// to its comparison with the acting credential: the read of the node's graph_nodes row and the
// case that names the node's author. Each statement follows it with the comparison over its own
// credential parameter and the graph_nodes key of the node it tests.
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

// mainAt4975SearchKeywordLegs is main's searchKeywordLegsSQL: the five kinds' keyword arms, the
// issue kind twice (its matches and the issues the query names by key), each ranked by
// ts_rank_cd with length normalisation (32). The comment, ask and message arms' updated_since
// filters read coalesce(edited_at, created_at), as #3512 made them.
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

// mainAt4975SearchQuery is main's searchQuery, the keyword statement: searchQOpener(9), then
// searchQueryBody over mainAt4975SearchKeywordLegs and searchFusedSQL with the acting credential
// at $15. It takes the fifteen parameters searchQueryArguments binds.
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

// mainAt4975SearchMeaningOpener is main's searchQOpener(12), the q search's three meaning
// statements open with.
const mainAt4975SearchMeaningOpener = `
with q as (select
         case when $12 = '' then websearch_to_tsquery('english', $1)
              when $13 = '' then websearch_to_tsquery('english', $12)
              else websearch_to_tsquery('english', $12) && websearch_to_tsquery('english', $13)
         end as tsq,
         $4::text as term, $14::text[] as own_keys,
         $15::text as status_filter, $16::text as author_filter, $17::timestamptz as updated_since),
`

// mainAt4975MeaningDocumentCandidates, mainAt4975MeaningDocumentCandidatesScoped and
// mainAt4975MeaningDocumentCandidatesJoined are main's meaning_document_candidates CTE in search's
// three meaning statements (every project, the row's own project_key, and the project read off
// the document's own row), with the acting credential at $18: the nearest document windows,
// each joined to its document, and the document's date read from its latest version through a
// lateral over artifact_versions. Each is the CTE from its name to its closing parenthesis, the
// text the statement holds between `meaning_issue`'s `),` and `meaning_document`.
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

// mainAt4975SearchMeaningArms, mainAt4975SearchMeaningArmsScoped and
// mainAt4975SearchMeaningArmsJoined are the five meaning arms of searchQueryMeaningBody as main
// built them for search, in each of the three project scopes, with the acting credential at
// $18: each kind's candidate CTE and the arm over it, from meaning_issue_candidates through
// meaning_message. The document arm's candidates are the constants above. The joined scope's
// comment arm is the one whose joins stand below its candidate limit
// (searchMeaningCommentArmJoined).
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

// mainAt4975SearchMeaningTail is the rest of searchQueryMeaningBody as main built it for search,
// the same in all three scopes: kinds over mainAt4975SearchKeywordLegs and the five meaning arms,
// the ranking, searchFusedSQL's fusion, legs_unique, the totals and the page, with the acting
// credential at $18.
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

// mainAt4975SearchQueryMeaning, mainAt4975SearchQueryMeaningScoped and
// mainAt4975SearchQueryMeaningJoined are main's searchQueryMeaning, searchQueryMeaningScoped and
// searchQueryMeaningJoined. Each takes the eighteen parameters searchMeaningQueryArguments binds.
const (
	mainAt4975SearchQueryMeaning       = mainAt4975SearchMeaningOpener + mainAt4975SearchMeaningArms + mainAt4975SearchMeaningTail
	mainAt4975SearchQueryMeaningScoped = mainAt4975SearchMeaningOpener + mainAt4975SearchMeaningArmsScoped + mainAt4975SearchMeaningTail
	mainAt4975SearchQueryMeaningJoined = mainAt4975SearchMeaningOpener + mainAt4975SearchMeaningArmsJoined + mainAt4975SearchMeaningTail
)

// mainAt4975KindNames are the five kinds a search can name, by the bit that leaves each out of a
// set, bit 0 first, spelled as main's builder wrote them. They are written out here and not read
// from searchIndexedKinds.
var mainAt4975KindNames = [...]string{"issue", "document", "comment", "ask", "message"}

// mainAt4975KindsFilter is where main's statements filter the kinds CTE's union: the line that
// closes the derived table and opens its `where`, which each of search's four statements holds
// once. A statement of a set that leaves kinds out holds the exclusion right after it
// (mainAt4975Statement).
const mainAt4975KindsFilter = "\n) arms where "

// mainAt4975Statement is main's text of one of search's four statements for the set of kinds
// whose bits are set, the kinds the search leaves out, one bit for each of mainAt4975KindNames,
// bit 0 first: base is main's text of the same statement leaving nothing out
// (mainAt4975SearchQuery or one of the three mainAt4975SearchQueryMeaning texts). Main builds a
// set that leaves kinds out as base with `not (kind in ('issue', 'comment')) and `, the left-out
// kinds in bit order, written between mainAt4975KindsFilter and the visibility predicate, and
// no other byte of it differs: this is the difference between main's texts of set 0 and of every
// other set at 497581c7. The set that leaves nothing out is base itself, and the set with every
// bit set leaves out all five kinds.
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

// mainAt4975Statements is main's four statements for one set of kinds (mainAt4975Statement).
func mainAt4975Statements(set uint8) *searchStatements {
	return &searchStatements{
		keyword:       mainAt4975Statement(mainAt4975SearchQuery, set),
		meaningEvery:  mainAt4975Statement(mainAt4975SearchQueryMeaning, set),
		meaningScoped: mainAt4975Statement(mainAt4975SearchQueryMeaningScoped, set),
		meaningJoined: mainAt4975Statement(mainAt4975SearchQueryMeaningJoined, set),
	}
}

// mainAt4975MovedStatements is main's four statements (mainAt4975Statements) for the set of main's
// kinds that set, a set of this build's kinds, stands for (mainMovedKinds), over a database whose
// messages are moved posts: main's comment keyword leg leaves out the comments the mirror wrote for
// them (comments.moved). Main's database held no such comment, and main found each such post once,
// as a message; without this its comment leg would find it a second time, as a comment.
func mainAt4975MovedStatements(set searchKinds) *searchStatements {
	statements := mainAt4975Statements(mainMovedKinds(set))
	for _, text := range []*string{&statements.keyword, &statements.meaningEvery, &statements.meaningScoped, &statements.meaningJoined} {
		*text = mainAt4975WithoutMovedComments(*text)
	}
	return statements
}

// mainAt4975CommentKeywordTest is the test of main's comment keyword leg
// (mainAt4975SearchKeywordLegs), which each of search's four statements holds once.
const mainAt4975CommentKeywordTest = "   where c.search @@ q.tsq and ($2 = '' or coalesce(i.project_key, p.key) = $2)"

// mainAt4975WithoutMovedComments is text, one of main's search statements, with its comment keyword
// leg reading no moved comment (mainAt4975MovedStatements). It panics unless text holds that leg's
// test once.
func mainAt4975WithoutMovedComments(text string) string {
	if count := strings.Count(text, mainAt4975CommentKeywordTest); count != 1 {
		panic(fmt.Sprintf("mainAt4975WithoutMovedComments: the statement holds the comment keyword leg's test %d times; want once", count))
	}
	return strings.Replace(text, mainAt4975CommentKeywordTest,
		"   where not c.moved and c.search @@ q.tsq and ($2 = '' or coalesce(i.project_key, p.key) = $2)", 1)
}

// mainAt4975RelatedMeaningOpener is main's relatedQOpener followed by relatedTermWeights(12), the
// opening the related-item check's meaning statements share: q over a tsquery already built,
// and the chosen lexemes' idf at $12 and $13.
const mainAt4975RelatedMeaningOpener = `
with q as (select $1::tsquery as tsq, $4::text as term, '{}'::text[] as own_keys,
                  ''::text as status_filter, ''::text as author_filter, null::timestamptz as updated_since),
term_weights as (
  select quote_literal(w.lexeme)::tsquery as tq, w.idf from unnest($12::text[], $13::float8[]) w(lexeme, idf)
),
`

// mainAt4975RelatedKeywordLegs is main's relatedKeywordLegs: mainAt4975SearchKeywordLegs' arms,
// each ranked by relatedCoordinationRank, the sum of the idf of the chosen lexemes the row holds
// plus a thousandth of its normalised ts_rank_cd.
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

// mainAt4975RelatedMeaningArmsScoped is mainAt4975SearchMeaningArmsScoped with the acting
// credential at $14, where the related-item check's plain meaning statements bind it.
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

// mainAt4975RelatedMeaningTail is mainAt4975SearchMeaningTail as the related-item check's plain
// meaning statements end: over mainAt4975RelatedKeywordLegs, fused by relatedFusedSQL's
// reciprocal rank fusion, with the acting credential at $14.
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

// mainAt4975RelatedMeaningScopedQuery is main's relatedMeaningScopedQuery: the related-item
// check's meaning stage for a check of one project that leaves nothing out, over the fourteen
// parameters relatedSearch binds it.
const mainAt4975RelatedMeaningScopedQuery = mainAt4975RelatedMeaningOpener + mainAt4975RelatedMeaningArmsScoped + mainAt4975RelatedMeaningTail

// The other related-item reference shapes use the frozen search arms, with the acting
// credential renumbered for the related-item check. The excluding form adds its owner filter.
var (
	mainAt4975RelatedMeaningQuery = mainAt4975RelatedMeaningOpener +
		strings.ReplaceAll(mainAt4975SearchMeaningArms, "$18", "$14") + mainAt4975RelatedMeaningTail
	mainAt4975RelatedMeaningJoinedQuery = mainAt4975RelatedMeaningOpener +
		strings.ReplaceAll(mainAt4975SearchMeaningArmsJoined, "$18", "$14") + mainAt4975RelatedMeaningTail
	mainAt4975RelatedMeaningExcludingQuery       = mainAt4975RelatedMeaningExcluding(mainAt4975SearchMeaningArms)
	mainAt4975RelatedMeaningScopedExcludingQuery = mainAt4975RelatedMeaningExcluding(mainAt4975SearchMeaningArmsScoped)
	mainAt4975RelatedMeaningJoinedExcludingQuery = mainAt4975RelatedMeaningExcluding(mainAt4975SearchMeaningArmsJoined)
)

func mainAt4975RelatedMeaningExcluding(arms string) string {
	tail := strings.ReplaceAll(mainAt4975RelatedMeaningTail, "$14", "$15")
	tail = strings.Replace(tail, ") arms where ", `) arms where not (coalesce(case when owner_artifact_id is null then 'issue:' || issue_key
                     else 'document:' || owner_artifact_id end, '') = any($14::text[])
      or (kind = 'document' and 'document:' || id = any($14::text[]))
      or (kind = 'ask' and 'ask:' || id = any($14::text[]))) and `, 1)
	return mainAt4975RelatedMeaningOpener + strings.ReplaceAll(arms, "$18", "$15") + tail
}

// These literals are main's searchAsOfQuery, searchAsOfMeaningQuery and
// searchAsOfMeaningScopedQuery at 88530c672247c4c8f16e4ad6f61508fe1e028f1e, rendered by main's
// builders and written out here so that no builder of this package can move the answers this
// file expects. They hold main's artifact_deletions tests in the document keyword arms, its
// keyword relation over narrowed versions, its visibility and project access tests, both of its
// meaning walks and its page's snippet-origin lateral. Each marker stands for what main writes per
// statement: the cut, the acting credential's parameter, the snippet origin's two parameters, the
// kinds a set leaves out of text_matched, and a meaning walk's project scope.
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
	// mainAt8853AsOfPage's select ends with two columns main did not cut, the headline of a joined
	// name's parts and the text it is cut from (searchHeadlineSelectSQL): null, as the statement
	// answers them for every row whose first headline marks something, so a comparison of rows
	// still compares main's ranking, scores and totals.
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

// mainAt8853AsOfText is main's text of one statement at a cut for the kinds set leaves out, with
// the cut and the credential still markers. Main builds a set's statement from the arms the set
// ranks and narrows text_matched by kind, so the set is composed here rather than filtered after
// the union: an outer filter would still run the arms the set leaves out and would not give
// main's bounded keyword tail.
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

// mainAt8853AsOfStatement is base, a text of mainAt8853AsOfText, as main writes it for cut and
// set: the cut in UTC to the microsecond, the credential at $13 in the keyword statement and at
// $16 in a meaning one, the snippet origin's two parameters two and three past the credential
// (whether the search reads display trees, and its cut), and the kinds set leaves out between
// mainAt4975KindsFilter and the visibility predicate, where main's searchKindsCTE writes them at
// 88530c67 as at 497581c7.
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

// Leaving a kind out of the outer union would also leave out its keyword hits, so only the two
// frozen meaning CTEs and their union entries are removed, before ranking and fusion. Each must
// be present exactly where main's text for set ranks its kind.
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

// mainMovedKinds is the set of main's five kinds (mainAt4975KindNames, which main's statements at
// 497581c7 and 88530c67 both read) that set, a set of this build's kinds, leaves out: the same
// bits, and main's messages where set leaves out comments, since this build answers a moved post
// as the comment with its id and its moved posts' arm runs only where comments are searched.
func mainMovedKinds(set searchKinds) uint8 {
	const comment, message = 1 << searchCommentKind, 1 << 4
	main := uint8(set)
	if main&comment != 0 {
		main |= message
	}
	return main
}

// mainAt8853AsOfMovedPosts is text, main's meaning statement at a cut with its message meaning arm
// (mainAt8853AsOfMeaningMessage), with that arm answering a moved post as this build's moved posts'
// arm does, so the two statements answer the same rows: its rows are the comment kind's, each
// window under its comment twin's id, and it reads a post's version at the cut of either kind
// (store.TextVersionKinds), since main's keyword fill wrote a message's versions under kind message
// and this build's fill writes a base message's under kind comment. It panics unless text holds
// each part it rewrites once.
func mainAt8853AsOfMovedPosts(text string) string {
	for _, part := range []struct{ main, moved string }{
		{"where n.kind = 'message' and n.id = m.id::text", "where n.kind in ('message', 'comment') and n.id = m.id::text"},
		{"'message' as kind, 'meaning' as list, issue_key, null::uuid, null::uuid, id::text, null::text,\n         window_id, covers,",
			"'comment' as kind, 'meaning' as list, issue_key, null::uuid, null::uuid, id::text, null::text,\n         regexp_replace(window_id, '^message/', 'comment/'), covers,"},
	} {
		if count := strings.Count(text, part.main); count != 1 {
			panic(fmt.Sprintf("mainAt8853AsOfMovedPosts: the message arm's %q occurs %d times; want 1", part.main, count))
		}
		text = strings.Replace(text, part.main, part.moved, 1)
	}
	return text
}

// searchResultsItems is how many items of each kind hold the kind's word in R3's fixture: more
// than the 1,000 matches of a kind R3 names, and more than searchWindowCandidates, the windows a
// meaning arm takes.
const searchResultsItems = 1500

// searchResultsKinds is R3's five kinds, each with the word its items hold and no other item
// does. A kind's place in the list is the dimension whose unit vector the fake embedder answers
// for its word, which the fixture's windows are written against (searchResultsVectorSQL).
var searchResultsKinds = []struct{ kind, word string }{
	{"issue", "wombat"}, {"document", "ibex"}, {"comment", "okapi"}, {"ask", "quokka"}, {"message", "tapir"},
}

// searchResultsBase is the instant R3's fixture dates its items from: item n of each kind is
// written n minutes after it.
var searchResultsBase = time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)

// searchResultsFixture is R3's corpus (newSearchResultsFixture).
type searchResultsFixture struct {
	database *store.Store
	embedder *fakeEmbedder
	// projects are the two projects the items alternate between: the first holds every odd item
	// of each kind, and so the oldest.
	projects [2]string
	// since is an updated_since that keeps the newer half of each kind's items and not the oldest.
	since time.Time
	// oldest is each kind's first item, by the id the statements answer for it (r.id).
	oldest map[string]string
}

// searchResultsItem is what item n of every kind of R3's fixture is written with, over the
// parameters each insert of an item takes ($1 and $2 the two projects, $3 searchResultsBase, $4
// searchResultsItems): its project, the first for an odd n and the second for an even one; its
// author, bob for every fourth and alice for the rest; and when it was written.
const searchResultsItem = `
			from generate_series(1, $4::int) n
			cross join lateral (
			  select case when n % 2 = 1 then $1::text else $2::text end as key,
			         jsonb_build_object('kind', 'user', 'id', case when n % 4 = 0 then 'bob' else 'alice' end) as author,
			         $3::timestamptz + make_interval(mins => n) as at
			) item`

// searchResultsVectorSQL is the vector of item n of the kind at dimension, both SQL
// expressions: a cosine of 0.9 - 0.0002 n with the unit vector of dimension, which the fake
// embedder answers for the kind's word, and a cosine of 0 with every other kind's. The rest of its
// length stands at a position past the five kinds' own, one of its own for each item of a kind,
// so no two windows of a corpus share a vector.
func searchResultsVectorSQL(dimension, n string) string {
	return pairVectorSQL("("+dimension+") + 1",
		fmt.Sprintf("%d + (%d * (%s) + (%s)) %% %d", len(searchResultsKinds)+1, len(searchResultsKinds), n, dimension, embed.Dimension-len(searchResultsKinds)),
		"0.9 - 0.0002 * ("+n+")")
}

// searchResultsTemplate is the key of the template R3's corpus is written in
// (writeSearchResultsCorpus).
const searchResultsTemplate = "R3's corpus (writeSearchResultsCorpus)"

// searchResultsProjects are the two projects of R3's corpus (searchResultsFixture.projects).
var searchResultsProjects = [2]string{"ANSA", "BETA"}

// newSearchResultsFixture answers a database of its own that holds R3's corpus, cloned from a
// template of it (storetest.OpenFilled, searchResultsTemplate) that the first test to ask writes
// (writeSearchResultsCorpus), so the tests that read the corpus share one write.
func newSearchResultsFixture(t *testing.T) searchResultsFixture {
	t.Helper()
	embedder := &fakeEmbedder{vectors: map[string][]float32{}}
	for dimension, kind := range searchResultsKinds {
		vector := make([]float32, embed.Dimension)
		vector[dimension] = 1
		embedder.vectors[kind.word] = vector
	}
	database := storetest.OpenFilled(t, storetest.Filled{Key: searchResultsTemplate, Fill: func(_ context.Context, database *store.Store) error {
		writeSearchResultsCorpus(t, database, embedder)
		return nil
	}})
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

// writeSearchResultsCorpus writes R3's corpus into database: its projects through a server of its
// own, which stops before it returns (newStoppableTestServer), and the rest as SQL. Each of the
// five kinds has searchResultsItems items holding the kind's word, item n written as
// searchResultsItem says. The issues carry the status the others are filtered by: issue n is done
// for every third n and todo for the rest. Item n of each of the other four kinds sits on issue n,
// except that a document n whose n%4 is 3 or 0 is its project's own, and the comment and the ask n
// whose n%4 is 3 sit on that document. So the status filter leaves out every project document and
// every item on one, and each kind's first item sits on the first issue, in the first project, by
// alice. The messages are written as the base writes them: release 1's mirror carries each to the
// comment of its id, marked moved, and each message window to that comment's marked twin, whose
// copy the copies triggers write into moved_comment_vectors, the table the moved posts' arm
// (searchMovedCommentArm) reads. This build answers each message as that comment.
//
// The first item of each kind holds its word three times or more and every other item holds it
// once, so the oldest item is the best match by ts_rank_cd. Every item has one window settled at
// the fake embedder's identity, whose vector (searchResultsVectorSQL) is the nearest to the
// kind's query for the first item and further for each later one, and orthogonal to every other
// kind's query: a search for one kind's word meets no other kind's window above
// searchMeaningFloor. The issues' windows are the rows the issues' own trigger enqueued. The other
// kinds' inserted windows have matching content_hash and embedded_hash, so the queue cannot
// overwrite their controlled vectors; a moved comment's window is its message window's twin, so the
// comment windows written here are the other comments'.
//
// The windows' two writes would copy each window they set into meaning_vectors one row at a time,
// through embeddings' per-row triggers (meaning_vectors_insert and meaning_vectors_update, each a
// call of meaning_vectors_sync that plans its statements with its values): 9,000 calls, about half
// of the corpus's write. They run in one transaction with those two triggers off, and once the
// server is stopped, meaning_vectors is filled from embeddings by production's own fill
// (fillMeaningVectors, store.FillMeaningVectorsBatch), which writes a row for each embedded window
// whose owner stands in a project, a moved post's message window and its comment twin each: so the
// count of meaning_vectors, one for each window, holds that every owner stands in a project. The
// copies of the twins are in moved_comment_vectors, one for each message window, read back too.
func writeSearchResultsCorpus(t *testing.T, database *store.Store, embedder *fakeEmbedder) {
	t.Helper()
	handler, _, _, stop := newStoppableTestServer(t, testServerOptions{store: database, embedder: embedder})
	defer stop()
	createTestProject(t, handler, searchResultsProjects[:]...)
	ctx := context.Background()
	items := []any{searchResultsProjects[0], searchResultsProjects[1], searchResultsBase, searchResultsItems}
	// corpusStep is one statement of the write with its arguments and the rows it must write.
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
		written, err := database.Pool.Exec(ctx, statement, arguments...)
		return written.RowsAffected(), err
	})
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the windows' write: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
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
			    union all select 'comment_block', 2, 'comment/' || c.id || '#b1', c.created_at from comments c where not c.moved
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
	if copies != 6*searchResultsItems {
		t.Fatalf("the fill copied %d windows into meaning_vectors, want %d: the five kinds' windows and the moved posts' twins", copies, 6*searchResultsItems)
	}
	var moved int64
	if err := database.Pool.QueryRow(ctx, `select count(*) from moved_comment_vectors`).Scan(&moved); err != nil {
		t.Fatalf("count the moved posts' copies: %v", err)
	}
	if moved != searchResultsItems {
		t.Fatalf("moved_comment_vectors holds %d copies, want %d, one for each message window's twin", moved, searchResultsItems)
	}
	drainThenAnalyze(t, ctx, database, "analyze")
}

// statementAnswer is one statement's answer as R3 reads it: every row as text, in the order the
// statement answers them, and the total, the reachable and the items of the page, each written
// "kind/id". It is not search_as_of_test.go's searchAnswer, which is a route's decoded answer.
// asMain is each row as text without the columns this build's page names and main's frozen page
// has no column of (searchPageAddedColumns), so a row of either reads as main's would. uncapped is
// asMain's row without its last column too, total_capped, which every page of this build carries
// (searchPageAndTailReading) and main's texts at 497581c7 do not.
type statementAnswer struct {
	rows, uncapped, asMain []string
	total, reachable       int64
	items                  []string
}

// searchPageAddedColumns is the columns of this build's page (searchPageAndTailReading) that
// main's frozen page has none of: the covers and the query a hit's block was matched by, which the
// route reads to mark the block a hit shows.
var searchPageAddedColumns = []string{"hit_covers", "hit_query"}

// readStatementAnswer runs statement bound to arguments under settings (runSearchStatement) and
// reads its answer. A page past the last row is one row of totals and no item.
func readStatementAnswer(t *testing.T, ctx context.Context, database *store.Store, statement string, arguments []any, settings []string) statementAnswer {
	t.Helper()
	answer := statementAnswer{rows: []string{}}
	runSearchStatement(t, ctx, database, statement, arguments, settings, answer.read)
	return answer
}

// read adds row, one row of a search statement, to the answer: the row as text, the totals, and
// the item it names.
func (a *statementAnswer) read(row pgx.CollectableRow) error {
	values, err := row.Values()
	if err != nil {
		return err
	}
	a.rows = append(a.rows, fmt.Sprint(values...))
	var asMain []any
	for at, field := range row.FieldDescriptions() {
		if !slices.Contains(searchPageAddedColumns, field.Name) {
			asMain = append(asMain, values[at])
		}
	}
	a.asMain = append(a.asMain, fmt.Sprint(asMain...))
	a.uncapped = append(a.uncapped, fmt.Sprint(asMain[:len(asMain)-1]...))
	// The columns scanSearchRows reads: the totals first, the kind third and the id fifteenth.
	// The kind and the id are null on a page past the last row.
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

// page is the statement's answer at offset for limit rows, cut from a, its answer from offset 0
// at a limit of at least offset + limit: the same total and reachable, and the items from offset
// on, as many as the page holds. A read that answers fewer items than its limit answers every item
// the statement pages, so a page past them holds none, as the statement's own page past its last
// row holds none. The rows are not cut: requirePresentAnswer reads no row of main's answer.
func (a statementAnswer) page(offset, limit int) statementAnswer {
	return statementAnswer{total: a.total, reachable: a.reachable,
		items: a.items[min(offset, len(a.items)):min(offset+limit, len(a.items))]}
}

// searchFilterTotal is what a filter row of R3 requires of the total its answer counts.
type searchFilterTotal int

const (
	// totalOpen leaves the total to the comparison with main's answer: the filter narrows the
	// matches by an amount this test does not state.
	totalOpen searchFilterTotal = iota
	// totalEvery is every match of the kind's word, 1,500 in every project and 750 in one, which
	// a search of the present counts up to searchTotalCap.
	totalEvery
	// totalNone is no match at all, and no item on the page.
	totalNone
)

// searchFilter is one narrowing of R3's search: how it sets the search's parameters, whether
// the first page of its answer must hold the oldest item of the word's kind, and what it
// requires of the total.
type searchFilter struct {
	name        string
	narrow      func(*searchParameters)
	keepsOldest bool
	total       searchFilterTotal
}

// searchKindFilters are the filter rows that name kinds, for the word of the kind at index of
// searchResultsKinds: each of the five kinds alone, a pair holding the word's kind and the kind
// after it, and a pair of two other kinds. A row names the kinds the search asks for; the set the
// parameters carry is the kinds it leaves out, searchNoKind &^ asked, a message asked as the
// comment kind (searchResultsBuildKind). A row that asks for the word's kind counts every match
// and holds the oldest item on its first page, and a row that asks only for other kinds answers no
// match.
func searchKindFilters(index int) []searchFilter {
	row := func(asked ...int) searchFilter {
		var named searchKinds
		var names []string
		holds := false
		for _, kind := range asked {
			named |= 1 << searchResultsBuildKind(kind)
			names = append(names, searchResultsKinds[kind].kind)
			holds = holds || searchResultsBuildKind(kind) == searchResultsBuildKind(index)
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

// searchResultsBuildKind is the place in searchIndexedKinds of the kind at index of
// searchResultsKinds: the same place for the four kinds this build names, and the comment kind's
// for the message, since this build answers a moved post as the comment with its id.
func searchResultsBuildKind(index int) int {
	if index >= len(searchIndexedKinds) {
		return searchCommentKind
	}
	return index
}

// movedAsComments is answer, main's, with each message it names named as the comment of its id,
// as this build names a moved post, so its items compare with this build's.
func movedAsComments(answer statementAnswer) statementAnswer {
	items := make([]string, len(answer.items))
	for at, item := range answer.items {
		if id, message := strings.CutPrefix(item, "message/"); message {
			item = "comment/" + id
		}
		items[at] = item
	}
	answer.items = items
	return answer
}

// searchGenericPlanSetting makes a statement run under its generic plan, planned without the
// parameter values, which Postgres takes for a prepared text after five custom plans when it
// costs no more than their average (plan_cache_mode = auto).
const searchGenericPlanSetting = `set local plan_cache_mode = force_generic_plan`

// searchWithoutApproximateIndexes is the statement that drops, inside the transaction a reference
// read runs in, every index whose access method can answer approximately (hnsw and ivfflat), so
// that no read of the statement walks one and the nearest candidates are found exactly; every
// other index, each of which answers exactly, stays usable. runSearchStatement and
// readMeaningReferences roll the transaction back, so the next read finds every index again.
//
// Each caller sends it only where nothing else reads that database while the transaction lasts:
// DROP INDEX holds the table's ACCESS EXCLUSIVE lock until the rollback, so a read of another
// test or another goroutine on the same database would wait for it. Each caller here holds a
// clone of its own and runs its subtests one after another.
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

// searchWithoutUnkeptWindows is the statement that deletes, inside the transaction R3 reads main's
// meaning statements in (readMeaningReferences), every document and comment window but the windows
// of the items keep names ("kind/id", as statementAnswer writes them): the documents and comments
// whose meaning this build's statement reads for the same search (searchKeptByKeywords). This
// build's meaning statements of the present run no document or comment arm
// (searchMeaningUnindexedKinds) and read the windows of exactly those items (searchOwnWindowLegs),
// so main's statement over that corpus answers what this build's must answer over the whole one.
// readMeaningReferences rolls the transaction back, so the next read finds every window again.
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

// searchKeywordCandidates is main's keyword answer for parameters' search read from offset 0 with
// a limit of every kind's depth, which the legs cannot outnumber, so its page holds every row the
// statement reaches: its kind's keyword candidates, which searchKeptByKeywords reads, and main's
// keyword answer at every page R3 reads, each cut from it (statementAnswer.page). Main's keyword
// text reads the limit only in its page's `limit $3 offset $6`, its totals never read the page,
// and the page's order ends in the id, so a page cut from this read is the page main reads at that
// limit.
func searchKeywordCandidates(t *testing.T, ctx context.Context, database *store.Store, parameters searchParameters) statementAnswer {
	t.Helper()
	parameters.limit, parameters.offset = len(searchIndexedKinds)*contracts.SearchKindDepth, 0
	answer := readStatementAnswer(t, ctx, database, mainAt4975MovedStatements(parameters.kinds).keyword,
		mainAt4975Arguments(searchQueryArguments(ctx, parameters), false), searchScanSettings(searchKeywordScan, searchStatementBound))
	if int64(len(answer.items)) != answer.reachable {
		t.Fatalf("main's keyword page of %d rows holds %d items, want all %d it reaches", parameters.limit, len(answer.items), answer.reachable)
	}
	return answer
}

// searchKeptByKeywords is every document and comment among candidates, a kind's keyword
// candidates (searchKeywordCandidates), that fits in its window budget, as "kind/id": the
// candidates whose own windows this build's statement reads (searchOwnWindowLegs), whatever the
// page. It takes each kind's rows in their page order, which within a kind is the keyword rank
// order, since no document or comment row is own. Every item of R3's fixture holds one window, so
// of a kind's candidates the first as many as its window budget (searchOwnWindowDocumentWindows,
// searchOwnWindowCommentWindows) fit and the rest keep their keyword score: every one of the 100
// documents, and the first 50 comments, which leaves 50 comments held to main's answer with no
// window of theirs, as this build reads none of them.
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

// searchReferenceRead is one of main's meaning statements as R3 reads it for a reference: its
// text, its arguments and the settings it runs under.
type searchReferenceRead struct {
	statement string
	arguments []any
	settings  []string
}

// readMeaningReferences answers each of reads, main's meaning statements of searches whose keyword
// candidates keep the documents and comments keep names (searchKeptByKeywords), all of them read in
// one transaction over the same corpus: the approximate indexes dropped
// (searchWithoutApproximateIndexes) and every document and comment window but those of keep
// deleted (searchWithoutUnkeptWindows), once for every read, since each read finds the same
// corpus. Each read runs under its own settings, all of them `set local`, in a savepoint of its own
// whose rollback undoes them before the next read, so each runs under exactly its settings, as
// runSearchStatement runs one statement (runSearchStatementIn). The transaction is rolled back, so
// the next read finds every index and every window again.
func readMeaningReferences(t *testing.T, ctx context.Context, database *store.Store, keep []string, reads []searchReferenceRead) []statementAnswer {
	t.Helper()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the references' transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, statement := range []string{"set local statement_timeout = 0", searchWithoutApproximateIndexes, searchWithoutUnkeptWindows(keep)} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	answers := make([]statementAnswer, len(reads))
	for index, read := range reads {
		if _, err := tx.Exec(ctx, "savepoint reference"); err != nil {
			t.Fatalf("open the savepoint of reference %d: %v", index, err)
		}
		answer := statementAnswer{rows: []string{}}
		runSearchStatementIn(t, ctx, tx, read.statement, read.arguments, read.settings, answer.read)
		for _, statement := range []string{"rollback to savepoint reference", "release savepoint reference"} {
			if _, err := tx.Exec(ctx, statement); err != nil {
				t.Fatalf("%s %d: %v", statement, index, err)
			}
		}
		answers[index] = answer
	}
	return answers
}

// TestSearchAnswersMainsRowsOrderTotalAndReachable holds R3: each keyword arm ranks and counts
// every match whatever its age, and a search answers what main's statements at 497581c7 answer,
// which are main's statements at 588af9ce byte for byte, for every set of kinds it names. The
// fixture (newSearchResultsFixture) gives each of the five kinds 1,500 items holding the kind's
// word, the oldest of them the best match by ts_rank_cd and by vector, and each kind's word is a
// query. Its messages are moved posts, written as the base writes them: this build asks for a
// message as a comment and answers it as the comment of its id, the moved posts' arm
// (searchMovedCommentArm) finding it by meaning, where main's message arm found it. So a set of
// kinds names a message by the comment's bit (searchResultsBuildKind), main's set leaves its
// messages out where this build's leaves comments out and main's comment keyword leg reads none of
// the moved comments, which main's database never held (mainAt4975MovedStatements), main's answer
// is compared with each message named as the comment of its id (movedAsComments), and each meaning
// statement binds the moved posts' arm's two arguments as the route does (movedArgumentsAsRouted).
//
// For each query, each of the four statements of the present - the keyword statement, and the
// meaning statements over every project, one project's column and the joined owners, over the
// vector the fake embedder answers for the word - runs for each project form its caller binds it
// with (every project and one), with no filter and with each of status, author, updated_since and
// kinds alone, at offsets 0 and 50, this build's text and main's over the same search, each bound
// to its own arguments: this build's with the bm25 read's answer (presentSearchArguments), main's
// with main's own (mainAt4975Arguments). The live statement uses the route's settings
// (searchScanSettings over searchKeywordScan or searchMeaningScan), including its 15-second bound
// (D3). The meaning reference drops the approximate indexes in its own transaction
// (searchWithoutApproximateIndexes) and lifts its SQL timeout, so it finds candidates exactly; the
// test harness still bounds the whole test.
// The kinds are no kind named, each of the five kinds alone, and two
// pairs of kinds, one holding the word's kind and one not (searchKindFilters). Each search runs
// its set's statement (searchKinds.statements) against main's statement for the same set
// (mainAt4975Statements). Set 0 gives the unkinded texts on both sides. A search of the present
// ranks by BM25 and reciprocal rank fusion, so its order and scores differ from main's. Its
// answer is held to main's as far as requirePresentAnswer says it still answers it: kinds, words,
// total and the same hits wherever both answers end on the page. A search narrowed by nothing, or
// by kinds that include the word's own, must count all 1,500 matches up to searchTotalCap, or the
// 750 of one project; a search naming only other kinds must count and page none. The first page
// of a search whose filters keep the oldest item must hold it.
//
// This build's meaning statements of the present leave out the document and comment arms
// (searchMeaningUnindexedKinds) and give each document and comment its kind's keyword arm keeps,
// within the kind's window budget, the meaning of its own windows (searchOwnWindowLegs), where
// main's arms read every window of the kind. So main's meaning statement is read with every
// document and comment window deleted in its transaction but those of exactly those candidates
// (searchWithoutUnkeptWindows, searchKeptByKeywords): there main's document and comment arms find
// them alone, each by its nearest window, well inside their window limit and their depth, which is
// where this build is to score and rank each of them as main does. For wombat, quokka and tapir
// main's keyword candidates hold no document or comment (main finds tapir's moved posts as
// messages), and the deletion changes nothing main reads, since those windows are
// orthogonal to the query; for ibex and okapi the candidates are the best match and the newest
// items of 1,500, and main over the whole corpus ranks the 100 nearest by meaning, most of which
// are no candidate and this build does not find at the present. So every arm this build runs, the
// meaning term and block of every candidate, the fusion, the totals and the page are held to
// main's, and the items only main's two arms find by meaning are not: this build finds no such
// item by meaning, since at the present it scores only its keyword arms' candidates by their own
// windows, and at a cut it leaves both arms out and finds documents and comments by their words
// alone (TestASearchAtACutAnswersMainsRowsOrderTotalAndReachable). A set that ranks documents,
// comments or both and no other kind is held so too.
//
// Main's answer to a search read at both offsets is read once, from offset 0, and each page's
// answer is cut from it (statementAnswer.page): main's texts read the limit ($3) and the offset
// ($6) only in the page's `limit $3 offset $6`, its totals never read the page, and the page's
// order ends in the id, so main's page at either offset is that slice of its answer. A second read
// would run main's exact candidate scans again for the same answer. So main's keyword answer of a
// search, read through every row it reaches to find the meaning statements' candidates
// (searchKeywordCandidates), is also the keyword statement's reference at both offsets; and main's
// meaning statements of every search whose candidates keep the same documents and comments, which
// read the same corpus, are read in one transaction that deletes the unkept windows once
// (readMeaningReferences). For wombat, quokka and tapir every search keeps none, so all the kind's
// meaning references are read in one.
//
// Each kind's searches run beside the other kinds', each kind on a clone of the corpus of its own
// (newSearchResultsFixture): main's meaning reads delete the unkept windows in their transactions,
// and on one database those deletions would wait on each other's row locks.
func TestSearchAnswersMainsRowsOrderTotalAndReachable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for bit, kind := range searchResultsKinds {
		if kind.kind != mainAt4975KindNames[bit] || bit < len(searchIndexedKinds) && kind.kind != searchIndexedKinds[bit] {
			t.Fatalf("kind %d of the fixture is %q, but main's bit %d names %q and this build's place for it %q",
				bit, kind.kind, bit, mainAt4975KindNames[bit], searchIndexedKinds[searchResultsBuildKind(bit)])
		}
	}
	every, one := "", searchResultsProjects[0]
	statements := []struct {
		name     string
		meaning  bool
		projects []string
		// generic runs the form of the statement that names a project under the generic plan
		// (searchGenericPlanSetting). The joined shape's custom plan for one project, the plan a
		// text takes for its first five runs, runs for about 16 seconds on this corpus - main's
		// text and this build's alike, with no kind named too - past the 15-second bound, and
		// its generic plan for about a quarter of a second. The live statement keeps that
		// generic plan; the reference reads without the approximate indexes, for an exact
		// candidate sort.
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
	for index, kind := range searchResultsKinds {
		t.Run(kind.word, func(t *testing.T) {
			t.Parallel()
			fixture := newSearchResultsFixture(t)
			vectors, err := fixture.embedder.Embed(ctx, []string{kind.word}, embed.InputQuery)
			if err != nil {
				t.Fatalf("embed %q: %v", kind.word, err)
			}
			oldest := searchIndexedKinds[searchResultsBuildKind(index)] + "/" + fixture.oldest[kind.kind]
			filters := append([]searchFilter{
				{"no filter", nil, true, totalEvery},
				{"status todo", func(p *searchParameters) { p.status = "todo" }, true, totalOpen},
				{"author alice", func(p *searchParameters) { p.author = "alice" }, true, totalOpen},
				{"updated since", func(p *searchParameters) { p.since = &fixture.since }, false, totalOpen},
			}, searchKindFilters(index)...)
			// parametersOf is the first page of the search of project narrowed by the filter row at
			// place filter of filters.
			parametersOf := func(project string, filter int) searchParameters {
				parameters := searchParameters{text: kind.word, project: project, limit: searchDefaultLimit, viewer: everyProjectViewer}
				if narrow := filters[filter].narrow; narrow != nil {
					narrow(&parameters)
				}
				return parameters
			}
			// offsetsOf is the offsets the subtests of a filter row read.
			offsetsOf := func(filter searchFilter) []int {
				if filter.total == totalNone {
					return []int{0}
				}
				return []int{0, 50}
			}
			// settingsOf is what the statement at place statement runs under for project.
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
			// bindOf is the arguments the statement at place statement binds for a search.
			bindOf := func(statement int) func(searchParameters) []any {
				return func(parameters searchParameters) []any {
					if statements[statement].meaning {
						return searchMeaningQueryArguments(ctx, parameters, vectors[0], fixture.embedder.Identity())
					}
					return searchQueryArguments(ctx, parameters)
				}
			}
			// A form is a search's project and the place of its filter row in filters, and a
			// referenceKey names main's answer a statement's subtests of a form are held to. A form's
			// candidates are read by the first subtest that needs them, and a meaning answer with every
			// meaning answer of its kept set by the first subtest that needs any of them, each with that
			// subtest's t, so a run that selects one subtest still reads what it needs and a failed read
			// fails the subtest that made it.
			type form struct {
				project string
				filter  int
			}
			type referenceKey struct {
				statement int
				form
			}
			candidates := map[form]statementAnswer{}
			candidatesOf := func(t *testing.T, at form) statementAnswer {
				t.Helper()
				answer, read := candidates[at]
				if !read {
					answer = searchKeywordCandidates(t, ctx, fixture.database, parametersOf(at.project, at.filter))
					candidates[at] = answer
				}
				return answer
			}
			// keptOf is the documents and comments the search of form at keeps of its keyword
			// candidates (searchKeptByKeywords), sorted, so two searches that keep one set compare
			// equal.
			keptOf := func(t *testing.T, at form) []string {
				t.Helper()
				return slices.Sorted(slices.Values(searchKeptByKeywords(candidatesOf(t, at))))
			}
			// cases is every statement, project and filter row the subtests read, in their order;
			// reference's grouping ranges over the same list, so it reads main's answer for every key
			// a subtest asks for.
			var cases []referenceKey
			for at, statement := range statements {
				for _, project := range statement.projects {
					for filter := range filters {
						cases = append(cases, referenceKey{at, form{project, filter}})
					}
				}
			}
			meaning := map[referenceKey]statementAnswer{}
			reference := func(t *testing.T, key referenceKey) statementAnswer {
				t.Helper()
				if !statements[key.statement].meaning {
					return candidatesOf(t, key.form)
				}
				if answer, read := meaning[key]; read {
					return answer
				}
				kept := keptOf(t, key.form)
				var group []referenceKey
				var reads []searchReferenceRead
				for _, other := range cases {
					statement := statements[other.statement]
					if !statement.meaning {
						continue
					}
					if _, read := meaning[other]; read || !slices.Equal(keptOf(t, other.form), kept) {
						continue
					}
					through := parametersOf(other.project, other.filter)
					offsets := offsetsOf(filters[other.filter])
					through.limit += offsets[len(offsets)-1]
					group = append(group, other)
					reads = append(reads, searchReferenceRead{
						statement: statement.selectText(mainAt4975MovedStatements(through.kinds)),
						arguments: mainAt4975Arguments(bindOf(other.statement)(through), true),
						// Exact reference work is not a production latency check: the read
						// keeps the live settings but lifts their bound, and the test harness
						// bounds it.
						settings: append(settingsOf(other.statement, other.project), "set local statement_timeout = 0"),
					})
				}
				for at, answer := range readMeaningReferences(t, ctx, fixture.database, kept, reads) {
					meaning[group[at]] = answer
				}
				answer, read := meaning[key]
				if !read {
					t.Fatalf("no read of main's meaning statements answered %+v, so its subtests have no reference", key)
				}
				return answer
			}
			for _, key := range cases {
				statement := statements[key.statement]
				scope := "every project"
				if key.project != every {
					scope = key.project
				}
				settings := settingsOf(key.statement, key.project)
				bind := bindOf(key.statement)
				filter := filters[key.filter]
				parameters := parametersOf(key.project, key.filter)
				live := statement.selectText(parameters.kinds.statements())
				for _, offset := range offsetsOf(filter) {
					t.Run(fmt.Sprintf("%s, %s, %s, offset %d", statement.name, scope, filter.name, offset), func(t *testing.T) {
						page := parameters
						page.offset = offset
						arguments := presentSearchArguments(t, ctx, fixture.database, page, bind(page))
						if statement.meaning {
							arguments = movedArgumentsAsRouted(t, fixture.database, page, arguments)
						}
						want := movedAsComments(reference(t, key).page(offset, page.limit))
						got := readStatementAnswer(t, ctx, fixture.database, live, arguments, settings)
						requirePresentAnswer(t, ctx, fixture.database, page, got, want)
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
					})
				}
			}
		})
	}
}

// TestASearchAtACutAnswersMainsRowsOrderTotalAndReachable holds R3 at a cut: each of search's
// statements at a cut, searchAsOfQuery, searchAsOfKeywordQuery with q inlined,
// searchAsOfMeaningQuery and searchAsOfMeaningScopedQuery, built for a search that ranks each post
// kind first and for one that reads them whole, answers the rows, the order, the total and the
// reachable of main's statement of the same shape at 88530c67 (mainAt8853AsOfText,
// mainAt8853AsOfStatement), for each set of kinds a filter row names, over the same arguments, at
// the same cut and under the settings the route runs them under (searchScanSettings over
// searchKeywordScan or searchMeaningScan), the 15-second bound among them, each sent in an Exec of
// its own as beginSearchScan sends them at a cut. Each meaning statement answers as main's of the
// same project scope does less exactly its document and comment meaning arms
// (mainAt8853AsOfMeaningWithoutDocumentAndCommentArms), which a search at a past time leaves out,
// with every keyword leg kept, and with its message arm answering a moved post as this build's
// moved posts' arm does (mainAt8853AsOfMovedPosts); the scoped one runs only for the filter rows
// that name the project, since with $2 empty its walks keep no window and no search naming no
// project runs it (meaningStatementAtACut). Each meaning statement binds the moved posts' arm's
// arguments as the route does (movedArgumentsAsRouted). A search whose kinds are documents alone runs
// no meaning statement at a cut (runSearch): for those filter rows the route sends
// searchAsOfKeywordQuery with q inlined, and keywords_only sends searchAsOfQuery, and both are held
// to main's keyword statement. A set of kinds that holds comments runs the meaning statement, whose
// moved posts' arm answers for main's message arm, so main's text for a set leaves its messages out
// where the set leaves comments out (mainMovedKinds).
//
// The corpus is written through the routes, so each item has the events the keyword table and
// the shadows read at a cut: an issue whose title and spec hold the word, with a second version of
// its spec before the cut, two comments and an ask that hold it, a moved post that holds it,
// written as the base writes one (baseIssueMessage), a window of each comment and of the moved
// post embedded before the cut, and two documents that hold it, one marked deleted before the cut
// (markDeleted). A second project holds an issue with a moved post that holds no word of the query
// and whose window, embedded before the cut, is near the query: a search of every project finds
// that post by meaning, and a search of the first project leaves it out.
// After the cut one comment is edited to drop the word and another is written with it, the other
// document is marked deleted, the spec gets a third version, and the keyword table is filled past
// the cut. A statement that ranks first serves only a search that narrows by no status, author or
// time, so it runs with no filter, with a project and with each kinds row; one that reads whole
// runs with every filter row. The scoped statement runs only for a row that names the project, so
// each set of kinds that keeps a meaning arm has a row of its own that names the project too, which
// only the scoped statement runs. Each runs for two pages: the first of the default limit, and two
// rows from the second. The unfiltered first page of each must hold the comment edited after the
// cut, by the word it held then, and not the comment written after the cut, and must hold the
// document marked deleted after the cut and not the one marked before it, so each pair compared is
// of statements that read the cut, the deletion mark at the cut among it.
//
// The window of the comment that stays as it was is above searchMeaningFloor and was embedded
// before the cut, so main's comment arm ranks that comment by meaning. On the unfiltered first page
// of each meaning statement, main's statement with both arms must answer otherwise than the
// oracle: a head that still ranked a comment by meaning at a cut would fail the comparison.
//
// It runs in two phases, so that this build's answer on the table after the keyword fill's
// background pass narrows it is held to main's answer on the table as the fill wrote it. First the
// table is filled with no sweep, every row whole, and main's answer is read for every statement,
// filter and page. Then one whole sweep of the pass runs (textversions.SweepToEnd), which must
// narrow at least one issue row, the issue's version at the cut among them, since the spec's third
// version replaced it; and this build's answer for each statement, filter and page on the table
// under the rule must be main's.
func TestASearchAtACutAnswersMainsRowsOrderTotalAndReachable(t *testing.T) {
	t.Parallel()
	const word, project, otherProject = "wombat", "ORACUT", "ORAOTH"
	w := newSearchAtCutWorld(t, project, "Wombat census", "The wombat count for the season.")
	w.embedder.vectors[word] = queryVector()
	agentEdit(t, w.handler, w.spec, 2, map[string]string{"op": "insert", "after": "end", "markdown": "The wombat burrows by the creek hold two litters.\n"})
	kept := w.comment(t, "A wombat sighting at the creek.")
	edited := w.comment(t, "Two wombat burrows by the fence.")
	message := w.movedPost(t, "The wombat survey starts at dawn.")
	createIssueAsk(t, w.handler, w.issue, "Count the wombat burrows again?")
	otherIssue := createInteractionIssue(t, w.handler, otherProject, "Tally elsewhere", "The other survey.")
	other := &searchAtCutWorld{handler: w.handler, database: w.database, served: w.served, embedder: w.embedder, issue: otherIssue.Key}
	otherMessage := other.movedPost(t, "The tally of the other survey.")
	goneBefore := uploadSearchDocument(t, w.handler, w.issue, "wombat-tally.md", "# Wombat tally\n\nThe wombat tally of the first survey.\n")
	goneAfter := uploadSearchDocument(t, w.handler, w.issue, "wombat-notes.md", "# Wombat notes\n\nThe wombat notes of the second survey.\n")
	markDeleted(t, w.database, goneBefore.ID, 1)
	w.embedPost(t, "comment", kept, angledVector(0.9, 2))
	w.embedPost(t, "comment", edited, angledVector(0.85, 3))
	w.embedPost(t, "message", message, angledVector(0.8, 4))
	w.embedPost(t, "message", otherMessage, angledVector(0.88, 5))
	processAllPending(t, w.database, w.embedder)
	requireMovedPostCopied(t, w.database, message, otherMessage)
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
	statements := []struct {
		name                                string
		meaning, ranksFirst, scoped, inline bool
	}{
		{"searchAsOfQuery ranking first", false, true, false, false},
		{"searchAsOfQuery reading whole", false, false, false, false},
		{"searchAsOfKeywordQuery inlined ranking first", false, true, false, true},
		{"searchAsOfKeywordQuery inlined reading whole", false, false, false, true},
		{"searchAsOfMeaningQuery ranking first", true, true, false, false},
		{"searchAsOfMeaningQuery reading whole", true, false, false, false},
		{"searchAsOfMeaningScopedQuery ranking first", true, true, true, false},
		{"searchAsOfMeaningScopedQuery reading whole", true, false, true, false},
	}
	since := cut.Time().Add(-time.Hour)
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
		wordsAlone := !slices.ContainsFunc(named, func(kind string) bool { return kind != "document" })
		filters = append(filters, cutFilter{"kinds " + strings.Join(named, " and "),
			func(p *searchParameters) { p.kinds = set }, false, wordsAlone, false})
		if !wordsAlone {
			filters = append(filters, cutFilter{"project " + project + ", kinds " + strings.Join(named, " and "),
				func(p *searchParameters) { p.project, p.kinds = project, set }, false, false, true})
		}
	}
	pages := []struct{ limit, offset int }{{searchDefaultLimit, 0}, {2, 1}}

	// The first phase: main's answer to each statement, filter and page, on the table as the fill
	// wrote it, every row whole.
	type cutCase struct {
		name       string
		unfiltered bool
		live       string
		arguments  []any
		settings   []string
		main       statementAnswer
	}
	var cases []cutCase
	for _, statement := range statements {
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
				liveArguments := arguments
				if statement.meaning {
					liveArguments = movedArgumentsAsRouted(t, w.database, parameters, arguments)
				}
				set := mainMovedKinds(parameters.kinds)
				text := mainAt8853AsOfText(statement.meaning, statement.ranksFirst, statement.scoped, set)
				if statement.meaning && set&(1<<searchCommentKind) == 0 {
					text = mainAt8853AsOfMovedPosts(text)
				}
				base := text
				if statement.meaning {
					base = mainAt8853AsOfMeaningWithoutDocumentAndCommentArms(text, statement.scoped, set)
				}
				// main's statements at 88530c67 number their parameters as this build's do, so both
				// sides bind the same arguments.
				mainAnswer := readStatementAnswer(t, ctx, w.database, mainAt8853AsOfStatement(base, statement.meaning, cut.Time(), set), arguments, settings)
				unfiltered := filter.narrow == nil && page.offset == 0
				// The other project's moved post must be a meaning hit of every project, or a scoped
				// statement that read every project's copies would answer as main's does.
				if statement.meaning && unfiltered && !slices.Contains(mainAnswer.items, "comment/"+otherMessage) {
					t.Fatalf("%s, unfiltered first page: main's statement answers no moved post %s of %s by meaning, so no row could find a scoped statement that reads another project's copies:\n%s",
						statement.name, otherMessage, otherProject, strings.Join(mainAnswer.rows, "\n"))
				}
				if statement.meaning && unfiltered {
					both := readStatementAnswer(t, ctx, w.database, mainAt8853AsOfStatement(text, true, cut.Time(), set), arguments, settings)
					if slices.Equal(both.rows, mainAnswer.rows) {
						t.Fatalf("%s, unfiltered first page: main's statement with its document and comment arms answers as the oracle without them, so the comparison could not find a head that still ranked a comment by meaning at a cut:\n%s",
							statement.name, strings.Join(mainAnswer.rows, "\n"))
					}
				}
				cases = append(cases, cutCase{
					name:       fmt.Sprintf("%s, %s, limit %d offset %d", statement.name, filter.name, page.limit, page.offset),
					unfiltered: unfiltered,
					live:       live,
					arguments:  liveArguments,
					settings:   settings,
					main:       mainAnswer,
				})
			}
		}
	}

	// The second phase: the sweep narrows the replaced issue versions, the one at the cut among
	// them, and this build's statements read the table under the rule.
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
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := readStatementAnswer(t, ctx, w.database, c.live, c.arguments, c.settings)
			if !slices.Equal(got.asMain, c.main.asMain) {
				t.Fatalf("this build's statement at the cut, on the table under the rule, answered\n%s\nwant main's on the table the fill wrote\n%s",
					strings.Join(got.asMain, "\n"), strings.Join(c.main.asMain, "\n"))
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
