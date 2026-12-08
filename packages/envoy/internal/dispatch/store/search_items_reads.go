package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// The reads of the search table (search_items, 20261201082431), of its term statistics
// (20261202123349) and of its worker's cursor that api and cmd/dispatch-seed run, here since a
// statement runs in a store of the module that owns the tables it reads. Several bind the rules
// of a reader that packages access and refs build - the projects a reader may read
// (access.ProjectClause and the rules of an item's own row) and the nodes a reader may see
// (refs.VisibleEnd) - and both of those packages import this one, so each such statement is
// written out here whole, as those builders make it, and a change of one of those rules is
// written into it here by hand.

// Querier is what a read here runs on: a *Pool and a pgx.Tx alike.
type Querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// RelatedTermStatsCTEs is the read of the search table's term statistics that api's
// relatedTermsSQL picks the related-item check's words by: CTEs over text_lexemes (lexeme), the
// text's lexemes, and own_items (kind, id, lexemes), the counted items of the check's own source,
// which the statement defines before them, for the project $1 names, read by the reader whose
// projects the statement binds at $6 (access.VisibilityArgument). TextTermStatsQuery holds the
// same read over its own text, with nothing more subtracted and its reader at $3, so the
// statistics are corrected for what a reader may not read in one form.
//
// The statistics (search_items_terms and search_items_term_totals) count each item of the project
// whose node was not reserved for its author when the search table's worker took it
// (countSearchItemsQuery). An item reserved since by a change of visibility alone stays counted
// until the worker takes its `keyword` mark, so the read subtracts, from each lexeme's ndoc and
// from the item count, the counted items of the project (search_items_counted) whose node is
// reserved for its author now (graph_nodes, read through graph_nodes_author_only,
// 20261202123350): no item some reader may not read moves a df or N, from the moment its
// visibility changes. Each df also leaves out the items of own_items; an item both name is
// subtracted once.
//
// It sums only over a project of its scope that the reader may read: each of its reads of the
// three tables keeps a row of a project the reader's projects pass (access.ProjectClause over the
// row's own project_key), so the statistics of a project the reader may not read are none at all,
// as those of a project no build has made are: no totals row, and every df null.
//
// It writes four CTEs:
//
//   - hidden, the counted items of the project whose node is reserved for its author now;
//   - subtracted_counts, for each lexeme of the text, how many of those and of own_items hold it;
//   - totals, the project's item count less the hidden items, as items, and no row where the
//     project has no totals row the reader may read: statistics no build has made yet, which the
//     worker builds in its next pass (RebuildUnbuiltSearchItemsTerms), or those of a project the
//     reader may not read;
//   - term_stats, one row for each lexeme of the text: df, the lexeme's ndoc less the items
//     subtracted_counts holds of it, never below 0, and null where the statistics hold no such
//     lexeme or no totals row; and items, totals' item count, null where it has no row.
const RelatedTermStatsCTEs = `hidden as (
  select c.kind, c.id, c.lexemes
    from public.graph_nodes g
    left join public.artifacts a on g.kind = 'artifact' and a.ref_key = g.id
    join public.search_items_counted c
      on c.kind = case when g.kind = 'artifact' then 'document' else g.kind end
     and c.id = case when g.kind = 'artifact' then a.id::text else g.id end
   where g.visibility = 'author' and c.project_key = $1 and /* project access: ProjectClause */ coalesce((coalesce(($6::jsonb->>'all')::boolean, false) or ($6::jsonb->'sees') ? (c.project_key)), false)
),
subtracted_counts as (
  select u.lexeme, count(*) as n
    from (select h.kind, h.id, h.lexemes from hidden h union select x.kind, x.id, x.lexemes from own_items x) x cross join lateral unnest(x.lexemes) u(lexeme)
   where u.lexeme in (select lexeme from text_lexemes)
   group by u.lexeme
),
totals as (
  select greatest(t.items - (select count(*) from hidden), 0) as items
    from public.search_items_term_totals t
   where t.project_key = $1 and /* project access: ProjectClause */ coalesce((coalesce(($6::jsonb->>'all')::boolean, false) or ($6::jsonb->'sees') ? (t.project_key)), false)
),
term_stats as (
  select l.lexeme,
         case when t.items is not null and s.ndoc is not null then greatest(s.ndoc - coalesce(x.n, 0), 0) end as df,
         t.items
    from text_lexemes l
    left join totals t on true
    left join public.search_items_terms s on s.project_key = $1 and s.lexeme = l.lexeme and /* project access: ProjectClause */ coalesce((coalesce(($6::jsonb->>'all')::boolean, false) or ($6::jsonb->'sees') ? (s.project_key)), false)
    left join subtracted_counts x on x.lexeme = l.lexeme
)`

// TextTermStatsQuery is the term statement of the near-copy gate (api's pickRelatedTerms with
// priceUnknownTerms) and of the related-item check's weights (api's weighRelatedTerms), in api's
// relatedTermsSQL's columns: for every lexeme of the text, its tf, its quoted form, its df in the
// project, an empty surface and the project's item count. The text is tokenized as
// relatedTermsSQL tokenizes it, so its lexemes are the ones stored vectors hold.
//
// df and the item count are the search table's term statistics of the project less the counted
// items whose node is reserved for its author now (RelatedTermStatsCTEs' read, with nothing more
// subtracted): the weights count no item some reader may not read. A df that the subtraction
// brings to 0 is priced as a word the statistics do not hold.
//
// A project with no totals row has statistics no build has made yet
// (RebuildUnbuiltSearchItemsTerms), and the statement reads none of it: df and the item count are
// null, so the picker prices no lexeme and takes each at df 1, and every term weighs the same.
// That is what the gate weighed in a project with no statistics before it read the search table,
// and a project's statistics are built by the worker's first pass that finds the project without
// them.
//
// It excludes no owner's items, since the new issue owns none yet, and reads no surface, since the
// gate names no search words.
//
// Parameters: $1 project, $2 text, $3 the reader's projects (access.VisibilityArgument).
const TextTermStatsQuery = `
with text_lexemes as (
  select u.lexeme, coalesce(array_length(u.positions, 1), 1) as tf
    from unnest(search_vector('', search_document_text($2::text))) u
),
hidden as (
  select c.kind, c.id, c.lexemes
    from public.graph_nodes g
    left join public.artifacts a on g.kind = 'artifact' and a.ref_key = g.id
    join public.search_items_counted c
      on c.kind = case when g.kind = 'artifact' then 'document' else g.kind end
     and c.id = case when g.kind = 'artifact' then a.id::text else g.id end
   where g.visibility = 'author' and c.project_key = $1 and /* project access: ProjectClause */ coalesce((coalesce(($3::jsonb->>'all')::boolean, false) or ($3::jsonb->'sees') ? (c.project_key)), false)
),
subtracted_counts as (
  select u.lexeme, count(*) as n
    from (select h.kind, h.id, h.lexemes from hidden h) x cross join lateral unnest(x.lexemes) u(lexeme)
   where u.lexeme in (select lexeme from text_lexemes)
   group by u.lexeme
),
totals as (
  select greatest(t.items - (select count(*) from hidden), 0) as items
    from public.search_items_term_totals t
   where t.project_key = $1 and /* project access: ProjectClause */ coalesce((coalesce(($3::jsonb->>'all')::boolean, false) or ($3::jsonb->'sees') ? (t.project_key)), false)
),
term_stats as (
  select l.lexeme,
         case when t.items is not null and s.ndoc is not null then greatest(s.ndoc - coalesce(x.n, 0), 0) end as df,
         t.items
    from text_lexemes l
    left join totals t on true
    left join public.search_items_terms s on s.project_key = $1 and s.lexeme = l.lexeme and /* project access: ProjectClause */ coalesce((coalesce(($3::jsonb->>'all')::boolean, false) or ($3::jsonb->'sees') ? (s.project_key)), false)
    left join subtracted_counts x on x.lexeme = l.lexeme
)
select l.lexeme, l.tf, quote_literal(l.lexeme), s.df, ''::text, s.items
  from text_lexemes l
  join term_stats s on s.lexeme = l.lexeme`

// QueryTextTermStats runs TextTermStatsQuery on q over text, for project as the reader whose
// projects sees binds (access.VisibilityArgument) may read its statistics, and answers its rows.
func QueryTextTermStats(ctx context.Context, q Querier, project, text string, sees []byte) (pgx.Rows, error) {
	return q.Query(ctx, TextTermStatsQuery, project, text, sees)
}

// ReadableOffersQuery answers which of the items a kept answer's related-item checks offered a
// reader may read now (api's answerLessUnreadableOffers). $1 and $2 are each offer's kind and id,
// pairwise, as the check answered them (model.WriteSuggestion), $3 the acting credential
// (refs.VisibilityArg) and $4 the caller's projects (access.VisibilityArgument). It answers the
// place in those lists, from 1, of each offer that passes the two tests the check's own
// statements bind over the rows they rank (api's searchKindsCTE): the registry's predicate over
// the item's node (refs.VisibleEnd over the kinds an offer names, api's searchRowKinds), which
// compares an author-only node's author with the author $3 proved (graphstore.AuthorIsSQL), a
// search row's kind being the reader's word for it, and `document` the node kind `artifact`; and
// the rule of project access over the item's own row (api's searchItemAccess, which an offer that
// carries its kind and its id alone reads by its primary key). Each offer reads graph_nodes and
// its own row by their primary keys.
const ReadableOffersQuery = `
	select offered.place
	  from unnest($1::text[], $2::text[]) with ordinality as offered (kind, id, place)
	 where /* visibility predicate: every kind */(coalesce((select visible_node.visibility <> 'author' or (case when (case when visible_node.kind = 'block' and (visible_node.id like 'lens/%') then 'lens_block' else visible_node.kind end) in ('interaction') then coalesce((coalesce(visible_node.made_by->>'id', '') <> '' or coalesce(visible_node.made_by->>'owner', '') <> '' or coalesce(visible_node.made_by->>'service', '') <> '') and jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', coalesce(visible_node.made_by->>'id', ''), 'owner', visible_node.made_by->'owner', 'service', visible_node.made_by->'service') = ($3::jsonb - 'author'::text), false) else coalesce(case
		when coalesce(visible_node.made_by->>'owner', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'owner') else visible_node.made_by->>'owner' end)
		when visible_node.made_by->>'kind' = 'user' and coalesce(visible_node.made_by->>'id', '') <> ''
			then jsonb_build_object('kind', 'person', 'id', case when 'person' = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'id', '') <> ''
		     and (coalesce(visible_node.made_by->>'kind', '') <> 'session' or visible_node.made_by->>'proven' = 'true')
			then jsonb_build_object('kind', coalesce(visible_node.made_by->>'kind', ''), 'id', case when coalesce(visible_node.made_by->>'kind', '') = 'person' then user_threads_login(visible_node.made_by->>'id') else visible_node.made_by->>'id' end)
		when coalesce(visible_node.made_by->>'service', '') <> ''
			then jsonb_build_object('kind', 'service', 'id', case when 'service' = 'person' then user_threads_login(visible_node.made_by->>'service') else visible_node.made_by->>'service' end)
	end = jsonb_build_object('kind', ($3::jsonb -> 'author')->>'kind', 'id', case when ($3::jsonb -> 'author')->>'kind' = 'person' then user_threads_login(($3::jsonb -> 'author')->>'id') else ($3::jsonb -> 'author')->>'id' end), false) end)
		from graph_nodes visible_node where visible_node.kind = (case case offered.kind when 'document' then 'artifact' else offered.kind end when 'lens_block' then 'block' else case offered.kind when 'document' then 'artifact' else offered.kind end end) and visible_node.id = case case offered.kind when 'document' then 'artifact' else offered.kind end when 'artifact' then (select store_artifact.ref_key from artifacts store_artifact where store_artifact.id::text = offered.id) else offered.id end), true))
	   and (case when null::text is not null then /* project access: IssueProjectClause */ coalesce(/* project access: ProjectClause */ coalesce((coalesce(($4::jsonb->>'all')::boolean, false) or ($4::jsonb->'sees') ? ((select clause_issue.project_key from issues clause_issue where clause_issue.key = null::text))), false), false)
      when null::text is not null then /* project access: ProjectClause */ coalesce((coalesce(($4::jsonb->>'all')::boolean, false) or ($4::jsonb->'sees') ? (null::text)), false)
      else case offered.kind
        when 'issue' then /* project access: IssueProjectClause */ coalesce(/* project access: ProjectClause */ coalesce((coalesce(($4::jsonb->>'all')::boolean, false) or ($4::jsonb->'sees') ? ((select clause_issue.project_key from issues clause_issue where clause_issue.key = offered.id))), false), false)
        when 'document' then exists (select 1 from artifacts access_item where access_item.id = (case when offered.id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (offered.id)::uuid end) and /* project access: DocumentClause */ coalesce((case when access_item.project_key is not null then /* project access: ProjectClause */ coalesce((coalesce(($4::jsonb->>'all')::boolean, false) or ($4::jsonb->'sees') ? (access_item.project_key)), false) else /* project access: PartyClause */ coalesce((coalesce(($4::jsonb->>'all')::boolean, false)
		or ((('person:' || ($4::jsonb->>'person')) = any(array['session:' || access_item.session_id])
				or ('session:' || ($4::jsonb->>'session')) = any(array['session:' || access_item.session_id])
				or (coalesce(($4::jsonb->>'open')::boolean, false) and (not coalesce(($4::jsonb->>'private')::boolean, false) or coalesce(cardinality(array['session:' || access_item.session_id]), 0) > 0))
				or (not coalesce(($4::jsonb->>'open')::boolean, false) and coalesce(cardinality(array['session:' || access_item.session_id]), 0) > 0 and not exists (
					select 1 from unnest(array['session:' || access_item.session_id]) party
					where party not like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest(array['session:' || access_item.session_id]) party
				where party like 'session:%' and not (/* project access: SessionClause */ coalesce((coalesce(($4::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $4::jsonb->>'session'
		or (coalesce(($4::jsonb->>'open')::boolean, false) and not coalesce(($4::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), $4::jsonb,
			case when coalesce(($4::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false) and /* project access: SessionContentClause */ coalesce((coalesce(($4::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $4::jsonb->>'session'
		or (coalesce(($4::jsonb->>'open')::boolean, false) and not coalesce(($4::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), $4::jsonb)), false))
				offset 0))), false) end), false) offset 0)
        when 'comment' then exists (select 1 from comments access_item where access_item.id = (case when offered.id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (offered.id)::uuid end) and (case when access_item.issue_key is not null then /* project access: IssueProjectClause */ coalesce(/* project access: ProjectClause */ coalesce((coalesce(($4::jsonb->>'all')::boolean, false) or ($4::jsonb->'sees') ? ((select clause_issue.project_key from issues clause_issue where clause_issue.key = access_item.issue_key))), false), false)
      else exists (select 1 from artifacts access_document where access_document.id = access_item.artifact_id
                     and /* project access: DocumentClause */ coalesce((case when access_document.project_key is not null then /* project access: ProjectClause */ coalesce((coalesce(($4::jsonb->>'all')::boolean, false) or ($4::jsonb->'sees') ? (access_document.project_key)), false) else /* project access: PartyClause */ coalesce((coalesce(($4::jsonb->>'all')::boolean, false)
		or ((('person:' || ($4::jsonb->>'person')) = any(array['session:' || access_document.session_id])
				or ('session:' || ($4::jsonb->>'session')) = any(array['session:' || access_document.session_id])
				or (coalesce(($4::jsonb->>'open')::boolean, false) and (not coalesce(($4::jsonb->>'private')::boolean, false) or coalesce(cardinality(array['session:' || access_document.session_id]), 0) > 0))
				or (not coalesce(($4::jsonb->>'open')::boolean, false) and coalesce(cardinality(array['session:' || access_document.session_id]), 0) > 0 and not exists (
					select 1 from unnest(array['session:' || access_document.session_id]) party
					where party not like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest(array['session:' || access_document.session_id]) party
				where party like 'session:%' and not (/* project access: SessionClause */ coalesce((coalesce(($4::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $4::jsonb->>'session'
		or (coalesce(($4::jsonb->>'open')::boolean, false) and not coalesce(($4::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), $4::jsonb,
			case when coalesce(($4::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false) and /* project access: SessionContentClause */ coalesce((coalesce(($4::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $4::jsonb->>'session'
		or (coalesce(($4::jsonb->>'open')::boolean, false) and not coalesce(($4::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), $4::jsonb)), false))
				offset 0))), false) end), false) offset 0) end) offset 0)
        when 'ask' then exists (select 1 from asks access_item where access_item.id = (case when offered.id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (offered.id)::uuid end) and (case when access_item.issue_key is not null then /* project access: IssueProjectClause */ coalesce(/* project access: ProjectClause */ coalesce((coalesce(($4::jsonb->>'all')::boolean, false) or ($4::jsonb->'sees') ? ((select clause_issue.project_key from issues clause_issue where clause_issue.key = access_item.issue_key))), false), false)
      else exists (select 1 from artifacts access_document where access_document.id = coalesce(access_item.artifact_id, access_item.block_artifact_id)
                     and /* project access: DocumentClause */ coalesce((case when access_document.project_key is not null then /* project access: ProjectClause */ coalesce((coalesce(($4::jsonb->>'all')::boolean, false) or ($4::jsonb->'sees') ? (access_document.project_key)), false) else /* project access: PartyClause */ coalesce((coalesce(($4::jsonb->>'all')::boolean, false)
		or ((('person:' || ($4::jsonb->>'person')) = any(array['session:' || access_document.session_id])
				or ('session:' || ($4::jsonb->>'session')) = any(array['session:' || access_document.session_id])
				or (coalesce(($4::jsonb->>'open')::boolean, false) and (not coalesce(($4::jsonb->>'private')::boolean, false) or coalesce(cardinality(array['session:' || access_document.session_id]), 0) > 0))
				or (not coalesce(($4::jsonb->>'open')::boolean, false) and coalesce(cardinality(array['session:' || access_document.session_id]), 0) > 0 and not exists (
					select 1 from unnest(array['session:' || access_document.session_id]) party
					where party not like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest(array['session:' || access_document.session_id]) party
				where party like 'session:%' and not (/* project access: SessionClause */ coalesce((coalesce(($4::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $4::jsonb->>'session'
		or (coalesce(($4::jsonb->>'open')::boolean, false) and not coalesce(($4::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), $4::jsonb,
			case when coalesce(($4::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false) and /* project access: SessionContentClause */ coalesce((coalesce(($4::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $4::jsonb->>'session'
		or (coalesce(($4::jsonb->>'open')::boolean, false) and not coalesce(($4::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), $4::jsonb)), false))
				offset 0))), false) end), false) offset 0) end) offset 0)
        when 'message' then exists (select 1 from messages access_item where access_item.id = (case when offered.id ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then (offered.id)::uuid end) and /* project access: MessageClause */ coalesce((case when access_item.issue_key is not null then /* project access: IssueProjectClause */ coalesce(/* project access: ProjectClause */ coalesce((coalesce(($4::jsonb->>'all')::boolean, false) or ($4::jsonb->'sees') ? ((select clause_issue.project_key from issues clause_issue where clause_issue.key = access_item.issue_key))), false), false)
		else /* project access: PartyClause */ coalesce((coalesce(($4::jsonb->>'all')::boolean, false)
		or ((('person:' || ($4::jsonb->>'person')) = any((select message_node.parties from graph_nodes message_node
		where message_node.kind = 'message' and message_node.id = access_item.id::text)::text[])
				or ('session:' || ($4::jsonb->>'session')) = any((select message_node.parties from graph_nodes message_node
		where message_node.kind = 'message' and message_node.id = access_item.id::text)::text[])
				or (coalesce(($4::jsonb->>'open')::boolean, false) and (not coalesce(($4::jsonb->>'private')::boolean, false) or coalesce(cardinality((select message_node.parties from graph_nodes message_node
		where message_node.kind = 'message' and message_node.id = access_item.id::text)::text[]), 0) > 0))
				or (not coalesce(($4::jsonb->>'open')::boolean, false) and coalesce(cardinality((select message_node.parties from graph_nodes message_node
		where message_node.kind = 'message' and message_node.id = access_item.id::text)::text[]), 0) > 0 and not exists (
					select 1 from unnest((select message_node.parties from graph_nodes message_node
		where message_node.kind = 'message' and message_node.id = access_item.id::text)::text[]) party
					where party not like 'session:%'
					offset 0)))
			and not exists (
				select 1 from unnest((select message_node.parties from graph_nodes message_node
		where message_node.kind = 'message' and message_node.id = access_item.id::text)::text[]) party
				where party like 'session:%' and not (/* project access: SessionClause */ coalesce((coalesce(($4::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $4::jsonb->>'session'
		or (coalesce(($4::jsonb->>'open')::boolean, false) and not coalesce(($4::jsonb->>'private')::boolean, false))
		or session_clause_visible((substr(party, 9)), $4::jsonb,
			case when coalesce(($4::jsonb->>'private')::boolean, false) then exists (
				select 1 from session_projects_filled
				offset 0)
			else true end)), false) and /* project access: SessionContentClause */ coalesce((coalesce(($4::jsonb->>'all')::boolean, false) or (substr(party, 9)) = $4::jsonb->>'session'
		or (coalesce(($4::jsonb->>'open')::boolean, false) and not coalesce(($4::jsonb->>'private')::boolean, false))
		or session_content_visible((substr(party, 9)), $4::jsonb)), false))
				offset 0))), false) end), false) offset 0)
        else false end
    end)`

// ReadableOfferPlaces runs ReadableOffersQuery over the offers of kinds and ids, pairwise, for
// the acting credential seen (refs.VisibilityArg) and the caller's projects sees
// (access.VisibilityArgument), and answers the place, from 1, of each offer the reader may read.
func (s *Store) ReadableOfferPlaces(ctx context.Context, kinds, ids []string, seen any, sees []byte) ([]int, error) {
	rows, err := s.Pool.Query(ctx, ReadableOffersQuery, kinds, ids, seen, sees)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int])
}

// SearchTermQueuedProjectsQuery is every project a row of search_term_queue names, each once, in
// key order: the project of the row's item as api's searchTermQueueProjectSQL reads it, an
// issue's and a message's from its issue, a comment's and an ask's from its issue else its
// document, a document's from its artifact, which must be a doc.
const SearchTermQueuedProjectsQuery = `select distinct p.project_key
  from (select coalesce(
           (select i.project_key from issues i where i.key = q.issue_key),
           (select a.project_key from artifacts a where a.id = q.artifact_id and (q.kind <> 'document' or a.kind = 'doc'))) as project_key from search_term_queue q) p
 where p.project_key is not null
 order by 1`

// SearchTermQueuedProjects answers SearchTermQueuedProjectsQuery on q: the projects whose release
// before's term statistics the related terms refresh's queue holds a change of (api's
// refreshQueuedSearchTermStats).
func SearchTermQueuedProjects(ctx context.Context, q Querier) ([]string, error) {
	rows, err := q.Query(ctx, SearchTermQueuedProjectsQuery)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// searchItemsDocumentsMatchingQuery counts, for each word of $1 in its order, the documents of the
// search table whose vector matches plainto_tsquery('english', word): one row for each document
// at its latest version with markdown, the rows search's document arm, the related-item check and
// the near-copy gate read.
const searchItemsDocumentsMatchingQuery = `
	select (select count(*) from public.search_items s
	         where s.kind = 'document' and s.search @@ plainto_tsquery('english', w.word))
	  from unnest($1::text[]) with ordinality as w (word, n)
	 order by w.n`

// SearchItemsDocumentsMatching answers, for each of words in its order, how many documents of
// the search table match it (searchItemsDocumentsMatchingQuery): what cmd/dispatch-seed's word
// report chooses its rare, medium and common word by.
func (s *Store) SearchItemsDocumentsMatching(ctx context.Context, words []string) ([]int, error) {
	rows, err := s.Pool.Query(ctx, searchItemsDocumentsMatchingQuery, words)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int])
}

// searchItemsCursorPresentQuery answers whether the schema carries the search table's worker's
// cursor and term statistics (20261202123349), read from the catalogue.
const searchItemsCursorPresentQuery = `select to_regclass('search_items_cursor') is not null`

// SearchItemsCursorPresent answers searchItemsCursorPresentQuery: a database migrated from a
// release before 20261202123349 has the search table and its queue and neither the worker's
// cursor nor its statistics, and the worker that reads them does not run there
// (cmd/dispatch-seed's settling of the statistics).
func (s *Store) SearchItemsCursorPresent(ctx context.Context) (bool, error) {
	var present bool
	if err := s.Pool.QueryRow(ctx, searchItemsCursorPresentQuery).Scan(&present); err != nil {
		return false, fmt.Errorf("look for the search table's cursor: %w", err)
	}
	return present, nil
}
