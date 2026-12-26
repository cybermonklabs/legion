-- Keep deferred project-privacy bookkeeping effective after role restoration on PostgreSQL before 18.
alter function public.record_project_made_private() security definer;
alter function public.record_project_made_private() set search_path = pg_catalog, public, pg_temp;
revoke all on function public.record_project_made_private() from public, dispatch_app, dispatch_row_limited;
