-- A release before legion-envoy-v98.1.0 needs what the function did. This file gives back the trigger with the function that
-- does nothing, and the down file of 20270101080200 then gives the function its work. Run this one after the down file of
-- 20270101195001 and before that of 20270101080200.
--
-- PUBLIC gets no EXECUTE on the function that this makes, as 20261229060000 leaves it.
--
-- Every write of projects queues behind the lock that create trigger waits for, so the wait ends after 500 ms. Run the file
-- again when it does.
set local lock_timeout = '500ms';

create function public.record_project_made_private() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
	return null;
end
$$;
revoke execute on function public.record_project_made_private() from public;

create constraint trigger projects_made_private_reached
    after update of visibility on public.projects
    deferrable initially deferred
    for each row when (old.visibility = 'public' and new.visibility = 'private')
    execute function public.record_project_made_private();

delete from public.schema_migrations where version = 20270101195000;
