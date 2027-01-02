-- The read login reads the public rows of artifact_deletions alone while its rules are on.
set local lock_timeout = '500ms';
create policy dispatch_read_login on public.artifact_deletions as restrictive for select to dispatch_reader, dispatch_row_limited
  using ((select public.dispatch_reads_every_row()) or (public.dispatch_read_rules_planned() and ("artifact_deletions"."subject_project" in (select unnest(((select public.dispatch_read_public_projects()))::text[])) or ("artifact_deletions"."subject_project" is null and ((false) or ("artifact_deletions"."owner" is not null and "artifact_deletions"."parties" && (array[]::text[])::text[]))))));
