-- The read login reads the public rows of artifact_version_forms alone while its rules are on.
set local lock_timeout = '500ms';
create policy dispatch_read_login on public.artifact_version_forms as restrictive for select to dispatch_reader, dispatch_row_limited
  using ((select public.dispatch_reads_every_row()) or (public.dispatch_read_rules_planned() and ("artifact_version_forms"."project_key" in (select unnest(((select public.dispatch_read_public_projects()))::text[])) or ("artifact_version_forms"."project_key" is null and ((false) or ("artifact_version_forms"."owner" is not null and "artifact_version_forms"."parties" && (array[]::text[])::text[]))))));
