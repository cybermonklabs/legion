-- Run by hand, in one transaction, only after every server is gone that leaves the answer out of the row. The older
-- search trigger reads the answer from the row: a question that such a server answered has none there, so the next
-- change of its words takes the answer out of search. The older trigger also gives no Reply for an answer that the row
-- does not get. The locks are taken together and never waited for.
lock table public.asks, public.graph_tuples in access exclusive mode nowait;
drop trigger if exists item_guard_state_delete on public.graph_tuples;
drop trigger if exists item_guard_state_update on public.graph_tuples;
drop trigger if exists item_guard_state_insert on public.graph_tuples;
drop trigger if exists item_answerer_fill on public.graph_tuples;
drop trigger if exists item_state_fill on public.graph_tuples;
drop trigger if exists item_guard_state on public.asks;
drop function if exists public.graph_tuples_state_fill();

create or replace function public.asks_search() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
begin
  new.search := search_vector('', search_text(new.question || ' ' || ask_search_suffix(new.options, new.answer)));
  return new;
end $$;

create or replace function public.user_threads_ask() RETURNS trigger
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
begin
  if tg_op = 'INSERT' and new.author->>'kind' = 'user' then
    perform user_threads_record(
      new.id, 'ask', 'user', new.author->>'id', new.created_at, null, false,
      new.issue_key, new.artifact_id
    );
  end if;
  if new.answer->>'user' is not null and (tg_op = 'INSERT' or new.answer is distinct from old.answer) then
    perform user_threads_record(
      new.id, 'ask', 'user', new.answer->>'user', (new.answer->>'at')::timestamptz, new.id, true,
      new.issue_key, new.artifact_id
    );
  end if;
  return null;
end;
$$;

create or replace function public.user_threads_record(
  p_thread uuid, p_kind text, p_author_kind text, p_author_id text, p_at timestamptz,
  p_write uuid, p_reply boolean, p_issue text, p_artifact uuid
) returns void language plpgsql as $$
declare
  v_writer text := case when p_author_kind = 'user' then user_threads_login(p_author_id) end;
  v_project text;
begin
  if p_issue is not null then
    select project_key into v_project from issues where key = p_issue;
  elsif p_artifact is not null then
    select project_key into v_project from artifacts where id = p_artifact;
  end if;
  if v_project is null then
    return;
  end if;
  if p_reply then
    update user_threads
    set replied_at = greatest(replied_at, p_at),
        last_reply_id = case when replied_at is null or p_at >= replied_at then p_write else last_reply_id end,
        dismissed_at = case when muted then dismissed_at end,
        read_through = case when muted then greatest(read_through, p_at) else read_through end,
        version = version + 1
    where thread_id = p_thread and login is distinct from v_writer and read_through is not null;
  end if;
  if v_writer is not null then
    insert into user_threads (login, thread_id, kind, project_key, issue_key, artifact_id, read_through)
    values (v_writer, p_thread, p_kind, v_project, p_issue,
            case when p_issue is null then p_artifact end, p_at)
    on conflict (login, thread_id) do update
      set read_through = greatest(user_threads.read_through, excluded.read_through);
  end if;
end;
$$;

create or replace function public.user_threads_item_time() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  item_time timestamptz;
begin
  if new.kind = 'ask' and new.last_reply_id = new.thread_id then
    select (asked.answer->>'at')::timestamptz into item_time
    from public.asks asked
    where asked.id = new.thread_id;
  else
    select node.made_at into item_time
    from public.graph_nodes node
    where node.kind = case when new.kind = 'ask' and new.last_reply_id is not null then 'comment' else new.kind end
      and node.id = coalesce(new.last_reply_id, new.thread_id)::text;
  end if;
  if item_time is null then
    raise exception using errcode = 'object_not_in_prerequisite_state',
      message = format('the %s thread %s names a person in %s, which has no stored time',
        new.kind, new.thread_id, coalesce(new.last_reply_id, new.thread_id));
  end if;
  new.replied_at := item_time;
  new.read_through := item_time - interval '1 microsecond';
  return new;
end;
$$;

create or replace function public.ask_guard(ask uuid) returns void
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

create or replace trigger asks_search BEFORE INSERT OR UPDATE OF question, options, answer ON public.asks FOR EACH ROW EXECUTE FUNCTION public.asks_search();
create or replace trigger user_threads_ask AFTER INSERT OR UPDATE OF answer ON public.asks FOR EACH ROW EXECUTE FUNCTION public.user_threads_ask();
create or replace trigger asks_item_blocks_owed AFTER INSERT OR UPDATE OF question, options, answer ON public.asks FOR EACH ROW EXECUTE FUNCTION public.item_blocks_owe('ask');
create or replace trigger asks_refs_forms_owed_update AFTER UPDATE OF question, options, answer, anchor, block_artifact_id, artifact_id, issue_key ON public.asks FOR EACH ROW WHEN (((old.question IS DISTINCT FROM new.question) OR (old.options IS DISTINCT FROM new.options) OR (old.answer IS DISTINCT FROM new.answer) OR ((old.anchor ->> 'artifact_id'::text) IS DISTINCT FROM (new.anchor ->> 'artifact_id'::text)) OR (old.block_artifact_id IS DISTINCT FROM new.block_artifact_id) OR (old.artifact_id IS DISTINCT FROM new.artifact_id) OR (old.issue_key IS DISTINCT FROM new.issue_key))) EXECUTE FUNCTION public.refs_forms_owe('ask');
create or replace trigger asks_search_items_queue AFTER INSERT OR DELETE OR UPDATE OF question, options, answer, search, edited_at, issue_key, artifact_id, block_artifact_id, author ON public.asks FOR EACH ROW EXECUTE FUNCTION public.search_items_queue_by_id('ask');
create or replace trigger asks_search_term_queue AFTER INSERT OR DELETE OR UPDATE OF question, options, answer, search ON public.asks FOR EACH ROW EXECUTE FUNCTION public.asks_search_term_queue();
drop function if exists public.ask_answer(uuid);
delete from public.schema_migrations where version = 20270102070100;
