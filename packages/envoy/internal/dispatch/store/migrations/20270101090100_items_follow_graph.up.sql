-- create view takes ACCESS SHARE on asks, graph_nodes and graph_tuples, which no read and no write of
-- them waits for.
--
-- The views read with the rights of whoever asks. A role that reads them needs to read asks.id, the
-- columns kind and id of graph_nodes, and seq, from_kind, from_id, kind, to_kind, to_id, at and
-- asserted of graph_tuples.
create view public.ask_answers (ask_id, answer, resolution) with (security_invoker = true) as
select asked.id,
  case when held.state = 'answered' then
    jsonb_build_object(
      'user', (
        select person.to_id
        from (
          select distinct on (fact.to_kind, fact.to_id) fact.to_id, fact.asserted, fact.seq
          from public.graph_tuples fact
          where fact.from_kind = 'ask' and fact.from_id = node.id
            and fact.kind = 'answered_by' and fact.to_kind <> 'value'
          order by fact.to_kind, fact.to_id, fact.seq desc
        ) person
        where person.asserted
        order by person.seq desc
        limit 1
      ),
      'selected', held.selected::jsonb,
      'text', held.words,
      'at', held.answered_at
    ) || case when held.act is null then '{}'::jsonb else jsonb_build_object('act', held.act::jsonb) end
  end,
  case when held.state = 'resolved' then held.resolution::jsonb end
from public.asks asked
left join lateral (
  select named.id
  from public.graph_nodes named
  where named.kind = 'ask' and named.id = asked.id::text
  limit 1
) node on true
cross join lateral (
  select max(newest.to_id) filter (where newest.kind = 'answer_state') as state,
    max(newest.to_id) filter (where newest.kind = 'answer') as words,
    max(newest.to_id) filter (where newest.kind = 'selected') as selected,
    max(newest.to_id) filter (where newest.kind = 'answered_at') as answered_at,
    max(newest.to_id) filter (where newest.kind = 'answer_act') as act,
    max(newest.to_id) filter (where newest.kind = 'resolution') as resolution
  from (
    select distinct on (fact.kind) fact.kind, fact.to_id, fact.asserted
    from public.graph_tuples fact
    where fact.from_kind = 'ask' and fact.from_id = node.id and fact.to_kind = 'value'
      and fact.kind in ('answer', 'answer_act', 'answer_state', 'answered_at', 'resolution', 'selected')
    order by fact.kind, fact.seq desc
  ) newest
  where newest.asserted
) held;

create view public.ask_follows (ask_id, session_id, since) with (security_invoker = true) as
select asked.id, fact.to_id, fact.at
from public.asks asked
cross join lateral (select asked.id::text as id offset 0) node
join public.graph_tuples fact on fact.from_id = any (array[node.id])
join lateral (select fact.from_id::uuid as id offset 0) named on named.id = asked.id
where fact.from_kind = 'ask' and fact.kind = 'followed_by' and fact.to_kind = 'session' and fact.asserted
  and fact.seq = (
    select newest.seq
    from public.graph_tuples newest
    where newest.from_kind = 'ask' and newest.from_id = fact.from_id and newest.kind = 'followed_by'
      and newest.to_kind = 'session' and newest.to_id = fact.to_id
    order by newest.seq desc
    limit 1
  );

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (ask_id, answer, resolution) on public.ask_answers to dispatch_reader;
    grant select (ask_id, session_id, since) on public.ask_follows to dispatch_reader;
  end if;
end
$$;
