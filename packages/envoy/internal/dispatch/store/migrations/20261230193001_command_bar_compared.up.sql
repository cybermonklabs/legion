-- 20261230193001_command_bar_compared.up.sql - each short answer, each of its parts and each queued
-- run says what the graph says.
--
-- The comparison is a file of its own, after the one with the guards, because it must hold no lock
-- that stops a write: every save writes the two tables of the graph. The guards compare each write
-- from their commit on. One statement reads both sides at one moment, and every server writes both
-- sides in one transaction, so a write beside it is seen whole or not at all.
--
-- The file repairs nothing. It stops at a row that differs from the graph and lists each one.
-- card_person may be null, because short answers from before that column have none. The parts stand in
-- the graph in the order of their numbers, because the newest one says whether the answer has ended.
-- Each item that an answer cites is a source of it, because the stored sources alone say who may read it.
do $$
declare
  differs text;
begin
  select string_agg(line, '; ' order by line) into differs from (
    select 'short answer ' || r.id || ' ' || case when copies.author is null then 'has no node' else 'differs from the graph: ' || concat_ws(', ',
        case when r.author is distinct from copies.author then 'author' end,
        case when r.project is distinct from copies.project then 'project' end,
        case when r.words is distinct from stated.words then 'words' end,
        case when r.created_at is distinct from stated.created_at then 'created_at' end,
        case when r.ends_at is distinct from stated.ends_at then 'ends_at' end,
        case when r.card_person <> stated.card_person then 'card_person' end) end as line
    from public.going_requests r
    left join lateral public.going_request_copies(r.id) copies on true
    left join public.going_request_facts stated on stated.id = r.id::text
    where (r.author, r.project, r.words, r.created_at, r.ends_at, coalesce(r.card_person, stated.card_person))
      is distinct from (copies.author, copies.project, stated.words, stated.created_at, stated.ends_at, stated.card_person)
    union all
    select 'part ' || coalesce(e.sequence::text, part.sequence::text, 'without a number') || ' of short answer ' || coalesce(e.request_id, part.request_id) || ' differs from the graph'
    from public.going_events e
    full join (
      select r.id as request_id, stated.sequence, stated.name, stated.data, stated.created_at
      from public.going_requests r
      cross join lateral (
        select p.sequence, p.name, p.data, p.created_at from public.going_request_parts p where p.request_id = r.id::text offset 0
      ) stated
    ) part on part.request_id = e.request_id and part.sequence = e.sequence
    where e.request_id is null or part.request_id is null or (e.name, e.data, e.created_at) is distinct from (part.name, part.data, part.created_at)
    union all
    select 'part ' || stated.sequence || ' of short answer ' || r.id || ' stands after part ' || stated.before || ' in the graph'
    from public.going_requests r
    cross join lateral (
      select p.sequence, lag(p.sequence) over (order by p.seq) as before from public.going_request_parts p where p.request_id = r.id::text
    ) stated
    where stated.before >= stated.sequence
    union all
    select 'part ' || e.sequence || ' of short answer ' || e.request_id || ' cites an item that is not stored as its source'
    from public.going_events e
    where e.name = 'item' and not exists (
      select from public.going_request_sources source
      where source.request_id = e.request_id and source.kind = e.data ->> 'kind' and source.item_id = e.data ->> 'id'
    )
    union all
    select 'queued run ' || r.id || ' ' || case when copies.created_at is null then 'has no node' else 'differs from the graph: ' || concat_ws(', ',
        case when r.author_login is distinct from copies.author_login then 'author_login' end,
        case when r.created_at is distinct from copies.created_at then 'created_at' end,
        case when coalesce(r.conversation_id, r.id) is distinct from copies.conversation_id then 'conversation_id' end) end
    from public.going_runs r
    left join lateral public.going_run_copies(r.id) copies on true
    where (r.author_login, r.created_at, coalesce(r.conversation_id, r.id))
      is distinct from (copies.author_login, copies.created_at, copies.conversation_id)
  ) differing;
  if differs is not null then
    raise exception 'command_bar_follows_graph: %', differs using errcode = 'check_violation';
  end if;
end
$$;
