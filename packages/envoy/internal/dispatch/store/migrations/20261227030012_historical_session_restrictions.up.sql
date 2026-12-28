-- 20261227030012_historical_session_restrictions.up.sql — the transcript restrictions recorded before
-- agent_sessions decides them, and a mark on each session that is older than its row.
--
-- The release before hides a transcript from a viewer who does not see a project that
-- session_reached_projects pairs with its session. The migration after this one replaces that rule,
-- for both builds, with one that reads agent_sessions alone. So every pair goes into
-- target_project_keys first. A copy only adds projects, and changes no session's project_key.
--
-- Every session with a row by now is marked seen_before, because a use of it can be missing. The rows
-- of older sessions are made before the copy, or their pairs would have no row to go to. They have no
-- person, because an older session counts as used by more than one. An id over 1024 bytes gets no row,
-- as in store.RecordSessionUse, and a session without one is refused.
--
-- The insert trigger marks each later row, whichever code makes it. It runs as its owner, because row
-- security can hide the earlier event from the role that inserts. It stays volatile and its name
-- sorts after agent_sessions_first_use, so it reads what committed while that trigger waited for the
-- session's lock.
--
-- Locks: SHARE on session_reached_projects waits for each open write of a pair and holds back the next
-- one until this commits, so the copy misses none. EXCLUSIVE on agent_sessions waits for each open write
-- of a row, and for each open write that names a session, since its stamp reads that session's row for key
-- share. It holds back the next of both, and no plain read. It stands for the first-use lock of every
-- session at once, so the locks of this transaction do not grow with the sessions, and the insert runs
-- without agent_sessions_first_use, which takes that lock and does nothing else. A writer that holds one
-- of the two tables can wait for the other. lock_timeout ends such a wait before Postgres looks for a
-- deadlock, and the runner applies the migration again.
--
-- Each new row looks for the stored rows that name its session, so this comes after the indexes
-- events_user_agent_session and write_suggestions_suggested. The rows, the copy and the rule that reads
-- them stay next to each other: a session without its row answers nobody under that rule, and a row
-- without its pairs answers everybody.
--
-- An image rollback leaves the copied projects and the trigger in place: the release before names
-- neither. The function reads events and session_owners, and no table that a later release drops, so
-- the trigger stays when session_reached_projects goes.
set local lock_timeout = '500ms';

lock table public.session_reached_projects in share mode;
lock table public.agent_sessions in exclusive mode;

create function public.agent_sessions_mark_seen_before() returns trigger
language plpgsql volatile security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  new.seen_before := new.seen_before
    or exists (select from public.events e where e.actor ->> 'kind' = 'session' and e.actor ->> 'id' = new.id)
    or exists (select from public.events e where e.actor -> 'act' ->> 'session' = new.id)
    or exists (select from public.session_owners o where o.session_id = new.id);
  return new;
end
$$;
revoke all on function public.agent_sessions_mark_seen_before() from public;

create trigger agent_sessions_seen_before_insert before insert on public.agent_sessions
  for each row execute function public.agent_sessions_mark_seen_before();

alter table public.agent_sessions disable trigger agent_sessions_first_use;

do $$
declare
  older_ids text[];
begin
  older_ids := array(
    select named.id
    from (
      select reached.session_id from public.session_reached_projects reached
      union
      select listed ->> 'session_id' from public.route_roster roster, jsonb_array_elements(roster.sessions) listed
    ) named (id)
    where named.id <> '' and octet_length(named.id) <= 1024
      and not exists (select from public.agent_sessions held where held.id = named.id)
    order by named.id collate "C");
  insert into public.agent_sessions (id, seen_before)
  select older.id, true from unnest(older_ids) older (id) order by older.id collate "C";
end
$$;

alter table public.agent_sessions enable trigger agent_sessions_first_use;

update public.agent_sessions set seen_before = true where not seen_before;

update public.agent_sessions held
set target_project_keys = array(
  select distinct project.key
  from unnest(held.target_project_keys || reached.project_keys) project (key)
  order by project.key)
from (
  select pair.session_id, array_agg(distinct pair.project_key) as project_keys
  from public.session_reached_projects pair
  group by pair.session_id
) reached
where held.id = reached.session_id
  and not held.target_project_keys @> reached.project_keys;
