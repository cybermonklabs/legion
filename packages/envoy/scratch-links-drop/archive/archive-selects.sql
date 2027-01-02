-- The values of the old link tables, of the facts that repeat a link, and of the parts that stand nowhere else.
-- Run them in one read-only snapshot, after release 3 has closed the tables. Each gives the key of the row first
-- and is ordered by that key. They hold ids, times and names, and no words of a text.

-- name: link_facts
-- Each time that a block of a document, or a question, got a link (asserted) or lost it (not asserted), and who did it.
-- Two values of the archive stand in these rows: when a link was taken out, and who wrote a link.
-- The file has as many rows as the job of release 4 deletes.
-- Where who is empty, the writer is the actor of the event source_event, which stays in events.
select seq, from_kind, from_id, kind, to_kind, to_id, asserted, at, who, source_event, legacy_source_seq
from public.graph_tuples
where to_kind <> 'value'
  and ((from_kind = 'block' and from_id not like 'lens/%'
        and kind in ('mentions', 'attests', 'needs', 'parent', 'serves', 'shaped', 'from_ask'))
    or (from_kind = 'ask' and kind = 'shaped'))
order by seq;

-- name: link_first_times
-- When a text first had a link, where each row of text_links for that link is younger or there is none any more.
select r.from_kind, r.from_id, r.to_kind, r.to_id, r.created_at, r.source_seq
from public.refs r
where not exists (
  select from public.text_links l
  where l.from_kind = r.from_kind
    and l.from_id = case when r.from_id ~ '^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$' then r.from_id::uuid end
    and l.to_kind = r.to_kind and l.to_id = r.to_id
    and l.created_at <= r.created_at)
order by r.from_kind, r.from_id, r.to_kind, r.to_id;

-- name: comment_part_rows
-- When the row of each part of a comment was written.
select comment_id, block_id, created_at
from public.comment_blocks
order by comment_id, block_id;

-- name: ask_part_rows
-- When the row of each part of a question was written.
select ask_id, block_id, created_at
from public.ask_blocks
order by ask_id, block_id;
