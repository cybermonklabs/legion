-- issue_role_session_holders.team_run: the run of the issue's team whose architect the session is, as
-- the project's daemon published it with the role. A take that the architect makes with its own
-- credential names no run, and its team can hold no plan task yet, so Dispatch reads the run here.
-- Null for every other role, and where the daemon published none.
-- Rollout: a nullable column with no default. The release before this one names its columns in every
-- insert and reads none of this one, so it rolls beside this one
-- (internal/dispatch/store/README.md, "Rolling releases").
set local lock_timeout = '500ms';
alter table public.issue_role_session_holders add column team_run uuid;
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (team_run) on public.issue_role_session_holders to dispatch_reader;
  end if;
end
$$;
