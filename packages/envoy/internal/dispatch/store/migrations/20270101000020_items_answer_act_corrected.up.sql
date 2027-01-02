-- 20270101000020_items_answer_act_corrected.up.sql - each answer says in the graph who acted for the one who
-- answered.
--
-- A server of the release before can leave that fact wrong, and 20270101000200 stops at each one that differs
-- from its row.
--
-- It finds the questions whose act differs and states each act, and holds no lock that a save takes: with a
-- cold disk, the new rows of some thousand questions take seconds. Then it locks the questions, and compares
-- each again in the next statement, which sees what an answer wrote meanwhile.
--
-- A server takes the lock of the question's issue or document, reads which act the graph states, and ends
-- that act only if it read one. So a server that read before the end of this file can leave the act that the
-- file states to an answer without one. This file takes the same locks (OwnerLockNamespace of
-- store/ownerlock.go) before it compares again, and an act that differs then refuses the file.
--
-- It waits for no lock: a save can hold one of them and wait for another that this file holds, and PostgreSQL
-- would end one of the two. So a lock that a save holds refuses the file too. After each refusal the runner
-- starts the file again, and its pages are in memory then. That is why it stands apart from 20270101000000,
-- which reads much more.
--
-- The fact gets the time, the writer and the event of the answer. A question that is open again has those of
-- its reopening.
do $$
declare
  differing uuid[];
  corrected uuid[];
  owners text[];
begin
  select array_agg(asked.id), array_agg(distinct coalesce('issue:' || asked.issue_key, 'artifact:' || asked.artifact_id))
  into differing, owners
  from public.asks asked
  left join lateral (
    select case when fact.asserted then fact.to_id::jsonb end as act
    from public.graph_tuples fact
    where fact.from_kind = 'ask' and fact.from_id = asked.id::text and fact.kind = 'answer_act' and fact.to_kind = 'value'
    order by fact.seq desc limit 1
  ) stated on true
  where nullif(asked.answer -> 'act', 'null') is distinct from stated.act;

  with stated_acts as (
    insert into public.graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
    select 'ask', asked.id::text, 'answer_act', 'value', coalesce(held.act::text, stated.to_id),
      answered.at, answered.who, answered.source_event, held.act is not null
    from public.asks asked
    cross join lateral (select nullif(asked.answer -> 'act', 'null') as act) held
    cross join lateral (
      select fact.at, fact.who, fact.source_event
      from public.graph_tuples fact
      where fact.from_kind = 'ask' and fact.from_id = asked.id::text and fact.kind = 'answered_at' and fact.to_kind = 'value'
      order by fact.seq desc limit 1
    ) answered
    left join lateral (
      select fact.to_id, case when fact.asserted then fact.to_id::jsonb end as act
      from public.graph_tuples fact
      where fact.from_kind = 'ask' and fact.from_id = asked.id::text and fact.kind = 'answer_act' and fact.to_kind = 'value'
      order by fact.seq desc limit 1
    ) stated on true
    where asked.id = any (differing) and held.act is distinct from stated.act
    order by asked.id
    returning from_id
  )
  select array_agg(from_id::uuid) into corrected from stated_acts;

  if (select count(*) from public.owner_lock('try', 1331121746, owners, 0, 0)) < cardinality(owners) then
    raise exception 'items_follow_graph: a save holds the issue or the document of a question whose act is corrected'
      using errcode = 'lock_not_available';
  end if;
  perform from public.asks where id = any (corrected) for no key update nowait;

  if exists (
    select from public.asks asked
    left join lateral (
      select case when fact.asserted then fact.to_id::jsonb end as act
      from public.graph_tuples fact
      where fact.from_kind = 'ask' and fact.from_id = asked.id::text and fact.kind = 'answer_act' and fact.to_kind = 'value'
      order by fact.seq desc limit 1
    ) stated on true
    where asked.id = any (corrected) and nullif(asked.answer -> 'act', 'null') is distinct from stated.act
  ) then
    raise exception 'items_follow_graph: a question got another answer while its act was corrected'
      using errcode = 'lock_not_available';
  end if;
end
$$;
