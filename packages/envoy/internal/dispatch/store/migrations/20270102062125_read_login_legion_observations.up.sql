-- The read login reads the public rows of legion_observations alone while its rules are on.
set local lock_timeout = '500ms';
create policy dispatch_read_login on public.legion_observations as restrictive for select to dispatch_reader, dispatch_row_limited
  using ((select public.dispatch_reads_every_row()) or (public.dispatch_read_rules_planned() and ("legion_observations"."project" in (select unnest(((select public.dispatch_read_public_projects()))::text[])) or ("legion_observations"."project" is null and (false))) and coalesce(substring("legion_observations"."issue_key" from '^(.+)-[0-9]+$') = any((select public.dispatch_read_public_projects())::text[]), true)));
