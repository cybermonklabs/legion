-- Counts of values that could stand in the old link tables alone, beside those of archive-selects.sql.
-- Each should be 0, or the archive needs one more SELECT.

-- name: block_links_that_stand_nowhere
-- A row of block_refs that text_links has not, and one whose own time or event stands neither in text_links nor in any
-- fact of its link. text_links takes the time of the newest fact, and link_facts keeps the time of every fact.
select count(*) filter (where l.from_id is null) as not_in_text_links,
  count(*) filter (where l.created_at <> b.created_at and not exists (
    select from public.graph_tuples g
    where g.from_kind = b.node_kind and g.from_id = b.node_address and g.kind = b.kind
      and g.to_kind = b.to_kind and g.to_id = b.to_id and g.to_kind <> 'value' and g.at = b.created_at)) as time_nowhere,
  count(*) filter (where l.from_id is not null and b.source_seq <> all (array_remove(array[l.source_seq, l.source_event], null)) and not exists (
    select from public.graph_tuples g
    where g.from_kind = b.node_kind and g.from_id = b.node_address and g.kind = b.kind
      and g.to_kind = b.to_kind and g.to_id = b.to_id and g.to_kind <> 'value'
      and b.source_seq in (g.legacy_source_seq, g.source_event))) as event_nowhere
from public.block_refs b
left join public.text_links l on l.from_kind = 'artifact' and l.from_id = b.artifact_id and l.block_id = b.block_id
  and l.kind = b.kind and l.to_kind = b.to_kind and l.to_id = b.to_id
where b.kind <> 'decided_by';

-- name: text_links_that_stand_nowhere
-- A row of refs that link_first_times leaves out, because text_links has the link since then or longer, and whose own
-- time or event no row of text_links has for that link.
select count(*) filter (where earliest <= created_at and not same_time) as time_nowhere,
  count(*) filter (where earliest <= created_at and not same_event) as event_nowhere
from (
  select r.created_at, min(l.created_at) as earliest, bool_or(l.created_at = r.created_at) as same_time,
    r.source_seq is null or coalesce(bool_or(r.source_seq in (l.source_seq, l.source_event)), false) as same_event
  from public.refs r
  join public.text_links l on l.from_kind = r.from_kind and l.from_id::text = r.from_id
    and l.to_kind = r.to_kind and l.to_id = r.to_id
  group by r.from_kind, r.from_id, r.to_kind, r.to_id
) link;

-- name: decided_by_without_a_fact
-- A row of decided_by that no fact of graph_tuples states, and one whose time no such fact has. text_links leaves these
-- rows out, and release 4 deletes no fact of this kind.
select count(*) filter (where not fact.stands) as no_fact,
  count(*) filter (where fact.stands and not fact.same_time) as time_nowhere
from public.block_refs b
cross join lateral (
  select count(*) > 0 as stands, coalesce(bool_or(g.at = b.created_at), false) as same_time
  from public.graph_tuples g
  where g.from_kind = b.node_kind and g.from_id = b.node_address and g.kind = b.kind
    and g.to_kind = b.to_kind and g.to_id = b.to_id and g.to_kind <> 'value'
) fact
where b.kind = 'decided_by';

-- name: links_of_another_kind
-- A row of refs that is no mention, or that starts at no comment, question, message or document.
select count(*) filter (where kind <> 'mentions') as no_mention,
  count(*) filter (where from_kind not in ('artifact', 'ask', 'comment', 'message')) as no_text
from public.refs;
