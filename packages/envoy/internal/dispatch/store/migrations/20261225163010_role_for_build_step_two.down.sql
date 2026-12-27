create or replace function public.dispatch_role_for_build(build_step integer) returns text
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$ select 'dispatch_app'::text $$;
