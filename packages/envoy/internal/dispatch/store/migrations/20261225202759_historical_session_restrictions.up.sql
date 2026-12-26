-- 20261225202759_historical_session_restrictions.up.sql — the transcript restrictions recorded before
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
-- one until this commits, so the copy misses none. The trigger is made before the rows are marked,
-- because that takes SHARE ROW EXCLUSIVE on agent_sessions: it waits for each open write of a row,
-- which the mark could not see, and holds back the next one. A writer that holds a session's lock can
-- wait for that table while this waits for the session's lock. lock_timeout ends such a wait before
-- Postgres looks for a deadlock, and the runner applies the migration again.
--
-- An image rollback leaves the copied projects and the trigger in place: the release before names
-- neither. The function reads events and session_owners, and no table that a later release drops, so
-- the trigger stays when session_reached_projects goes.
set local lock_timeout = '500ms';

lock table public.session_reached_projects in share mode;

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

do $$
declare
  older_ids text[];
  older_id text;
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
  foreach older_id in array older_ids loop
    perform pg_advisory_xact_lock(1397052243, hashtext(older_id));
  end loop;
  insert into public.agent_sessions (id, seen_before)
  select older.id, true from unnest(older_ids) older (id) order by older.id collate "C";
end
$$;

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
