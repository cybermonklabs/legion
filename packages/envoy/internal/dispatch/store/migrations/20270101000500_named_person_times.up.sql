-- create trigger takes SHARE ROW EXCLUSIVE on user_threads, which each write of the table waits for
-- and no read does. So the wait for the lock ends after 1.5 s, and the runner then tries again. The limit
-- exceeds deadlock_timeout, 1 s by default, because only then does PostgreSQL cancel a routine autovacuum
-- of the table that holds the lock back.
--
-- The trigger judges only a row whose read_through is a microsecond before its replied_at. The release before
-- writes so the times that it took from the item, and this one writes -infinity for both, which that
-- rule takes too. A row without a read_through is a snooze alone, and it stays without.
--
-- The function runs as its owner, who needs to read kind, id and made_at of graph_nodes, and id and
-- answer of asks.
create function public.user_threads_item_time() returns trigger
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

revoke all on function public.user_threads_item_time() from public;

set local lock_timeout = '1500ms';

create trigger user_threads_item_time before insert on public.user_threads
  for each row
  when (new.read_through = new.replied_at - interval '1 microsecond')
  execute function public.user_threads_item_time();
