-- 20270102061500_snoozes_stand_in_user_threads.up.sql: the time until which a person put a question aside stands in that
-- person's row of user_threads. A row without a read_through gives no part in the thread: it holds a snooze alone.
--
-- A build that does not know the column reads and writes user_ask_snooze, so triggers keep both places equal. Each of them
-- writes only a value that the other side does not hold yet, which ends the exchange after one step, and each names the
-- column that it carries, so the key fill does not run it.
--
-- Locks: ACCESS EXCLUSIVE on user_threads and user_ask_snooze until commit, in one statement or not at all. Each holds the
-- marks of persons, so the copy and the checks read few rows.
set local lock_timeout = '500ms';
lock table user_threads, user_ask_snooze in access exclusive mode nowait;

alter table user_threads
  add column snoozed_until timestamptz,
  -- Each read of a part in a thread asks for a read_through since legion-envoy-v91.0.0.
  -- squawk-ignore ban-drop-not-null
  alter column read_through drop not null,
  add constraint user_threads_snooze_alone check (
    read_through is not null
    or (snoozed_until is not null and replied_at is null and last_reply_id is null and dismissed_at is null)
  ) not valid,
  add constraint user_threads_snoozed_kind check (snoozed_until is null or kind = 'ask') not valid;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (snoozed_until) on public.user_threads to dispatch_reader;
  end if;
end
$$;

insert into user_threads (login, thread_id, kind, project_key, issue_key, artifact_id, snoozed_until)
select s.login, a.id, 'ask', coalesce(i.project_key, d.project_key), a.issue_key,
       case when a.issue_key is null then a.artifact_id end, s.snoozed_until
from user_ask_snooze s
join asks a on a.id = s.ask_id
left join issues i on i.key = a.issue_key
left join artifacts d on d.id = a.artifact_id
on conflict (login, thread_id) do update set snoozed_until = excluded.snoozed_until;

do $$
begin
  if exists (
    select from (select login, ask_id, snoozed_until from user_ask_snooze) old
    full join (select login, thread_id, snoozed_until from user_threads where snoozed_until is not null) new
      on (new.login, new.thread_id) = (old.login, old.ask_id)
    where new.snoozed_until is distinct from old.snoozed_until
  ) then
    raise exception 'user_threads does not hold the snoozes of user_ask_snooze';
  end if;
end
$$;

-- Each of the two reads the table once, under the lock that this file holds, as the comparison above does.
-- squawk-ignore constraint-missing-not-valid
alter table user_threads validate constraint user_threads_snooze_alone;
-- squawk-ignore constraint-missing-not-valid
alter table user_threads validate constraint user_threads_snoozed_kind;

create function user_threads_snooze_states_old() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if tg_op = 'DELETE' then
    delete from user_ask_snooze where login = old.login and ask_id = old.thread_id;
  elsif new.snoozed_until is null then
    delete from user_ask_snooze where login = new.login and ask_id = new.thread_id;
  else
    insert into user_ask_snooze as held (login, ask_id, snoozed_until)
    values (new.login, new.thread_id, new.snoozed_until)
    on conflict (login, ask_id) do update set snoozed_until = excluded.snoozed_until
      where held.snoozed_until is distinct from excluded.snoozed_until;
  end if;
  return null;
end
$$;

create function user_ask_snooze_moves_to_threads() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if tg_op = 'DELETE' then
    delete from user_threads where login = old.login and thread_id = old.ask_id and read_through is null;
    update user_threads set snoozed_until = null
    where login = old.login and thread_id = old.ask_id and snoozed_until is not null;
    return null;
  end if;
  insert into user_threads as held (login, thread_id, kind, project_key, issue_key, artifact_id, snoozed_until)
  select new.login, a.id, 'ask', coalesce(i.project_key, d.project_key), a.issue_key,
         case when a.issue_key is null then a.artifact_id end, new.snoozed_until
  from asks a
  left join issues i on i.key = a.issue_key
  left join artifacts d on d.id = a.artifact_id
  where a.id = new.ask_id
  on conflict (login, thread_id) do update set snoozed_until = excluded.snoozed_until
    where held.snoozed_until is distinct from excluded.snoozed_until;
  return null;
end
$$;

revoke all on function user_threads_snooze_states_old(), user_ask_snooze_moves_to_threads() from public;

create trigger user_threads_snooze_states_old_set
  after insert or update of snoozed_until on user_threads
  for each row when (new.snoozed_until is not null)
  execute function user_threads_snooze_states_old();
create trigger user_threads_snooze_states_old_ended
  after update of snoozed_until on user_threads
  for each row when (old.snoozed_until is not null and new.snoozed_until is null)
  execute function user_threads_snooze_states_old();
create trigger user_threads_snooze_states_old_removed
  after delete on user_threads
  for each row when (old.snoozed_until is not null)
  execute function user_threads_snooze_states_old();
create trigger user_ask_snooze_moves_to_threads
  after insert or update of snoozed_until or delete on user_ask_snooze
  for each row execute function user_ask_snooze_moves_to_threads();
