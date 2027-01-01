-- 20270101000200_items_compared.up.sql - each comment, each question, each answer and each follower says
-- what the graph says.
--
-- pgmigrate:statement-timeout 3h
--
-- The comparison has the form of 20261230193001, and that file says why it is a file of its own and why
-- a write beside it is seen whole or not at all. It reads every comment and every question, which can
-- outlast the limit of a statement.
--
-- The file repairs nothing. It stops and lists each row that differs from the graph, and never a value,
-- because the address of a document is a path. What it compares as the guards do:
-- - For a question in a block that quotes nothing, the graph's quoted document is none where it is the
--   block's own.
-- What the guards do not compare:
-- - The server marks a follower whose question's node is in the graph with node_kind, so one without it is
--   listed too.
-- - The time of an answer and of a resolution is compared as text, because a timestamptz keeps
--   microseconds alone and the server shows more decimals.
-- - An answer without a selected option is equal to one with an empty list, and an act or a resolution
--   that is a JSON null is equal to none.
-- - The graph names the person who answered by the stored login. The row keeps what the person gave, so
--   its login is trimmed and lowered as card_person is in 20261230193000.
-- - The time of the fact answer_state is not compared, because the row does not keep it.
do $$
declare
  differs text;
begin
  select string_agg(line, '; ' order by line) into differs from (
    select 'comment ' || c.id || ' ' || case when copies.author is null then 'has no node' else 'differs from the graph: ' || concat_ws(', ',
        case when c.node_kind is distinct from 'comment' then 'node_kind' end,
        case when c.node_address is distinct from c.id::text then 'node_address' end,
        case when c.author is distinct from copies.author then 'author' end,
        case when c.created_at is distinct from copies.created_at then 'created_at' end,
        case when c.artifact_id is distinct from copies.artifact_id then 'artifact_id' end,
        case when (c.anchor ->> 'artifact_id')::uuid is distinct from copies.anchor_artifact_id then 'anchor' end) end as line
    from public.comments c
    left join lateral public.comment_copies(c.id) copies on true
    where (c.node_kind, c.node_address, c.author, c.created_at, c.artifact_id, (c.anchor ->> 'artifact_id')::uuid)
      is distinct from ('comment', c.id::text, copies.author, copies.created_at, copies.artifact_id, copies.anchor_artifact_id)
    union all
    select 'question ' || a.id || ' ' || case when copies.author is null then 'has no node' else 'differs from the graph: ' || concat_ws(', ',
        case when a.node_kind is distinct from 'ask' then 'node_kind' end,
        case when a.node_address is distinct from a.id::text then 'node_address' end,
        case when a.author is distinct from copies.author then 'author' end,
        case when a.created_at is distinct from copies.created_at then 'created_at' end,
        case when a.state is distinct from copies.state then 'state' end,
        case when a.artifact_id is distinct from copies.artifact_id then 'artifact_id' end,
        case when a.block_artifact_id is distinct from copies.block_artifact_id then 'block_artifact_id' end,
        case when quoted.held is distinct from quoted.stated then 'anchor' end) end
    from public.asks a
    left join lateral public.ask_copies(a.id) copies on true
    cross join lateral (
      select case when pg_input_is_valid(a.anchor ->> 'artifact_id', 'uuid') then (a.anchor ->> 'artifact_id')::uuid::text
          else a.anchor ->> 'artifact_id' end as held,
        case when a.anchor ->> 'artifact_id' is not null or copies.anchor_artifact_id is distinct from a.block_artifact_id
          then copies.anchor_artifact_id::text end as stated
    ) quoted
    where (a.node_kind, a.node_address, a.author, a.created_at, a.state, a.artifact_id, a.block_artifact_id, quoted.held)
      is distinct from ('ask', a.id::text, copies.author, copies.created_at, copies.state, copies.artifact_id, copies.block_artifact_id, quoted.stated)
    union all
    select 'question ' || a.id || ' is answered otherwise in the graph: ' || concat_ws(', ',
        case when held.login is distinct from stated.login then 'user' end,
        case when held.selected is distinct from stated.selected then 'selected' end,
        case when held.words is distinct from stated.words then 'text' end,
        case when held.at is distinct from stated.at then 'at' end,
        case when held.act is distinct from stated.act then 'act' end,
        case when held.resolution is distinct from stated.resolution then 'resolution' end)
    from public.asks a
    join (select ask_id, answer, resolution from public.ask_answers offset 0) graph on graph.ask_id = a.id
    cross join lateral (
      select lower(btrim(a.answer ->> 'user',
          E' \t\n\x0b\f\r\u0085\u00a0\u1680\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200a\u2028\u2029\u202f\u205f\u3000') collate "C") as login,
        coalesce(nullif(a.answer -> 'selected', 'null'), '[]') as selected, a.answer ->> 'text' as words, a.answer ->> 'at' as at,
        nullif(a.answer -> 'act', 'null') as act, nullif(a.resolution, 'null') as resolution
    ) held
    cross join lateral (
      select (graph.answer ->> 'user') collate "C" as login, coalesce(nullif(graph.answer -> 'selected', 'null'), '[]') as selected,
        graph.answer ->> 'text' as words, graph.answer ->> 'at' as at,
        nullif(graph.answer -> 'act', 'null') as act, nullif(graph.resolution, 'null') as resolution
    ) stated
    where held is distinct from stated
    union all
    select 'follower ' || coalesce(held.session_id, stated.session_id) || ' of question ' || coalesce(held.ask_id, stated.ask_id) ||
      case when stated.ask_id is null then ' is not in the graph'
        when held.ask_id is null then ' is in the graph alone'
        when held.since is distinct from stated.since then ' differs from the graph: since'
        else ' has no node_kind' end
    from public.ask_followers held
    full join public.ask_follows stated on stated.ask_id = held.ask_id and stated.session_id = held.session_id
    where held.ask_id is null or stated.ask_id is null or held.since is distinct from stated.since or held.node_kind is null
  ) differing;
  if differs is not null then
    raise exception 'items_follow_graph: %', differs using errcode = 'check_violation';
  end if;
end
$$;
