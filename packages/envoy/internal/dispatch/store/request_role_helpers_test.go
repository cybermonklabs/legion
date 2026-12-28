package store

const asksAsStepTwo = `
	alter function public.dispatch_role_for_build(integer) rename to dispatch_role_for_step;
	create function public.dispatch_role_for_build(build_step integer) returns text
	language sql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp
	as $$ select public.dispatch_role_for_step(case build_step when 1 then 2 else build_step end) $$;
	revoke all on function public.dispatch_role_for_build(integer) from public;
	grant execute on function public.dispatch_role_for_build(integer) to dispatch_app`
