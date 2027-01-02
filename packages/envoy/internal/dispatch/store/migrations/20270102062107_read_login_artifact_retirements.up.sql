-- The read login reads the public rows of artifact_retirements alone while its rules are on.
set local lock_timeout = '500ms';
create policy dispatch_read_login on public.artifact_retirements as restrictive for select to dispatch_reader, dispatch_row_limited
  using ((select public.dispatch_reads_every_row()) or (public.dispatch_read_rules_planned() and ("artifact_retirements"."project_key" in (select unnest(((select public.dispatch_read_public_projects()))::text[])) or ("artifact_retirements"."project_key" is null and ((false) or ("artifact_retirements"."owner" is not null and "artifact_retirements"."parties" && (array[]::text[])::text[]))))));
