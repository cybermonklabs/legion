# The values of the old link tables that go into the archive

Release 4 deletes the seven old link tables and the facts that repeat a link. Almost all that they hold stands in `text_links` too. The four SELECTs below read what stands nowhere else.

## The SELECTs

Run them in one read-only snapshot, after release 3 has closed the tables. The archive Job reads as `dispatch_dump_reader`.

| Name | What it keeps | Key and order |
| --- | --- | --- |
| `link_facts` | each time that a text got a link or lost it, and who did it | `seq`, the primary key of `graph_tuples` |
| `link_first_times` | when a text first had a link, where `text_links` has only a later time, or no row for that link | `from_kind, from_id, to_kind, to_id`, the primary key of `refs` |
| `comment_part_rows` | when the row of each part of a comment was written | `comment_id, block_id`, the primary key |
| `ask_part_rows` | when the row of each part of a question was written | `ask_id, block_id`, the primary key |

`link_facts` gives two of the values at once: when a link was taken out, and who wrote it. Both stand in the same rows of `graph_tuples`, so one SELECT reads that table once. Its row count is also the number of rows that the job of release 4 deletes.

Two things to know when you read `link_facts`:

- Where `who` is empty, the writer is the actor of the event `source_event`. That event stays in `events`.
- Where `source_event` is 0, release 2 wrote the row by its trigger. Then `who` and `at` are the writer and the time of the newest version of the document.

```sql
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
-- A message is a comment with the same id, so a row of a message is compared with the links of that comment.
select r.from_kind, r.from_id, r.to_kind, r.to_id, r.created_at, r.source_seq
from public.refs r
where not exists (
  select from public.text_links l
  where l.from_kind = case r.from_kind when 'message' then 'comment' else r.from_kind end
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
```

## How they were tried

`TestArchiveTrial` ran all eight statements on one test database, after saves that set a link, moved it, took it out and set it again. `link_facts` gave 11 rows with both states, `link_first_times` gave the one link that had moved inside a comment, and the counts below, in an earlier form, were 0. On an empty database with sequential scans and sorts turned off, each SELECT followed the primary key named above.

## Rows and times in production

INFRA-10504's architect read these on 2 January 2027 at 05:42Z, without the output of the rows.

| Name | Rows | Time to read |
| --- | ---: | --- |
| `link_facts` | 12 to 16 million, from 12 ranges that hold 6.5% of the table | about 3 minutes, one process, along the primary key |
| `comment_part_rows` | 5,379,168 | 9.2 s, with a sort of 220 MB on disk |
| `ask_part_rows` | 95,222 | 0.12 s |
| `link_first_times` | not known before the copy of release 1 has ended | not known |

`link_facts` reads all of `graph_tuples` once, so its session needs a statement timeout of more than 3 minutes.

## Five counts that should be 0

Each of these finds a value that neither `text_links` nor the SELECTs above keep. If a number is not 0 in production, the archive needs one more SELECT.

Run them once the copy of release 1 (#21870) has ended and `table_copy_open` has no row of `text_links`. Before that, a text that is not copied yet shows up here.

**No number above 0 is a difference that the spec allows.** The differences that "What differs today" names do not show up:

- **A document or a comment had the link earlier than its block.** `link_first_times` keeps that time, and the second count leaves the row out.
- **`text_links` has the time of the newest fact, and the old row has an older one.** That older time stands in an older fact, and `link_facts` keeps it. The first count looks there. It shows only a time or an event that no fact of the link has.
- **`block_refs` has rows of `decided_by`.** Their facts stay. The third count shows only a row whose fact is missing or has another time.

The fourth count finds rows of a kind that the SELECTs do not name.

The fifth count is about messages. Since #11493 each message is a comment with the same id, and `text_links` holds the links of that comment alone. So each link of a message must stand with its comment. The count leaves out a comment whose text was edited after the copy, because its links are those of the new text.

`without_an_issue` is the one number that can be above 0. The copy of #11493 gives no links to the comment of a message that stands on no issue. If it is above 0, such a link stands in the old tables alone, and `link_first_times` keeps the rows of `refs`.

On planted rows, with right rows and one wrong row for each number, each number of the first four counts was 1. For the fifth, five messages gave 2 and 1: one link in `refs` and one in `message_block_refs` had no counterpart, one message had no issue, one comment was edited since, and one had its link.

```sql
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
  join public.text_links l on l.from_kind = case r.from_kind when 'message' then 'comment' else r.from_kind end and l.from_id::text = r.from_id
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

-- name: message_links_without_their_comment
-- A link of a message that the comment of the same id does not state in text_links, though both have the same text.
select count(*) filter (where issue_key is not null and same_text) as not_at_the_comment,
  count(*) filter (where issue_key is null) as without_an_issue
from (
  select m.issue_key, c.body is not distinct from m.body as same_text
  from public.messages m
  join public.refs r on r.from_kind = 'message' and r.from_id = m.id::text
  left join public.comments c on c.id = m.id
  where not exists (
    select from public.text_links l
    where l.from_kind = 'comment' and l.from_id = m.id and l.to_kind = r.to_kind and l.to_id = r.to_id)
  union all
  select m.issue_key, c.body is not distinct from m.body
  from public.messages m
  join public.message_block_refs b on b.message_id = m.id
  left join public.comments c on c.id = m.id
  where not exists (
    select from public.text_links l
    where l.from_kind = 'comment' and l.from_id = m.id and l.block_id = b.block_id and l.kind = b.kind
      and l.to_kind = b.to_kind and l.to_id = b.to_id)
) link;
```
