-- A server asks for the role of a request by the step of its build, so that a later release can take rights
-- from dispatch_app while servers of this one still answer: that release has the function name another role
-- for the steps before its own. It runs as its owner, since a later answer may read whether anything is private.
create function public.dispatch_role_for_build(build_step integer) returns text
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$ select 'dispatch_app'::text $$;

revoke all on function public.dispatch_role_for_build(integer) from public;
grant execute on function public.dispatch_role_for_build(integer) to dispatch_app;
