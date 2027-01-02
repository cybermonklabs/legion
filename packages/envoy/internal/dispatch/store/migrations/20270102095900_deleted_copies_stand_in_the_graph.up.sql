-- Each value that the next four files delete stands in the graph: each member of a question's answer and its resolution, who
-- follows a question, and the words, the times, the card's person and each part of a short answer of the command bar.
--
-- pgmigrate:statement-timeout 3h
--
-- It is a file of its own, because it reads every question and the facts of each. A file that stops the reads of a busy
-- table reads no other one, and a file that locks several tables begins with that, so that each refused try costs nothing.
--
-- Nothing can change between this file and the deletions. No server of the release before writes these columns and tables, a
-- server from before that writes each value to the graph in the same transaction, and no server deletes a fact or ends one
-- except by a second fact.
--
-- So an ended fact counts like a present one: the copy is as old as the last server that wrote it, and the answer may have
-- changed since. A value that is null, and an empty list of options, is nothing to keep. The login is the stored one, as in
-- 20270101000200, and the times of an answer are compared as text, because the graph keeps more decimals than a timestamptz.
--
-- It repairs nothing. It stops and names the first twenty rows, and never a value. It says how many rows it read of each table,
-- because an empty table proves nothing, and says it as a warning, because the runner logs nothing less.
--
-- No .down.sql: it changes nothing.
do $$
declare
  missing text[];
  compared text;
begin
  select array_agg(item || ': ' || lacks order by item) filter (where lacks <> ''),
      format('compared %s rows of asks, %s of ask_followers, %s of going_requests and %s of going_events with the graph',
        count(*) filter (where source = 'asks'), count(*) filter (where source = 'ask_followers'),
        count(*) filter (where source = 'going_requests'), count(*) filter (where source = 'going_events'))
    into missing, compared from (
    select 'asks' as source, 'question ' || a.id as item, concat_ws(', ',
        case when held.login is not null and stated.login is not true then 'user' end,
        case when held.selected is not null and stated.selected is not true then 'selected' end,
        case when held.words is not null and stated.words is not true then 'text' end,
        case when held.at is not null and stated.at is not true then 'at' end,
        case when held.act is not null and stated.act is not true then 'act' end,
        case when held.other then 'a member that the graph does not know' end,
        case when held.resolution is not null and stated.resolution is not true then 'resolution' end) as lacks
    from public.asks a
    cross join lateral (
      select lower(btrim(a.answer ->> 'user',
          E' \t\n\x0b\f\r\u0085\u00a0\u1680\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200a\u2028\u2029\u202f\u205f\u3000') collate "C") as login,
        nullif(nullif(a.answer -> 'selected', 'null'), '[]') as selected, a.answer ->> 'text' as words, a.answer ->> 'at' as at,
        nullif(a.answer -> 'act', 'null') as act, nullif(a.answer, 'null') - '{user,selected,text,at,act}'::text[] <> '{}' as other,
        nullif(a.resolution, 'null') as resolution
    ) held
    cross join lateral (
      select bool_or(fact.to_id collate "C" = held.login) filter (where fact.kind = 'answered_by') as login,
        bool_or(case fact.kind when 'selected' then fact.to_id::jsonb = held.selected end) as selected,
        bool_or(fact.to_id = held.words) filter (where fact.kind = 'answer') as words,
        bool_or(fact.to_id = held.at) filter (where fact.kind = 'answered_at') as at,
        bool_or(case fact.kind when 'answer_act' then fact.to_id::jsonb = held.act end) as act,
        bool_or(case fact.kind when 'resolution' then fact.to_id::jsonb = held.resolution end) as resolution
      from public.graph_tuples fact
      where fact.from_kind = 'ask' and fact.from_id = a.id::text and fact.asserted
        and fact.kind in ('answered_by', 'selected', 'answer', 'answered_at', 'answer_act', 'resolution')
    ) stated
    where a.answer is not null or a.resolution is not null
    union all
    select 'ask_followers', 'follower ' || held.session_id || ' of question ' || held.ask_id, case when (
        select bool_or(fact.at = held.since) from public.graph_tuples fact
        where fact.from_kind = 'ask' and fact.from_id = held.ask_id::text and fact.kind = 'followed_by'
          and fact.to_kind = 'session' and fact.to_id = held.session_id and fact.asserted) is not true then 'since' end
    from public.ask_followers held
    union all
    select 'going_requests', 'short answer ' || held.id, concat_ws(', ',
        case when held.words is not null and held.words is distinct from stated.words then 'words' end,
        case when held.created_at is not null and held.created_at is distinct from stated.created_at then 'created_at' end,
        case when held.ends_at is not null and held.ends_at is distinct from stated.ends_at then 'ends_at' end,
        case when held.card_person is not null and held.card_person is distinct from stated.card_person then 'card_person' end)
    from public.going_requests held
    left join lateral (select * from public.going_request_nodes node where node.id = held.id::text offset 0) stated on true
    union all
    select 'going_events', 'part ' || held.sequence || ' of short answer ' || held.request_id, case when (
        select bool_or((part.name, part.data, part.created_at) = (held.name, held.data, held.created_at)) from public.going_request_parts part
        where part.request_id = held.request_id::text and part.sequence = held.sequence) is not true then 'name, data or created_at' end
    from public.going_events held
  ) copy;
  raise warning 'deleted_copies_stand_in_the_graph: %', compared;
  if missing is not null then
    raise exception 'deleted_copies_stand_in_the_graph: the graph lacks what % rows hold, the first by kind and id: %',
      cardinality(missing), array_to_string(missing[1:20], '; ') using errcode = 'check_violation';
  end if;
end
$$;
