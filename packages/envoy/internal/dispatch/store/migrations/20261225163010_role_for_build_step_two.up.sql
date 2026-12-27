-- The files after this one take rights from dispatch_app and put policies on tables that servers of step 1 use while
-- this release rolls out. So those servers work as the tables' owner, but only while everybody may see everything.
-- The step is decided first, so a server of this release pays for no read.
create or replace function public.dispatch_role_for_build(build_step integer) returns text
language plpgsql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
begin
  if build_step is distinct from 1 then
    return 'dispatch_app';
  end if;
  if public.dispatch_privacy_active() or exists (select from public.people where member_kind = 'restricted') then
    return 'dispatch_app';
  end if;
  return 'none';
end
$$;
