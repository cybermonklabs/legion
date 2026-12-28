-- The files after this one take rights from dispatch_open too, on tables that servers of steps 1 and 2 use while this
-- release rolls out. So those servers work as the tables' owner, and only while nothing is hidden from anyone. Step 3 is
-- this release, which works as dispatch_open for a reader with full access.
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
    when build_step in (1, 2) then 'none'
    when build_step = 3 and current_setting('dispatch.viewer_open', true) = 'true' then 'dispatch_open'
    else 'dispatch_app'
  end);
end
$$;
