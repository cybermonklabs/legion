-- The read login reads the public rows of artifact_reviews alone while its rules are on.
set local lock_timeout = '500ms';
create policy dispatch_read_login on public.artifact_reviews as restrictive for select to dispatch_reader, dispatch_row_limited
  using ((select public.dispatch_reads_every_row()) or (public.dispatch_read_rules_planned() and ("artifact_reviews"."project_key" in (select unnest(((select public.dispatch_read_public_projects()))::text[])) or ("artifact_reviews"."project_key" is null and ((false) or ("artifact_reviews"."owner" is not null and "artifact_reviews"."parties" && (array[]::text[])::text[])))) and coalesce(substring("artifact_reviews"."parent_issue_key" from '^(.+)-[0-9]+$') = any((select public.dispatch_read_public_projects())::text[]), true)));
