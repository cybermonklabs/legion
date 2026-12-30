-- A request asks here for its role by the step of its build, and nothing else chooses one.
--
-- Every answer but dispatch_app needs a statement that finds the switch off in its one row, no project that is private
-- or being made private, and nobody whose access is limited. A missing row and a null count as something to hide. The
-- facts stand beside the switch because a restored database, or a write by plain SQL, can hold a private project while
-- the switch is off. They say again what dispatch_privacy_active() says, which saves each transaction a call.
--
-- The server's own work has no step to send, and a later release may give an old step an error. It asks
-- dispatch_may_hide(), which holds the same condition once more. The test that enters each state asks both.
--
-- All three functions compare with the one value that hides nothing, so a value that a later migration allows counts as
-- something to hide.
--
-- Step 1 is a build whose handlers may still read tables that later files close to requests. While nothing is hidden it
-- works as the tables' owner. Step 2 is a build whose handlers read no such table. It works as dispatch_open for a
-- reader with full access. The server's code raises its step, once, when no build in production has a handler that reads
-- such a table. No migration raises it.
create or replace function public.dispatch_role_for_build(build_step integer) returns text
language plpgsql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
begin
  return (select case
    when (
      (select count(*) = 1 and bool_and(turned_on_at is null) from public.row_security_switch)
      and not exists (select from public.projects where visibility is distinct from 'public')
      and not exists (
        select from (
          select distinct on (project_key) state
          from public.project_privacy_preparations
          order by project_key, revision desc
        ) newest
        where newest.state is distinct from 'cancelled')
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

create function public.dispatch_may_hide() returns boolean
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select (
    (select count(*) = 1 and bool_and(turned_on_at is null) from public.row_security_switch)
    and not exists (select from public.projects where visibility is distinct from 'public')
    and not exists (
      select from (
        select distinct on (project_key) state
        from public.project_privacy_preparations
        order by project_key, revision desc
      ) newest
      where newest.state is distinct from 'cancelled')
    and not exists (select from public.people where member_kind is distinct from 'full')
  ) is not true
$$;
revoke all on function public.dispatch_may_hide() from public;
grant execute on function public.dispatch_may_hide() to dispatch_app;
