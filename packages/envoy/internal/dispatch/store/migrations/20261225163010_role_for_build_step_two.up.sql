-- A request asks here for its role by the step of its build, and nothing else chooses one.
--
-- Every answer but dispatch_app needs a statement that finds the switch off in its one row, no project that is private
-- or being made private, and nobody whose access is limited. A missing row and a null count as something to hide. The
-- facts stand beside the switch because a restored database, or a write by plain SQL, can hold a private project while
-- the switch is off. They say again what dispatch_privacy_active() says, which saves each transaction a call.
--
-- Step 1 is the release before this one. The files after this one take rights from dispatch_app and put policies on
-- tables that its servers use while this release rolls out, so those servers work as the tables' owner. Step 2 is this
-- release, which works as dispatch_open for a reader with full access.
create or replace function public.dispatch_role_for_build(build_step integer) returns text
language plpgsql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
begin
  return (select case
    when (
      (select count(*) = 1 and bool_and(turned_on_at is null) from public.row_security_switch)
      and not exists (select from public.projects where visibility = 'private')
      and not exists (
        select from (
          select distinct on (project_key) state
          from public.project_privacy_preparations
          order by project_key, revision desc
        ) newest
        where newest.state in ('preparing', 'committed'))
      and not exists (select from public.people where member_kind = 'restricted')
    ) is not true then 'dispatch_app'
    when build_step = 1 then 'none'
    when build_step = 2 and current_setting('dispatch.viewer_open', true) = 'true' then 'dispatch_open'
    else 'dispatch_app'
  end);
end
$$;
