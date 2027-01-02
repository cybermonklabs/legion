-- Counts of values that could stand in the old link tables alone, beside those of archive-selects.sql.
-- Each should be 0, or the archive needs one more SELECT.

-- name: block_links_with_another_time
-- A row of block_refs whose own time or event is not the one that text_links took from the newest fact.
select count(*) filter (where l.from_id is null) as not_in_text_links,
  count(*) filter (where l.created_at <> b.created_at) as another_time,
  count(*) filter (where b.source_seq is not null and l.source_seq is distinct from b.source_seq) as another_event
from public.block_refs b
left join public.text_links l on l.from_kind = 'artifact' and l.from_id = b.artifact_id and l.block_id = b.block_id
  and l.kind = b.kind and l.to_kind = b.to_kind and l.to_id = b.to_id
where b.kind <> 'decided_by';

-- name: text_links_with_another_event
-- A row of refs whose time text_links has, and whose event it has not.
select count(*) as another_event
from public.refs r
where r.source_seq is not null
  and exists (
    select from public.text_links l
    where l.from_kind = r.from_kind and l.from_id::text = r.from_id and l.to_kind = r.to_kind and l.to_id = r.to_id
      and l.created_at <= r.created_at)
  and not exists (
    select from public.text_links l
    where l.from_kind = r.from_kind and l.from_id::text = r.from_id and l.to_kind = r.to_kind and l.to_id = r.to_id
      and (l.source_seq = r.source_seq or l.source_event = r.source_seq));

-- name: decided_by_without_a_fact
-- A row of decided_by that no fact of graph_tuples states. text_links leaves these rows out.
select count(*) as no_fact
from public.block_refs b
where b.kind = 'decided_by'
  and not exists (
    select from public.graph_tuples g
    where g.from_kind = b.node_kind and g.from_id = b.node_address and g.kind = b.kind
      and g.to_kind = b.to_kind and g.to_id = b.to_id and g.to_kind <> 'value' and g.kind <> 'delivered_to');

-- name: links_of_another_kind
-- A row of refs that is no mention, or that starts at no comment, question, message or document.
select count(*) filter (where kind <> 'mentions') as no_mention,
  count(*) filter (where from_kind not in ('artifact', 'ask', 'comment', 'message')) as no_text
from public.refs;
