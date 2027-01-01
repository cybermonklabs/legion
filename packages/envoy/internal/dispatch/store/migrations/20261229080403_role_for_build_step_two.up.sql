-- A request asks here for its role by the step of its build, and nothing else chooses one.
--
-- Every answer but dispatch_app needs a statement that finds the switch off in its one row, and nobody whose access is
-- limited. A missing row and a null count as a switch that is on. The question about people stands beside the switch
-- because a restored database, or a write by plain SQL, can hold a limited person while the switch is off.
--
-- A private project does not count. It can be there before the switch is on, and the server's own access checks alone
-- hide it then. They ask dispatch_privacy_active(), so that function must not follow the switch. A dump asks it too, as a
-- login that inherits dispatch_dump_reader.
--
-- The server's own work has no step to send, and a later release may give an old step an error. It asks
-- dispatch_may_hide(), which holds the condition of dispatch_role_for_build() once more: each transaction of a request
-- asks for its role, and a function called from there would cost every one of them. The test that enters each state asks
-- both.
--
-- All three functions compare with the one value that hides nothing, so a value that a later migration allows counts as
-- something to hide.
--
-- Step 1 is a build whose handlers may still read tables that later files close to requests. While the switch is off and
-- nobody is limited it works as the tables' owner. Step 2 is a build whose handlers read no such table. It works as
-- dispatch_open then, for a reader with full access. The server's code raises its step, once, when no build in production
-- has a handler that reads such a table. No migration raises it.
create or replace function public.dispatch_role_for_build(build_step integer) returns text
language plpgsql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
begin
  return (select case
    when (
      (select count(*) = 1 and bool_and(turned_on_at is null) from public.row_security_switch)
      and not exists (select from public.people where member_kind is distinct from 'full')
    ) is not true then 'dispatch_app'
    when build_step = 1 then 'none'
    when build_step = 2 and current_setting('dispatch.viewer_open', true) = 'true' then 'dispatch_open'
    else 'dispatch_app'
  end);
end
$$;

create or replace function public.dispatch_privacy_active() returns boolean
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select exists (select from public.projects where visibility is distinct from 'public')
    or exists (
      select from (
        select distinct on (project_key) state
        from public.project_privacy_preparations
        order by project_key, revision desc
      ) newest
      where newest.state is distinct from 'cancelled')
$$;

do $$
begin
  if to_regrole('dispatch_dump_reader') is not null then
    grant execute on function public.dispatch_privacy_active() to dispatch_dump_reader;
  end if;
end
$$;

create function public.dispatch_may_hide() returns boolean
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select (
    (select count(*) = 1 and bool_and(turned_on_at is null) from public.row_security_switch)
    and not exists (select from public.people where member_kind is distinct from 'full')
  ) is not true
$$;
revoke all on function public.dispatch_may_hide() from public;
grant execute on function public.dispatch_may_hide() to dispatch_app;
