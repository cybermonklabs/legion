-- 20261229100003_session_restrictions_kept.up.sql
--
-- Adds to agent_sessions each project that session_reached_projects held for a session before
-- 20261225202759_historical_session_restrictions ran and that its copy missed, because the write was
-- still open then. A pair of a later time records only that a person lost access, which no rule reads.
set local lock_timeout = '500ms';

lock table public.session_reached_projects in share mode;

create temporary view kept_session_pairs as
select pair.session_id, pair.project_key
from public.session_reached_projects pair
where octet_length(pair.session_id) <= 1024
    and pair.first_at < (select applied_at from public.schema_migrations where version = 20261225202759);

insert into public.agent_sessions (id, seen_before)
select distinct pair.session_id, true from kept_session_pairs pair
order by pair.session_id
on conflict (id) do nothing;

update public.agent_sessions held
set target_project_keys = array(
    select distinct project.key from unnest(held.target_project_keys || kept.project_keys) project (key) order by project.key)
from (select pair.session_id, array_agg(distinct pair.project_key) as project_keys from kept_session_pairs pair group by pair.session_id) kept
where held.id = kept.session_id and not coalesce(held.target_project_keys, '{}') @> kept.project_keys;

drop view kept_session_pairs;
