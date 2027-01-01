-- 20261229080511_live_session_rows.up.sql — a row in agent_sessions for each live session that has none.
--
-- The migration after this one makes the rows of all older sessions that have none, and holds back the first write of
-- every session for as long as it runs. Nearly all such sessions are in the listener's list of live ones, so this makes
-- their rows before, one session's lock at a time, and leaves the other only those that came to the list meanwhile. The
-- rows are the ones that it makes: without a person and marked seen_before.
--
-- The locks grow with the live sessions, which are about a thousand, and not with the stored ones.
set local lock_timeout = '3s';
insert into public.agent_sessions (id, seen_before)
select listed.id, true
from (
  select distinct entry ->> 'session_id' as id
  from public.route_roster roster, jsonb_array_elements(roster.sessions) entry
) listed
where listed.id <> '' and octet_length(listed.id) <= 1024
  and not exists (select from public.agent_sessions held where held.id = listed.id)
order by listed.id collate "C"
on conflict (id) do nothing;
