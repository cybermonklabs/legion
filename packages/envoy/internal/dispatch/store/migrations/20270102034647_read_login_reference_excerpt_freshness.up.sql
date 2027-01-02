-- The read login reads the public rows of reference_excerpt_freshness alone while its rules are on.
set local lock_timeout = '500ms';
create policy dispatch_read_login on public.reference_excerpt_freshness as restrictive for select to dispatch_reader, dispatch_row_limited
  using ((select public.dispatch_reads_every_row()) or (public.dispatch_read_rules_planned() and ("reference_excerpt_freshness"."project_key" in (select unnest(((select public.dispatch_read_public_projects()))::text[])) or ("reference_excerpt_freshness"."project_key" is null and ((false) or ("reference_excerpt_freshness"."owner" is not null and "reference_excerpt_freshness"."parties" && (array[]::text[])::text[]))))));
