-- The read login reads the public rows of check_state_serials alone while its rules are on.
set local lock_timeout = '500ms';
create policy dispatch_read_login on public.check_state_serials as restrictive for select to dispatch_reader, dispatch_row_limited
  using ((select public.dispatch_reads_every_row()) or (public.dispatch_read_rules_planned() and ("check_state_serials"."project_key" in (select unnest(((select public.dispatch_read_public_projects()))::text[])) or ("check_state_serials"."project_key" is null and (false))) and coalesce(substring("check_state_serials"."issue_key" from '^(.+)-[0-9]+$') = any((select public.dispatch_read_public_projects())::text[]), true)));
