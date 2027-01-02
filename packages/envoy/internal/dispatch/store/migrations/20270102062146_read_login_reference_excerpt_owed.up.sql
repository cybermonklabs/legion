-- The read login reads the public rows of reference_excerpt_owed alone while its rules are on.
set local lock_timeout = '500ms';
create policy dispatch_read_login on public.reference_excerpt_owed as restrictive for select to dispatch_reader, dispatch_row_limited
  using ((select public.dispatch_reads_every_row()) or (public.dispatch_read_rules_planned() and ("reference_excerpt_owed"."project_key" in (select unnest(((select public.dispatch_read_public_projects()))::text[])) or ("reference_excerpt_owed"."project_key" is null and ((false) or ("reference_excerpt_owed"."owner" is not null and "reference_excerpt_owed"."parties" && (array[]::text[])::text[]))))));
