-- The read login reads the public rows of doc_pending_authors alone while its rules are on.
set local lock_timeout = '500ms';
create policy dispatch_read_login on public.doc_pending_authors as restrictive for select to dispatch_reader, dispatch_row_limited
  using ((select public.dispatch_reads_every_row()) or (public.dispatch_read_rules_planned() and ("doc_pending_authors"."project_key" in (select unnest(((select public.dispatch_read_public_projects()))::text[])) or ("doc_pending_authors"."project_key" is null and ((false) or ("doc_pending_authors"."owner" is not null and "doc_pending_authors"."parties" && (array[]::text[])::text[]))))));
