-- 20270102070100_asks_state_follows_graph.up.sql - the state of a question follows its facts.
--
-- asks.state repeats the newest fact answer_state of the question. The fill writes it when such a fact arrives, and the
-- guard of 20270101000050 compares it at the end of the transaction. A server of the release before writes the state, the
-- answer and the resolution in the row itself, before or after the facts: the fill then finds the state that it would write.
--
-- The fill:
-- - It locks the row and reads the facts in the next statements, so of two transactions the second sees what the first
--   left. It writes the row, so the lock on the id that the guard takes would not do.
-- - The search text, the Reply rows and the marks for the indexes need the answer, which only the facts hold. So the fill
--   writes them too, and no trigger of asks names the column answer. All values of one ending come in one statement, and
--   each ending states answer_state again. So the other values of an answer start nothing.
-- - The graph's writer stores the facts that name a person after the values, in a statement of their own, and the Reply
--   rows need the person who answered. So these rows start at answered_by, which each answer states again. Its time and
--   its event tell the ending that it belongs to.
-- - The time of an answer tells it from every other one (asks.Given). The same answer stated again gives no Reply.
-- - Of two endings of which the one with the lower number comes last, the other one has done all this already.
-- - The server names people in the thread before the facts of the answer arrive. user_threads_item_time leaves the time of
--   their Reply empty, and the fill gives it to them. So user_threads_record leaves the version of such a row alone:
--   the row is new, and a version is what a person's dismissal names. It still leaves a row without a read_through as it is,
--   and it still leaves a muted row dismissed and marks it read through the reply.
--
-- ask_answer gives the answer of the view ask_answers by the question's id alone. The view needs the row, which a trigger
-- before its insert does not have yet.
--
-- The guard takes a changed state beside the columns of 20270101000100. PostgreSQL cannot change the condition of a
-- constraint trigger in place, and to drop one stops the reads of its table, so these have names of their own.
--
-- The functions that the triggers of asks already call change under the locks, because the older triggers would call them
-- with the older columns. The locks stop no read and are never waited for, because every save writes graph_tuples.
--
-- The functions run as their owner, who needs to read asks, graph_nodes and graph_tuples, and to write asks, user_threads
-- and the four tables of marks.
lock table public.asks, public.graph_tuples in share row exclusive mode nowait;

create function public.ask_answer(id uuid) returns table (answer jsonb)
language sql stable parallel safe as $$
  select jsonb_build_object(
    'user', (
      select person.to_id
      from (
        select distinct on (fact.to_kind, fact.to_id) fact.to_id, fact.asserted, fact.seq
        from public.graph_tuples fact
        where fact.from_kind = 'ask' and fact.from_id = $1::text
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
  )
  from (
    select max(newest.to_id) filter (where newest.kind = 'answer_state') as state,
      max(newest.to_id) filter (where newest.kind = 'answer') as words,
      max(newest.to_id) filter (where newest.kind = 'selected') as selected,
      max(newest.to_id) filter (where newest.kind = 'answered_at') as answered_at
    from (
      select distinct on (fact.kind) fact.kind, fact.to_id, fact.asserted
      from public.graph_tuples fact
      where fact.from_kind = 'ask' and fact.from_id = $1::text and fact.to_kind = 'value'
        and fact.kind in ('answer', 'answer_state', 'answered_at', 'selected')
      order by fact.kind, fact.seq desc
    ) newest
    where newest.asserted
  ) held
  where held.state = 'answered'
$$;

create function public.graph_tuples_state_fill() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  asked record;
  copies record;
  given jsonb;
  searched tsvector;
  overtaken boolean;
  answered_before boolean;
  given_again boolean;
  ending bigint := new.seq;
begin
  if new.from_id !~ '^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$' then
    return null;
  end if;
  select a.id, a.question, a.options, a.issue_key, a.artifact_id into asked
  from public.asks a where a.id = new.from_id::uuid for no key update;
  if not found then
    return null;
  end if;
  select a.answer into given from public.ask_answer(asked.id) a;
  if new.kind = 'answered_by' then
    select stated.seq into ending
    from public.graph_tuples stated
    where stated.from_kind = 'ask' and stated.from_id = new.from_id and stated.kind = 'answer_state' and stated.to_kind = 'value'
      and stated.at = new.at and stated.source_event = new.source_event
    order by stated.seq desc limit 1;
    if not found then
      return null;
    end if;
  else
    select c.state into copies from public.ask_copies(asked.id) c;
    if not found then
      return null;
    end if;
    searched := search_vector('', search_text(asked.question || ' ' || ask_search_suffix(asked.options, given)));
    update public.asks a set state = copies.state, search = searched
    where a.id = asked.id and (a.state, a.search) is distinct from (copies.state, searched);
    if not found then
      insert into public.search_items_queue (kind, item_id) values ('ask', new.from_id);
    end if;
    insert into public.ask_block_state (ask_id, owed_at, windows_owed_at) values (asked.id, now(), now())
    on conflict (ask_id) do update set owed_at = excluded.owed_at, windows_owed_at = excluded.windows_owed_at;
  end if;

  select exists (
    select from public.graph_tuples later
    where later.from_kind = 'ask' and later.from_id = new.from_id and later.kind = 'answer_state' and later.to_kind = 'value'
      and later.seq > ending
  ) into overtaken;
  select coalesce((
    select earlier.asserted and earlier.to_id = 'answered'
    from public.graph_tuples earlier
    where earlier.from_kind = 'ask' and earlier.from_id = new.from_id and earlier.kind = 'answer_state' and earlier.to_kind = 'value'
      and earlier.seq < ending
    order by earlier.seq desc limit 1
  ), false) into answered_before;
  select given is not null and answered_before and count(*) = 2 and count(distinct stated.to_id) = 1 into given_again
  from (
    select fact.to_id
    from public.graph_tuples fact
    where fact.from_kind = 'ask' and fact.from_id = new.from_id and fact.kind = 'answered_at' and fact.to_kind = 'value'
    order by fact.seq desc limit 2
  ) stated;
  if overtaken or given_again or (given is null and not answered_before) then
    return null;
  end if;
  if new.kind = 'answer_state' then
    insert into public.refs_forms_owed (kind, id, enqueued_at) values ('ask', asked.id, now())
    on conflict (kind, id) do update set enqueued_at = excluded.enqueued_at;
  elsif given ->> 'user' is not null then
    perform user_threads_record(
      asked.id, 'ask', 'user', given ->> 'user', (given ->> 'at')::timestamptz, asked.id, true,
      asked.issue_key, asked.artifact_id
    );
  end if;
  return null;
end
$$;
revoke all on function public.graph_tuples_state_fill() from public;

create or replace function public.asks_search() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  given jsonb;
begin
  select a.answer into given from public.ask_answer(new.id) a;
  new.search := search_vector('', search_text(new.question || ' ' || ask_search_suffix(new.options, given)));
  return new;
end
$$;
revoke all on function public.asks_search() from public;

create or replace function public.user_threads_ask() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  given jsonb;
begin
  if new.author->>'kind' = 'user' then
    perform user_threads_record(
      new.id, 'ask', 'user', new.author->>'id', new.created_at, null, false,
      new.issue_key, new.artifact_id
    );
  end if;
  select a.answer into given from public.ask_answer(new.id) a;
  if given ->> 'user' is not null then
    perform user_threads_record(
      new.id, 'ask', 'user', given ->> 'user', (given ->> 'at')::timestamptz, new.id, true,
      new.issue_key, new.artifact_id
    );
  end if;
  return null;
end
$$;

create or replace function public.user_threads_record(p_thread uuid, p_kind text, p_author_kind text, p_author_id text,
  p_at timestamptz, p_write uuid, p_reply boolean, p_issue text, p_artifact uuid) returns void
language plpgsql as $$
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
        read_through = case
          when muted then greatest(read_through, p_at)
          when replied_at is null and last_reply_id = p_write then p_at - interval '1 microsecond'
          else read_through
        end,
        version = version + case when replied_at is null and last_reply_id = p_write then 0 else 1 end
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
  names_in_answer boolean := new.kind = 'ask' and new.last_reply_id is not distinct from new.thread_id;
  item_time timestamptz;
begin
  select node.made_at into item_time
  from public.graph_nodes node
  where node.kind = case when new.kind = 'ask' and new.last_reply_id is not null and not names_in_answer then 'comment' else new.kind end
    and node.id = coalesce(new.last_reply_id, new.thread_id)::text;
  if item_time is null then
    raise exception using errcode = 'object_not_in_prerequisite_state',
      message = format('the %s thread %s names a person in %s, which has no stored time',
        new.kind, new.thread_id, coalesce(new.last_reply_id, new.thread_id));
  end if;
  new.replied_at := case when not names_in_answer then item_time end;
  new.read_through := case when names_in_answer then item_time else item_time - interval '1 microsecond' end;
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
  select a.node_kind, a.node_address, a.author, a.created_at, a.state, a.artifact_id, a.block_artifact_id,
    case when pg_input_is_valid(a.anchor ->> 'artifact_id', 'uuid') then (a.anchor ->> 'artifact_id')::uuid::text
      else a.anchor ->> 'artifact_id' end as anchor into held
  from public.asks a where a.id = ask;
  if not found then
    return;
  end if;
  select c.author, c.created_at, c.state, c.artifact_id, c.block_artifact_id, c.anchor_artifact_id::text as anchor into copies
  from public.ask_copies(ask) c;
  if not found then
    raise exception 'asks_follow_graph: question % has no node', ask
      using errcode = 'check_violation', table = 'asks', constraint = 'asks_follow_graph';
  end if;
  if held.anchor is null and copies.anchor = held.block_artifact_id::text then
    copies.anchor := null;
  end if;
  if (held.node_kind, held.node_address, held.author, held.created_at, held.state, held.artifact_id, held.block_artifact_id, held.anchor)
    is distinct from ('ask', ask::text, copies.author, copies.created_at, copies.state, copies.artifact_id, copies.block_artifact_id, copies.anchor) then
    raise exception 'asks_follow_graph: question % differs from the graph: %', ask,
      concat_ws(', ', case when held.node_kind is distinct from 'ask' then 'node_kind' end,
        case when held.node_address is distinct from ask::text then 'node_address' end,
        case when held.author is distinct from copies.author then 'author' end,
        case when held.created_at is distinct from copies.created_at then 'created_at' end,
        case when held.state is distinct from copies.state then 'state' end,
        case when held.artifact_id is distinct from copies.artifact_id then 'artifact_id' end,
        case when held.block_artifact_id is distinct from copies.block_artifact_id then 'block_artifact_id' end,
        case when held.anchor is distinct from copies.anchor then 'anchor' end)
      using errcode = 'check_violation', table = 'asks', constraint = 'asks_follow_graph';
  end if;
end
$$;

create or replace trigger asks_search before insert or update of question, options on public.asks
  for each row execute function public.asks_search();
create or replace trigger user_threads_ask after insert on public.asks
  for each row execute function public.user_threads_ask();
create or replace trigger asks_item_blocks_owed after insert or update of question, options on public.asks
  for each row execute function public.item_blocks_owe('ask');
create or replace trigger asks_refs_forms_owed_update
  after update of question, options, anchor, block_artifact_id, artifact_id, issue_key on public.asks
  for each row
  when (old.question is distinct from new.question or old.options is distinct from new.options
    or old.anchor ->> 'artifact_id' is distinct from new.anchor ->> 'artifact_id'
    or old.block_artifact_id is distinct from new.block_artifact_id or old.artifact_id is distinct from new.artifact_id
    or old.issue_key is distinct from new.issue_key)
  execute function public.refs_forms_owe('ask');
create or replace trigger asks_search_items_queue
  after insert or delete or update of question, options, search, edited_at, issue_key, artifact_id, block_artifact_id, author on public.asks
  for each row execute function public.search_items_queue_by_id('ask');
create or replace trigger asks_search_term_queue after insert or delete or update of question, options, search on public.asks
  for each row execute function public.asks_search_term_queue();

create constraint trigger item_guard_state after update on public.asks
  deferrable initially deferred for each row
  when (old.state is distinct from new.state)
  execute function public.asks_guard();

create trigger item_state_fill after insert on public.graph_tuples
  for each row
  when (new.from_kind = 'ask' and new.kind = 'answer_state' and new.to_kind = 'value')
  execute function public.graph_tuples_state_fill();
create trigger item_answerer_fill after insert on public.graph_tuples
  for each row
  when (new.from_kind = 'ask' and new.kind = 'answered_by' and new.to_kind <> 'value' and new.asserted)
  execute function public.graph_tuples_state_fill();
create constraint trigger item_guard_state_insert after insert on public.graph_tuples
  deferrable initially deferred for each row
  when (new.from_kind = 'ask' and new.kind = 'answer_state' and new.to_kind = 'value')
  execute function public.graph_tuples_item_guard();
create constraint trigger item_guard_state_update after update on public.graph_tuples
  deferrable initially deferred for each row
  when (((old.from_kind = 'ask' and old.kind = 'answer_state' and old.to_kind = 'value')
      or (new.from_kind = 'ask' and new.kind = 'answer_state' and new.to_kind = 'value'))
    and (old.from_kind, old.from_id, old.kind, old.to_kind, old.to_id, old.asserted, old.seq)
      is distinct from (new.from_kind, new.from_id, new.kind, new.to_kind, new.to_id, new.asserted, new.seq))
  execute function public.graph_tuples_item_guard();
create constraint trigger item_guard_state_delete after delete on public.graph_tuples
  deferrable initially deferred for each row
  when (old.from_kind = 'ask' and old.kind = 'answer_state' and old.to_kind = 'value')
  execute function public.graph_tuples_item_guard();
