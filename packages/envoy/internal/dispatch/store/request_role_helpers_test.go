package store

// asksAsStepTwo has the requests of a build of step 1 ask for their role as a build of step 2, which knows OpenRole. The
// function that the migration made goes on under the name dispatch_role_for_step.
const asksAsStepTwo = `
	alter function public.dispatch_role_for_build(integer) rename to dispatch_role_for_step;
	create function public.dispatch_role_for_build(build_step integer) returns text
	language sql stable parallel safe security definer set search_path = pg_catalog, public, pg_temp
	as $$ select public.dispatch_role_for_step(case build_step when 1 then 2 else build_step end) $$;
	revoke all on function public.dispatch_role_for_build(integer) from public;
	grant execute on function public.dispatch_role_for_build(integer) to dispatch_app`
