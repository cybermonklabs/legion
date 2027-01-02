-- 20270101000050_items_follow_graph_functions.up.sql - the graph is the one source of who wrote a comment or a
-- question, when, and about which documents, and of answers and followers.
--
-- comments and asks repeat a few facts of graph_nodes and graph_tuples. This file makes the functions that
-- 20270101000100 starts for each write, and the views of the answers and the followers. So the tables are
-- locked only while that file makes its triggers, and here no table is.
--
-- The derivation (comment_copies, ask_copies), the fill and the guard have the form of 20261230193000, and that
-- file states the rules that hold for them here too: what the fill replaces, why the guard locks the id of an
-- item and neither its row nor its node, and the isolation that it requires.
--
-- A document:
-- - The newest fact about each address counts, and only if it is asserted: item_addresses gives these
--   addresses, to the derivation and to the lock alike. Two addresses for one relation, or an address that
--   no document has, give the id of zeros, so that the guard refuses them also where the row names no
--   document.
-- - to_kind || '' keeps PostgreSQL from the indexes by the far end of a fact. Where its statistics know
--   no document, it would take one of them and read every fact about the document for each comment.
-- - anchor_artifact_id is the one part of the column anchor that the graph states.
-- - For a question in a block that quotes nothing, the server states the block's document as the quoted
--   one too. So there the guard takes that document for none, and refuses every other one.
-- - Every address is looked up in artifacts, so a changed id, a changed address and a removal of a document
--   start the guard of each item that names the old or the new address by such a fact. The index by the far
--   end of a fact finds them, and from_kind || '' keeps PostgreSQL from the indexes by the item.
-- - The guard of an item locks the rows of these documents before it compares. So it waits for a transaction
--   that changes the id or the address of such a document or removes it, and that transaction waits for it:
--   of the two, the second sees what the first left. Only a change of id or of ref_key, which unique indexes
--   hold, and a removal wait for the lock, and no save of a document does. An item that named a document
--   once neither locks it nor is compared when it changes, so neither writer waits for the other.
-- - A word that is no id can stand in the anchor of a question in a block. An index casts every other
--   anchor, so there the cast cannot fail.
--
-- A row names its node in node_kind and node_address, and the server finds the facts of an answer and the
-- edges of an item by them. The foreign key lets a row name no node or the node of another item, so the
-- guards refuse both. A server can write the two columns later than the row, in the same transaction.
--
-- ask_copies gives the state too, which nothing here compares.
--
-- The views read with the rights of whoever asks. A role that reads them needs to read asks.id, the
-- columns kind and id of graph_nodes, and seq, from_kind, from_id, kind, to_kind, to_id, at and
-- asserted of graph_tuples.
create function public.item_addresses(item_kind text, item text)
returns table (relation text, address text)
language sql stable parallel safe as $$
  select newest.kind, newest.to_id
  from (
    select distinct on (fact.kind, fact.to_id) fact.kind, fact.to_id, fact.asserted
    from public.graph_tuples fact
    where fact.from_kind = $1 and fact.from_id = $2 and fact.to_kind || '' = 'artifact'
      and fact.kind in ('anchored_to', 'owned_by', 'part_of')
    order by fact.kind, fact.to_id, fact.seq desc
  ) newest
  where newest.asserted
$$;

create function public.item_documents(item_kind text, item text)
returns table (owned_by uuid, part_of uuid, anchored_to uuid)
language sql stable parallel safe as $$
  select (max(stated.document) filter (where stated.relation = 'owned_by'))::uuid,
    (max(stated.document) filter (where stated.relation = 'part_of'))::uuid,
    (max(stated.document) filter (where stated.relation = 'anchored_to'))::uuid
  from (
    select named.relation,
      case when count(*) = 1 then coalesce(max(document.id::text), '00000000-0000-0000-0000-000000000000')
        else '00000000-0000-0000-0000-000000000000' end as document
    from public.item_addresses($1, $2) named
    left join public.artifacts document on document.ref_key = named.address
    group by named.relation
  ) stated
$$;

create function public.comment_copies(id uuid)
returns table (author jsonb, created_at timestamptz, artifact_id uuid, anchor_artifact_id uuid)
language sql stable parallel safe as $$
  select node.made_by, node.made_at, document.owned_by, document.anchored_to
  from public.graph_nodes node
  cross join lateral public.item_documents('comment', node.id) document
  where node.kind = 'comment' and node.id = $1::text
$$;

create function public.ask_copies(id uuid)
returns table (author jsonb, created_at timestamptz, state text, artifact_id uuid, block_artifact_id uuid, anchor_artifact_id uuid)
language sql stable parallel safe as $$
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
  perform 1 from public.artifacts document
  where document.ref_key = any (array(select named.address from public.item_addresses(item_kind, item::text) named))
  order by document.id for key share;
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
  select c.node_kind, c.node_address, c.author, c.created_at, c.artifact_id, (c.anchor ->> 'artifact_id')::uuid as anchor_artifact_id into held
  from public.comments c where c.id = comment;
  if not found then
    return;
  end if;
  select * into copies from public.comment_copies(comment);
  if not found then
    raise exception 'comments_follow_graph: comment % has no node', comment
      using errcode = 'check_violation', table = 'comments', constraint = 'comments_follow_graph';
  end if;
  if (held.node_kind, held.node_address, held.author, held.created_at, held.artifact_id, held.anchor_artifact_id)
    is distinct from ('comment', comment::text, copies.author, copies.created_at, copies.artifact_id, copies.anchor_artifact_id) then
    raise exception 'comments_follow_graph: comment % differs from the graph: %', comment,
      concat_ws(', ', case when held.node_kind is distinct from 'comment' then 'node_kind' end,
        case when held.node_address is distinct from comment::text then 'node_address' end,
        case when held.author is distinct from copies.author then 'author' end,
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
  select a.node_kind, a.node_address, a.author, a.created_at, a.artifact_id, a.block_artifact_id,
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
  if held.anchor is null and copies.anchor = held.block_artifact_id::text then
    copies.anchor := null;
  end if;
  if (held.node_kind, held.node_address, held.author, held.created_at, held.artifact_id, held.block_artifact_id, held.anchor)
    is distinct from ('ask', ask::text, copies.author, copies.created_at, copies.artifact_id, copies.block_artifact_id, copies.anchor) then
    raise exception 'asks_follow_graph: question % differs from the graph: %', ask,
      concat_ws(', ', case when held.node_kind is distinct from 'ask' then 'node_kind' end,
        case when held.node_address is distinct from ask::text then 'node_address' end,
        case when held.author is distinct from copies.author then 'author' end,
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

create function public.artifacts_item_guard() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  addresses text[] := array[old.ref_key];
  isolation text := current_setting('transaction_isolation');
  item record;
begin
  if isolation <> 'read committed' then
    raise exception 'artifacts_follow_graph: a document that gets another id or address or is removed requires READ COMMITTED isolation (got %): under a fixed snapshot the guard would miss a fact that another transaction committed', isolation
      using errcode = 'object_not_in_prerequisite_state', table = 'artifacts', constraint = 'artifacts_follow_graph';
  end if;
  if tg_op = 'UPDATE' then
    addresses := addresses || new.ref_key;
  end if;
  for item in
    select distinct newest.from_kind, newest.from_id
    from (
      select distinct on (fact.from_kind, fact.from_id, fact.kind, fact.to_id) fact.from_kind, fact.from_id, fact.asserted
      from public.graph_tuples fact
      where fact.to_kind = 'artifact' and fact.to_id = any (addresses)
        and fact.kind in ('anchored_to', 'owned_by', 'part_of') and fact.from_kind || '' in ('ask', 'comment')
      order by fact.from_kind, fact.from_id, fact.kind, fact.to_id, fact.seq desc
    ) newest
    where newest.asserted
    order by newest.from_kind, newest.from_id
  loop
    perform public.item_guard(item.from_kind, item.from_id);
  end loop;
  return null;
end
$$;
revoke all on function public.artifacts_item_guard() from public;

create function public.graph_truncate_refused() returns trigger
language plpgsql set search_path = pg_catalog as $$
begin
  raise exception 'cannot truncate %: delete its rows, so that each row that repeats one of them is compared', tg_table_name
    using errcode = 'object_not_in_prerequisite_state', table = tg_table_name;
end
$$;
revoke all on function public.graph_truncate_refused() from public;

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
join lateral (select case when pg_input_is_valid(fact.from_id, 'uuid') then fact.from_id::uuid end as id offset 0) named on named.id = asked.id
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
