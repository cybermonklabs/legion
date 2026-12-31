-- 20261230193000_command_bar_follows_graph.up.sql - the graph is the one source of who asked the
-- command bar, when, in which project and in which conversation.
--
-- graph_nodes and graph_tuples hold each fact. going_requests and going_runs repeat a few of them,
-- because a list, a limit or a rule on who may read a row needs them there.
-- - The derivation (going_request_copies, going_run_copies) is the only SQL that computes a repeated
--   value. The fill, the guard and the comparison at the end of this file all call it.
-- - The fill (item_fill) replaces a null at the insert and leaves a given value alone, because a
--   server of the release before gives every value itself. It sorts before zz_row_security_stamp,
--   which makes the row's protection keys from the filled values.
-- - The guard compares at the end of the transaction, because a server of the release before writes a
--   queued run before its node. It takes the row's lock and reads the graph in the next statement, so
--   of two transactions that change one side each, the second sees what the first committed.
--
-- The graph states a run's conversation two times, in the node and as a fact. The derivation gives
-- none where the two differ, so the guard refuses the row then.
--
-- The conditions of the triggers on graph_nodes and graph_tuples stand in the triggers themselves:
-- every save writes those tables, and PostgreSQL calls and queues nothing where a condition is false.
--
-- The messages begin with the constraint's name, because some logs of the server hold the text alone.
--
-- The file repairs nothing. It stops at a row that differs from the graph and lists each one.
--
-- A trigger takes no lock that stops a read. The locks are taken together and never waited for,
-- because every save writes the two tables of the graph.
lock table public.going_requests, public.going_events, public.going_runs, public.graph_nodes, public.graph_tuples
  in share row exclusive mode nowait;

create function public.going_request_copies(id uuid) returns table (author jsonb, project text)
language sql stable as $$
  select node.made_by, coalesce(node.project_key, '')
  from public.graph_nodes node
  where node.kind = 'interaction' and node.id = $1::text
$$;

create function public.going_run_copies(id uuid)
returns table (author_login text, created_at timestamptz, conversation_id uuid)
language sql stable as $$
  select node.made_by ->> 'id', node.made_at,
    case when node.attributes ->> 'conversation' = stated.conversation
      and stated.conversation ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$'
      then stated.conversation::uuid end
  from public.graph_nodes node
  left join lateral (
    select case when fact.asserted then fact.to_id end as conversation
    from public.graph_tuples fact
    where fact.from_kind = 'interaction' and fact.from_id = node.id
      and fact.kind = 'conversation' and fact.to_kind = 'value'
    order by fact.seq desc limit 1
  ) stated on true
  where node.kind = 'interaction' and node.id = $1::text
$$;

create function public.going_requests_fill() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  copies record;
begin
  select * into copies from public.going_request_copies(new.id);
  new.author := coalesce(new.author, copies.author);
  new.project := coalesce(new.project, copies.project);
  return new;
end
$$;
revoke all on function public.going_requests_fill() from public;

create function public.going_runs_fill() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  copies record;
begin
  select * into copies from public.going_run_copies(new.id);
  new.author_login := coalesce(new.author_login, copies.author_login);
  new.created_at := coalesce(new.created_at, copies.created_at);
  new.conversation_id := coalesce(new.conversation_id, copies.conversation_id);
  return new;
end
$$;
revoke all on function public.going_runs_fill() from public;

create function public.going_request_guard(request uuid) returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  held record;
  copies record;
begin
  select r.author, r.project into held from public.going_requests r where r.id = request for no key update;
  if not found then
    return;
  end if;
  select * into copies from public.going_request_copies(request);
  if not found then
    raise exception 'going_requests_follow_graph: short answer % has no node', request
      using errcode = 'check_violation', table = 'going_requests', constraint = 'going_requests_follow_graph';
  end if;
  if (held.author, held.project) is distinct from (copies.author, copies.project) then
    raise exception 'going_requests_follow_graph: short answer % differs from the graph: %', request,
      concat_ws(', ', case when held.author is distinct from copies.author then 'author' end,
        case when held.project is distinct from copies.project then 'project' end)
      using errcode = 'check_violation', table = 'going_requests', constraint = 'going_requests_follow_graph';
  end if;
end
$$;
revoke all on function public.going_request_guard(uuid) from public;

create function public.going_run_guard(run uuid) returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  held record;
  copies record;
begin
  select r.author_login, r.created_at, coalesce(r.conversation_id, r.id) as conversation_id into held
  from public.going_runs r where r.id = run for no key update;
  if not found then
    return;
  end if;
  select * into copies from public.going_run_copies(run);
  if not found then
    raise exception 'going_runs_follow_graph: queued run % has no node', run
      using errcode = 'check_violation', table = 'going_runs', constraint = 'going_runs_follow_graph';
  end if;
  if (held.author_login, held.created_at, held.conversation_id)
    is distinct from (copies.author_login, copies.created_at, copies.conversation_id) then
    raise exception 'going_runs_follow_graph: queued run % differs from the graph: %', run,
      concat_ws(', ', case when held.author_login is distinct from copies.author_login then 'author_login' end,
        case when held.created_at is distinct from copies.created_at then 'created_at' end,
        case when held.conversation_id is distinct from copies.conversation_id then 'conversation_id' end)
      using errcode = 'check_violation', table = 'going_runs', constraint = 'going_runs_follow_graph';
  end if;
end
$$;
revoke all on function public.going_run_guard(uuid) from public;

create function public.going_requests_guard() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  perform public.going_request_guard(new.id);
  return null;
end
$$;
revoke all on function public.going_requests_guard() from public;

create function public.going_runs_guard() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  perform public.going_run_guard(new.id);
  return null;
end
$$;
revoke all on function public.going_runs_guard() from public;

create function public.interaction_guard(interaction text) returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if interaction ~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then
    perform public.going_request_guard(interaction::uuid);
    perform public.going_run_guard(interaction::uuid);
  end if;
end
$$;
revoke all on function public.interaction_guard(text) from public;

create function public.graph_nodes_interaction_guard() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if old.kind = 'interaction' then
    perform public.interaction_guard(old.id);
  end if;
  if tg_op = 'UPDATE' then
    if new.kind = 'interaction' and (old.kind, old.id) is distinct from (new.kind, new.id) then
      perform public.interaction_guard(new.id);
    end if;
  end if;
  return null;
end
$$;
revoke all on function public.graph_nodes_interaction_guard() from public;

create function public.graph_tuples_interaction_guard() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if tg_op <> 'INSERT' then
    if old.from_kind = 'interaction' then
      perform public.interaction_guard(old.from_id);
    end if;
  end if;
  if tg_op <> 'DELETE' then
    if new.from_kind = 'interaction' then
      perform public.interaction_guard(new.from_id);
    end if;
  end if;
  return null;
end
$$;
revoke all on function public.graph_tuples_interaction_guard() from public;

create trigger item_fill before insert on public.going_requests
  for each row when (new.author is null or new.project is null)
  execute function public.going_requests_fill();
create constraint trigger item_guard_insert after insert on public.going_requests
  deferrable initially deferred for each row
  execute function public.going_requests_guard();
create constraint trigger item_guard_update after update on public.going_requests
  deferrable initially deferred for each row
  when ((old.id, old.author, old.project) is distinct from (new.id, new.author, new.project))
  execute function public.going_requests_guard();

create trigger item_fill before insert on public.going_runs
  for each row when (new.author_login is null or new.created_at is null or new.conversation_id is null)
  execute function public.going_runs_fill();
create constraint trigger item_guard_insert after insert on public.going_runs
  deferrable initially deferred for each row
  execute function public.going_runs_guard();
create constraint trigger item_guard_update after update on public.going_runs
  deferrable initially deferred for each row
  when ((old.id, old.author_login, old.created_at, old.conversation_id)
    is distinct from (new.id, new.author_login, new.created_at, new.conversation_id))
  execute function public.going_runs_guard();

create constraint trigger interaction_guard_update after update on public.graph_nodes
  deferrable initially deferred for each row
  when ((old.kind = 'interaction' or new.kind = 'interaction')
    and (old.kind, old.id, old.made_by, old.made_at, old.project_key, old.attributes ->> 'conversation')
      is distinct from (new.kind, new.id, new.made_by, new.made_at, new.project_key, new.attributes ->> 'conversation'))
  execute function public.graph_nodes_interaction_guard();
create constraint trigger interaction_guard_delete after delete on public.graph_nodes
  deferrable initially deferred for each row
  when (old.kind = 'interaction')
  execute function public.graph_nodes_interaction_guard();

create constraint trigger interaction_guard_insert after insert on public.graph_tuples
  deferrable initially deferred for each row
  when (new.from_kind = 'interaction' and new.kind = 'conversation')
  execute function public.graph_tuples_interaction_guard();
create constraint trigger interaction_guard_update after update on public.graph_tuples
  deferrable initially deferred for each row
  when (((old.from_kind = 'interaction' and old.kind = 'conversation')
      or (new.from_kind = 'interaction' and new.kind = 'conversation'))
    and (old.from_kind, old.from_id, old.kind, old.to_kind, old.to_id, old.asserted)
      is distinct from (new.from_kind, new.from_id, new.kind, new.to_kind, new.to_id, new.asserted))
  execute function public.graph_tuples_interaction_guard();
create constraint trigger interaction_guard_delete after delete on public.graph_tuples
  deferrable initially deferred for each row
  when (old.from_kind = 'interaction' and old.kind = 'conversation')
  execute function public.graph_tuples_interaction_guard();

-- The short answers and their parts in the shape of going_requests and going_events. An id is the
-- node's text, so that a read by it uses the key of the graph. A new part has the highest seq.
create view public.going_request_facts with (security_invoker = true) as
select node.id, node.made_by as author, coalesce(node.project_key, '') as project,
  node.attributes ->> 'words' as words, node.made_at as created_at,
  (node.attributes ->> 'ends_at')::timestamptz as ends_at,
  case
    when node.made_by ->> 'kind' = 'user' then lower(btrim(node.made_by ->> 'id') collate "C")
    when node.made_by ->> 'owner' is not null then lower(btrim(node.made_by ->> 'owner') collate "C")
    else coalesce(node.made_by ->> 'kind', '') || ':' || coalesce(node.made_by ->> 'id', '')
  end as card_person
from public.graph_nodes node
where node.kind = 'interaction' and node.state <> 'gone' and node.attributes ->> 'source' = 'going_requests';

create view public.going_request_parts with (security_invoker = true) as
select fact.from_id as request_id, (part.value ->> 'sequence')::integer as sequence,
  part.value ->> 'name' as name, part.value -> 'data' as data, fact.at as created_at, fact.seq
from public.graph_tuples fact
cross join lateral (select fact.to_id::jsonb as value) part
where fact.from_kind = 'interaction' and fact.kind = 'frame' and fact.to_kind = 'value' and fact.asserted;

grant select (id, author, project, words, created_at, ends_at, card_person) on public.going_request_facts to dispatch_reader;
grant select (request_id, sequence, name, data, created_at, seq) on public.going_request_parts to dispatch_reader;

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
    select 'part ' || coalesce(e.sequence, part.sequence) || ' of short answer ' || coalesce(e.request_id, part.request_id) || ' differs from the graph'
    from public.going_events e
    full join (
      select r.id as request_id, stated.sequence, stated.name, stated.data
      from public.going_requests r
      cross join lateral (
        select p.sequence, p.name, p.data from public.going_request_parts p where p.request_id = r.id::text offset 0
      ) stated
    ) part on part.request_id = e.request_id and part.sequence = e.sequence
    where (e.name, e.data) is distinct from (part.name, part.data)
    union all
    select 'queued run ' || r.id || ' ' || case when copies.author_login is null then 'has no node' else 'differs from the graph: ' || concat_ws(', ',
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
