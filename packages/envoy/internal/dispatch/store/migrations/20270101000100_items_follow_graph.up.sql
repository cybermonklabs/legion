-- 20270101000100_items_follow_graph.up.sql - the graph is the one source of who wrote a comment or a
-- question, when, and about which documents, and of answers and followers.
--
-- comments and asks repeat a few facts of graph_nodes and graph_tuples. The derivation (comment_copies,
-- ask_copies), the fill and the guard have the form of 20261230193000, and that file states the rules
-- that hold for them here too: what the fill replaces, why the guard locks the id of an item and
-- neither its row nor its node, and the isolation that it requires.
--
-- created_at has a default, which stands before the fill. So a statement that leaves the time to the
-- fill names created_at and gives null.
--
-- A document:
-- - The newest fact about each address counts, and only if it is asserted. Two addresses for one
--   relation, or an address that no document has, give the id of zeros, so that the guard refuses them
--   also where the row names no document.
-- - to_kind || '' keeps PostgreSQL from the indexes by the far end of a fact. Where its statistics know
--   no document, it would take one of them and read every fact about the document for each comment.
-- - anchor_artifact_id is the one part of the column anchor that the graph states. A save of a document
--   writes the quote and orphaned of its anchors again, so a trigger names that part and not the anchor.
-- - For a question in a block that quotes nothing, the server states the block's document as the quoted
--   one too. There, and only there, the guard does not compare the quoted document.
-- - A word that is no id can stand in the anchor of a question in a block. An index casts every other
--   anchor, so there the cast cannot fail.
--
-- A change of project_key, owner or parties alone starts no guard. Their fills write the nodes and the facts
-- of many items in one transaction, in no order of the items, so two of them that took the locks on the
-- ids could wait for each other.
--
-- ask_copies gives the state too, which nothing here compares.
--
-- TRUNCATE runs no trigger of a row, so it would leave rows that differ from the graph. The two tables of
-- the graph refuse it, also in a session whose session_replication_role is replica. The tables that
-- repeat the graph need no such trigger: without a row nothing differs.
--
-- The views read with the rights of whoever asks. A role that reads them needs to read asks.id, the
-- columns kind and id of graph_nodes, and seq, from_kind, from_id, kind, to_kind, to_id, at and
-- asserted of graph_tuples.
--
-- A trigger takes no lock that stops a read. The locks are taken together and never waited for,
-- because every save writes the two tables of the graph.
lock table public.asks, public.comments, public.graph_nodes, public.graph_tuples
  in share row exclusive mode nowait;

create function public.item_documents(item_kind text, item text)
returns table (owned_by uuid, part_of uuid, anchored_to uuid)
language sql stable as $$
  select (max(stated.document) filter (where stated.relation = 'owned_by'))::uuid,
    (max(stated.document) filter (where stated.relation = 'part_of'))::uuid,
    (max(stated.document) filter (where stated.relation = 'anchored_to'))::uuid
  from (
    select newest.kind as relation,
      case when count(*) = 1 then coalesce(max(document.id::text), '00000000-0000-0000-0000-000000000000')
        else '00000000-0000-0000-0000-000000000000' end as document
    from (
      select distinct on (fact.kind, fact.to_id) fact.kind, fact.to_id, fact.asserted
      from public.graph_tuples fact
      where fact.from_kind = $1 and fact.from_id = $2 and fact.to_kind || '' = 'artifact'
        and fact.kind in ('anchored_to', 'owned_by', 'part_of')
      order by fact.kind, fact.to_id, fact.seq desc
    ) newest
    left join public.artifacts document on document.ref_key = newest.to_id
    where newest.asserted
    group by newest.kind
  ) stated
$$;

create function public.comment_copies(id uuid)
returns table (author jsonb, created_at timestamptz, artifact_id uuid, anchor_artifact_id uuid)
language sql stable as $$
  select node.made_by, node.made_at, document.owned_by, document.anchored_to
  from public.graph_nodes node
  cross join lateral public.item_documents('comment', node.id) document
  where node.kind = 'comment' and node.id = $1::text
$$;

create function public.ask_copies(id uuid)
returns table (author jsonb, created_at timestamptz, state text, artifact_id uuid, block_artifact_id uuid, anchor_artifact_id uuid)
language sql stable as $$
  select node.made_by, node.made_at,
    coalesce((
      select case when fact.asserted then fact.to_id end
      from public.graph_tuples fact
      where fact.from_kind = 'ask' and fact.from_id = node.id
        and fact.kind = 'answer_state' and fact.to_kind = 'value'
      order by fact.seq desc limit 1
    ), 'open'),
    document.owned_by, document.part_of, document.anchored_to
  from public.graph_nodes node
  cross join lateral public.item_documents('ask', node.id) document
  where node.kind = 'ask' and node.id = $1::text
$$;

create function public.comments_fill() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  copies record;
begin
  select * into copies from public.comment_copies(new.id);
  new.author := coalesce(new.author, copies.author);
  new.created_at := coalesce(new.created_at, copies.created_at);
  return new;
end
$$;
revoke all on function public.comments_fill() from public;

create function public.asks_fill() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  copies record;
begin
  select * into copies from public.ask_copies(new.id);
  new.author := coalesce(new.author, copies.author);
  new.created_at := coalesce(new.created_at, copies.created_at);
  return new;
end
$$;
revoke all on function public.asks_fill() from public;

create function public.item_copies_lock(item_kind text, item uuid) returns void
language plpgsql set search_path = pg_catalog as $$
declare
  guard text := item_kind || 's_follow_graph';
  isolation text := current_setting('transaction_isolation');
begin
  if isolation <> 'read committed' then
    raise exception '%: the guard requires READ COMMITTED isolation (got %): under a fixed snapshot it would miss a write that another transaction committed', guard, isolation
      using errcode = 'object_not_in_prerequisite_state', constraint = guard;
  end if;
  perform pg_advisory_xact_lock(hashtextextended(item_kind || ':' || item, 0));
end
$$;
revoke all on function public.item_copies_lock(text, uuid) from public;

create function public.comment_guard(comment uuid) returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  held record;
  copies record;
begin
  perform public.item_copies_lock('comment', comment);
  select c.author, c.created_at, c.artifact_id, (c.anchor ->> 'artifact_id')::uuid as anchor_artifact_id into held
  from public.comments c where c.id = comment;
  if not found then
    return;
  end if;
  select * into copies from public.comment_copies(comment);
  if not found then
    raise exception 'comments_follow_graph: comment % has no node', comment
      using errcode = 'check_violation', table = 'comments', constraint = 'comments_follow_graph';
  end if;
  if (held.author, held.created_at, held.artifact_id, held.anchor_artifact_id)
    is distinct from (copies.author, copies.created_at, copies.artifact_id, copies.anchor_artifact_id) then
    raise exception 'comments_follow_graph: comment % differs from the graph: %', comment,
      concat_ws(', ', case when held.author is distinct from copies.author then 'author' end,
        case when held.created_at is distinct from copies.created_at then 'created_at' end,
        case when held.artifact_id is distinct from copies.artifact_id then 'artifact_id' end,
        case when held.anchor_artifact_id is distinct from copies.anchor_artifact_id then 'anchor' end)
      using errcode = 'check_violation', table = 'comments', constraint = 'comments_follow_graph';
  end if;
end
$$;
revoke all on function public.comment_guard(uuid) from public;

create function public.ask_guard(ask uuid) returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  held record;
  copies record;
begin
  perform public.item_copies_lock('ask', ask);
  select a.author, a.created_at, a.artifact_id, a.block_artifact_id,
    case when pg_input_is_valid(a.anchor ->> 'artifact_id', 'uuid') then (a.anchor ->> 'artifact_id')::uuid::text
      else a.anchor ->> 'artifact_id' end as anchor into held
  from public.asks a where a.id = ask;
  if not found then
    return;
  end if;
  select c.author, c.created_at, c.artifact_id, c.block_artifact_id, c.anchor_artifact_id::text as anchor into copies
  from public.ask_copies(ask) c;
  if not found then
    raise exception 'asks_follow_graph: question % has no node', ask
      using errcode = 'check_violation', table = 'asks', constraint = 'asks_follow_graph';
  end if;
  if held.anchor is null and held.block_artifact_id is not null then
    copies.anchor := null;
  end if;
  if (held.author, held.created_at, held.artifact_id, held.block_artifact_id, held.anchor)
    is distinct from (copies.author, copies.created_at, copies.artifact_id, copies.block_artifact_id, copies.anchor) then
    raise exception 'asks_follow_graph: question % differs from the graph: %', ask,
      concat_ws(', ', case when held.author is distinct from copies.author then 'author' end,
        case when held.created_at is distinct from copies.created_at then 'created_at' end,
        case when held.artifact_id is distinct from copies.artifact_id then 'artifact_id' end,
        case when held.block_artifact_id is distinct from copies.block_artifact_id then 'block_artifact_id' end,
        case when held.anchor is distinct from copies.anchor then 'anchor' end)
      using errcode = 'check_violation', table = 'asks', constraint = 'asks_follow_graph';
  end if;
end
$$;
revoke all on function public.ask_guard(uuid) from public;

create function public.comments_guard() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  perform public.comment_guard(new.id);
  return null;
end
$$;
revoke all on function public.comments_guard() from public;

create function public.asks_guard() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  perform public.ask_guard(new.id);
  return null;
end
$$;
revoke all on function public.asks_guard() from public;

create function public.item_guard(item_kind text, item text) returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if item !~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then
    return;
  end if;
  if item_kind = 'comment' then
    perform public.comment_guard(item::uuid);
  elsif item_kind = 'ask' then
    perform public.ask_guard(item::uuid);
  end if;
end
$$;
revoke all on function public.item_guard(text, text) from public;

create function public.graph_nodes_item_guard() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  perform public.item_guard(old.kind, old.id);
  return null;
end
$$;
revoke all on function public.graph_nodes_item_guard() from public;

create function public.graph_tuples_item_guard() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if tg_op <> 'INSERT' then
    perform public.item_guard(old.from_kind, old.from_id);
  end if;
  if tg_op <> 'DELETE' then
    perform public.item_guard(new.from_kind, new.from_id);
  end if;
  return null;
end
$$;
revoke all on function public.graph_tuples_item_guard() from public;

create trigger item_fill before insert on public.comments
  for each row when (new.author is null or new.created_at is null)
  execute function public.comments_fill();
create constraint trigger item_guard_insert after insert on public.comments
  deferrable initially deferred for each row
  execute function public.comments_guard();
create constraint trigger item_guard_update after update on public.comments
  deferrable initially deferred for each row
  when ((old.id, old.author, old.created_at, old.artifact_id, old.anchor ->> 'artifact_id')
    is distinct from (new.id, new.author, new.created_at, new.artifact_id, new.anchor ->> 'artifact_id'))
  execute function public.comments_guard();

create trigger item_fill before insert on public.asks
  for each row when (new.author is null or new.created_at is null)
  execute function public.asks_fill();
create constraint trigger item_guard_insert after insert on public.asks
  deferrable initially deferred for each row
  execute function public.asks_guard();
create constraint trigger item_guard_update after update on public.asks
  deferrable initially deferred for each row
  when ((old.id, old.author, old.created_at, old.artifact_id, old.block_artifact_id, old.anchor ->> 'artifact_id')
    is distinct from (new.id, new.author, new.created_at, new.artifact_id, new.block_artifact_id, new.anchor ->> 'artifact_id'))
  execute function public.asks_guard();

create constraint trigger item_guard_update after update on public.graph_nodes
  deferrable initially deferred for each row
  when (old.kind in ('ask', 'comment')
    and (old.kind, old.id, old.made_by, old.made_at) is distinct from (new.kind, new.id, new.made_by, new.made_at))
  execute function public.graph_nodes_item_guard();
create constraint trigger item_guard_delete after delete on public.graph_nodes
  deferrable initially deferred for each row
  when (old.kind in ('ask', 'comment'))
  execute function public.graph_nodes_item_guard();

create constraint trigger item_guard_insert after insert on public.graph_tuples
  deferrable initially deferred for each row
  when (new.from_kind in ('ask', 'comment') and new.to_kind = 'artifact'
    and new.kind in ('anchored_to', 'owned_by', 'part_of'))
  execute function public.graph_tuples_item_guard();
create constraint trigger item_guard_update after update on public.graph_tuples
  deferrable initially deferred for each row
  when (((old.from_kind in ('ask', 'comment') and old.to_kind = 'artifact' and old.kind in ('anchored_to', 'owned_by', 'part_of'))
      or (new.from_kind in ('ask', 'comment') and new.to_kind = 'artifact' and new.kind in ('anchored_to', 'owned_by', 'part_of')))
    and (old.from_kind, old.from_id, old.kind, old.to_kind, old.to_id, old.asserted, old.seq)
      is distinct from (new.from_kind, new.from_id, new.kind, new.to_kind, new.to_id, new.asserted, new.seq))
  execute function public.graph_tuples_item_guard();
create constraint trigger item_guard_delete after delete on public.graph_tuples
  deferrable initially deferred for each row
  when (old.from_kind in ('ask', 'comment') and old.to_kind = 'artifact'
    and old.kind in ('anchored_to', 'owned_by', 'part_of'))
  execute function public.graph_tuples_item_guard();

create function public.graph_truncate_refused() returns trigger
language plpgsql set search_path = pg_catalog as $$
begin
  raise exception 'cannot truncate %: delete its rows, so that each row that repeats one of them is compared', tg_table_name
    using errcode = 'object_not_in_prerequisite_state', table = tg_table_name;
end
$$;
revoke all on function public.graph_truncate_refused() from public;

create trigger item_guard_truncate before truncate on public.graph_nodes
  for each statement execute function public.graph_truncate_refused();
alter table public.graph_nodes enable always trigger item_guard_truncate;
create trigger item_guard_truncate before truncate on public.graph_tuples
  for each statement execute function public.graph_truncate_refused();
alter table public.graph_tuples enable always trigger item_guard_truncate;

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
      and newest.to_kind = 'session' and newest.to_id || '' = fact.to_id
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
