drop function public.dispatch_may_hide();

do $$
begin
  if to_regrole('dispatch_dump_reader') is not null then
    revoke execute on function public.dispatch_privacy_active() from dispatch_dump_reader;
  end if;
end
$$;

create or replace function public.dispatch_role_for_build(build_step integer) returns text
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$ select 'dispatch_app'::text $$;

create or replace function public.dispatch_privacy_active() returns boolean
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select exists (select from public.projects where visibility = 'private')
    or exists (
      select from (
        select distinct on (project_key) state
        from public.project_privacy_preparations
        order by project_key, revision desc
      ) newest
      where newest.state in ('preparing', 'committed'))
$$;
