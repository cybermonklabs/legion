-- The read login reads the public rows of project_access alone while its rules are on.
set local lock_timeout = '500ms';
create policy dispatch_read_login on public.project_access as restrictive for select to dispatch_reader, dispatch_row_limited
  using ((select public.dispatch_reads_every_row()) or (public.dispatch_read_rules_planned() and ("project_access"."project_key" in (select unnest(((select public.dispatch_read_public_projects()))::text[])) or ("project_access"."project_key" is null and (false)))));
