-- The read login reads the public rows of doc_closed_edit_sources alone while its rules are on.
set local lock_timeout = '500ms';
create policy dispatch_read_login on public.doc_closed_edit_sources as restrictive for select to dispatch_reader, dispatch_row_limited
  using ((select public.dispatch_reads_every_row()) or (public.dispatch_read_rules_planned() and ("doc_closed_edit_sources"."project_key" in (select unnest(((select public.dispatch_read_public_projects()))::text[])) or ("doc_closed_edit_sources"."project_key" is null and ((false) or ("doc_closed_edit_sources"."owner" is not null and "doc_closed_edit_sources"."parties" && (array[]::text[])::text[]))))));
