-- The read login reads the public rows of issue_external_links alone while its rules are on.
set local lock_timeout = '500ms';
create policy dispatch_read_login on public.issue_external_links as restrictive for select to dispatch_reader, dispatch_row_limited
  using ((select public.dispatch_reads_every_row()) or (public.dispatch_read_rules_planned() and ("issue_external_links"."project_key" in (select unnest(((select public.dispatch_read_public_projects()))::text[])) or ("issue_external_links"."project_key" is null and (false))) and coalesce(substring("issue_external_links"."issue_key" from '^(.+)-[0-9]+$') = any((select public.dispatch_read_public_projects())::text[]), true)));
