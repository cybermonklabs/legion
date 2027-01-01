-- 20270101000000_items_facts_corrected.up.sql - each answer says in the graph who acted for the one who
-- answered, and no fact names a comment, a question or a message in another spelling than its row.
--
-- pgmigrate:statement-timeout 3h
--
-- The guards of 20270101000100 refuse a row that differs from the graph. So this file corrects the two
-- facts that a server of the release before can leave wrong, and it stops where only that release can
-- write what is missing:
-- - a message that its background copy has not made a comment yet. moved_posts_copy records that copy,
--   and a database without the table has no such copy.
-- - a comment without a node, which its background work writes.
-- It also stops at an address that is too long for a fact, and gives its length alone, because the
-- address of a document is a path.
--
-- The mentions of a text keep the spelling of that text, so each statement here names the kinds of fact
-- that it reads.
--
-- It looks at every comment and every question, which can outlast the limit of a statement, and takes no
-- lock for that. Then it locks the questions whose act differs, in the order of their ids, as an answer
-- locks its question, and compares each again in the next statement, which sees what an answer wrote
-- meanwhile. The fact gets the time, the writer and the event of the answer. A question that is open
-- again has those of its reopening.
do $$
declare
  copied boolean := true;
  without_node bigint;
  first_ids text;
  too_long text;
  differing uuid[];
begin
  if to_regclass('public.moved_posts_copy') is not null then
    execute 'select exists (select from public.moved_posts_copy where done)' into copied;
  end if;
  if not copied then
    raise exception 'items_follow_graph: the copy of the messages has not ended. Run the release before this one until it has'
      using errcode = 'object_not_in_prerequisite_state';
  end if;

  update public.graph_nodes set id = id::uuid::text
  where kind in ('ask', 'comment', 'message') and id = any (array(
    select node.id from public.graph_nodes node
    where node.kind in ('ask', 'comment', 'message')
      and node.id <> case when pg_input_is_valid(node.id, 'uuid') then node.id::uuid::text else node.id end
  ));
  update public.graph_tuples set from_id = from_id::uuid::text
  where seq = any (array(
    select fact.seq from public.graph_tuples fact
    where fact.from_kind in ('ask', 'comment', 'message') and fact.kind in ('followed_by', 'part_of') and fact.to_kind <> 'value'
      and fact.from_id <> case when pg_input_is_valid(fact.from_id, 'uuid') then fact.from_id::uuid::text else fact.from_id end
  ));
  update public.graph_tuples set to_id = to_id::uuid::text
  where seq = any (array(
    select fact.seq from public.graph_tuples fact
    where fact.to_kind in ('ask', 'comment', 'message') and fact.kind = 'part_of'
      and fact.to_id <> case when pg_input_is_valid(fact.to_id, 'uuid') then fact.to_id::uuid::text else fact.to_id end
  ));

  select count(*), array_to_string((array_agg(c.id order by c.id))[:20], ', ') into without_node, first_ids from public.comments c
  where not exists (select from public.graph_nodes node where node.kind = 'comment' and node.id = c.id::text);
  if without_node > 0 then
    raise exception 'items_follow_graph: comments without a node: %, the first by id: %. Run the release before this one until it has written them', without_node, first_ids
      using errcode = 'object_not_in_prerequisite_state';
  end if;

  select string_agg(line, '; ' order by line) into too_long from (
    select 'document ' || id || ' has an address of ' || octet_length(ref_key) || ' bytes' as line
    from public.artifacts where octet_length(ref_key) > 512
    union all
    select 'comment ' || id || ' has an author whose session id has ' || octet_length(author ->> 'id') || ' bytes'
    from public.comments where author ->> 'kind' = 'session' and octet_length(author ->> 'id') > 1024
    union all
    select 'question ' || id || ' has an author whose session id has ' || octet_length(author ->> 'id') || ' bytes'
    from public.asks where author ->> 'kind' = 'session' and octet_length(author ->> 'id') > 1024
    union all
    select 'question ' || ask_id || ' has a follower whose session id has ' || octet_length(session_id) || ' bytes'
    from public.ask_followers where octet_length(session_id) > 1024
  ) long;
  if too_long is not null then
    raise exception 'items_follow_graph: %', too_long using errcode = 'check_violation';
  end if;

  select array_agg(asked.id) into differing
  from public.asks asked
  left join lateral (
    select case when fact.asserted then fact.to_id::jsonb end as act
    from public.graph_tuples fact
    where fact.from_kind = 'ask' and fact.from_id = asked.id::text and fact.kind = 'answer_act' and fact.to_kind = 'value'
    order by fact.seq desc limit 1
  ) stated on true
  where nullif(asked.answer -> 'act', 'null') is distinct from stated.act;

  perform from public.asks where id = any (differing) order by id for no key update;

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
  order by asked.id;
end
$$;
